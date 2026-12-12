package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Protected by mcpConn.mu. A signal goes to just one of the client's open
// streams. It carries no session data: eligibility is checked when consumed.
type mcpReminderStream struct {
	check   chan struct{}
	readers int
	muted   bool
}

func (c *mcpConn) setReminderLevel(params json.RawMessage) bool {
	var p struct{ Level string }
	if json.Unmarshal(params, &p) != nil {
		return false
	}
	var muted bool
	switch p.Level {
	case "debug", "info", "notice", "warning":
	case "error", "critical", "alert", "emergency":
		muted = true
	default:
		return false
	}
	c.mu.Lock()
	c.muted = muted
	c.mu.Unlock()
	return true
}

func (c *mcpConn) checkReminders() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.check != nil && !c.muted && !c.closed.Load() {
		select {
		case c.check <- struct{}{}:
		default:
		}
	}
}

func (c *mcpConn) closeReminders() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.check != nil {
		close(c.check)
		c.check = nil
	}
}

func wantsMCPStream(r *http.Request) bool {
	if r.Header.Get("Mcp-Session-Id") == "" {
		return false
	}
	for _, h := range r.Header.Values("Accept") {
		for kind := range strings.SplitSeq(h, ",") {
			media, params, err := mime.ParseMediaType(kind)
			if err != nil || media != "text/event-stream" {
				continue
			}
			if raw, exists := params["q"]; !exists {
				return true
			} else if quality, err := strconv.ParseFloat(raw, 64); err == nil && quality > 0 && quality <= 1 {
				return true
			}
		}
	}
	return false
}

func (srv *Server) serveMCPReminders(w http.ResponseWriter, r *http.Request) {
	if origin := r.Header.Get("Origin"); origin != "" && !slices.Contains(srv.origins(), origin) {
		http.Error(w, "Origin 不在允许范围", http.StatusForbidden)
		return
	}
	if !wantsMCPStream(r) {
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "订阅提醒需 Mcp-Session-Id 和 Accept: text/event-stream", http.StatusMethodNotAllowed)
		return
	}
	if v := r.Header.Get("MCP-Protocol-Version"); v != "" && !slices.Contains(mcpProtocols, v) {
		http.Error(w, "不支持的 MCP 协议版本", http.StatusBadRequest)
		return
	}
	c, ok := srv.mcp.lookup(r.Header.Get("Mcp-Session-Id"))
	if !ok {
		http.Error(w, "MCP 会话已失效", http.StatusNotFound)
		return
	}
	c.mu.Lock()
	if c.closed.Load() {
		c.mu.Unlock()
		http.Error(w, "MCP 会话已失效", http.StatusNotFound)
		return
	}
	if c.check == nil {
		c.check = make(chan struct{}, 1)
	}
	check := c.check
	c.readers++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.readers--
		if c.readers == 0 {
			c.check = nil
		}
		c.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	rc := http.NewResponseController(w)
	send := func(frame string) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		defer rc.SetWriteDeadline(time.Time{})
		_, err := fmt.Fprint(w, frame)
		return err == nil && rc.Flush() == nil
	}
	if !send(": connected\n\n") {
		return
	}
	c.checkReminders()
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			if !send(": ping\n\n") {
				return
			}
			if !c.stdio { // stdio has an independent parent/heartbeat check
				if _, ok := srv.mcp.lookup(c.id); !ok {
					return
				}
			}
		case _, ok := <-check:
			if !ok || c.closed.Load() || r.Context().Err() != nil {
				return
			}
			c.mu.Lock()
			muted := c.muted
			c.mu.Unlock()
			if muted {
				continue
			}
			msg := srv.store.mcpReminders(c, "", false, true, now())
			if msg == "" {
				continue
			}
			payload, err := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "method": "notifications/message",
				"params": map[string]string{"level": "warning", "logger": "tick.progress", "data": msg},
			})
			if err != nil || c.closed.Load() || !send("event: message\ndata: "+string(payload)+"\n\n") {
				return
			}
		}
	}
}

// Only consume Tick's own single-line notification frames. The bridge is the
// sole stdout writer and serializes them with ordinary JSON-RPC responses.
func streamMCPReminders(ctx context.Context, url, session string, out chan<- []byte) {
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for ctx.Err() == nil {
		conn, cancel := context.WithCancel(ctx)
		req, err := http.NewRequestWithContext(conn, http.MethodGet, url, nil)
		if err != nil {
			cancel()
			return
		}
		req.Header.Set("Accept", "text/event-stream")
		req.Header.Set("Mcp-Session-Id", session)
		const idle = time.Minute // expect a comment every 25s, even if no steps are due
		timer := time.AfterFunc(idle, cancel)
		resp, err := client.Do(req)
		if err == nil {
			if resp.StatusCode == http.StatusOK {
				sc := bufio.NewScanner(resp.Body)
				sc.Buffer(nil, maxBody)
				for sc.Scan() {
					timer.Reset(idle)
					data, found := bytes.CutPrefix(sc.Bytes(), []byte("data: "))
					var rpc rpcRequest
					if !found || json.Unmarshal(data, &rpc) != nil || rpc.JSONRPC != "2.0" || rpc.Method != "notifications/message" || len(rpc.ID) != 0 {
						continue
					}
					select {
					case out <- bytes.Clone(data):
					case <-conn.Done():
					}
				}
			}
			resp.Body.Close()
		}
		timer.Stop()
		cancel()
		if err == nil && resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return // stale session or an older Tick without GET support
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(3 * time.Second):
		}
	}
}
