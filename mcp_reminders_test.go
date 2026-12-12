package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func reminderClient(t *testing.T, h *harness) string {
	t.Helper()
	res, conn := h.mcp("", "initialize", map[string]any{"clientInfo": map[string]string{"name": "codex"}}, 1)
	caps := res["result"].(map[string]any)["capabilities"].(map[string]any)
	if conn == "" || caps["logging"] == nil {
		t.Fatalf("missing session or logging capability: %#v", res)
	}
	h.mcp(conn, "notifications/initialized", nil, 0)
	return conn
}

func reminderTask(t *testing.T, h *harness, conn, title string) string {
	t.Helper()
	result, failed := h.tool(conn, "tick_start", map[string]any{"title": title, "items": []string{"private step"}})
	id := regexp.MustCompile("session_id: (s_[a-z0-9]+)").FindStringSubmatch(result)
	if failed || id == nil {
		t.Fatal(result)
	}
	if result, failed = h.tool(conn, "tick_item", map[string]any{"session_id": id[1], "n": 1, "status": "doing"}); failed {
		t.Fatal(result)
	}
	return id[1]
}

func ageReminderSteps(st *Store, ids ...string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, id := range ids {
		st.sessions[id].Items[0].UpdatedAt = now() - agentReminderDelay.Milliseconds()
	}
}

func TestMCPReminderOwnerFallbackAndCooldown(t *testing.T) {
	h := newHarness(t, t.TempDir())
	a, b := reminderClient(t, h), reminderClient(t, h)
	first := reminderTask(t, h, a, "first")
	second := reminderTask(t, h, a, "second")
	other := reminderTask(t, h, b, "other")
	st := h.srv.store
	ageReminderSteps(st, first, second, other)
	c, _ := h.srv.mcp.lookup(a)
	at := now()
	push := st.mcpReminders(c, "", false, true, at)
	if !strings.Contains(push, first) || !strings.Contains(push, second) || strings.Contains(push, other) || strings.Contains(push, "private") {
		t.Fatalf("owner isolation: %q", push)
	}
	if msg := st.mcpReminders(c, "", false, true, at+1); msg != "" {
		t.Fatalf("duplicate push: %s", msg)
	}
	// Some MCP clients only display tool responses. An ignored notification
	// should not suppress the next one, even for a different task on this connection.
	res, failed := h.tool(a, "tick_show", map[string]any{"session_id": second})
	if failed || !strings.Contains(res, "session_id="+first) || !strings.Contains(res, "session_id="+second) || strings.Contains(res, other) {
		t.Fatal(res)
	}
	if res, failed = h.tool(a, "tick_show", map[string]any{}); failed || strings.Contains(res, "Tick 提醒") {
		t.Fatalf("duplicate fallback: %s", res)
	}
	if res, failed = h.tool(b, "tick_show", map[string]any{}); failed || !strings.Contains(res, "session_id="+other) || strings.Contains(res, first) {
		t.Fatalf("other owner lost reminder: %s", res)
	}
	if res, failed = h.tool(a, "tick_item", map[string]any{"session_id": first, "n": 1, "status": "doing", "note": "fresh progress"}); failed {
		t.Fatal(res)
	}
	s, _ := st.Session(first)
	due := s.Items[0].UpdatedAt + agentReminderDelay.Milliseconds()
	if msg := st.mcpReminders(c, "", false, true, due-1); strings.Contains(msg, first) {
		t.Fatalf("fresh item alerted early: %s", msg)
	}
	if msg := st.mcpReminders(c, "", false, true, due); !strings.Contains(msg, first) {
		t.Fatalf("updated item lost its new 30min timer: %s", msg)
	}
}

func TestMCPReminderFallbackFromOtherTools(t *testing.T) {
	for _, tool := range []string{"tick_list", "tick_start"} {
		t.Run(tool, func(t *testing.T) {
			h := newHarness(t, t.TempDir())
			a, b := reminderClient(t, h), reminderClient(t, h)
			first := reminderTask(t, h, a, "first")
			second := reminderTask(t, h, a, "second")
			other := reminderTask(t, h, b, "other")
			ageReminderSteps(h.srv.store, first, second, other)
			args := map[string]any{}
			if tool == "tick_start" {
				args["title"] = "new"
			}
			got, failed := h.tool(a, tool, args)
			// The tool's normal result may already contain same-agent history.
			// The appended reminder must be scoped strictly to this connection.
			_, extra, ok := strings.Cut(got, "Tick 提醒")
			if failed || !ok || strings.Contains(extra, "private step") || strings.Contains(extra, "「first」") || !strings.Contains(extra, "session_id="+first) || !strings.Contains(extra, "session_id="+second) || strings.Contains(extra, other) {
				t.Fatal(got)
			}
			if msg, failed := h.tool(a, "tick_list", map[string]any{}); failed || strings.Contains(msg, "Tick 提醒") {
				t.Fatalf("duplicated cross-task reminder: %s", msg)
			}
		})
	}
}

func TestMCPReminderInactiveAndMissingFinish(t *testing.T) {
	h := newHarness(t, t.TempDir())
	conn := reminderClient(t, h)
	c, _ := h.srv.mcp.lookup(conn)
	st := h.srv.store
	at := now()
	for _, status := range []string{"paused", "waiting", "blocked", "done", "failed", "cancelled", "archived", "planning", "running"} {
		reminderSession(t, st, "example", at)
		st.mu.Lock()
		s := st.sessions["example"]
		s.mcpOwner = c.owner
		s.Status = status
		s.UpdatedAt = at - agentReminderDelay.Milliseconds()
		if status == "archived" {
			s.Archived = true
			s.Status = "running"
		}
		if status == "planning" {
			s.Items = nil
		}
		if status == "running" {
			s.Items = s.Items[:1]
			s.Items[0].Status = "done"
		}
		st.mu.Unlock()
		msg := st.mcpReminders(c, "", false, true, at)
		if status == "planning" || status == "running" {
			if !strings.Contains(msg, "session_id=example") || !strings.Contains(msg, "tick_finish") {
				t.Fatalf("missing idle %s reminder: %q", status, msg)
			}
			at += agentReminderDelay.Milliseconds()
		} else if msg != "" {
			t.Fatalf("unexpected %s reminder: %q", status, msg)
		}
	}
	st.mu.Lock()
	st.sessions["example"].Items[0].Status = "blocked"
	st.mu.Unlock()
	if msg := st.mcpReminders(c, "", false, true, at); msg != "" {
		t.Fatalf("blocked step should not be prodded: %s", msg)
	}
}

func verifyReminderFrame(t *testing.T, raw string, id string) {
	t.Helper()
	var msg struct {
		JSONRPC, Method string
		ID              json.RawMessage
		Params          struct{ Level, Logger, Data string }
	}
	if err := json.Unmarshal([]byte(raw), &msg); err != nil || msg.JSONRPC != "2.0" || msg.Method != "notifications/message" ||
		len(msg.ID) != 0 || msg.Params.Logger != "tick.progress" || msg.Params.Level != "warning" {
		t.Fatalf("invalid MCP notification: %s (%v)", raw, err)
	}
	for _, needle := range []string{"session_id=" + id, "#1", "id=i1", "30 分钟", "tick_item", "tick_finish"} {
		if !strings.Contains(msg.Params.Data, needle) {
			t.Fatalf("missing %q in %s", needle, raw)
		}
	}
	if strings.Contains(raw, "private") {
		t.Fatalf("log payload included task data: %s", raw)
	}
}

func TestMCPReminderGatewayAndSSE(t *testing.T) {
	h := newHarness(t, t.TempDir())
	token := strings.Repeat("t", 64)
	gw := httptest.NewServer(gatewayHandler(h.srv.port, token))
	defer gw.Close()
	conn := reminderClient(t, h)
	id := reminderTask(t, h, conn, "private title")
	for _, tc := range []struct {
		auth, sid, origin string
		want              int
	}{
		{"", conn, "", 401},
		{token, "", "", 405},
		{token, "unknown", "", 404},
		{token, conn, "https://example.com", 403},
	} {
		code, _, _ := gatewayRequest(t, gw.URL, "GET", "/mcp", "", map[string]string{
			"Authorization": "Bearer " + tc.auth, "Mcp-Session-Id": tc.sid, "Origin": tc.origin, "Accept": "text/event-stream",
		})
		if code != tc.want {
			t.Fatalf("status %d, want %d", code, tc.want)
		}
	}
	if res, _ := h.mcp(conn, "logging/setLevel", map[string]string{"level": "invalid"}, 2); res["error"].(map[string]any)["code"] != float64(-32602) {
		t.Fatal(res)
	}
	if res, _ := h.mcp(conn, "logging/setLevel", map[string]string{"level": "error"}, 3); res["error"] != nil {
		t.Fatal(res)
	}
	req, _ := http.NewRequest(http.MethodGet, gw.URL+"/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Mcp-Session-Id", conn)
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("unexpected response: %v", res)
	}
	r := bufio.NewReader(res.Body)
	if line, err := r.ReadString('\n'); err != nil || line != ": connected\n" {
		t.Fatalf("stream not ready: %q, %v", line, err)
	}
	ageReminderSteps(h.srv.store, id)
	h.srv.sweepMCP(time.Now())
	c, _ := h.srv.mcp.lookup(conn)
	c.mu.Lock()
	muted := c.muted && len(c.check) == 0
	c.mu.Unlock()
	if !muted {
		t.Fatal("logging/setLevel did not silence notifications")
	}
	if reply, _ := h.mcp(conn, "logging/setLevel", map[string]string{"level": "warning"}, 4); reply["error"] != nil {
		t.Fatal(reply)
	}
	// No further request is made. The normal lifecycle sweep must find this
	// stale step on the already-open stream.
	h.srv.sweepMCP(time.Now())
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if raw, found := strings.CutPrefix(line, "data: "); found {
			verifyReminderFrame(t, raw, id)
			break
		}
	}
	h.srv.sweepMCP(time.Now())
	code, _, _ := gatewayRequest(t, gw.URL, "DELETE", "/mcp", "", map[string]string{"Authorization": "Bearer " + token, "Mcp-Session-Id": conn})
	if code != 204 {
		t.Fatalf("disconnect: HTTP %d", code)
	}
	if tail, err := io.ReadAll(r); err != nil || strings.Contains(string(tail), "data:") {
		t.Fatalf("stream stayed open or duplicated a message: %q, %v", tail, err)
	}
}

func TestMCPReminderStdioWhileIdle(t *testing.T) {
	h := newHarness(t, t.TempDir())
	in, out, cmd := startMCPBridge(t, h.srv.port)
	bridgeStartTask(t, in, out)
	list := h.srv.store.Sessions(false)
	if len(list) != 1 || list[0].mcpOwner <= mcpStatelessOwner {
		t.Fatal("bridge did not own its session")
	}
	id := list[0].ID
	ageReminderSteps(h.srv.store, id)
	// Deliberately leave stdin open without submitting any more requests.
	h.srv.sweepMCP(time.Now())
	message := make(chan string, 1)
	go func() {
		data, _ := out.ReadString('\n')
		message <- data
	}()
	select {
	case raw := <-message:
		verifyReminderFrame(t, raw, id)
	case <-time.After(5 * time.Second):
		t.Fatal("idle stdio client received nothing")
	}
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	h.srv.mcp.mu.Lock()
	left := len(h.srv.mcp.conns)
	h.srv.mcp.mu.Unlock()
	if left != 0 {
		t.Fatal("bridge left an open MCP stream")
	}
}

func TestMCPReminderBoundariesAndRedaction(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Flush()
	agent, title := "codex", "hidden title"
	conn := &mcpConn{owner: mcpStatelessOwner + 1}
	task, _, err := st.Start(StartInput{mcp: conn, Agent: &agent, Title: &title, Items: rawPlan(t, []map[string]string{{"text": "private label", "status": "doing"}})})
	if err != nil {
		t.Fatal(err)
	}
	at := task.Items[0].UpdatedAt + agentReminderDelay.Milliseconds()
	if got := st.mcpReminders(conn, "", false, true, at-1); got != "" {
		t.Fatal(got)
	}
	for _, push := range []bool{true, false} {
		got := st.mcpReminders(conn, "another", false, push, at)
		if !strings.Contains(got, task.ID) || !strings.Contains(got, task.Items[0].ID) || strings.Contains(got, "private") || strings.Contains(got, title) {
			t.Fatal(got)
		}
	}
}
