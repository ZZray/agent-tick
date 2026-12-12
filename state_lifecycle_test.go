package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStateMachineLifecycleAndAtomicity(t *testing.T) {
	h := newHarness(t, t.TempDir())
	body := map[string]any{"agent": "codex", "title": "flow", "externalId": "thread", "stateMachine": sampleWorkflowSM(),
		"items": []any{map[string]string{"text": "code", "stateId": "impl"}, map[string]string{"text": "test", "stateId": "verify"}}}
	created := h.ok("POST", "/api/sessions", body)
	path := "/api/sessions/" + created["id"].(string)
	h.ok("PATCH", path+"/items/1", map[string]string{"status": "doing"})
	attached := h.ok("POST", "/api/sessions", body)
	if attached["stateMachine"].(map[string]any)["current"] != "impl" {
		t.Fatalf("reattach rewound state: %v", attached["stateMachine"])
	}
	h.ok("POST", path+"/transition", map[string]string{"event": "run_tests"})
	wait := h.ok("POST", path+"/transition", map[string]string{"event": "ask_user", "note": "approve?"})
	if wait["status"] != "waiting" || wait["statusNote"] != "approve?" || num(items(wait)[0]["startedAt"]) != 0 || num(wait["waitSince"]) == 0 {
		t.Fatalf("transition did not pause execution: %v", wait)
	}
	h.ok("POST", path+"/archive", map[string]bool{"archived": true})
	before := h.ok("GET", path, nil)
	ch, cancel := h.srv.store.Subscribe()
	defer cancel()
	if code, _, _ := h.do("PATCH", path+"/items/1", map[string]string{"status": "doing", "result": "passed", "event": "bad"}); code != 400 {
		t.Fatalf("undeclared edge HTTP %d", code)
	}
	if after := h.ok("GET", path, nil); !reflect.DeepEqual(after, before) || len(ch) != 0 || h.srv.store.UnreadNotices() != 1 {
		t.Fatalf("failed write mutated state/notice/SSE: %v", after)
	}
	fin := h.ok("PATCH", path+"/items/2", map[string]string{"event": "approve", "note": "ready"})
	if fin["status"] != "done" || num(fin["endedAt"]) == 0 || fin["archived"] != false || num(fin["waitSince"]) != 0 || num(items(fin)[0]["startedAt"]) != 0 {
		t.Fatalf("event-only item transition did not recall/finish: %v", fin)
	}
	h.ok("PATCH", path, map[string]string{"status": "done", "summary": "result"})
	if got := len(h.notices(created["id"].(string))); got != 2 {
		t.Fatalf("expected waiting + finish, got %d", got)
	}
	next := h.ok("POST", path+"/items", map[string]string{"text": "new job"})
	if next["status"] != "running" || next["stateMachine"].(map[string]any)["current"] != "plan" {
		t.Fatalf("new work stuck in terminal: %v", next)
	}
}

func TestStateMachineRejectsTrapsAndDerivedJump(t *testing.T) {
	h := newHarness(t, t.TempDir())
	badGraph := sampleWorkflowSM()
	edges := badGraph["transitions"].([]map[string]any)
	edges[4]["to"] = "wait_user"
	if code, _, _ := h.do("POST", "/api/sessions", map[string]any{"agent": "test", "title": "trap", "stateMachine": badGraph}); code != 400 {
		t.Errorf("closed nonterminal cycle accepted: %d", code)
	}
	old := h.ok("POST", "/api/sessions", map[string]any{"agent": "test", "title": "legacy", "items": []string{"a", "b"}})
	path := "/api/sessions/" + old["id"].(string)
	if code, _, _ := h.do("POST", path+"/transition", map[string]string{"event": "invalid", "to": "done"}); code != 400 {
		t.Errorf("derived graph accepted arbitrary jump: %d", code)
	}
	if code, _, _ := h.do("PATCH", path+"/items/1", map[string]string{"status": "doing", "event": "next"}); code != 400 {
		t.Errorf("derived graph accepted divergent event: %d", code)
	}
	solo := h.ok("POST", "/api/sessions", map[string]string{"agent": "test", "title": "empty"})
	failed := h.ok("PATCH", "/api/sessions/"+solo["id"].(string), map[string]string{"status": "failed"})
	terminal := failed["stateMachine"].(map[string]any)["states"].([]any)[1].(map[string]any)
	if terminal["kind"] != "error" {
		t.Fatalf("empty failed checklist shows success: %v", terminal)
	}
}

func TestStateMachineCurrentAndBindings(t *testing.T) {
	h := newHarness(t, t.TempDir())
	graph := sampleWorkflowSM()
	body := map[string]any{"agent": "test", "title": "session", "externalId": "one", "items": []string{"a"}}
	plain := h.ok("POST", "/api/sessions", body)
	path := "/api/sessions/" + plain["id"].(string)
	body["stateMachine"] = graph
	body["items"] = []any{map[string]string{"text": "a", "stateId": "impl"}}
	explicit := h.ok("POST", "/api/sessions", body)
	if items(explicit)[0]["stateId"] != "impl" {
		t.Fatalf("legacy projection leaked into explicit graph: %v", explicit)
	}
	graph["current"] = "verify"
	updated := h.ok("PUT", path+"/items", body)
	if updated["stateMachine"].(map[string]any)["current"] != "verify" {
		t.Fatalf("current ignored: %v", updated)
	}
	h.ok("PATCH", path, map[string]string{"status": "paused", "note": "later"})
	h.ok("POST", path+"/archive", map[string]bool{"archived": true})
	resumed := h.ok("POST", path+"/transition", map[string]string{"event": "fix_bug"})
	if resumed["archived"] != false || resumed["status"] != "running" || resumed["statusNote"] != "" {
		t.Fatalf("transition failed to resume paused session: %v", resumed)
	}
}

func TestStateMachineSelfLoopAndArchiveCallbacks(t *testing.T) {
	h := newHarness(t, t.TempDir())
	var mu sync.Mutex
	var events []string
	h.srv.store.SetOnCallback(func(ev CallbackEvent) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, ev.Event)
		_ = h.srv.store.Sessions(false) // callbacks must run after Store.mu is released
	})
	graph := sampleWorkflowSM()
	graph["transitions"] = append(graph["transitions"].([]map[string]any), map[string]any{"from": "plan", "to": "plan", "event": "retry"})
	s := h.ok("POST", "/api/sessions", map[string]any{"agent": "test", "title": "session", "stateMachine": graph})
	path := "/api/sessions/" + s["id"].(string)
	h.ok("PATCH", path, map[string]bool{"archived": true})
	h.ok("PATCH", path, map[string]bool{"archived": true})
	result := h.ok("POST", path+"/transition", map[string]string{"event": "retry"})
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(events, []string{"session.archived", "state.transition", "session.recalled"}) || result["status"] != "running" {
		t.Fatalf("missing self-loop or duplicate callback: %v, status %v", events, result["status"])
	}
}

func TestCallbackOnlyMetadataNoRedirect(t *testing.T) {
	t.Setenv("TICK_ALLOW_REMOTE_CALLBACKS", "")
	var requests atomic.Int32
	payload := make(chan string, 1)
	cb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path == "/redirect" {
			var body json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			payload <- string(body)
			http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
		}
	}))
	defer cb.Close()
	h := newHarness(t, t.TempDir())
	h.ok("POST", "/api/callbacks", map[string]string{"url": cb.URL + "/redirect?private=secret"})
	id := h.ok("POST", "/api/sessions", map[string]string{"agent": "test", "title": "private title", "workspace": "private workspace"})["id"].(string)
	h.ok("POST", "/api/sessions/"+id+"/archive", map[string]bool{"archived": true})
	select {
	case data := <-payload:
		if !strings.Contains(data, id) || strings.Contains(data, "private") {
			t.Errorf("unexpected payload: %s", data)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no callback delivered")
	}
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
		d := h.srv.store.Diagnostics(h.srv.callbacks)
		if d.CallbacksFailed+d.CallbacksSent > 0 {
			if d.CallbacksFailed != 1 || requests.Load() != 1 || strings.Contains(d.LastCallbackError, "secret") || strings.Contains(d.LastCallbackError, "/redirect") {
				t.Fatalf("redirect followed or secret leaked: %d %+v", requests.Load(), d)
			}
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("missing delivery result")
}

func TestSSEOverflowRequiresResync(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ch, cancel := st.Subscribe()
	defer cancel()
	for i := 0; i <= cap(ch); i++ {
		st.publish("session", i)
	}
	select {
	case f := <-ch:
		if f.Event != "resync" {
			t.Fatalf("slow client may retain stale state: %v", f)
		}
	default:
		t.Fatal("missing resync")
	}
	if st.Diagnostics(nil).SSEDroppedFrames == 0 {
		t.Fatal("missing overflow metric")
	}
}

func TestStateMachineConcurrentReattachAndArchive(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Flush() })
	agent, title, ext := "test", "parallel", "same"
	raw, err := json.Marshal(sampleWorkflowSM())
	if err != nil {
		t.Fatal(err)
	}
	start := StartInput{Agent: &agent, Title: &title, ExternalID: &ext, StateMachine: raw,
		Items: []json.RawMessage{json.RawMessage(`{"text":"do","stateId":"impl"}`)}}
	var wg sync.WaitGroup
	begin := make(chan struct{})
	for range 12 {
		wg.Go(func() {
			<-begin
			s, _, err := st.Start(start)
			if err != nil || s.StateMachine == nil || len(s.Items) != 1 {
				t.Errorf("non-atomic attach: %v (%v)", s, err)
				return
			}
			if _, err := st.ArchiveTree(s.ID, true); err != nil {
				t.Error(err)
			}
			status := "doing"
			s, err = st.PatchItem(s.ID, "1", ItemPatch{Status: &status})
			if err != nil || s.StateMachine.Current != "impl" || s.Archived || s.Items[0].StartedAt == 0 {
				t.Errorf("incoherent recall: %v (%v)", s, err)
			}
		})
	}
	close(begin)
	wg.Wait()
	if err := st.Flush(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	all := reloaded.Sessions(true)
	if len(all) != 1 || all[0].Archived || len(all[0].Items) != 1 || all[0].StateMachine.Current != "impl" || len(all[0].StateMachine.History) != 1 {
		t.Fatalf("reattach created duplicates or lost progress: %+v", all)
	}
}

func TestStateMachineInvalidPlanRollsBack(t *testing.T) {
	h := newHarness(t, t.TempDir())
	path := "/api/sessions"
	graph := sampleWorkflowSM()
	graph["current"] = "bogus"
	if code, _, _ := h.do("POST", path, map[string]any{"agent": "test", "title": "broken", "stateMachine": graph}); code != 400 || len(h.srv.store.Sessions(true)) != 0 {
		t.Fatalf("invalid start left records, HTTP %d", code)
	}
	delete(graph, "current")
	s := h.ok("POST", path, map[string]any{"agent": "test", "title": "good", "stateMachine": graph, "items": []string{"step"}})
	path += "/" + s["id"].(string)
	h.ok("PATCH", path, map[string]any{"status": "waiting", "note": "ready?", "archived": true})
	before := h.ok("GET", path, nil)
	ch, cancel := h.srv.store.Subscribe()
	defer cancel()
	graph["current"] = "bogus"
	if code, _, _ := h.do("PUT", path+"/items", map[string]any{"stateMachine": graph, "items": []any{map[string]string{"text": "new", "status": "doing"}}}); code != 400 {
		t.Fatalf("bad current accepted, HTTP %d", code)
	}
	if after := h.ok("GET", path, nil); !reflect.DeepEqual(before, after) || len(ch) != 0 || h.srv.store.UnreadNotices() != 1 {
		t.Fatalf("invalid plan failed to restore state: %+v", after)
	}
}

func TestAutoArchiveDisabledDuringScan(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	at := archiveFixture(t, st)
	st.SetArchiveEnabled(false)
	if n := st.autoArchive(at, nil); n != 0 {
		t.Fatalf("disabled sweep archived %d sessions", n)
	}
}

func TestAutoArchiveDefersLiveChildToMCPLease(t *testing.T) {
	h := newHarness(t, t.TempDir())
	srv, st := h.srv, h.srv.store
	childID, grandchildID := reminderClient(t, h), reminderClient(t, h)
	child, _ := srv.mcp.lookup(childID)
	grandchild, _ := srv.mcp.lookup(grandchildID)
	at := archiveFixture(t, st)
	st.mu.Lock()
	for id, conn := range map[string]*mcpConn{"c": child, "g": grandchild} {
		s := st.sessions[id]
		s.mcpOwner = conn.owner
		s.Status, s.EndedAt = "running", 0
		s.Items = []*Item{{ID: "i1", Text: "build", Status: "doing", UpdatedAt: s.UpdatedAt, StartedAt: s.UpdatedAt}}
	}
	start := st.sessions["c"].UpdatedAt
	st.mu.Unlock()

	if n := st.autoArchive(start+archiveQuietDelay.Milliseconds(), nil); n != 0 {
		t.Fatalf("quiet policy hid %d sessions before the reminder", n)
	}
	if msg := st.mcpReminders(child, "", false, true, start+agentReminderDelay.Milliseconds()); !strings.Contains(msg, "session_id=c") {
		t.Fatalf("live child missed its reminder: %q", msg)
	}
	srv.disconnectMCP(childID)
	if n := st.autoArchive(at, nil); n != 1 {
		t.Fatalf("expected only the finished root to expire, got %d", n)
	}
	c, _ := st.Session("c")
	g, _ := st.Session("g")
	if !c.Archived || c.Status != "paused" || c.Items[0].StartedAt != 0 ||
		g.Archived || g.Status != "running" || g.Items[0].StartedAt != start {
		t.Fatalf("disconnect affected the wrong executor: child=%+v grandchild=%+v", c, g)
	}
	if msg := st.mcpReminders(grandchild, "", false, true, at); !strings.Contains(msg, "session_id=g") {
		t.Fatalf("surviving descendant missed its reminder: %q", msg)
	}
}

func TestAutoArchiveRestoredVisibilityWindow(t *testing.T) {
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Flush() })
	at := archiveFixture(t, st)
	if n := st.autoArchive(at, nil); n != 3 {
		t.Fatalf("initial archive count = %d", n)
	}
	restored, err := st.ArchiveTree("p", false)
	if err != nil {
		t.Fatal(err)
	}
	root := restored.Sessions[0]
	when := root.Events[len(root.Events)-1].At
	if root.UpdatedAt >= at || st.autoArchive(when+archiveQuietDelay.Milliseconds()-1, nil) != 0 {
		t.Fatal("manual restore changed progress timestamps or was immediately archived")
	}
	if n := st.autoArchive(now()+archiveQuietDelay.Milliseconds(), nil); n != 3 {
		t.Fatalf("restored group never expired: %d", n)
	}
}

func TestStateMachineTerminalRetry(t *testing.T) {
	h := newHarness(t, t.TempDir())
	graph := sampleWorkflowSM()
	graph["transitions"] = append(graph["transitions"].([]map[string]any), map[string]any{"from": "failed", "to": "impl", "event": "retry"})
	graph["current"] = "verify"
	s := h.ok("POST", "/api/sessions", map[string]any{"agent": "test", "title": "retry", "stateMachine": graph, "items": []string{"step"}})
	path := "/api/sessions/" + s["id"].(string)
	failed := h.ok("POST", path+"/transition", map[string]string{"event": "abort", "note": "failed"})
	if failed["status"] != "failed" || num(failed["endedAt"]) == 0 {
		t.Fatalf("error edge left a running session: %v", failed)
	}
	retry := h.ok("PATCH", path+"/items/1", map[string]string{"status": "doing", "event": "retry"})
	if retry["status"] != "running" || num(items(retry)[0]["startedAt"]) == 0 || retry["stateMachine"].(map[string]any)["current"] != "impl" {
		t.Fatalf("terminal retry lost original edge: %v", retry)
	}
}

func TestStateMachineCannotInferFinishFromNewWork(t *testing.T) {
	h := newHarness(t, t.TempDir())
	for _, status := range []string{"doing", "blocked"} {
		for _, id := range []string{"done", "failed"} {
			body := map[string]any{"agent": "test", "title": "new work", "stateMachine": sampleWorkflowSM(),
				"items": []map[string]string{{"text": "work", "status": status, "stateId": id}}}
			if code, _, _ := h.do("POST", "/api/sessions", body); code != 400 {
				t.Errorf("implicit %s on %s returned HTTP %d", id, status, code)
			}
		}
	}
	if st := h.srv.store; len(st.Sessions(true)) != 0 || st.UnreadNotices() != 0 {
		t.Fatal("rejected start left a session or notice")
	}
}

func TestStateMachineRedefinedCurrentKind(t *testing.T) {
	for kind, want := range map[string]string{"waiting": "waiting", "blocked": "blocked", "terminal": "done", "error": "failed"} {
		t.Run(kind, func(t *testing.T) {
			h := newHarness(t, t.TempDir())
			graph := sampleWorkflowSM()
			body := map[string]any{"agent": "test", "title": "flow", "stateMachine": graph,
				"items": []map[string]string{{"text": "code", "status": "doing", "stateId": "impl"}}}
			created := h.ok("POST", "/api/sessions", body)
			if num(items(created)[0]["startedAt"]) == 0 {
				t.Fatal("no active timer")
			}
			graph["states"].([]map[string]any)[1]["kind"] = kind
			updated := h.ok("PUT", "/api/sessions/"+created["id"].(string)+"/items", body)
			if updated["stateMachine"].(map[string]any)["current"] != "impl" || updated["status"] != want ||
				num(items(updated)[0]["startedAt"]) != 0 || h.srv.store.UnreadNotices() != 1 {
				t.Fatalf("redefined node failed to pause or notify: %v", updated)
			}
		})
	}
}

func TestStateMachineBoundBatchProgress(t *testing.T) {
	for _, method := range []string{"POST", "PUT", "PUT with graph"} {
		t.Run(method, func(t *testing.T) {
			h := newHarness(t, t.TempDir())
			s := h.ok("POST", "/api/sessions", map[string]any{"agent": "test", "title": "flow", "stateMachine": sampleWorkflowSM()})
			path := "/api/sessions/" + s["id"].(string)
			item := map[string]string{"text": "code", "status": "doing", "stateId": "verify"}
			body := map[string]any{"items": []map[string]string{item}}
			if method == "PUT with graph" {
				body["stateMachine"] = sampleWorkflowSM()
			}
			verb, _, _ := strings.Cut(method, " ")
			if code, _, _ := h.do(verb, path+"/items", body); code != 400 {
				t.Fatalf("batch jumped over required edge, HTTP %d", code)
			}
			before := h.ok("GET", path, nil)
			if len(items(before)) != 0 || before["status"] != "planning" {
				t.Fatal("failed batch did not roll back")
			}
			item["stateId"] = "impl"
			progress := h.ok(verb, path+"/items", body)
			sm := progress["stateMachine"].(map[string]any)
			if sm["current"] != "impl" || len(sm["history"].([]any)) != 1 || num(items(progress)[0]["startedAt"]) == 0 {
				t.Fatalf("batch failed to advance along declared edge: %v", progress)
			}
			h.ok("POST", path+"/transition", map[string]string{"event": "run_tests"})
			repeat := h.ok("PUT", path+"/items", body)
			if repeat["stateMachine"].(map[string]any)["current"] != "verify" {
				t.Fatal("unchanged plan rewound progress")
			}
		})
	}
}
