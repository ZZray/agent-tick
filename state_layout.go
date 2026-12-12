//go:build windows

package main

// Minimum distance from Initial gives a stable layer even for a graph with
// retry cycles. Edges that don't advance a layer use lanes above the graph.
type statePosition struct{ x, y float64 }
type stateLayout struct {
	positions     map[string]statePosition
	width, height float64
	lanes         map[int]int
	routes        []stateRoute
}

type stateRoute struct {
	first  int
	events []string
}

const (
	nodeWidth  = 212.
	nodeHeight = 100.
	columnStep = 318.
	rowStep    = 148.
)

func layoutStates(m *StateMachine) stateLayout {
	var graph = stateLayout{positions: make(map[string]statePosition), lanes: make(map[int]int)}
	if m == nil {
		return graph
	}
	children := map[string][]string{}
	for _, e := range m.Transitions {
		children[e.From] = append(children[e.From], e.To)
	}
	ranks := map[string]int{m.Initial: 0}
	q := []string{m.Initial}
	for i := 0; i < len(q); i++ {
		for _, to := range children[q[i]] {
			if _, ok := ranks[to]; !ok {
				ranks[to] = ranks[q[i]] + 1
				q = append(q, to)
			}
		}
	}
	// One visible path per ordered pair. The detail pane lists every event and guard.
	index := map[[2]string]int{}
	for i, e := range m.Transitions {
		key := [2]string{e.From, e.To}
		if k, ok := index[key]; ok {
			graph.routes[k].events = append(graph.routes[k].events, e.Event)
			continue
		}
		index[key] = len(graph.routes)
		graph.routes = append(graph.routes, stateRoute{i, []string{e.Event}})
		if ranks[e.To] <= ranks[e.From] {
			graph.lanes[i] = len(graph.lanes)
		}
	}
	top := 0.
	if len(graph.lanes) > 0 {
		top = 40 + float64(len(graph.lanes))*24
	}
	counts := map[int]int{}
	for _, n := range m.States {
		rank := ranks[n.ID]
		counts[rank]++
		graph.height = max(graph.height, float64(counts[rank]-1)*rowStep+nodeHeight)
		graph.width = max(graph.width, float64(rank)*columnStep+nodeWidth)
	}
	rows := map[int]int{}
	for _, n := range m.States {
		rank := ranks[n.ID]
		y := top + (graph.height-nodeHeight-float64(counts[rank]-1)*rowStep)/2 + float64(rows[rank])*rowStep
		graph.positions[n.ID] = statePosition{float64(rank) * columnStep, y}
		rows[rank]++
	}
	graph.height += top
	return graph
}

// An edge proves a visit, not successful completion. Bound items outrank
// history for retry, skipped and partially executed states.
func nodeStatus(s *Session, id string) string {
	m := s.StateMachine
	if id == m.Current {
		return s.Status
	}
	total, done, skipped := 0, 0, 0
	active, blocked := false, false
	for _, it := range s.Items {
		if it.StateID != id {
			continue
		}
		total++
		switch it.Status {
		case "done":
			done++
		case "skipped":
			skipped++
		case "doing":
			active = true
		case "blocked":
			blocked = true
		}
	}
	if active {
		if isPaused(s.Status) {
			return "paused"
		}
		return "doing"
	}
	if blocked {
		return "blocked"
	}
	if total > 0 && skipped == total {
		return "skipped"
	}
	if total > 0 && done+skipped == total {
		return "done"
	}
	for _, h := range m.History {
		if h.From == id || h.To == id {
			return "visited"
		}
	}
	return "todo"
}
