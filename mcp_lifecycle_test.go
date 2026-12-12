package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMCPBridgeRetriesHeartbeatAfterFailedInitialization(t *testing.T) {
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Session-Id") == "old" {
			writeJSON(w, 404, rpcResponse{JSONRPC: "2.0", Error: &rpcError{-32001, "expired"}})
			return
		}
		http.Error(w, "restarting", http.StatusServiceUnavailable)
	}))
	defer failing.Close()
	b := &mcpBridge{url: failing.URL, session: "old", key: newID("", 32),
		hello: []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`), client: http.Client{Timeout: 3 * time.Second}}
	b.heartbeat(context.Background())
	if b.session != "" {
		t.Fatal("did not drop stale session")
	}
	h := newHarness(t, t.TempDir())
	b.url = h.base + "/mcp"
	defer b.disconnect()
	b.heartbeat(context.Background())
	if b.session == "" {
		t.Fatal("bridge never retried initialize")
	}
}

func TestMCPBridgeRestoresOnlyOwnLiveTasks(t *testing.T) {
	h := newHarness(t, t.TempDir())
	b := &mcpBridge{url: h.base + "/mcp", client: http.Client{Timeout: 3 * time.Second}}
	const ping = `{"jsonrpc":"2.0","id":2,"method":"ping"}`
	const hello = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"codex"}}}`
	call := func(bridge *mcpBridge, line string) string {
		t.Helper()
		reply, err := bridge.send(context.Background(), []byte(line))
		if err != nil || !bytes.Contains(reply, []byte(`"result":`)) || bytes.Contains(reply, []byte(`"isError":true`)) {
			t.Fatalf("bridge response: %s %v", reply, err)
		}
		return string(reply)
	}
	call(b, hello)
	defer b.disconnect()
	first := mcpTask(t, h, b.session, "first")
	handoff := mcpTask(t, h, b.session, "handoff")
	manual := mcpTask(t, h, b.session, "manual")
	last := mcpTask(t, h, b.session, "last")
	call(b, ping)
	before, _ := h.srv.store.Session(first)
	if b.last != last || b.key == "" || before.mcpBridge != bridgeDigest(b.key) {
		t.Fatal("missing bridge ownership")
	}
	if err := h.srv.store.Flush(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(h.dir, "sessions.json"))
	if err != nil || bytes.Contains(raw, []byte(b.key)) || bytes.Contains(raw, []byte(b.session)) {
		t.Fatal("plain bridge credentials persisted", err)
	}
	_, _, raw = h.do("GET", "/api/sessions/"+first, nil)
	if bytes.Contains(raw, []byte(before.mcpBridge)) || bytes.Contains(raw, []byte(b.key)) {
		t.Fatal("bridge metadata exposed by API")
	}

	restarted := newHarness(t, h.dir)
	b.url = restarted.base + "/mcp"
	store := restarted.srv.store
	// 同一个 owner 数字会在新进程复用，不能据此恢复。
	other := &mcpBridge{url: b.url, client: b.client, last: first}
	call(other, hello)
	defer other.disconnect()
	oc, _ := restarted.srv.mcp.lookup(other.session)
	if oc.owner != before.mcpOwner || other.last != "" {
		t.Fatal("owner serial reused as identity")
	}
	foreign := &mcpBridge{url: b.url, client: b.client, key: b.key, last: first}
	call(foreign, strings.Replace(hello, "codex", "kiro", 1))
	defer foreign.disconnect()
	if s, _ := store.Session(first); s.mcpOwner != mcpRestartOwner || foreign.last != "" {
		t.Fatal("wrong agent recovered task")
	}
	if text, fail := restarted.tool(other.session, "tick_item", map[string]any{"session_id": handoff, "n": 1, "status": "doing"}); fail {
		t.Fatal(text)
	}
	restarted.ok("PATCH", "/api/sessions/"+manual+"/items/i1", map[string]string{"status": "doing"})
	call(b, ping)
	c, ok := restarted.srv.mcp.lookup(b.session)
	if !ok || c.owner == oc.owner || b.last != last {
		t.Fatal("ping did not reinitialize the original bridge")
	}
	if msg := call(b, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tick_show"}}`); !strings.Contains(msg, last) {
		t.Fatalf("missing last: %s", msg)
	}
	restarted.srv.sweepMCP(restarted.srv.mcp.started.Add(bridgeTTL))
	for id, owner := range map[string]uint64{first: c.owner, last: c.owner, handoff: oc.owner, manual: 0} {
		s, _ := store.Session(id)
		if s.mcpOwner != owner || s.Status != "running" || s.Archived {
			t.Fatalf("wrong owner or status %s: %d %s", id, s.mcpOwner, s.Status)
		}
		if id == first && (s.UpdatedAt != before.UpdatedAt || s.Items[0].StartedAt != before.Items[0].StartedAt) {
			t.Fatal("recovery fabricated progress or reset timer")
		}
	}
	b.disconnect()
	for _, id := range []string{first, last, handoff, manual} {
		if s, _ := store.Session(id); (s.Status == "paused") != (id == first || id == last) {
			t.Fatal("disconnect changed a borrowed session")
		}
	}
}

func TestMCPRejectsInvalidArgumentsAndStaleMetadata(t *testing.T) {
	h := newHarness(t, t.TempDir())
	a, b := reminderClient(t, h), reminderClient(t, h)
	id := mcpTask(t, h, a, "original")
	before, _ := h.srv.store.Session(id)
	for name, args := range map[string]map[string]any{
		"tick_start":      {"title": "new", "conversation_id": false},
		"tick_plan":       {"mode": 42, "items": []string{"replace"}},
		"tick_transition": {"event": 42, "to": "Z"},
		"tick_item":       {"session_id": 1, "n": 1, "note": "wrong"},
		"tick_notify":     {"kind": false, "message": "wrong"},
		"tick_finish":     {"failed": "yes", "summary": "wrong"},
		"tick_pause":      {"session_id": "", "note": "wrong"},
		"tick_rename":     {"session_id": nil, "title": "wrong"},
	} {
		if msg, fail := h.tool(a, name, args); !fail || name == "tick_transition" && !strings.Contains(msg, "event") {
			t.Fatalf("invalid %s arguments: %s", name, msg)
		}
	}
	if after, _ := h.srv.store.Session(id); !reflect.DeepEqual(before, after) || len(h.srv.store.Sessions(true)) != 1 {
		t.Fatal("invalid arguments changed state")
	}
	if msg, fail := h.tool(b, "tick_rename", map[string]any{"session_id": id, "title": "newer"}); fail {
		t.Fatal(msg)
	}
	if s, _ := h.srv.store.Session(id); s.mcpOwner != before.mcpOwner {
		t.Fatal("rename transferred ownership")
	}
	if msg, fail := h.tool(b, "tick_item", map[string]any{"session_id": id, "n": 1, "status": "doing"}); fail {
		t.Fatal(msg)
	}
	before, _ = h.srv.store.Session(id)
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"tick_rename", map[string]any{"title": "stale"}},
		{"tick_notify", map[string]any{"message": "stale"}},
		{"tick_item", map[string]any{"n": 1, "result": "failed"}},
		{"tick_item", map[string]any{"n": 1, "note": "stale"}},
		{"tick_item", map[string]any{"n": 1, "evidence": "stale"}},
		{"tick_item", map[string]any{"n": 1, "state_id": "st1"}},
	} {
		if msg, fail := h.tool(a, tc.name, tc.args); !fail || !strings.Contains(msg, "接管") {
			t.Fatalf("stale %s: %s", tc.name, msg)
		}
	}
	if after, _ := h.srv.store.Session(id); !reflect.DeepEqual(before, after) || len(h.notices(id)) != 0 {
		t.Fatal("stale writer changed state or generated notice")
	}
}

func mcpTask(t *testing.T, h *harness, conn, ext string) string {
	t.Helper()
	msg, failed := h.tool(conn, "tick_start", map[string]any{
		"title": ext, "conversation_id": ext, "workspace": "C:/Test/Proj",
		"items": []any{map[string]any{"text": "first", "status": "doing", "result": "unknown", "evidence": "run.txt"}, "second"},
	})
	if id := regexp.MustCompile(`^session_id: (s_[a-z0-9]+)`).FindStringSubmatch(msg); !failed && id != nil {
		return id[1]
	}
	t.Fatal(msg)
	return ""
}

func TestMCPDisconnectRecoveryAndList(t *testing.T) {
	h := newHarness(t, t.TempDir())
	st := h.srv.store
	a, b := reminderClient(t, h), reminderClient(t, h)
	id := mcpTask(t, h, a, "this")
	other := mcpTask(t, h, a, "other")
	current := mcpTask(t, h, b, "current")
	_, kiro := h.mcp("", "initialize", map[string]any{"clientInfo": map[string]string{"name": "kiro"}}, 1)
	foreign := mcpTask(t, h, kiro, "this")
	if _, err := h.tool(b, "tick_show", map[string]any{"session_id": id}); err {
		t.Fatal("show")
	}
	if _, err := h.tool(b, "tick_item", map[string]any{"session_id": id, "n": 3, "status": "doing"}); !err {
		t.Fatal("invalid item took over")
	}
	before, _ := st.Session(id)
	if status, _, _ := h.do("DELETE", "/mcp", nil, "Mcp-Session-Id", a); status != 204 {
		t.Fatal(status)
	}
	s, _ := st.Session(id)
	if s.Status != "paused" || !s.Archived || s.EndedAt != 0 || s.Items[0].Status != "doing" ||
		s.Items[0].StartedAt != 0 || s.Items[0].Result != "unknown" || s.Items[0].Evidence != "run.txt" ||
		s.StateMachine.Current != before.StateMachine.Current || s.Items[0].ID != before.Items[0].ID {
		t.Fatalf("disconnect lost task: %+v %+v", s, s.Items[0])
	}
	for _, tc := range []struct {
		args             map[string]any
		include, exclude []string
	}{
		{nil, []string{id, other, current}, []string{foreign}},
		{map[string]any{"conversation_id": "this", "workspace": `c:\TEST\proj\`}, []string{id, "已归档"}, []string{other, current, foreign}},
		{map[string]any{"workspace": "/unrelated"}, nil, []string{id, current, foreign}},
		{map[string]any{"include_archived": false}, []string{current}, []string{id, other}},
		{map[string]any{"offset": 1, "limit": 1}, []string{"offset=2"}, []string{foreign}},
	} {
		msg, err := h.tool(b, "tick_list", tc.args)
		if err {
			t.Fatal(msg)
		}
		for _, key := range tc.include {
			if !strings.Contains(msg, key) {
				t.Fatalf("missing %q in %q", key, msg)
			}
		}
		for _, key := range tc.exclude {
			if strings.Contains(msg, key) {
				t.Fatalf("leaked %q in %q", key, msg)
			}
		}
	}
	for _, args := range []map[string]any{{"workspace": " "}, {"conversation_id": false}, {"include_archived": "false"}, {"offset": -1}, {"limit": 101}, {"offset": 1.5}, {"workspce": "x"}} {
		if msg, err := h.tool(b, "tick_list", args); !err {
			t.Fatalf("bad filter %v accepted: %s", args, msg)
		}
	}
	if msg, failed := h.tool(b, "tick_show", nil); failed || !strings.HasPrefix(msg, current) {
		t.Fatalf("list stole last task %q", msg)
	}
	after, _ := st.Session(id)
	if !after.Archived || after.UpdatedAt != s.UpdatedAt {
		t.Fatal("query changed task")
	}
	msg, failed := h.tool(b, "tick_item", map[string]any{"session_id": id, "item_id": s.Items[0].ID, "status": "doing"})
	if failed {
		t.Fatal(msg)
	}
	after, _ = st.Session(id)
	if after.Archived || after.Status != "running" || after.Items[0].StartedAt == 0 || after.Items[0].SpentMs != s.Items[0].SpentMs {
		t.Fatal("did not resume timer")
	}
	if msg, failed = h.tool(b, "tick_start", map[string]any{"title": "new", "conversation_id": "this"}); failed || !strings.Contains(msg, id) || len(st.Sessions(true)) != 4 {
		t.Fatalf("reconnect forked task: %s", msg)
	}
}

func TestMCPProtectsStoppedAndOtherWriters(t *testing.T) {
	h := newHarness(t, t.TempDir())
	srv := h.srv
	conn := reminderClient(t, h)
	keep := map[string]string{}
	for _, kind := range []string{"waiting", "blocked", "paused", "done", "failed"} {
		id := mcpTask(t, h, conn, kind)
		keep[id] = kind
		name, args := "tick_notify", map[string]any{"kind": kind, "message": "preserve"}
		switch kind {
		case "paused":
			name, args = "tick_pause", map[string]any{"note": "preserve"}
		case "done", "failed":
			name, args = "tick_finish", map[string]any{"summary": "preserve", "failed": kind == "failed"}
		}
		if msg, err := h.tool(conn, name, args); err {
			t.Fatal(msg)
		}
	}
	rest := mcpTask(t, h, conn, "rest handoff")
	h.ok("PATCH", "/api/sessions/"+rest+"/items/i1", map[string]string{"status": "doing"})
	keep[rest] = "running"
	manual := mcpTask(t, h, conn, "manual")
	h.do("PATCH", "/api/sessions/"+manual+"/items/i1", map[string]string{"note": "UI edit"}, "X-Tick-User", "1")
	srv.store.SetArchiveEnabled(false)
	srv.disconnectMCP(conn)
	for id, want := range keep {
		s, _ := srv.store.Session(id)
		if s.Archived || s.Status != want {
			t.Errorf("protected %s changed to %+v", want, s)
		}
	}
	if s, _ := srv.store.Session(manual); s.Status != "paused" || s.Archived || s.Items[0].StartedAt != 0 {
		t.Fatalf("disabled archive or manual edit changed lease: %+v", s)
	}
}

func TestMCPConcurrentDisconnectTakeover(t *testing.T) {
	h := newHarness(t, t.TempDir())
	srv := h.srv
	for i := range 20 {
		a, b := reminderClient(t, h), reminderClient(t, h)
		id := mcpTask(t, h, a, fmt.Sprint(i))
		old, _ := srv.mcp.lookup(a)
		next, _ := srv.mcp.lookup(b)
		doing := "doing"
		var wg sync.WaitGroup
		wg.Go(func() { srv.disconnectMCP(a) })
		wg.Go(func() { srv.sweepMCP(time.Now()) })
		wg.Go(func() {
			if _, err := srv.store.PatchItem(id, "1", ItemPatch{mcp: next, Status: &doing}); err != nil {
				t.Error(err)
			}
		})
		wg.Wait()
		if _, err := srv.store.PatchItem(id, "1", ItemPatch{mcp: old, Status: &doing}); err == nil {
			t.Fatal("late write accepted")
		}
		s, _ := srv.store.Session(id)
		if s.Status != "running" || s.Archived || s.mcpOwner != next.owner || s.Items[0].StartedAt == 0 {
			t.Fatalf("new owner lost: %+v", s)
		}
	}
}

func TestMCPActiveRestartTimeoutAndStateless(t *testing.T) {
	h := newHarness(t, t.TempDir())
	srv := h.srv
	a, b := reminderClient(t, h), reminderClient(t, h)
	first := mcpTask(t, h, a, "mcp")
	second := mcpTask(t, h, b, "resume")
	legacy := h.ok("POST", "/api/sessions", map[string]string{"agent": "codex", "title": "manual"})["id"].(string)
	if err := srv.store.Flush(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(h.dir, "sessions.json"))
	if err != nil || bytes.Contains(raw, []byte(a)) || bytes.Contains(raw, []byte(b)) {
		t.Fatal("MCP id in persisted state", err)
	}
	restarted := newHarness(t, h.dir)
	conn := reminderClient(t, restarted)
	if _, fail := restarted.tool(conn, "tick_item", map[string]any{"session_id": second, "n": 1, "status": "doing"}); fail {
		t.Fatal("resume")
	}
	epoch := restarted.srv.mcp.started
	restarted.srv.sweepMCP(epoch.Add(bridgeTTL - time.Millisecond))
	if len(restarted.srv.store.Sessions(false)) != 3 {
		t.Fatal("restart grace ignored")
	}
	restarted.srv.sweepMCP(epoch.Add(bridgeTTL))
	for _, id := range []string{first, second, legacy} {
		s, _ := restarted.srv.store.Session(id)
		if (id == first) != s.Archived || (id == first) != (s.Status == "paused") {
			t.Fatalf("wrong recovery: %+v", s)
		}
	}
	anon := mcpTask(t, restarted, "", "no session header")
	restarted.srv.sweepMCP(time.Now().Add(httpMCPTTL + time.Second))
	for _, id := range []string{anon, second} {
		if s, _ := restarted.srv.store.Session(id); s.Status != "paused" || !s.Archived {
			t.Fatalf("timeout: %+v", s)
		}
	}
	if status, _, _ := restarted.do("POST", "/mcp", map[string]any{"id": 2, "method": "ping"}, "Mcp-Session-Id", conn); status != 404 {
		t.Fatalf("stale conn: %d", status)
	}
}

func TestMCPDesktopStreamDoesNotPinAutoStart(t *testing.T) {
	for _, test := range []struct {
		method, path string
		passive      bool
	}{
		{"GET", "/api/stream?float=instance", true},
		{"GET", "/api/stream?float=another", false},
		{"GET", "/api/stream", false},
		{"POST", "/api/sessions?float=instance", false},
	} {
		h := newHarness(t, t.TempDir())
		srv := h.srv
		srv.desktop, srv.floatStream = true, "instance"
		srv.mcp.quit, srv.mcp.auto = func() {}, true
		start := time.Now()
		handler := srv.autoHandler(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			srv.beginIdleExit(start)
			if srv.beginIdleExit(start.Add(mcpIdleGrace)) != test.passive {
				t.Errorf("unexpected keepalive: %s %s", test.method, test.path)
			}
		}))
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(test.method, test.path, nil))
	}
}

func TestMCPAutoStartupIdleGuard(t *testing.T) {
	h := newHarness(t, t.TempDir())
	srv, m := h.srv, h.srv.mcp
	t0 := time.Now()
	m.quit = func() {}
	if srv.beginIdleExit(t0) || srv.beginIdleExit(t0.Add(time.Hour)) {
		t.Fatal("manual desktop stopped")
	}
	m.auto = true
	a, b := reminderClient(t, h), reminderClient(t, h)
	srv.disconnectMCP(a)
	if srv.beginIdleExit(t0) || srv.beginIdleExit(t0.Add(time.Hour)) {
		t.Fatal("shared service stopped")
	}
	waiting := mcpTask(t, h, b, "waiting")
	h.tool(b, "tick_notify", map[string]any{"kind": "waiting", "message": "question?"})
	srv.disconnectMCP(b)
	if srv.beginIdleExit(t0) || srv.beginIdleExit(t0.Add(time.Hour)) {
		t.Fatal("pending reply stopped service")
	}
	h.ok("PATCH", "/api/sessions/"+waiting, map[string]string{"status": "paused"})
	if srv.beginIdleExit(t0) || srv.beginIdleExit(t0.Add(mcpIdleGrace-time.Millisecond)) {
		t.Fatal("idle grace skipped")
	}
	handler := srv.autoHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if srv.beginIdleExit(t0.Add(time.Hour)) {
			t.Fatal("stopped during HTTP request")
		}
	}))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/stream", nil))
	if srv.beginIdleExit(t0) || !srv.beginIdleExit(t0.Add(mcpIdleGrace)) {
		t.Fatal("idle instance did not stop")
	}
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, httptest.NewRequest("POST", "/mcp", nil))
	if out.Code != 503 {
		t.Fatal("accepted write during shutdown")
	}
	h2 := newHarness(t, t.TempDir())
	h2.srv.mcp.auto = true
	h2.srv.mcp.quit = func() {}
	h2.srv.keepDesktop()
	if h2.srv.beginIdleExit(t0) || h2.srv.beginIdleExit(t0.Add(time.Hour)) {
		t.Fatal("explicitly opened instance stopped")
	}
}
