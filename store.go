package main

// 会话、清单、通知的数据模型和状态机。单项修改走 Store.change，失败整体回滚。

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	maxAgent, maxID, maxTitle, maxText = 40, 200, 200, 300
	maxNote, maxSummary, maxPath       = 2000, 4000, 500
	maxItems, maxEvents, maxEventText  = 1000, 300, 300
	maxNotices, maxGroup               = 300, 60
)

var (
	sessionStatus = []string{"planning", "running", "waiting", "blocked", "paused", "done", "failed", "cancelled"}
	itemStatus    = []string{"todo", "doing", "done", "skipped", "blocked"}
	itemResults   = []string{"passed", "failed", "unknown", "unverified"}
	noticeKinds   = []string{"info", "success", "warning"} // agent 主动发；waiting / blocked / done / failed 随状态自动生成
	statusText    = map[string]string{"planning": "回到写清单", "running": "继续执行", "waiting": "等你", "blocked": "受阻", "paused": "待续", "done": "完成", "failed": "失败", "cancelled": "取消"}
	itemText      = map[string]string{"todo": "重开", "doing": "开始", "done": "勾选", "skipped": "跳过", "blocked": "卡住"}
	noticeDefault = map[string]string{"waiting": "等你回复", "blocked": "卡住了", "done": "做完了", "failed": "没做成"}
)

func isWaiting(s string) bool { return s == "waiting" || s == "blocked" }
func isEnded(s string) bool   { return s == "done" || s == "failed" || s == "cancelled" }

// 等待和结束时，进行中条目的计时暂停：条目耗时只算 agent 干活的时间
func isPaused(s string) bool { return s == "paused" || isWaiting(s) || isEnded(s) }

type Item struct {
	ID            string       `json:"id"`
	Text          string       `json:"text"`
	Group         string       `json:"group,omitempty"` // 所属模块：清单里 "# 模块名" 那一行之后的条目都归它，界面按模块分段显示
	StateID       string       `json:"stateId,omitempty"`
	Status        string       `json:"status"`
	Note          string       `json:"note"`
	SpentMs       int64        `json:"spentMs"`
	StartedAt     int64        `json:"startedAt"`
	DoneAt        int64        `json:"doneAt"`
	Result        string       `json:"result,omitempty"`   // 显式验收结果；done 仅表示执行结束，不能推出 passed
	Evidence      string       `json:"evidence,omitempty"` // Run 或证据入口，不存独立 Run 台账
	ResultHistory []ItemResult `json:"resultHistory,omitempty"`
	UpdatedAt     int64        `json:"updatedAt,omitempty"` // 单项实际内容/状态更新；重复同值不刷新
}

func recordItemUpdate(it *Item, before Item) {
	if it.Text != before.Text || it.Group != before.Group || it.StateID != before.StateID || it.Status != before.Status || it.Note != before.Note || it.Result != before.Result || it.Evidence != before.Evidence {
		it.UpdatedAt = now()
	}
}

type ItemResult struct {
	At       int64  `json:"at"`
	Result   string `json:"result"`
	Evidence string `json:"evidence,omitempty"`
	Note     string `json:"note,omitempty"`
}

// Explicit result reports preserve summaries; identical reports are idempotent.
func reportItemResult(it *Item, result string) {
	it.Result = result
	report := ItemResult{At: now(), Result: result, Evidence: it.Evidence, Note: it.Note}
	if n := len(it.ResultHistory); n > 0 {
		last := it.ResultHistory[n-1]
		if last.Result == report.Result && last.Evidence == report.Evidence && last.Note == report.Note {
			return
		}
	}
	it.ResultHistory = append(it.ResultHistory, report)
}

type Event struct {
	At   int64  `json:"at"`
	Type string `json:"type"`
	Text string `json:"text"`
}

type Session struct {
	mcpOwner     uint64        // 只在 Store 锁内读写，0 代表非 MCP 任务，绝不把连接 ID 发到 API
	mcpBridge    string        // stdio 桥在重启后证明归属用的摘要，不进入 API
	ID           string        `json:"id"`
	Key          string        `json:"key"`
	Agent        string        `json:"agent"`
	ExternalID   string        `json:"externalId"`
	ParentID     string        `json:"parentId"` // 子 agent 的会话：挂在哪个主会话下（只支持一层）
	Title        string        `json:"title"`
	Goal         string        `json:"goal"`
	Workspace    string        `json:"workspace"`
	Link         string        `json:"link"`
	Status       string        `json:"status"`
	StatusNote   string        `json:"statusNote"`
	Summary      string        `json:"summary"`
	Archived     bool          `json:"archived"`
	Hint         string        `json:"-"` // 只在命令行解析登记结果时用（服务端的 hint 字段），不存盘
	CreatedAt    int64         `json:"createdAt"`
	UpdatedAt    int64         `json:"updatedAt"`
	EndedAt      int64         `json:"endedAt"`
	WaitMs       int64         `json:"waitMs"`
	WaitSince    int64         `json:"waitSince"`
	IdleMs       int64         `json:"idleMs"`
	NextItem     int           `json:"nextItem"`
	Items        []*Item       `json:"items"`
	Events       []Event       `json:"events"`
	StateMachine *StateMachine `json:"stateMachine,omitempty"`

	TitleHistory []string `json:"titleHistory,omitempty"` // 改名前的标题；独立保留供查找，不随动态记录裁剪
}

type Notice struct {
	ID        string `json:"id"`
	At        int64  `json:"at"`
	SessionID string `json:"sessionId"`
	Agent     string `json:"agent"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Text      string `json:"text"`
	Read      bool   `json:"read"`
}

// apiError 带 HTTP 状态码，消息直接给 agent 或用户看
type apiError struct {
	Status int
	Msg    string
}

func (e *apiError) Error() string { return e.Msg }
func bad(format string, a ...any) error {
	return &apiError{400, fmt.Sprintf(format, a...)}
}

func now() int64 { return time.Now().UnixMilli() }

func newID(prefix string, n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

func fmtMs(ms int64) string {
	s := max(ms/1000, 0)
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	m := s / 60
	if m < 60 {
		return fmt.Sprintf("%dm %02ds", m, s%60)
	}
	return fmt.Sprintf("%dh %02dm", m/60, m%60)
}

// ---------- 输入：只在边界校验一次 ----------

// field 接收可缺省的字符串：nil 表示没给，"" 表示清空
func field(p *string, name string, limit int) (*string, error) {
	if p == nil {
		return nil, nil
	}
	v := strings.TrimSpace(*p)
	if utf8.RuneCountInString(v) > limit {
		return nil, bad("%s 超过 %d 个字符", name, limit)
	}
	return &v, nil
}

func required(p *string, name string, limit int) (string, error) {
	v, err := field(p, name, limit)
	if err != nil {
		return "", err
	}
	if v == nil || *v == "" {
		return "", bad("缺少 %s", name)
	}
	return *v, nil
}

func oneOf(p *string, name string, allowed []string) (string, error) {
	if p == nil {
		return "", nil
	}
	if !slices.Contains(allowed, *p) {
		return "", bad("%s 只能是 %s", name, strings.Join(allowed, " / "))
	}
	return *p, nil
}

// 回到对话的链接会被系统默认程序打开，只放行网页和常见 agent 的协议
var linkSchemes = []string{"http", "https", "codex", "claude", "cursor", "vscode", "vscode-insiders", "kiro", "windsurf", "zed"}

func linkAllowed(v string) bool {
	scheme, rest, ok := strings.Cut(v, "://")
	return ok && rest != "" && slices.Contains(linkSchemes, strings.ToLower(scheme))
}

func linkField(p *string) (*string, error) {
	v, err := field(p, "link", maxPath)
	if err != nil || v == nil || *v == "" {
		return v, err
	}
	if !linkAllowed(*v) {
		return nil, bad("link 只支持 %s 这些协议，例如 https://… 或 codex://threads/<id>", strings.Join(linkSchemes, " / "))
	}
	return v, nil
}

type itemInput struct {
	ID               string
	Text             string
	Group            string
	StateID          string
	Status           string
	Note             *string
	Result, Evidence *string
}

// moduleHead 清单里的模块标题行："# 后端"、"## 前端"。返回模块名；不是标题行返回 ok=false
func moduleHead(s string) (string, bool) {
	t := strings.TrimLeft(s, "#")
	if t == s || (t != "" && t[0] != ' ' && t[0] != '\t') {
		return "", false // 不以 # 开头，或 "#3 修复" 这种编号
	}
	return strings.TrimSpace(t), true
}

// items 的每一项可以是字符串，或 {text, group, status, note}。
// 字符串 "# 模块名" 是模块标题：不算条目，它后面的条目都归这个模块，直到下一个标题（"#" 单独一行回到不分模块）
func parseItems(raw []json.RawMessage) ([]itemInput, error) {
	if len(raw) > maxItems*2 { // 模块标题行不算条目，给它们留一倍的位置
		return nil, bad("items 最多 %d 条", maxItems)
	}
	out := make([]itemInput, 0, len(raw))
	ids := map[string]bool{}
	group := ""
	for i, r := range raw {
		name := fmt.Sprintf("items[%d]", i)
		var s string
		if json.Unmarshal(r, &s) == nil {
			if g, ok := moduleHead(s); ok {
				group = clip(g, maxGroup)
				continue
			}
			t, err := required(&s, name, maxText)
			if err != nil {
				return nil, err
			}
			out = append(out, itemInput{Text: t, Group: group})
			continue
		}
		var o struct {
			ID, Text, Group, StateID, Status, Note, Result, Evidence *string
		}
		if err := json.Unmarshal(r, &o); err != nil {
			return nil, bad("%s 必须是字符串或 {text, group, stateId, status, note}", name)
		}
		t, err := required(o.Text, name+".text", maxText)
		if err != nil {
			return nil, err
		}
		st, err := oneOf(o.Status, name+".status", itemStatus)
		if err != nil {
			return nil, err
		}
		note, err := field(o.Note, name+".note", maxNote)
		if err != nil {
			return nil, err
		}
		g, err := field(o.Group, name+".group", maxGroup)
		if err != nil {
			return nil, err
		}
		stateID, err := field(o.StateID, name+".stateId", maxID)
		if err != nil {
			return nil, err
		}
		id, err := field(o.ID, name+".id", maxID)
		if err != nil {
			return nil, err
		}
		if id != nil {
			if *id == "" || ids[*id] {
				return nil, bad("%s.id 为空或重复", name)
			}
			ids[*id] = true
		}
		result, err := oneOf(o.Result, name+".result", itemResults)
		if err != nil {
			return nil, err
		}
		evidence, err := field(o.Evidence, name+".evidence", maxNote)
		if err != nil {
			return nil, err
		}
		x := itemInput{Text: t, Group: group, Status: st, Note: note, Evidence: evidence}
		if id != nil {
			x.ID = *id
		}
		if stateID != nil {
			x.StateID = *stateID
		}
		if o.Result != nil {
			x.Result = &result
		}
		if g != nil {
			x.Group = *g
		}
		out = append(out, x)
	}
	if len(out) > maxItems {
		return nil, bad("items 最多 %d 条", maxItems)
	}
	return out, nil
}

// ---------- Store ----------

type Store struct {
	mu               sync.Mutex
	file             string
	sessions         map[string]*Session
	notices          []*Notice
	pending          []*Notice                     // 本次修改中新建或改动的通知，落盘后推送
	pendingCallbacks []CallbackEvent               // 本次修改中触发的回调，锁外异步投递
	pendingRecall    bool                          // 本次修改从归档召回了会话
	recallReason     string                        // 召回原因
	archiveReason    string                        // 单项归档原因，区分手动与 MCP 失联
	agentReminders   map[string]agentReminderState // 仅请求响应内提示的内存节流，不是用户通知或会话状态

	archivePolicy ArchivePolicy

	subMu      sync.Mutex
	subs       map[chan Frame]struct{}
	onNotice   atomic.Pointer[func(*Notice)]
	onCallback atomic.Pointer[func(CallbackEvent)]

	rejectedStateMachines atomic.Int64
	rejectedTransitions   atomic.Int64
	derivedStateMachines  atomic.Int64
	explicitStateMachines atomic.Int64
	autoArchivedCount     atomic.Int64
	recalledCount         atomic.Int64
	sseDroppedFrames      atomic.Int64

	// 落盘合并：修改后最多等 saveDelay 写一次。多个 agent 一起高频勾选时，
	// 每次请求都整份重写会让请求排队（实测每次 15~20ms）
	saveMu    sync.Mutex // 串行写文件
	saveTimer *time.Timer
	dirty     bool
}

const saveDelay = 250 * time.Millisecond

// pushEvents 推送给页面的会话快照里带的动态条数（完整的用 GET 取）
const pushEvents = 40

// Frame 是推给 SSE 订阅者的一条消息
type Frame struct {
	Event string
	Data  []byte
}

type diskData struct {
	MCPActive  []string          `json:"mcpActive,omitempty"`  // 仅会话 ID，重启后给原工具留重连时间
	MCPBridges map[string]string `json:"mcpBridges,omitempty"` // 会话 ID → 桥密钥摘要，绝不保存原值
	Version    int               `json:"version"`
	Sessions   []*Session        `json:"sessions"`
	Notices    []*Notice         `json:"notices"`
}

func OpenStore(dir string) (*Store, error) {
	st := &Store{
		file:          filepath.Join(dir, "sessions.json"),
		sessions:      map[string]*Session{},
		subs:          map[chan Frame]struct{}{},
		archivePolicy: defaultArchivePolicy(),
	}
	b, err := os.ReadFile(st.file)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	var d diskData
	if err := json.Unmarshal(b, &d); err != nil {
		backup := fmt.Sprintf("%s.corrupt-%d", st.file, now())
		if rerr := os.Rename(st.file, backup); rerr != nil {
			return nil, fmt.Errorf("数据文件无法解析（%v），也没能移走：%w", err, rerr)
		}
		log.Printf("数据文件无法解析，已移到 %s，从空数据开始：%v", backup, err)
		return st, nil
	}
	for _, s := range d.Sessions {
		if s.StateMachine == nil {
			s.StateMachine = deriveStateMachine(s)
		}
		st.sessions[s.ID] = s
	}
	for _, id := range d.MCPActive {
		if s := st.sessions[id]; s != nil && !isPaused(s.Status) {
			s.mcpOwner = mcpRestartOwner
			s.mcpBridge = d.MCPBridges[id]
		}
	}
	st.notices = d.Notices
	supersedeOld(st.notices)
	unread := 0
	for _, n := range st.notices {
		if !n.Read {
			unread++
		}
	}
	log.Printf("[库] 载入 %d 个会话，%d 条通知（%d 条没读）", len(st.sessions), len(st.notices), unread)
	return st, nil
}

const (
	noticeTTL     = 24 * time.Hour // 没读的通知放这么久还没人看，自动算已读
	waitNoticeTTL = 72 * time.Hour // 会话还在“等你 / 受阻”的，通知多留几天；会话本身在列表里一直看得到
)

// ExpireOld 把放得太久还没读的通知自动算已读（通知历史还在，只是不再算未读、不再闪）；返回条数。
// 子 agent 问完就退场、没收尾的会话会一直挂着“等你”，靠这个清掉它的未读
func (st *Store) ExpireOld() int {
	// 在锁内才能看会话状态；只在确有过期的才走 change（它会落盘并推送）
	expired := func(n *Notice) bool {
		ttl := noticeTTL
		if isWaiting(n.Kind) {
			if s := st.sessions[n.SessionID]; s != nil && isWaiting(s.Status) {
				ttl = waitNoticeTTL
			}
		}
		return !n.Read && now()-n.At > ttl.Milliseconds()
	}
	st.mu.Lock()
	has := slices.ContainsFunc(st.notices, expired)
	st.mu.Unlock()
	if !has {
		return 0
	}
	count := 0
	_, _ = st.change("", func(*Session) error {
		count = st.markRead(expired)
		return nil
	})
	log.Printf("[通知] 过期 %d 条未读，自动算已读", count)
	return count
}

// markDirty 在 st.mu 内调用：记下有改动，saveDelay 后写盘（已经排上就不重复排）
func (st *Store) markDirty() {
	st.dirty = true
	if st.saveTimer == nil {
		st.saveTimer = time.AfterFunc(saveDelay, func() {
			if err := st.Flush(); err != nil {
				log.Printf("数据写盘失败，1 秒后重试：%v", err)
				st.mu.Lock()
				st.saveTimer = nil
				st.markDirty()
				st.saveTimer.Reset(time.Second)
				st.mu.Unlock()
			}
		})
	}
}

// Flush 把还没写盘的改动立刻写下去（退出前、测试里调用）。序列化在锁内，写文件在锁外
func (st *Store) Flush() error {
	st.saveMu.Lock()
	defer st.saveMu.Unlock()
	st.mu.Lock()
	if st.saveTimer != nil {
		st.saveTimer.Stop()
		st.saveTimer = nil
	}
	if !st.dirty {
		st.mu.Unlock()
		return nil
	}
	d := diskData{Version: 2, Sessions: make([]*Session, 0, len(st.sessions)), Notices: st.notices}
	for _, s := range st.sessions {
		d.Sessions = append(d.Sessions, s)
		if s.mcpOwner != 0 && !isPaused(s.Status) {
			d.MCPActive = append(d.MCPActive, s.ID)
			if s.mcpBridge != "" {
				if d.MCPBridges == nil {
					d.MCPBridges = map[string]string{}
				}
				d.MCPBridges[s.ID] = s.mcpBridge
			}
		}
	}
	b, err := json.Marshal(d)
	st.dirty = false
	st.mu.Unlock()
	if err == nil {
		err = st.write(b)
	}
	if err != nil {
		st.mu.Lock()
		st.dirty = true
		st.mu.Unlock()
	}
	return err
}

func (st *Store) write(b []byte) error {
	if err := os.MkdirAll(filepath.Dir(st.file), 0o755); err != nil {
		return err
	}
	tmp := st.file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	// Windows 上杀毒或索引偶尔短暂占用目标文件，重试几次
	for attempt := 1; ; attempt++ {
		err := os.Rename(tmp, st.file)
		if err == nil || attempt >= 4 {
			return err
		}
		time.Sleep(time.Duration(50*attempt) * time.Millisecond)
	}
}

func (st *Store) Subscribe() (chan Frame, func()) {
	ch := make(chan Frame, 64)
	st.subMu.Lock()
	st.subs[ch] = struct{}{}
	st.subMu.Unlock()
	return ch, func() {
		st.subMu.Lock()
		delete(st.subs, ch)
		st.subMu.Unlock()
	}
}

func (st *Store) publish(event string, v any) {
	st.subMu.Lock()
	defer st.subMu.Unlock()
	if len(st.subs) == 0 {
		return
	}
	b, _ := json.Marshal(v)
	for ch := range st.subs {
		select {
		case ch <- Frame{event, b}:
		default:
			// Missing even one delete/archive would leave a client stale forever.
			// Only this publisher can send under subMu. Discard the stale backlog
			// and tell the reader to reload rather than blocking a Store write.
			dropped := int64(1)
		drain:
			for {
				select {
				case <-ch:
					dropped++
				default:
					break drain
				}
			}
			st.sseDroppedFrames.Add(dropped)
			ch <- Frame{Event: "resync", Data: []byte("{}")}
		}
	}
}

// change 在锁内执行 fn；成功则落盘并推送，失败把会话和通知恢复原样
func (st *Store) change(sessionID string, fn func(s *Session) error) (*Session, error) {
	st.mu.Lock()
	return st.changeLocked(sessionID, false, fn)
}

// Also used by Start, which must keep key lookup, insertion and initialization
// atomic. Always releases st.mu before invoking callbacks or returning.
func (st *Store) changeLocked(sessionID string, created bool, fn func(s *Session) error) (*Session, error) {
	var s *Session
	var backup *Session
	if sessionID != "" {
		s = st.sessions[sessionID]
		if s == nil {
			st.mu.Unlock()
			return nil, &apiError{404, "没有会话 " + sessionID}
		}
		if !created {
			backup = cloneSession(s)
		}
	}
	noticeBackup := cloneNotices(st.notices)
	st.pendingCallbacks = nil
	st.pendingRecall = false
	st.recallReason = ""
	st.archiveReason = ""
	err := fn(s)
	if err == nil {
		if s != nil {
			if backup != nil && backup.Status != s.Status {
				st.syncMachineStatus(s)
			}
			if backup != nil && backup.StateMachine != nil && s.StateMachine != nil &&
				backup.StateMachine.Current != s.StateMachine.Current &&
				!slices.ContainsFunc(st.pendingCallbacks, func(ev CallbackEvent) bool { return ev.Event == "state.transition" }) {
				st.pendingCallbacks = append(st.pendingCallbacks, CallbackEvent{
					Event: "state.transition", At: now(), SessionID: s.ID,
					From: backup.StateMachine.Current, To: s.StateMachine.Current, Trigger: "sync",
				})
			}
			s.UpdatedAt = now()
		}
		st.markDirty()
	}
	if err != nil {
		if created {
			delete(st.sessions, sessionID)
		} else if backup != nil {
			st.sessions[sessionID] = backup
		}
		st.notices = noticeBackup
		st.pending = nil
		st.pendingCallbacks = nil
		st.pendingRecall = false
		st.recallReason = ""
		st.mu.Unlock()
		return nil, err
	}
	var snap *Session
	if s != nil {
		snap = cloneSession(s)
	}
	pending := cloneNotices(st.pending)
	st.pending = nil
	pendingCbs := slices.Clone(st.pendingCallbacks)
	st.pendingCallbacks = nil
	recalled := st.pendingRecall
	recallReason := st.recallReason
	st.pendingRecall = false
	st.recallReason = ""
	// 在锁内推送，保证订阅者收到的顺序和修改顺序一致（publish 不阻塞）。
	// 推送只带最近 pushEvents 条动态（页面最多显示 40 条），否则每勾一项都要把几百条动态序列化、解析一遍
	if snap != nil {
		pub := *snap
		if n := len(pub.Events); n > pushEvents {
			pub.Events = pub.Events[n-pushEvents:]
		}
		st.publish("session", &pub)
		if backup != nil && !backup.Archived && pub.Archived {
			if st.archiveReason == "" {
				st.archiveReason = "manual"
			} else {
				st.autoArchivedCount.Add(1)
			}
			pendingCbs = append(pendingCbs, CallbackEvent{
				Event: "session.archived", At: now(), SessionID: pub.ID, Reason: st.archiveReason,
			})
		}
		if recalled {
			st.recalledCount.Add(1)
			st.publish("recall", map[string]any{"session": &pub, "reason": recallReason})
			pendingCbs = append(pendingCbs, CallbackEvent{
				Event:     "session.recalled",
				At:        now(),
				SessionID: pub.ID,
				Reason:    recallReason,
			})
		}
	}
	for _, n := range pending {
		st.publish("notice", n)
	}
	st.mu.Unlock()

	if backup != nil && snap != nil && backup.Status != snap.Status {
		log.Printf("[会话] %s %s → %s", sessionID, backup.Status, snap.Status)
	}
	for _, n := range pending {
		state := "新"
		if n.Read {
			state = "已读"
		}
		log.Printf("[通知] %s %s %s 会话=%s", n.ID, state, n.Kind, n.SessionID)
	}
	if hook := st.onNotice.Load(); hook != nil {
		for _, n := range pending {
			if !n.Read {
				(*hook)(n)
			}
		}
	}
	if hook := st.onCallback.Load(); hook != nil {
		for _, cb := range pendingCbs {
			(*hook)(cb)
		}
	}
	return snap, nil
}

// SetOnNotice 设置新通知的回调（桌面端弹系统通知），在锁外调用
func (st *Store) SetOnNotice(fn func(*Notice)) { st.onNotice.Store(&fn) }

// SetOnCallback 设置生命周期与状态机回调，在锁外异步投递
func (st *Store) SetOnCallback(fn func(CallbackEvent)) { st.onCallback.Store(&fn) }

func cloneSession(s *Session) *Session {
	c := *s
	c.TitleHistory = slices.Clone(s.TitleHistory)
	c.Items = make([]*Item, len(s.Items))
	for i, it := range s.Items {
		x := *it
		x.ResultHistory = slices.Clone(it.ResultHistory)
		c.Items[i] = &x
	}
	c.Events = slices.Clone(s.Events)
	c.StateMachine = cloneStateMachine(s.StateMachine)
	return &c
}

func cloneNotices(ns []*Notice) []*Notice {
	out := make([]*Notice, len(ns))
	for i, n := range ns {
		x := *n
		out[i] = &x
	}
	return out
}

// ---------- 读 ----------

func (st *Store) Sessions(includeArchived bool) []*Session {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := []*Session{}
	for _, s := range st.sessions {
		if includeArchived || !s.Archived {
			out = append(out, cloneSession(s))
		}
	}
	slices.SortFunc(out, func(a, b *Session) int { return int(b.UpdatedAt - a.UpdatedAt) })
	return out
}

// The canvas only needs recall rows for archived roots. Keep history and
// state-machine payloads in the store until the user recalls a task.
func (st *Store) screenSnapshot() []any {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]any, 0, len(st.sessions))
	for _, s := range st.sessions {
		if !s.Archived {
			out = append(out, cloneSession(s))
		} else if s.ParentID == "" {
			done := 0
			for _, it := range s.Items {
				if it.Status == "done" || it.Status == "skipped" {
					done++
				}
			}
			out = append(out, map[string]any{
				"id": s.ID, "title": s.Title, "status": s.Status, "updatedAt": s.UpdatedAt,
				"archived": true, "items": []any{}, "archiveProgress": map[string]int{"done": done, "total": len(s.Items)},
			})
		}
	}
	return out
}

func (st *Store) Session(id string) (*Session, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.sessions[id]
	if s == nil {
		return nil, &apiError{404, "没有会话 " + id}
	}
	return cloneSession(s), nil
}

func (st *Store) Notices() []*Notice {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := cloneNotices(st.notices)
	slices.Reverse(out)
	return out
}

// ---------- 状态与计时 ----------

func addEvent(s *Session, typ, text string) {
	s.Events = append(s.Events, Event{At: now(), Type: typ, Text: clip(text, maxEventText)})
	if len(s.Events) > maxEvents {
		s.Events = slices.Clone(s.Events[len(s.Events)-maxEvents:])
	}
}

func setItemStatus(s *Session, it *Item, status string) bool {
	if it.Status == status {
		return false
	}
	t := now()
	if it.StartedAt != 0 {
		it.SpentMs += t - it.StartedAt
		it.StartedAt = 0
	}
	if status == "doing" && !isPaused(s.Status) {
		it.StartedAt = t
	}
	it.DoneAt = 0
	if status == "done" || status == "skipped" {
		it.DoneAt = t
	}
	it.Status = status
	it.UpdatedAt = t
	return true
}

func (st *Store) setSessionStatus(s *Session, status string) bool {
	prev := s.Status
	if prev == status {
		return false
	}
	t := now()
	if isWaiting(prev) && s.WaitSince != 0 {
		s.WaitMs += t - s.WaitSince
		s.WaitSince = 0
	}
	if isWaiting(status) {
		s.WaitSince = t
	}
	// 不再等你了：之前那条“等你 / 受阻”通知自动算已读
	if isWaiting(prev) {
		st.markRead(func(n *Notice) bool { return n.SessionID == s.ID && isWaiting(n.Kind) })
	}
	// 结束后又被重新打开：中间空着的时间不算总耗时，也不算干活
	if isEnded(prev) && !isEnded(status) && s.EndedAt != 0 {
		s.IdleMs += t - s.EndedAt
	}
	pause, resume := !isPaused(prev) && isPaused(status), isPaused(prev) && !isPaused(status)
	for _, it := range s.Items {
		if it.Status != "doing" {
			continue
		}
		if pause && it.StartedAt != 0 {
			it.SpentMs += t - it.StartedAt
			it.StartedAt = 0
		}
		if resume {
			it.StartedAt = t
		}
	}
	s.EndedAt = 0
	if isEnded(status) {
		s.EndedAt = t
	}
	s.Status = status
	return true
}

// unarchive：归档过的会话又有 agent 接着干活（开始做某条、改状态、追加或重发清单、重新登记、发通知），
// 自动放回列表，不然新进度只进了“已归档”，悬浮窗和大屏都看不见
func (st *Store) unarchiveWithReason(s *Session, reason string) bool {
	if s.Archived {
		s.Archived = false
		addEvent(s, "unarchive", "有新进展，移出归档")
		st.pendingRecall = true
		if st.recallReason == "" {
			st.recallReason = reason
		}
		return true
	}
	return false
}

func (st *Store) wake(s *Session) {
	ended := isEnded(s.Status)
	st.setSessionStatus(s, "running")
	if ended {
		st.syncMachineStatus(s)
		s.Summary = ""
	}
	s.StatusNote = ""
	addEvent(s, "running", statusText["running"])
}

// 清单里有条目动过，写清单阶段就算开工了；有条目在做而会话暂停着，说明 agent 已回到工作
func (st *Store) autoRun(s *Session) {
	if s.Status == "planning" && slices.ContainsFunc(s.Items, func(it *Item) bool { return it.Status != "todo" }) {
		st.setSessionStatus(s, "running")
	} else if isPaused(s.Status) && slices.ContainsFunc(s.Items, func(it *Item) bool { return it.Status == "doing" }) {
		st.wake(s)
	}
}

func newItem(s *Session, x itemInput) *Item {
	it := &Item{ID: "i" + strconv.Itoa(s.NextItem), Text: x.Text, Group: x.Group, StateID: x.StateID, Status: "todo", UpdatedAt: now()}
	s.NextItem++
	if x.Note != nil {
		it.Note = *x.Note
	}
	if x.Evidence != nil {
		it.Evidence = *x.Evidence
	}
	if x.Result != nil {
		reportItemResult(it, *x.Result)
	}
	if x.Status != "" {
		setItemStatus(s, it, x.Status)
	}
	return it
}

// ---------- 通知 ----------

func (st *Store) pushNotice(s *Session, agent, kind, title, text string) *Notice {
	n := &Notice{ID: newID("n_", 5), At: now(), Agent: agent, Kind: kind, Title: title, Text: clip(text, maxNote)}
	if s != nil {
		n.SessionID, n.Agent, n.Title = s.ID, s.Agent, s.Title
		// 同一会话的状态通知只留最新一条没读：agent 常常先报“做完了”紧接着又问“接下来？”，
		// 两条都挂着，用户会看到同一个会话既做完了又在等你。agent 主动发的 info / success / warning 不受影响
		if isStatusNotice(kind) {
			st.markRead(func(x *Notice) bool { return x.SessionID == s.ID && isStatusNotice(x.Kind) })
		}
	}
	st.notices = append(st.notices, n)
	if len(st.notices) > maxNotices {
		st.notices = slices.Clone(st.notices[len(st.notices)-maxNotices:])
	}
	st.pending = append(st.pending, n)
	return n
}

// isStatusNotice 随会话状态自动生成的通知（等你 / 受阻 / 做完 / 没做成）
func isStatusNotice(kind string) bool {
	_, ok := noticeDefault[kind]
	return ok
}

// supersedeOld 打开旧数据时整理一次：每个会话只留最新一条没读的状态通知（老版本留下的“做完了 + 在等你”成对未读）
func supersedeOld(ns []*Notice) {
	seen := map[string]bool{}
	for i := len(ns) - 1; i >= 0; i-- { // 新的在后面
		n := ns[i]
		if n.Read || n.SessionID == "" || !isStatusNotice(n.Kind) {
			continue
		}
		if seen[n.SessionID] {
			n.Read = true
		}
		seen[n.SessionID] = true
	}
}

func (st *Store) markRead(match func(*Notice) bool) int {
	count := 0
	for _, n := range st.notices {
		if !n.Read && match(n) {
			n.Read = true
			st.pending = append(st.pending, n)
			count++
		}
	}
	return count
}

// ---------- 业务操作（输入已在 API 层解码，这里做校验和修改） ----------

type StartInput struct {
	mcp                                             *mcpConn
	Agent, Title, ExternalID, Goal, Workspace, Link *string
	ParentID                                        *string `json:"parentId"` // 子 agent 的会话挂在主会话下
	Items                                           []json.RawMessage
	StateMachine                                    json.RawMessage `json:"stateMachine"`
}

// Unfinished 同一 agent 还没收尾的其他主会话（不含子任务、不含已归档），最近动过的在前。
// 新登记会话时提醒 agent：其中有本对话之前开的，就先收尾，或者改用它追加条目，不要一个对话开好几个
func (st *Store) Unfinished(agent, except string) []*Session {
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []*Session
	for _, s := range st.sessions {
		if s.ID != except && s.Agent == agent && s.ParentID == "" && !s.Archived && !isEnded(s.Status) {
			out = append(out, &Session{ID: s.ID, Title: s.Title, Status: s.Status, UpdatedAt: s.UpdatedAt, ExternalID: s.ExternalID})
		}
	}
	slices.SortFunc(out, func(a, b *Session) int { return int(b.UpdatedAt - a.UpdatedAt) })
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

// unfinishedHint 给 agent 看的提醒文字（命令行和 MCP 共用）；没有就返回空
func unfinishedHint(list []*Session) string {
	if len(list) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "注意：你还有 %d 个会话没收尾。其中有本对话之前开的，先 tick finish 收尾（或改用它 tick plan / tick add 追加，不要一个对话开多个会话）；别的对话的不用管：", len(list))
	for _, s := range list {
		fmt.Fprintf(&b, "\n  %s  %s（%s）", s.ID, s.Title, statusLabel[s.Status])
	}
	return b.String()
}

// Start 登记会话。同 agent + externalId 拿回原会话（attached=true），只追加文字不同的新条目
func (st *Store) Start(in StartInput) (s *Session, attached bool, err error) {
	agent, err := required(in.Agent, "agent", maxAgent)
	if err != nil {
		return nil, false, err
	}
	agent = strings.ToLower(agent)
	title, err := required(in.Title, "title", maxTitle)
	if err != nil {
		return nil, false, err
	}
	ext, err := field(in.ExternalID, "externalId", maxID)
	if err != nil {
		return nil, false, err
	}
	goal, err := field(in.Goal, "goal", maxNote)
	if err != nil {
		return nil, false, err
	}
	ws, err := field(in.Workspace, "workspace", maxPath)
	if err != nil {
		return nil, false, err
	}
	link, err := linkField(in.Link)
	if err != nil {
		return nil, false, err
	}
	items, err := parseItems(in.Items)
	if err != nil {
		return nil, false, err
	}
	for _, x := range items {
		if x.ID != "" {
			return nil, false, bad("登记条目不能指定已有 id，请用完整清单更新")
		}
	}
	explicitSM, err := parseStateMachine(in.StateMachine)
	if err != nil {
		st.rejectedStateMachines.Add(1)
		return nil, false, err
	}
	if explicitSM == nil {
		for i, x := range items {
			if x.StateID != "" {
				st.rejectedStateMachines.Add(1)
				return nil, false, bad("items[%d].stateId 需要同时提供 stateMachine", i)
			}
		}
	}
	parent, err := field(in.ParentID, "parentId", maxID)
	if err != nil {
		return nil, false, err
	}
	val := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	key := ""
	if val(ext) != "" {
		key = agent + ":" + val(ext)
	}

	st.mu.Lock()
	if p := val(parent); p != "" {
		ps := st.sessions[p]
		if ps == nil {
			st.mu.Unlock()
			return nil, false, bad("没有父会话 %s", p)
		}
		if ps.ParentID != "" {
			st.mu.Unlock()
			return nil, false, bad("父会话 %s 本身是子任务，只支持一层", p)
		}
	}
	var existing string
	for _, x := range st.sessions {
		if key != "" && x.Key == key {
			existing = x.ID
			break
		}
	}
	var id string
	if existing == "" {
		for id = newID("s_", 3); st.sessions[id] != nil; id = newID("s_", 3) {
		}
		t := now()
		st.sessions[id] = &Session{ID: id, Key: key, Agent: agent, ExternalID: val(ext), Title: title, Goal: val(goal), ParentID: val(parent),
			Workspace: val(ws), Link: val(link), Status: "planning", CreatedAt: t, UpdatedAt: t, NextItem: 1, Items: []*Item{}, Events: []Event{}}
	}
	if existing != "" {
		s, err = st.changeLocked(existing, false, func(s *Session) error {
			if err := s.claimMCP(in.mcp); err != nil {
				return err
			}
			known := map[string]bool{}
			bindings := map[string]string{}
			if explicitSM != nil {
				for _, x := range items {
					bindings[x.Text] = x.StateID
				}
			}
			for _, it := range s.Items {
				known[it.Text] = true
				if explicitSM != nil {
					if s.StateMachine == nil || s.StateMachine.Source == "derived" {
						it.StateID = ""
					}
					if id := bindings[it.Text]; id != "" {
						it.StateID = id
					}
				}
			}
			fresh := slices.DeleteFunc(slices.Clone(items), func(x itemInput) bool { return known[x.Text] })
			if len(fresh)+len(s.Items) > maxItems {
				return bad("清单最多 %d 条", maxItems)
			}
			if len(fresh) > 0 {
				first := len(s.Items) == 0
				if isEnded(s.Status) {
					st.wake(s) // 同一对话来了新任务
				}
				for _, x := range fresh {
					s.Items = append(s.Items, newItem(s, x))
				}
				if first {
					addEvent(s, "plan", fmt.Sprintf("写好清单：%d 项", len(fresh)))
				} else {
					addEvent(s, "plan", fmt.Sprintf("追加 %d 项", len(fresh)))
				}
				st.autoRun(s)
			}
			if val(link) != "" {
				s.Link = val(link)
			}
			if val(ws) != "" {
				s.Workspace = val(ws)
			}
			if val(goal) != "" && s.Goal == "" {
				s.Goal = val(goal)
			}
			if explicitSM != nil {
				if err := st.installMachine(s, explicitSM, s.Items[len(s.Items)-len(fresh):]); err != nil {
					return err
				}
			} else if s.StateMachine == nil || s.StateMachine.Source == "derived" {
				s.StateMachine = deriveStateMachine(s)
				st.derivedStateMachines.Add(1)
			}
			st.unarchiveWithReason(s, "attach")
			addEvent(s, "attach", "重新关联到这个会话")
			return nil
		})
		if err == nil {
			log.Printf("[会话] %s 拿回原会话 agent=%s key=%s", existing, agent, key)
		}
		return s, true, err
	}

	s, err = st.changeLocked(id, true, func(s *Session) error {
		if err := s.claimMCP(in.mcp); err != nil {
			return err
		}
		addEvent(s, "created", "登记会话")
		if len(items) > 0 {
			for _, x := range items {
				s.Items = append(s.Items, newItem(s, x))
			}
			addEvent(s, "plan", fmt.Sprintf("写好清单：%d 项", len(items)))
			st.autoRun(s)
		}
		if explicitSM != nil {
			return st.installMachine(s, explicitSM, nil)
		}
		s.StateMachine = deriveStateMachine(s)
		st.derivedStateMachines.Add(1)
		return nil
	})
	if err == nil {
		log.Printf("[会话] %s 登记 agent=%s 父会话=%q 工作目录=%q 标题=%q", id, agent, val(parent), val(ws), clip(title, 40))
	}
	return s, false, err
}

type PatchInput struct {
	mcp                                                 *mcpConn
	Title, Goal, Workspace, Link, Status, Note, Summary *string
	Archived                                            *bool
}

func (st *Store) Patch(id string, in PatchInput) (*Session, error) {
	title, err := field(in.Title, "title", maxTitle)
	if err != nil {
		return nil, err
	}
	if title != nil && *title == "" {
		return nil, bad("title 不能为空")
	}
	goal, err := field(in.Goal, "goal", maxNote)
	if err != nil {
		return nil, err
	}
	ws, err := field(in.Workspace, "workspace", maxPath)
	if err != nil {
		return nil, err
	}
	link, err := linkField(in.Link)
	if err != nil {
		return nil, err
	}
	status, err := oneOf(in.Status, "status", sessionStatus)
	if err != nil {
		return nil, err
	}
	note, err := field(in.Note, "note", maxNote)
	if err != nil {
		return nil, err
	}
	summary, err := field(in.Summary, "summary", maxSummary)
	if err != nil {
		return nil, err
	}
	return st.change(id, func(s *Session) error {
		if status != "" {
			if err := s.claimMCP(in.mcp); err != nil {
				return err
			}
		} else if err := s.checkMCPWriter(in.mcp); err != nil {
			return err
		}
		if title != nil && *title != s.Title {
			if !slices.Contains(s.TitleHistory, s.Title) {
				s.TitleHistory = append(s.TitleHistory, s.Title)
			}
			addEvent(s, "rename", fmt.Sprintf("标题：%s → %s", s.Title, *title))
			s.Title = *title
		}
		for _, f := range []struct {
			src *string
			dst *string
		}{{goal, &s.Goal}, {ws, &s.Workspace}, {link, &s.Link}, {summary, &s.Summary}} {
			if f.src != nil {
				*f.dst = *f.src
			}
		}
		if in.Archived != nil {
			if !*in.Archived && s.Archived {
				st.unarchiveWithReason(s, "manual")
			} else {
				s.Archived = *in.Archived
			}
		} else if status != "" && !isEnded(status) {
			st.unarchiveWithReason(s, "status:"+status) // agent 报在跑 / 等你 / 受阻：它回来了
		}
		if status == "" {
			if note != nil {
				s.StatusNote = *note
			}
			return nil
		}
		st.reportStatus(s, status, note)
		if s.StateMachine == nil || s.StateMachine.Source == "derived" {
			s.StateMachine = deriveStateMachine(s)
		}
		return nil
	})
}

// Session status, item timers, notices and callbacks must agree regardless
// of whether this status was reported directly or entered via a graph edge.
func (st *Store) reportStatus(s *Session, status string, note *string) {
	changed := st.setSessionStatus(s, status)
	next := s.StatusNote
	switch {
	case status == "running":
		next = ""
	case note != nil:
		next = *note
	case changed:
		next = ""
	}
	if changed || next != s.StatusNote {
		extra := next
		if extra == "" && isEnded(status) {
			extra = s.Summary
		}
		if extra != "" {
			addEvent(s, status, statusText[status]+"："+extra)
		} else {
			addEvent(s, status, statusText[status])
		}
	}
	renewed := !changed && isWaiting(status) && next != s.StatusNote
	s.StatusNote = next
	// 已经在等你、又问了新问题：旧卡片算已读，换成新的
	if renewed {
		st.markRead(func(n *Notice) bool { return n.SessionID == s.ID && isWaiting(n.Kind) })
	}
	// 需要用户知道的状态变化，生成一条通知
	if def, ok := noticeDefault[status]; ok && (changed || renewed) {
		text := s.Summary
		if isWaiting(status) {
			text = next
		}
		if text == "" {
			text = def
		}
		st.pushNotice(s, "", status, "", text)
	}
	if changed || renewed {
		switch {
		case status == "waiting":
			st.pendingCallbacks = append(st.pendingCallbacks, CallbackEvent{Event: "session.waiting", At: now(), SessionID: s.ID})
		case status == "blocked":
			st.pendingCallbacks = append(st.pendingCallbacks, CallbackEvent{Event: "session.blocked", At: now(), SessionID: s.ID})
		case isEnded(status):
			st.pendingCallbacks = append(st.pendingCallbacks, CallbackEvent{Event: "session.ended", At: now(), SessionID: s.ID, Reason: status})
		}
	}
}

// ReplacePlan 重发完整清单：文字相同的条目保留原状态和耗时
func (st *Store) ReplacePlan(id string, raw []json.RawMessage, byUser bool) (*Session, error) {
	return st.ReplacePlanWithSM(id, raw, nil, byUser)
}

func (st *Store) ReplacePlanWithSM(id string, raw []json.RawMessage, rawSM json.RawMessage, byUser bool, source ...*mcpConn) (*Session, error) {
	if raw == nil {
		return nil, bad("缺少 items")
	}
	inputs, err := parseItems(raw)
	if err != nil {
		return nil, err
	}
	explicitSM, err := parseStateMachine(rawSM)
	if err != nil {
		st.rejectedStateMachines.Add(1)
		return nil, err
	}
	return st.change(id, func(s *Session) error {
		if !byUser {
			if err := s.claimMCP(source...); err != nil {
				return err
			}
		}
		pool := slices.Clone(s.Items)
		reserved := map[string]bool{}
		for _, x := range inputs {
			if x.ID != "" {
				if !slices.ContainsFunc(s.Items, func(it *Item) bool { return it.ID == x.ID }) {
					return bad("未知条目 id：%s", x.ID)
				}
				reserved[x.ID] = true
			}
		}
		next := make([]*Item, 0, len(inputs))
		var changedBindings []*Item
		added := 0
		for _, x := range inputs {
			k := slices.IndexFunc(pool, func(it *Item) bool {
				if x.ID != "" {
					return it.ID == x.ID
				}
				return it.Text == x.Text && !reserved[it.ID]
			})
			if k < 0 {
				it := newItem(s, x)
				next = append(next, it)
				changedBindings = append(changedBindings, it)
				added++
				continue
			}
			it := pool[k]
			before := *it
			pool = slices.Delete(pool, k, k+1)
			it.Group = x.Group // 重发清单时可以重新分模块
			if x.StateID != "" || explicitSM != nil {
				it.StateID = x.StateID
			}
			it.Text = x.Text
			if x.Status != "" {
				setItemStatus(s, it, x.Status)
			}
			if x.Note != nil {
				it.Note = *x.Note
			}
			if x.Evidence != nil {
				it.Evidence = *x.Evidence
			}
			if x.Result != nil {
				reportItemResult(it, *x.Result)
			}
			recordItemUpdate(it, before)
			if it.Status != before.Status || it.StateID != before.StateID {
				changedBindings = append(changedBindings, it)
			}
			next = append(next, it)
		}
		if explicitSM == nil && s.StateMachine != nil && s.StateMachine.Source == "explicit" {
			itemStateIDs := make([]string, len(next))
			for i, it := range next {
				itemStateIDs[i] = it.StateID
			}
			if err := validateStateMachine(s.StateMachine, itemStateIDs); err != nil {
				st.rejectedStateMachines.Add(1)
				return err
			}
		}
		first := len(s.Items) == 0
		s.Items = next
		st.unarchiveWithReason(s, "plan")
		st.resumeOnProgress(s, byUser)
		if first {
			addEvent(s, "plan", fmt.Sprintf("写好清单：%d 项", len(next)))
		} else {
			addEvent(s, "plan", fmt.Sprintf("调整清单：新增 %d，移除 %d，共 %d 项", added, len(pool), len(next)))
		}
		st.autoRun(s)
		if explicitSM != nil {
			return st.installMachine(s, explicitSM, changedBindings)
		}
		if s.StateMachine == nil || s.StateMachine.Source == "derived" {
			for _, x := range inputs {
				if x.StateID != "" {
					st.rejectedStateMachines.Add(1)
					return bad("items.stateId 需要提供 stateMachine")
				}
			}
			s.StateMachine = deriveStateMachine(s)
			st.derivedStateMachines.Add(1)
		} else {
			return st.advanceBindings(s, changedBindings)
		}
		return nil
	})
}

func (st *Store) AppendItems(id string, raw []json.RawMessage, text *string, byUser bool, source ...*mcpConn) (*Session, error) {
	var inputs []itemInput
	if raw != nil {
		var err error
		if inputs, err = parseItems(raw); err != nil {
			return nil, err
		}
		for _, x := range inputs {
			if x.ID != "" {
				return nil, bad("追加条目不能指定已有 id，请用完整清单更新")
			}
		}
	} else {
		t, err := required(text, "text", maxText)
		if err != nil {
			return nil, err
		}
		inputs = []itemInput{{Text: t}}
	}
	return st.change(id, func(s *Session) error {
		if !byUser {
			if err := s.claimMCP(source...); err != nil {
				return err
			}
		}
		if len(s.Items)+len(inputs) > maxItems {
			return bad("清单最多 %d 条", maxItems)
		}
		if s.StateMachine != nil && s.StateMachine.Source == "explicit" {
			for i, x := range inputs {
				if x.StateID != "" {
					if _, ok := stateNodeByID(s.StateMachine, x.StateID); !ok {
						st.rejectedStateMachines.Add(1)
						return bad("items[%d].stateId 引用了不存在的状态：%s", i, x.StateID)
					}
				}
			}
		} else {
			for i, x := range inputs {
				if x.StateID != "" {
					st.rejectedStateMachines.Add(1)
					return bad("items[%d].stateId 需要先定义显式 stateMachine", i)
				}
			}
		}
		if isEnded(s.Status) {
			st.wake(s)
		}
		st.unarchiveWithReason(s, "append")
		st.resumeOnProgress(s, byUser)
		texts := make([]string, len(inputs))
		for i, x := range inputs {
			s.Items = append(s.Items, newItem(s, x))
			texts[i] = x.Text
		}
		addEvent(s, "plan", fmt.Sprintf("追加 %d 项：%s", len(inputs), strings.Join(texts, "；")))
		st.autoRun(s)
		if s.StateMachine == nil || s.StateMachine.Source == "derived" {
			s.StateMachine = deriveStateMachine(s)
		} else {
			return st.advanceBindings(s, s.Items[len(s.Items)-len(inputs):])
		}
		return nil
	})
}

type ItemPatch struct {
	mcp                                  *mcpConn
	Status, Note, Text, Result, Evidence *string
	StateEvent                           *string `json:"event"`
	StateID                              *string `json:"stateId"`
	ExactID                              bool    `json:"-"`
	ByUser                               bool    `json:"-"` // 用户在界面上手动改的（请求带 X-Tick-User），不算 agent 回来干活
}

// resumeOnProgress agent 在“等你 / 受阻”时又报了进度（勾完、跳过一条，改了清单）：说明用户已经回答、它接着干了，
// 会话回到进行中。用户在界面上手动改的不算。只认 agent 实打实的进度，通知之类的不算（它可能是在催用户）
func (st *Store) resumeOnProgress(s *Session, byUser bool) {
	if !byUser && (isWaiting(s.Status) || s.Status == "paused") {
		st.wake(s)
	}
}

func (st *Store) PatchItem(id, ref string, in ItemPatch) (*Session, error) {
	status, err := oneOf(in.Status, "status", itemStatus)
	if err != nil {
		return nil, err
	}
	note, err := field(in.Note, "note", maxNote)
	if err != nil {
		return nil, err
	}
	text, err := field(in.Text, "text", maxText)
	if err != nil {
		return nil, err
	}
	if text != nil && *text == "" {
		return nil, bad("text 不能为空")
	}
	result, err := oneOf(in.Result, "result", itemResults)
	if err != nil {
		return nil, err
	}
	evidence, err := field(in.Evidence, "evidence", maxNote)
	if err != nil {
		return nil, err
	}
	stateEvent, err := field(in.StateEvent, "event", maxGroup)
	if err != nil {
		return nil, err
	}
	if stateEvent != nil && *stateEvent == "" {
		return nil, bad("event 不能为空")
	}
	stateID, err := field(in.StateID, "stateId", maxID)
	if err != nil {
		return nil, err
	}
	if in.Status == nil && note == nil && text == nil && in.Result == nil && evidence == nil && stateEvent == nil && stateID == nil {
		return nil, bad("至少更新 status、note、text、result、evidence、event 或 stateId 一项")
	}
	return st.change(id, func(s *Session) error {
		if !in.ByUser && (status != "" || stateEvent != nil) {
			if err := s.claimMCP(in.mcp); err != nil {
				return err
			}
		} else if err := s.checkMCPWriter(in.mcp); err != nil {
			return err
		}
		var it *Item
		if n, err := strconv.Atoi(ref); err == nil && !in.ExactID {
			if n >= 1 && n <= len(s.Items) {
				it = s.Items[n-1]
			}
		} else if k := slices.IndexFunc(s.Items, func(x *Item) bool { return x.ID == ref }); k >= 0 {
			it = s.Items[k]
		}
		if it == nil {
			return &apiError{404, fmt.Sprintf("没有条目 %s（清单共 %d 项）", ref, len(s.Items))}
		}
		before := *it
		if stateID != nil {
			if s.StateMachine == nil || s.StateMachine.Source != "explicit" {
				st.rejectedStateMachines.Add(1)
				return bad("stateId 需要会话定义了显式 stateMachine")
			}
			if *stateID != "" {
				if _, ok := stateNodeByID(s.StateMachine, *stateID); !ok {
					st.rejectedStateMachines.Add(1)
					return bad("stateId 引用了不存在的状态：%s", *stateID)
				}
			}
			it.StateID = *stateID
		}
		// agent 开始做某条，说明它已经回到工作状态；等你的时候直接勾完 / 跳过一条也是
		// A declared retry may start from a terminal node. Resolve the event
		// before any automatic restart can move its source back to initial.
		if stateEvent == nil {
			if status == "doing" && isPaused(s.Status) {
				st.wake(s)
			} else if status == "done" || status == "skipped" {
				st.resumeOnProgress(s, in.ByUser)
			} else if status != "" && status != "todo" && s.Status == "planning" {
				st.setSessionStatus(s, "running")
			}
		}
		// 勾选进度说明会话还在推进（结束后的补勾不算）
		if status != "" && status != "todo" && !isEnded(s.Status) {
			st.unarchiveWithReason(s, "item")
		}
		if text != nil {
			it.Text = *text
		}
		if note != nil {
			it.Note = *note
		}
		if evidence != nil {
			it.Evidence = *evidence
		}
		if in.Result != nil {
			reportItemResult(it, result)
		}
		if status != "" && setItemStatus(s, it, status) {
			n := slices.Index(s.Items, it) + 1
			msg := fmt.Sprintf("%s #%d %s", itemText[status], n, it.Text)
			if status == "done" && it.SpentMs > 0 {
				msg += "（" + fmtMs(it.SpentMs) + "）"
			}
			if (status == "skipped" || status == "blocked") && it.Note != "" {
				msg += "：" + it.Note
			}
			addEvent(s, "item-"+status, msg)
		}
		recordItemUpdate(it, before)
		if status == "doing" {
			it.UpdatedAt = now()
		} // 显式重复 doing 是 agent 确认仍执行
		message := ""
		if note != nil {
			message = *note
		}
		if stateEvent != nil {
			return st.transition(s, *stateEvent, "", "item:"+it.ID, message)
		}
		if sm := s.StateMachine; sm != nil && sm.Source == "explicit" {
			if (status == "doing" || status == "blocked") && it.StateID != "" && it.StateID != sm.Current {
				return st.transition(s, "", it.StateID, "item:"+it.ID, message)
			}
		} else {
			s.StateMachine = deriveStateMachine(s)
		}
		return nil
	})
}

// Transition explicitly triggers a state machine edge on a session.
func (st *Store) Transition(id, event, toState, note string, source ...*mcpConn) (*Session, error) {
	ev, err := field(&event, "event", maxGroup)
	if err != nil {
		return nil, err
	}
	to, err := field(&toState, "to", maxID)
	if err != nil {
		return nil, err
	}
	if *ev == "" && *to == "" {
		return nil, bad("缺少 event 或 to 目标状态")
	}
	text, err := field(&note, "note", maxNote)
	if err != nil {
		return nil, err
	}
	return st.change(id, func(s *Session) error {
		if err := s.claimMCP(source...); err != nil {
			return err
		}
		return st.transition(s, *ev, *to, "explicit", *text)
	})
}

// Delete 永久删除会话：连同它的子任务和相关通知。不可撤销（想留着就归档）
func (st *Store) Delete(id string) ([]string, error) {
	st.mu.Lock()
	s := st.sessions[id]
	if s == nil {
		st.mu.Unlock()
		return nil, &apiError{404, "没有会话 " + id}
	}
	ids := []string{id}
	for _, x := range st.sessions {
		if x.ParentID == id {
			ids = append(ids, x.ID)
		}
	}
	for _, x := range ids {
		delete(st.sessions, x)
	}
	gone := map[string]bool{}
	for _, x := range ids {
		gone[x] = true
	}
	st.notices = slices.DeleteFunc(slices.Clone(st.notices), func(n *Notice) bool { return gone[n.SessionID] })
	st.markDirty()
	st.mu.Unlock()
	st.publish("deleted", map[string][]string{"ids": ids})
	return ids, nil
}

// DeleteItem 删掉清单里的一条（agent 写错了、用户不想要了）
func (st *Store) DeleteItem(id, ref string) (*Session, error) {
	return st.change(id, func(s *Session) error {
		k := -1
		if n, err := strconv.Atoi(ref); err == nil && n >= 1 && n <= len(s.Items) {
			k = n - 1
		} else {
			k = slices.IndexFunc(s.Items, func(x *Item) bool { return x.ID == ref })
		}
		if k < 0 {
			return &apiError{404, fmt.Sprintf("没有条目 %s（清单共 %d 项）", ref, len(s.Items))}
		}
		addEvent(s, "plan", fmt.Sprintf("删掉 #%d %s", k+1, s.Items[k].Text))
		s.Items = slices.Delete(s.Items, k, k+1)
		if s.StateMachine == nil || s.StateMachine.Source == "derived" {
			s.StateMachine = deriveStateMachine(s)
		}
		return nil
	})
}

func (st *Store) Log(id string, text *string) (*Session, error) {
	t, err := required(text, "text", maxNote)
	if err != nil {
		return nil, err
	}
	return st.change(id, func(s *Session) error {
		addEvent(s, "log", t)
		return nil
	})
}

type NotifyInput struct {
	mcp                                 *mcpConn
	SessionID, Agent, Kind, Title, Text *string
}

// Notify 是 agent 主动发的通知：挂在会话上，或只带 agent 名
func (st *Store) Notify(in NotifyInput) (*Notice, error) {
	text, err := required(in.Text, "text", maxNote)
	if err != nil {
		return nil, err
	}
	kind := "info"
	if in.Kind != nil {
		if kind, err = oneOf(in.Kind, "kind", noticeKinds); err != nil {
			return nil, err
		}
	}
	sid, err := field(in.SessionID, "sessionId", maxID)
	if err != nil {
		return nil, err
	}
	// 返回副本：原对象之后可能在锁内被标为已读
	var n Notice
	if sid != nil && *sid != "" {
		_, err = st.change(*sid, func(s *Session) error {
			if err := s.checkMCPWriter(in.mcp); err != nil {
				return err
			}
			st.unarchiveWithReason(s, "notice")
			n = *st.pushNotice(s, "", kind, "", text)
			addEvent(s, "notice", "通知："+text)
			return nil
		})
		return &n, err
	}
	agent, err := required(in.Agent, "agent", maxAgent)
	if err != nil {
		return nil, err
	}
	title, err := field(in.Title, "title", maxTitle)
	if err != nil {
		return nil, err
	}
	_, err = st.change("", func(*Session) error {
		t := ""
		if title != nil {
			t = *title
		}
		n = *st.pushNotice(nil, strings.ToLower(agent), kind, t, text)
		return nil
	})
	return &n, err
}

// ClearNotices 清空通知历史（用户在通知抽屉里点“清空”）。会话本身和它们的动态不动
func (st *Store) ClearNotices() int {
	st.mu.Lock()
	n := len(st.notices)
	st.notices = nil
	st.markDirty()
	st.mu.Unlock()
	st.publish("notices-cleared", map[string]int{"n": n})
	return n
}

// UnreadNotices 还没读的通知条数（托盘按它闪）
func (st *Store) UnreadNotices() int {
	st.mu.Lock()
	defer st.mu.Unlock()
	n := 0
	for _, x := range st.notices {
		if !x.Read {
			n++
		}
	}
	return n
}

type ReadInput struct {
	IDs       []string
	All       bool
	SessionID *string
}

func (st *Store) ReadNotices(in ReadInput) (int, error) {
	if len(in.IDs) > maxNotices {
		return 0, bad("ids 最多 %d 个", maxNotices)
	}
	if in.IDs == nil && !in.All && in.SessionID == nil {
		return 0, bad("给出 ids、sessionId 或 all: true")
	}
	count := 0
	_, err := st.change("", func(*Session) error {
		count = st.markRead(func(n *Notice) bool {
			return in.All || slices.Contains(in.IDs, n.ID) || (in.SessionID != nil && n.SessionID == *in.SessionID)
		})
		return nil
	})
	return count, err
}

func (st *Store) Diagnostics(cm *CallbackManager) DiagnosticsSnapshot {
	snap := DiagnosticsSnapshot{
		RejectedStateMachines: st.rejectedStateMachines.Load(),
		RejectedTransitions:   st.rejectedTransitions.Load(),
		DerivedStateMachines:  st.derivedStateMachines.Load(),
		ExplicitStateMachines: st.explicitStateMachines.Load(),
		AutoArchivedCount:     st.autoArchivedCount.Load(),
		RecalledCount:         st.recalledCount.Load(),
		SSEDroppedFrames:      st.sseDroppedFrames.Load(),
	}
	if cm != nil {
		snap.CallbacksSent = cm.sent.Load()
		snap.CallbacksFailed = cm.failed.Load()
		snap.CallbacksDropped = cm.dropped.Load()
		cm.lastErrMu.Lock()
		snap.LastCallbackError = cm.lastErr
		cm.lastErrMu.Unlock()
	}
	return snap
}
