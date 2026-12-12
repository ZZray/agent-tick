package main

import (
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func sampleWorkflowSM() map[string]any {
	return map[string]any{
		"initial": "plan",
		"states": []map[string]any{
			{"id": "plan", "label": "方案设计", "kind": "initial"},
			{"id": "impl", "label": "编码实现", "kind": "active"},
			{"id": "verify", "label": "验证测试", "kind": "active"},
			{"id": "wait_user", "label": "等确认", "kind": "waiting"},
			{"id": "done", "label": "已完成", "kind": "terminal"},
			{"id": "failed", "label": "失败", "kind": "error"},
		},
		"transitions": []map[string]any{
			{"from": "plan", "to": "impl", "event": "start_impl"},
			{"from": "impl", "to": "verify", "event": "run_tests"},
			{"from": "verify", "to": "impl", "event": "fix_bug"},
			{"from": "verify", "to": "wait_user", "event": "ask_user"},
			{"from": "wait_user", "to": "done", "event": "approve"},
			{"from": "verify", "to": "done", "event": "pass"},
			{"from": "verify", "to": "failed", "event": "abort"},
		},
	}
}

func TestStateMachineFormalValidationRejectsBrokenGraphs(t *testing.T) {
	h := newHarness(t, t.TempDir())
	cases := []struct {
		name string
		body map[string]any
	}{
		{
			name: "missing terminal",
			body: map[string]any{
				"agent": "codex", "title": "bad",
				"stateMachine": map[string]any{
					"initial":     "a",
					"states":      []map[string]any{{"id": "a", "label": "A", "kind": "initial"}},
					"transitions": []map[string]any{{"from": "a", "to": "a", "event": "loop"}},
				},
			},
		},
		{
			name: "deadlock non-terminal state",
			body: map[string]any{
				"agent": "codex", "title": "bad",
				"stateMachine": map[string]any{
					"initial": "a",
					"states": []map[string]any{
						{"id": "a", "label": "A", "kind": "initial"},
						{"id": "stuck", "label": "Stuck", "kind": "active"},
						{"id": "done", "label": "Done", "kind": "terminal"},
					},
					"transitions": []map[string]any{
						{"from": "a", "to": "stuck", "event": "go"},
						{"from": "a", "to": "done", "event": "finish"},
					},
				},
			},
		},
		{
			name: "unreachable island state",
			body: map[string]any{
				"agent": "codex", "title": "bad",
				"stateMachine": map[string]any{
					"initial": "a",
					"states": []map[string]any{
						{"id": "a", "label": "A", "kind": "initial"},
						{"id": "island", "label": "Island", "kind": "active"},
						{"id": "done", "label": "Done", "kind": "terminal"},
					},
					"transitions": []map[string]any{
						{"from": "a", "to": "done", "event": "finish"},
						{"from": "island", "to": "done", "event": "finish"},
					},
				},
			},
		},
		{
			name: "non-deterministic duplicate (from, event)",
			body: map[string]any{
				"agent": "codex", "title": "bad",
				"stateMachine": map[string]any{
					"initial": "a",
					"states": []map[string]any{
						{"id": "a", "label": "A", "kind": "initial"},
						{"id": "b", "label": "B", "kind": "active"},
						{"id": "done", "label": "Done", "kind": "terminal"},
					},
					"transitions": []map[string]any{
						{"from": "a", "to": "b", "event": "go"},
						{"from": "a", "to": "done", "event": "go"},
						{"from": "b", "to": "done", "event": "finish"},
					},
				},
			},
		},
		{
			name: "dangling item stateId",
			body: map[string]any{
				"agent": "codex", "title": "bad",
				"stateMachine": sampleWorkflowSM(),
				"items":        []map[string]any{{"text": "step", "stateId": "nonexistent"}},
			},
		},
		{
			name: "item stateId without explicit stateMachine",
			body: map[string]any{
				"agent": "codex", "title": "bad",
				"items": []map[string]any{{"text": "step", "stateId": "impl"}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, _, raw := h.do("POST", "/api/sessions", tc.body)
			if code != 400 {
				t.Fatalf("expected 400 for %s, got %d: %s", tc.name, code, raw)
			}
		})
	}
	diag := h.ok("GET", "/api/diagnostics", nil)
	if int(num(diag["rejectedStateMachines"])) != len(cases) {
		t.Fatalf("expected %d rejected state machines, got %v", len(cases), diag["rejectedStateMachines"])
	}
}

func TestStateMachineExplicitTransitionsAndDerivedFallback(t *testing.T) {
	h := newHarness(t, t.TempDir())

	// 1. Explicit state machine with item binding + cyclic edge + strict guard
	created := h.ok("POST", "/api/sessions", map[string]any{
		"agent":        "codex",
		"title":        "状态机流程",
		"stateMachine": sampleWorkflowSM(),
		"items": []map[string]any{
			{"text": "写设计", "stateId": "plan"},
			{"text": "写代码", "stateId": "impl"},
			{"text": "跑验证", "stateId": "verify"},
		},
	})
	sid := created["id"].(string)
	sm := created["stateMachine"].(map[string]any)
	if sm["source"] != "explicit" || sm["current"] != "plan" {
		t.Fatalf("unexpected initial sm: %v", sm)
	}

	// Cannot jump plan -> verify directly when no direct edge exists
	if code, _, _ := h.do("PATCH", "/api/sessions/"+sid+"/items/3", map[string]any{"status": "doing"}); code != 400 {
		t.Fatalf("expected 400 on invalid jump plan->verify, got %d", code)
	}

	// Doing item 2 (impl) fires direct edge plan -> impl
	afterImpl := h.ok("PATCH", "/api/sessions/"+sid+"/items/2", map[string]any{"status": "doing"})
	if afterImpl["stateMachine"].(map[string]any)["current"] != "impl" {
		t.Fatalf("expected current=impl, got %v", afterImpl["stateMachine"])
	}

	// Explicit transition impl -> verify via /transition
	afterVerify := h.ok("POST", "/api/sessions/"+sid+"/transition", map[string]any{"event": "run_tests"})
	if afterVerify["stateMachine"].(map[string]any)["current"] != "verify" {
		t.Fatalf("expected current=verify, got %v", afterVerify["stateMachine"])
	}

	// Cyclic rollback verify -> impl via item doing
	afterLoop := h.ok("PATCH", "/api/sessions/"+sid+"/items/2", map[string]any{"status": "doing"})
	if afterLoop["stateMachine"].(map[string]any)["current"] != "impl" {
		t.Fatalf("expected loop current=impl, got %v", afterLoop["stateMachine"])
	}

	// Invalid transition event is rejected
	if code, _, _ := h.do("POST", "/api/sessions/"+sid+"/transition", map[string]any{"event": "pass"}); code != 400 {
		t.Fatalf("expected 400 for invalid event from impl, got %d", code)
	}

	// Ending session cleanly closes to terminal state
	afterDone := h.ok("PATCH", "/api/sessions/"+sid, map[string]any{"status": "done", "summary": "ok"})
	if afterDone["stateMachine"].(map[string]any)["current"] != "done" {
		t.Fatalf("expected current=done on finish, got %v", afterDone["stateMachine"])
	}

	// 2. Legacy plain checklist derives a valid linear state machine
	legacy := h.ok("POST", "/api/sessions", map[string]any{
		"agent": "claude",
		"title": "普通清单",
		"items": []string{"# 分析", "读代码", "# 实现", "改逻辑"},
	})
	lsid := legacy["id"].(string)
	lsm := legacy["stateMachine"].(map[string]any)
	if lsm["source"] != "derived" || lsm["current"] != "st1" {
		t.Fatalf("unexpected derived sm: %v", lsm)
	}
	h.ok("PATCH", "/api/sessions/"+lsid+"/items/2", map[string]any{"status": "doing"})
	updatedLegacy := h.ok("GET", "/api/sessions/"+lsid, nil)
	if updatedLegacy["stateMachine"].(map[string]any)["current"] != "st2" {
		t.Fatalf("derived sm did not advance to st2: %v", updatedLegacy["stateMachine"])
	}
}

func TestCallbacksArchiveRecallAndDiagnostics(t *testing.T) {
	var mu sync.Mutex
	var events []CallbackEvent
	cbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var ev CallbackEvent
		_ = json.NewDecoder(r.Body).Decode(&ev)
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer cbSrv.Close()

	h := newHarness(t, t.TempDir())
	sub := h.ok("POST", "/api/callbacks", map[string]any{"url": cbSrv.URL})
	cbID := sub["id"].(string)

	// Register broken callback too to verify non-blocking failure accounting
	h.ok("POST", "/api/callbacks", map[string]any{"url": "http://127.0.0.1:1/unreachable"})

	// Tune short archive policy via API
	h.ok("PUT", "/api/archive/policy", map[string]any{"enabled": true, "endedDelayMs": 1000, "quietDelayMs": 2000})

	created := h.ok("POST", "/api/sessions", map[string]any{
		"agent":        "codex",
		"title":        "归档与回调",
		"stateMachine": sampleWorkflowSM(),
		"items":        []map[string]any{{"text": "step1", "stateId": "impl"}},
	})
	sid := created["id"].(string)
	h.ok("PATCH", "/api/sessions/"+sid+"/items/1", map[string]any{"status": "doing"})
	h.ok("PATCH", "/api/sessions/"+sid, map[string]any{"status": "done", "summary": "done"})

	// Simulate auto-archive 2 seconds later
	s, _ := h.srv.store.Session(sid)
	count := h.srv.store.autoArchive(s.EndedAt+2000, nil)
	if count != 1 {
		t.Fatalf("expected 1 auto-archived session, got %d", count)
	}

	// Agent notification on archived session triggers recall
	ch, cancel := h.srv.store.Subscribe()
	defer cancel()
	h.ok("POST", "/api/notices", map[string]any{"sessionId": sid, "kind": "info", "text": "agent callback"})

	gotRecallSSE := false
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !gotRecallSSE {
		select {
		case f := <-ch:
			if f.Event == "recall" {
				gotRecallSSE = true
			}
		case <-time.After(50 * time.Millisecond):
		}
	}
	if !gotRecallSSE {
		t.Fatal("expected recall SSE event")
	}

	recalled, _ := h.srv.store.Session(sid)
	if recalled.Archived {
		t.Fatal("session remained archived after notice recall")
	}

	// Wait briefly for async callback worker
	waitDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitDeadline) {
		mu.Lock()
		n := len(events)
		mu.Unlock()
		if n >= 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	seen := map[string]bool{}
	for _, ev := range events {
		seen[ev.Event] = true
	}
	mu.Unlock()
	for _, want := range []string{"state.transition", "session.ended", "session.archived", "session.recalled"} {
		if !seen[want] {
			t.Fatalf("missing outbound callback %s in %v", want, seen)
		}
	}

	h.ok("DELETE", "/api/callbacks/"+cbID, nil)
	diag := h.ok("GET", "/api/diagnostics", nil)
	if num(diag["recalledCount"]) < 1 || num(diag["autoArchivedCount"]) < 1 || num(diag["callbacksSent"]) < 4 || num(diag["callbacksFailed"]) < 1 {
		t.Fatalf("unexpected diagnostics: %+v", diag)
	}
}

func TestStateMachineFormalInvariants(t *testing.T) {
	rng := rand.New(rand.NewSource(20261210))
	for seed := 0; seed < 40; seed++ {
		st, err := OpenStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		title := "fuzz"
		agent := "codex"
		smBytes, _ := json.Marshal(sampleWorkflowSM())
		itemsRaw := []json.RawMessage{
			json.RawMessage(`{"text":"A","stateId":"plan"}`),
			json.RawMessage(`{"text":"B","stateId":"impl"}`),
			json.RawMessage(`{"text":"C","stateId":"verify"}`),
		}
		s, _, err := st.Start(StartInput{Agent: &agent, Title: &title, Items: itemsRaw, StateMachine: smBytes})
		if err != nil {
			t.Fatal(err)
		}
		sid := s.ID
		for step := 0; step < 30; step++ {
			switch rng.Intn(6) {
			case 0:
				ev := []string{"start_impl", "run_tests", "fix_bug", "ask_user", "pass", "approve", "abort", "invalid"}[rng.Intn(8)]
				_, _ = st.Transition(sid, ev, "", "fuzz")
			case 1:
				ref := []string{"1", "2", "3"}[rng.Intn(3)]
				status := []string{"todo", "doing", "done", "blocked", "skipped"}[rng.Intn(5)]
				_, _ = st.PatchItem(sid, ref, ItemPatch{Status: &status})
			case 2:
				status := []string{"running", "waiting", "blocked", "paused", "done", "failed"}[rng.Intn(6)]
				_, _ = st.Patch(sid, PatchInput{Status: &status})
			case 3:
				_, _ = st.ArchiveTree(sid, rng.Intn(2) == 0)
			case 4:
				st.autoArchive(now()+int64(rng.Intn(20*60*1000)), nil)
			case 5:
				msg := "ping"
				kind := "info"
				_, _ = st.Notify(NotifyInput{SessionID: &sid, Kind: &kind, Text: &msg})
			}
			cur, err := st.Session(sid)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, it := range cur.Items {
				ids = append(ids, it.StateID)
			}
			if err := validateStateMachine(cur.StateMachine, ids); err != nil {
				t.Fatalf("seed=%d step=%d invariant failed: %v", seed, step, err)
			}
		}
		_ = st.Flush()
	}
}
