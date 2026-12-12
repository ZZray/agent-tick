package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const (
	maxStates       = 64
	maxTransitions  = 256
	maxStateHistory = 200
)

var stateKinds = []string{"initial", "active", "waiting", "blocked", "terminal", "error"}

type StateNode struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Kind  string `json:"kind"`
	Note  string `json:"note,omitempty"`
}

type StateEdge struct {
	ID    string `json:"id,omitempty"`
	From  string `json:"from"`
	To    string `json:"to"`
	Event string `json:"event"`
	Guard string `json:"guard,omitempty"`
}

type StateTransitionLog struct {
	At      int64  `json:"at"`
	From    string `json:"from"`
	To      string `json:"to"`
	Event   string `json:"event"`
	Trigger string `json:"trigger,omitempty"`
}

type StateMachine struct {
	Version     int                  `json:"version"`
	Source      string               `json:"source"` // "explicit" | "derived"
	Initial     string               `json:"initial"`
	Current     string               `json:"current"`
	States      []StateNode          `json:"states"`
	Transitions []StateEdge          `json:"transitions"`
	History     []StateTransitionLog `json:"history,omitempty"`
	UpdatedAt   int64                `json:"updatedAt,omitempty"`
}

func isTerminalStateKind(kind string) bool {
	return kind == "terminal" || kind == "error"
}

func cloneStateMachine(sm *StateMachine) *StateMachine {
	if sm == nil {
		return nil
	}
	c := *sm
	c.States = slices.Clone(sm.States)
	c.Transitions = slices.Clone(sm.Transitions)
	c.History = slices.Clone(sm.History)
	return &c
}

func parseStateMachine(raw json.RawMessage) (*StateMachine, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var in struct {
		Initial *string `json:"initial"`
		Current *string `json:"current"`
		States  []struct {
			ID    *string `json:"id"`
			Label *string `json:"label"`
			Kind  *string `json:"kind"`
			Note  *string `json:"note"`
		} `json:"states"`
		Transitions []struct {
			ID    *string `json:"id"`
			From  *string `json:"from"`
			To    *string `json:"to"`
			Event *string `json:"event"`
			Guard *string `json:"guard"`
		} `json:"transitions"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, bad("stateMachine 不是合法 JSON：%v", err)
	}
	if len(in.States) == 0 {
		return nil, bad("stateMachine.states 不能为空")
	}
	if len(in.States) > maxStates {
		return nil, bad("stateMachine.states 最多 %d 个", maxStates)
	}
	if len(in.Transitions) > maxTransitions {
		return nil, bad("stateMachine.transitions 最多 %d 条", maxTransitions)
	}
	initial, err := required(in.Initial, "stateMachine.initial", maxID)
	if err != nil {
		return nil, err
	}
	// Omitting current on a repeated plan means "keep the current state".
	cur := ""
	if in.Current != nil {
		c, err := field(in.Current, "stateMachine.current", maxID)
		if err != nil {
			return nil, err
		}
		if c != nil && *c != "" {
			cur = *c
		}
	}
	states := make([]StateNode, 0, len(in.States))
	for i, st := range in.States {
		prefix := fmt.Sprintf("stateMachine.states[%d]", i)
		id, err := required(st.ID, prefix+".id", maxID)
		if err != nil {
			return nil, err
		}
		label, err := required(st.Label, prefix+".label", maxTitle)
		if err != nil {
			return nil, err
		}
		kind := "active"
		if st.Kind != nil {
			kind, err = oneOf(st.Kind, prefix+".kind", stateKinds)
			if err != nil {
				return nil, err
			}
		} else if id == initial {
			kind = "initial"
		}
		note := ""
		if st.Note != nil {
			n, err := field(st.Note, prefix+".note", maxNote)
			if err != nil {
				return nil, err
			}
			if n != nil {
				note = *n
			}
		}
		states = append(states, StateNode{ID: id, Label: label, Kind: kind, Note: note})
	}
	transitions := make([]StateEdge, 0, len(in.Transitions))
	for i, tr := range in.Transitions {
		prefix := fmt.Sprintf("stateMachine.transitions[%d]", i)
		from, err := required(tr.From, prefix+".from", maxID)
		if err != nil {
			return nil, err
		}
		to, err := required(tr.To, prefix+".to", maxID)
		if err != nil {
			return nil, err
		}
		event, err := required(tr.Event, prefix+".event", maxGroup)
		if err != nil {
			return nil, err
		}
		eid := fmt.Sprintf("e%d", i+1)
		if tr.ID != nil {
			v, err := field(tr.ID, prefix+".id", maxID)
			if err != nil {
				return nil, err
			}
			if v != nil && *v != "" {
				eid = *v
			}
		}
		guard := ""
		if tr.Guard != nil {
			g, err := field(tr.Guard, prefix+".guard", maxText)
			if err != nil {
				return nil, err
			}
			if g != nil {
				guard = *g
			}
		}
		transitions = append(transitions, StateEdge{ID: eid, From: from, To: to, Event: event, Guard: guard})
	}
	return &StateMachine{
		Version:     1,
		Source:      "explicit",
		Initial:     initial,
		Current:     cur,
		States:      states,
		Transitions: transitions,
		UpdatedAt:   now(),
	}, nil
}

// validateStateMachine enforces formal graph invariants at the trust boundary:
// 1) unique IDs and valid kinds; 2) referential integrity for initial/current/edges/items;
// 3) determinism on (from, event); 4) terminal existence & deadlock-free non-terminal states;
// 5) full reachability from initial.
func validateStateMachine(sm *StateMachine, itemStateIDs []string) error {
	if sm == nil {
		return bad("stateMachine 不能为空")
	}
	if len(sm.States) == 0 || len(sm.States) > maxStates {
		return bad("stateMachine.states 数量必须在 1 到 %d 之间", maxStates)
	}
	if len(sm.Transitions) > maxTransitions {
		return bad("stateMachine.transitions 最多 %d 条", maxTransitions)
	}
	byID := make(map[string]StateNode, len(sm.States))
	hasTerminal := false
	for _, st := range sm.States {
		if st.ID == "" {
			return bad("stateMachine.states 存在空 id")
		}
		if _, dup := byID[st.ID]; dup {
			return bad("stateMachine.states 存在重复 id：%s", st.ID)
		}
		if !slices.Contains(stateKinds, st.Kind) {
			return bad("stateMachine.states[%s].kind 非法：%s", st.ID, st.Kind)
		}
		if isTerminalStateKind(st.Kind) {
			hasTerminal = true
		}
		byID[st.ID] = st
	}
	if _, ok := byID[sm.Initial]; !ok {
		return bad("stateMachine.initial 引用了不存在的状态：%s", sm.Initial)
	}
	if _, ok := byID[sm.Current]; !ok {
		return bad("stateMachine.current 引用了不存在的状态：%s", sm.Current)
	}
	if !hasTerminal {
		return bad("stateMachine 至少需要一个 terminal 或 error 终态")
	}
	edgeIDs := make(map[string]bool, len(sm.Transitions))
	adj := make(map[string][]string, len(sm.States))
	outDeg := make(map[string]int, len(sm.States))
	det := make(map[[2]string]bool, len(sm.Transitions))
	predecessors := make(map[string][]string, len(sm.States))
	for _, tr := range sm.Transitions {
		if tr.ID != "" {
			if edgeIDs[tr.ID] {
				return bad("stateMachine.transitions 存在重复 id：%s", tr.ID)
			}
			edgeIDs[tr.ID] = true
		}
		if _, ok := byID[tr.From]; !ok {
			return bad("stateMachine 迁移边 %s 的起点不存在：%s", tr.Event, tr.From)
		}
		if _, ok := byID[tr.To]; !ok {
			return bad("stateMachine 迁移边 %s 的终点不存在：%s", tr.Event, tr.To)
		}
		if strings.TrimSpace(tr.Event) == "" {
			return bad("stateMachine 迁移边 %s -> %s 缺少 event", tr.From, tr.To)
		}
		detKey := [2]string{tr.From, tr.Event}
		if det[detKey] {
			return bad("stateMachine 违反确定性：状态 %s 上存在重复事件 %q", tr.From, tr.Event)
		}
		det[detKey] = true
		adj[tr.From] = append(adj[tr.From], tr.To)
		predecessors[tr.To] = append(predecessors[tr.To], tr.From)
		outDeg[tr.From]++
	}
	for _, st := range sm.States {
		if !isTerminalStateKind(st.Kind) && outDeg[st.ID] == 0 {
			return bad("stateMachine 存在死锁状态（非终态无出边）：%s", st.ID)
		}
	}
	for i, sid := range itemStateIDs {
		if sid != "" {
			if _, ok := byID[sid]; !ok {
				return bad("items[%d].stateId 引用了不存在的状态：%s", i, sid)
			}
		}
	}
	// BFS reachability from Initial
	visited := map[string]bool{sm.Initial: true}
	queue := []string{sm.Initial}
	for i := 0; i < len(queue); i++ {
		for _, nxt := range adj[queue[i]] {
			if !visited[nxt] {
				visited[nxt] = true
				queue = append(queue, nxt)
			}
		}
	}
	if len(visited) != len(sm.States) {
		var missing []string
		for _, st := range sm.States {
			if !visited[st.ID] {
				missing = append(missing, st.ID)
			}
		}
		return bad("stateMachine 存在从 initial(%s) 不可达的状态：%s", sm.Initial, strings.Join(missing, ", "))
	}
	// A retry loop needs a way out. Out-degree alone accepts closed cycles.
	canFinish := make(map[string]bool, len(sm.States))
	queue = queue[:0]
	for _, node := range sm.States {
		if isTerminalStateKind(node.Kind) {
			canFinish[node.ID] = true
			queue = append(queue, node.ID)
		}
	}
	for i := 0; i < len(queue); i++ {
		for _, id := range predecessors[queue[i]] {
			if !canFinish[id] {
				canFinish[id] = true
				queue = append(queue, id)
			}
		}
	}
	for _, node := range sm.States {
		if !canFinish[node.ID] {
			return bad("stateMachine 状态 %s 无法到达任何终态", node.ID)
		}
	}
	return nil
}

// deriveStateMachine builds a deterministic linear state machine for legacy plain
// or "# group" checklists so all sessions render uniformly on the big screen.
func deriveStateMachine(s *Session) *StateMachine {
	t := now()
	var prevHistory []StateTransitionLog
	var prevCurrent string
	if s.StateMachine != nil && s.StateMachine.Source == "derived" {
		prevHistory = slices.Clone(s.StateMachine.History)
		prevCurrent = s.StateMachine.Current
	}
	states := make([]StateNode, 0, 16)
	transitions := make([]StateEdge, 0, 16)
	end := StateNode{ID: "done", Label: "完成", Kind: "terminal"}
	switch s.Status {
	case "failed":
		end.Label, end.Kind = "失败", "error"
	case "cancelled":
		end.Label = "已取消"
	}

	if len(s.Items) == 0 {
		states = append(states,
			StateNode{ID: "plan", Label: "写清单", Kind: "initial"},
			end,
		)
		transitions = append(transitions, StateEdge{ID: "e1", From: "plan", To: "done", Event: "finish"})
	} else {
		type bucket struct {
			id    string
			label string
			items []*Item
		}
		var buckets []bucket
		hasGroups := slices.ContainsFunc(s.Items, func(it *Item) bool { return strings.TrimSpace(it.Group) != "" })
		if hasGroups {
			for _, it := range s.Items {
				label := strings.TrimSpace(it.Group)
				if label == "" {
					label = "常规步骤"
				}
				if len(buckets) > 0 && buckets[len(buckets)-1].label == label {
					buckets[len(buckets)-1].items = append(buckets[len(buckets)-1].items, it)
				} else if len(buckets) >= maxStates-1 {
					buckets[len(buckets)-1].items = append(buckets[len(buckets)-1].items, it)
				} else {
					buckets = append(buckets, bucket{id: "st" + strconv.Itoa(len(buckets)+1), label: clip(label, maxTitle), items: []*Item{it}})
				}
			}
		} else {
			maxStages := 16
			if len(s.Items) <= maxStages {
				for i, it := range s.Items {
					buckets = append(buckets, bucket{id: "st" + strconv.Itoa(i+1), label: clip(it.Text, maxTitle), items: []*Item{it}})
				}
			} else {
				chunk := (len(s.Items) + maxStages - 1) / maxStages
				for i := 0; i < len(s.Items); i += chunk {
					end := min(i+chunk, len(s.Items))
					label := fmt.Sprintf("阶段 %d（#%d–#%d）", len(buckets)+1, i+1, end)
					buckets = append(buckets, bucket{id: "st" + strconv.Itoa(len(buckets)+1), label: label, items: s.Items[i:end]})
				}
			}
		}
		for i, b := range buckets {
			kind := "active"
			if i == 0 {
				kind = "initial"
			}
			states = append(states, StateNode{ID: b.id, Label: b.label, Kind: kind})
			for _, it := range b.items {
				it.StateID = b.id
			}
		}
		states = append(states, end)
		for i := 0; i < len(states)-1; i++ {
			ev := "next"
			if i == len(states)-2 {
				ev = "finish"
			}
			transitions = append(transitions, StateEdge{
				ID:    "e" + strconv.Itoa(i+1),
				From:  states[i].ID,
				To:    states[i+1].ID,
				Event: ev,
			})
		}
	}

	cur := states[0].ID
	switch {
	case isEnded(s.Status):
		cur = "done"
	case len(s.Items) > 0:
		if k := slices.IndexFunc(s.Items, func(it *Item) bool { return it.Status == "doing" && it.StateID != "" }); k >= 0 {
			cur = s.Items[k].StateID
		} else if k := slices.IndexFunc(s.Items, func(it *Item) bool { return it.Status == "blocked" && it.StateID != "" }); k >= 0 {
			cur = s.Items[k].StateID
		} else if k := slices.IndexFunc(s.Items, func(it *Item) bool { return it.Status == "todo" && it.StateID != "" }); k >= 0 {
			cur = s.Items[k].StateID
		} else if len(states) >= 2 {
			cur = states[len(states)-2].ID
		}
	}

	if prevCurrent != "" && prevCurrent != cur && slices.ContainsFunc(states, func(n StateNode) bool { return n.ID == prevCurrent }) {
		prevHistory = appendStateHistory(prevHistory, StateTransitionLog{
			At:      t,
			From:    prevCurrent,
			To:      cur,
			Event:   "sync",
			Trigger: "derived",
		})
	}
	return &StateMachine{
		Version:     1,
		Source:      "derived",
		Initial:     states[0].ID,
		Current:     cur,
		States:      states,
		Transitions: transitions,
		History:     prevHistory,
		UpdatedAt:   t,
	}
}

func appendStateHistory(h []StateTransitionLog, entry StateTransitionLog) []StateTransitionLog {
	h = append(h, entry)
	if len(h) > maxStateHistory {
		h = slices.Clone(h[len(h)-maxStateHistory:])
	}
	return h
}

func stateNodeByID(sm *StateMachine, id string) (StateNode, bool) {
	if sm == nil {
		return StateNode{}, false
	}
	for _, st := range sm.States {
		if st.ID == id {
			return st, true
		}
	}
	return StateNode{}, false
}

// installMachine validates the merged item list, including retained items on
// reconnect. Projection IDs ("st1", ...) are never user bindings.
func (st *Store) installMachine(s *Session, sm *StateMachine, changed []*Item) error {
	previous := s.StateMachine
	advance := false
	if sm.Current == "" {
		sm.Current = sm.Initial
		if previous != nil && previous.Source == "explicit" {
			if _, ok := stateNodeByID(sm, previous.Current); ok {
				sm.Current = previous.Current
				advance = true
			}
		} else if it, err := boundProgress(sm, s.Items); err != nil {
			st.rejectedStateMachines.Add(1)
			return err
		} else if it != nil {
			sm.Current = it.StateID
		}
	}
	ids := make([]string, len(s.Items))
	for i, it := range s.Items {
		ids[i] = it.StateID
	}
	if err := validateStateMachine(sm, ids); err != nil {
		st.rejectedStateMachines.Add(1)
		return err
	}
	if previous != nil && previous.Source == "explicit" {
		for _, e := range previous.History {
			_, from := stateNodeByID(sm, e.From)
			_, to := stateNodeByID(sm, e.To)
			if from && to {
				sm.History = append(sm.History, e)
			}
		}
		if _, valid := stateNodeByID(sm, previous.Current); valid && previous.Current != sm.Current {
			sm.History = appendStateHistory(sm.History, StateTransitionLog{
				At: sm.UpdatedAt, From: previous.Current, To: sm.Current, Event: "sync", Trigger: "plan",
			})
		}
	}
	s.StateMachine = sm
	// A reattach alone must not resume a paused, waiting or finished session.
	node, _ := stateNodeByID(sm, sm.Current)
	old, _ := stateNodeByID(previous, sm.Current)
	if !isPaused(s.Status) && (previous == nil || previous.Source != "explicit" || previous.Current != sm.Current || old.Kind != node.Kind) {
		if node.Kind != "initial" && (node.Kind != "active" || sm.Current != sm.Initial) {
			st.enterNode(s, node, "")
		}
	}
	if advance && !isPaused(s.Status) {
		if err := st.advanceBindings(s, changed); err != nil {
			return err
		}
	}
	st.explicitStateMachines.Add(1)
	return nil
}

// Parallel work has a single highlighted node. As in a derived plan, prefer
// the first in-progress binding, then the first blocker. Never infer a finish.
func boundProgress(sm *StateMachine, items []*Item) (*Item, error) {
	var selected *Item
	for _, it := range items {
		if it.StateID == "" || (it.Status != "doing" && it.Status != "blocked") {
			continue
		}
		if node, ok := stateNodeByID(sm, it.StateID); ok && isTerminalStateKind(node.Kind) {
			return nil, bad("条目开工不能直接进入终态 %s，请绑定执行阶段", node.ID)
		}
		if selected == nil || (selected.Status == "blocked" && it.Status == "doing") {
			selected = it
		}
	}
	return selected, nil
}

// A batch is a snapshot, not an ordered series of events. Only newly active
// bindings can advance an existing workflow. Reordering must not rewind it.
func (st *Store) advanceBindings(s *Session, changed []*Item) error {
	it, err := boundProgress(s.StateMachine, changed)
	if err != nil {
		st.rejectedTransitions.Add(1)
		return err
	}
	if it == nil || it.StateID == s.StateMachine.Current {
		return nil
	}
	return st.transition(s, "", it.StateID, "item:"+it.ID, it.Note)
}

// Every transition, including a self-loop, goes into history and emits one
// event. Status-driven completion and reopening can also move the projection.
func (st *Store) moveState(s *Session, to, event, trigger string) {
	sm := s.StateMachine
	h := StateTransitionLog{At: now(), From: sm.Current, To: to, Event: event, Trigger: trigger}
	sm.Current, sm.UpdatedAt = to, h.At
	sm.History = appendStateHistory(sm.History, h)
	st.pendingCallbacks = append(st.pendingCallbacks, CallbackEvent{
		Event: "state.transition", At: h.At, SessionID: s.ID, From: h.From, To: to, Trigger: event,
	})
}

func (st *Store) enterNode(s *Session, node StateNode, note string) {
	status := "running"
	switch node.Kind {
	case "waiting", "blocked":
		status = node.Kind
		if note == "" {
			note = node.Note
		}
		if note == "" {
			note = node.Label
		}
	case "terminal":
		status = "done"
	case "error":
		status = "failed"
	}
	if isEnded(status) && note != "" {
		s.Summary = note
	} else if isEnded(s.Status) && !isEnded(status) {
		s.Summary = ""
	}
	st.reportStatus(s, status, &note)
}

// Explicit events must select exactly one declared edge. An implicit item
// binding can only advance across a direct, unambiguous edge.
func (st *Store) transition(s *Session, event, to, trigger, note string) error {
	sm := s.StateMachine
	if sm == nil || sm.Source != "explicit" {
		st.rejectedTransitions.Add(1)
		return bad("普通清单的状态由条目进度自动推导，手动迁移需要显式 stateMachine")
	}
	var match *StateEdge
	for i := range sm.Transitions {
		tr := &sm.Transitions[i]
		if tr.From != sm.Current || event != "" && tr.Event != event || to != "" && tr.To != to {
			continue
		}
		if match != nil {
			st.rejectedTransitions.Add(1)
			return bad("状态 %s 到 %s 存在多条边，请指定 event", sm.Current, to)
		}
		match = tr
	}
	if match == nil {
		st.rejectedTransitions.Add(1)
		return bad("状态 %s 不允许迁移（event=%q, to=%q）", sm.Current, event, to)
	}
	node, _ := stateNodeByID(sm, match.To)
	if event == "" && strings.HasPrefix(trigger, "item:") && isTerminalStateKind(node.Kind) {
		st.rejectedTransitions.Add(1)
		return bad("条目开工不能直接进入终态 %s，请绑定执行阶段", node.ID)
	}
	st.unarchiveWithReason(s, "transition")
	st.moveState(s, match.To, match.Event, trigger)
	msg := fmt.Sprintf("状态迁移：%s → %s（%s）", match.From, match.To, match.Event)
	if note != "" {
		msg += "：" + note
	}
	addEvent(s, "state", msg)
	st.enterNode(s, node, note)
	return nil
}

// Status updates from legacy clients remain authoritative. Prefer a declared
// edge. A finish or a new round of work may span several unreported stages.
func (st *Store) syncMachineStatus(s *Session) {
	sm := s.StateMachine
	if sm == nil || sm.Source != "explicit" {
		return
	}
	cur, _ := stateNodeByID(sm, sm.Current)
	want := ""
	switch s.Status {
	case "waiting", "blocked":
		want = s.Status
	case "done", "cancelled":
		want = "terminal"
	case "failed":
		want = "error"
	case "running", "planning":
		if isTerminalStateKind(cur.Kind) {
			if sm.Current != sm.Initial {
				st.moveState(s, sm.Initial, "restart", "session:"+s.Status)
			}
			return
		}
		if !isWaiting(cur.Kind) {
			return
		}
		want = "active"
	default:
		return
	}
	if cur.Kind == want {
		return
	}
	trigger := "session:" + s.Status
	for _, tr := range sm.Transitions {
		if tr.From == sm.Current {
			if dst, ok := stateNodeByID(sm, tr.To); ok && dst.Kind == want {
				st.moveState(s, tr.To, tr.Event, trigger)
				return
			}
		}
	}
	if isEnded(s.Status) {
		for _, kind := range []string{want, "terminal", "error"} {
			for _, node := range sm.States {
				if node.Kind == kind {
					if node.ID != sm.Current {
						st.moveState(s, node.ID, s.Status, trigger)
					}
					return
				}
			}
		}
	} else if want == "active" {
		// No explicit resume edge: return to the interrupted work.
		for i := len(sm.History) - 1; i >= 0; i-- {
			if node, ok := stateNodeByID(sm, sm.History[i].From); ok && (node.Kind == "active" || node.Kind == "initial") {
				st.moveState(s, node.ID, "resume", trigger)
				return
			}
		}
	}
}
