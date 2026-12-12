package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"time"
)

const (
	mcpRestartOwner   uint64 = 1
	mcpStatelessOwner uint64 = 2
	bridgePing               = 15 * time.Second
	bridgeTTL                = 90 * time.Second
	httpMCPTTL               = time.Hour
	mcpIdleGrace             = 30 * time.Second
)

func bridgeDigest(key string) string {
	if len(key) != 64 {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// owner 是进程内序号，不能用于跨重启认领。只有仍待恢复且属于这个桥和
// 同一 agent 的任务可续租。仅换连接，不唤醒任务、不改进度时间、不产生回调。
func (st *Store) restoreBridge(c *mcpConn, last string) {
	agent, _ := c.get()
	st.mu.Lock()
	defer st.mu.Unlock()
	if c.closed.Load() || c.bridge == "" {
		return
	}
	for _, s := range st.sessions {
		if s.mcpOwner != mcpRestartOwner || s.mcpBridge != c.bridge || s.Agent != agent || isPaused(s.Status) {
			continue
		}
		s.mcpOwner = c.owner
		if s.ID == last {
			c.setLast(last)
		}
	}
}

// 在 Store 的写事务内接管。校验不通过时，change 会连同归属一起回滚。
// REST/CLI 的实际进展解绑旧连接。读取、改名、手动编辑与补写证据不接管。
func (s *Session) claimMCP(source ...*mcpConn) error {
	if len(source) == 0 || source[0] == nil {
		s.mcpOwner = 0
		s.mcpBridge = ""
		return nil
	}
	c := source[0]
	if err := s.checkMCPWriter(c); err != nil {
		return err
	}
	s.mcpOwner = c.owner
	s.mcpBridge = c.bridge
	return nil
}

// 元数据写入也必须挡住旧连接，但不能因此转移任务归属。
func (s *Session) checkMCPWriter(c *mcpConn) error {
	if c == nil {
		return nil
	}
	if c.closed.Load() || (c.owner < s.mcpOwner && c.owner != mcpStatelessOwner) {
		return bad("MCP 连接已关闭或该会话已被更新的连接接管，请重新连接")
	}
	return nil
}

// 在 m.mu 内先封住迟到的写入，再在锁外处理 Store 的失联会话。
func (m *mcpSessions) drop(c *mcpConn) {
	c.closed.Store(true)
	delete(m.conns, c.id)
	c.closeReminders()
}

func (srv *Server) disconnectMCP(id string) {
	m := srv.mcp
	m.mu.Lock()
	c := m.conns[id]
	if c != nil {
		m.drop(c)
	}
	m.mu.Unlock()
	if c != nil {
		srv.store.expireMCP(time.Now(), func(s *Session) bool { return s.mcpOwner == c.owner }, true)
	}
}

func (srv *Server) sweepMCP(at time.Time) {
	m := srv.mcp
	m.mu.Lock()
	live := make(map[uint64]bool, len(m.conns))
	serial := m.serial
	for _, c := range m.conns {
		ttl := httpMCPTTL
		if c.stdio {
			ttl = bridgeTTL
		}
		if at.Sub(c.touched) >= ttl {
			m.drop(c)
			continue
		}
		live[c.owner] = true
		c.checkReminders()
	}
	m.mu.Unlock()
	srv.store.expireMCP(at, func(s *Session) bool {
		switch s.mcpOwner {
		case 0:
			return false
		case mcpRestartOwner:
			return at.Sub(m.started) >= bridgeTTL
		case mcpStatelessOwner:
			return at.UnixMilli()-s.UpdatedAt >= httpMCPTTL.Milliseconds()
		default:
			return s.mcpOwner <= serial && !live[s.mcpOwner]
		}
	}, false)
}

var errMCPReclaimed = errors.New("会话已接管或状态已改变")

func (st *Store) expireMCP(at time.Time, expired func(*Session) bool, disconnected bool) {
	type candidate struct {
		id, agent, ext string
		owner          uint64
		updated        int64
	}
	var list []candidate
	st.mu.Lock()
	for _, s := range st.sessions {
		if !isPaused(s.Status) && expired(s) {
			list = append(list, candidate{s.ID, s.Agent, s.ExternalID, s.mcpOwner, s.UpdatedAt})
		}
	}
	st.mu.Unlock()
	for _, ref := range list {
		// 超时不等于退出。若仍在写对话，下一轮继续核对。磁盘扫描不持锁。
		if !disconnected && theTranscripts.lastActivity(ref.agent, ref.ext) > at.Add(-bridgeTTL).UnixMilli() {
			continue
		}
		_, err := st.change(ref.id, func(s *Session) error {
			if isPaused(s.Status) || s.mcpOwner != ref.owner || !expired(s) || s.mcpOwner == mcpStatelessOwner && s.UpdatedAt != ref.updated {
				return errMCPReclaimed
			}
			// 暂停计时，保留显式图的当前节点、条目状态和结果。只收起这张卡，
			// 不能整组归档，其他执行器可能仍在运行或等待答复。
			st.setSessionStatus(s, "paused")
			s.StatusNote = "MCP 连接超时，已暂停计时。工具重新上报进度后继续。"
			if disconnected {
				s.StatusNote = "MCP 工具已断开，已暂停计时。工具重新上报进度后继续。"
			}
			addEvent(s, "mcp-expired", s.StatusNote)
			if !s.Archived && st.archivePolicy.Enabled {
				s.Archived = true
				st.archiveReason = "mcp-expired"
			}
			return nil
		})
		if err != nil && !errors.Is(err, errMCPReclaimed) {
			log.Printf("[mcp] 回收会话 %s：%v", ref.id, err)
		}
	}
}

// 用户明确打开桌面后，生命周期由用户管理，自动拉起标志不再生效。
func (srv *Server) keepDesktop() {
	if m := srv.mcp; m != nil {
		m.mu.Lock()
		m.pinned = true
		m.mu.Unlock()
	}
}

// 将新请求的准入与最后一次空闲检查放在同一个锁内。浏览器 SSE、网关请求
// 和进行中的写操作均需等到结束，不能在实际写入与 Flush 之间关掉进程。
func (srv *Server) autoHandler(next http.Handler) http.Handler {
	m := srv.mcp
	if !m.auto {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		if m.closing {
			m.mu.Unlock()
			http.Error(w, "Tick 正在退出，请重新连接", http.StatusServiceUnavailable)
			return
		}
		// The automatically created float subscribes before any tool connects.
		// Counting that one read-only stream would keep its own process alive.
		if srv.desktop && srv.floatStream != "" && r.Method == http.MethodGet &&
			r.URL.Path == "/api/stream" && r.URL.Query().Get("float") == srv.floatStream {
			m.mu.Unlock()
			next.ServeHTTP(w, r)
			return
		}
		m.requests++
		if r.Method != http.MethodGet || r.URL.Path == "/api/stream" {
			m.idleSince = time.Time{}
		}
		m.mu.Unlock()
		defer func() {
			m.mu.Lock()
			m.requests--
			m.mu.Unlock()
		}()
		next.ServeHTTP(w, r)
	})
}

func (srv *Server) beginIdleExit(at time.Time) bool {
	m := srv.mcp
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.auto || m.pinned || m.closing || m.quit == nil {
		return false
	}
	if len(m.conns) > 0 || m.requests > 0 {
		m.idleSince = time.Time{}
		return false
	}
	st := srv.store
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, s := range st.sessions {
		if !s.Archived && !isEnded(s.Status) && s.Status != "paused" {
			m.idleSince = time.Time{}
			return false
		}
	}
	if m.idleSince.IsZero() {
		m.idleSince = at
	}
	if at.Sub(m.idleSince) < mcpIdleGrace {
		return false
	}
	m.closing = true
	return true
}

func (srv *Server) watchMCP() {
	timer := time.NewTicker(5 * time.Second)
	defer timer.Stop()
	for at := range timer.C {
		srv.sweepMCP(at)
		if srv.beginIdleExit(at) {
			log.Print("[mcp] 自动拉起的 Tick 已空闲，退出")
			srv.mcp.quit()
			return
		}
	}
}
