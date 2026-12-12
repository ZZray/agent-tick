//go:build windows

package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

func mapOrder(sessions []*Session) []*Session {
	list := slices.Clone(sessions)
	slices.SortFunc(list, func(a, b *Session) int {
		if a.CreatedAt == b.CreatedAt {
			return strings.Compare(a.ID, b.ID)
		}
		if a.CreatedAt > b.CreatedAt {
			return -1
		}
		return 1
	})
	return list
}

type mapBand struct {
	task  *Session
	graph stateLayout
	top   float64
}

type mapCamera struct{ x, y, z float64 }

// Fit an ordinary graph in the available space. For long maps keep the
// selected node readable instead of scaling hundreds of labels to dots.
func frameGraph(b mapBand, area box, node string) mapCamera {
	g := b.graph
	edge := min(66., area.w*.055)
	z := min(2., (area.w-edge*2)/max(1., g.width), (area.h-38)/max(1., g.height))
	z = max(.82, z)
	if area.w < 780 {
		z = max(.58, min(z, (area.w-44)/max(1., g.width)))
	}
	p := g.positions[node]
	axis := func(view, span, focus, margin float64) float64 {
		if span*z+margin*2 <= view {
			return (view - span*z) / 2
		}
		return min(margin, max(view-margin-span*z, view/2-focus*z))
	}
	x := area.x + axis(area.w, g.width, p.x+nodeWidth/2, edge)
	y := area.y + axis(area.h, g.height, p.y+nodeHeight/2, 16) - b.top*z
	return mapCamera{x, y, z}
}

func (v *nativeView) zoomAt(x, y, factor float64) {
	old := v.zoom
	v.zoom = min(2.5, max(.25, old*factor))
	v.panX = x - (x-v.panX)*v.zoom/old
	v.panY = y - (y-v.panY)*v.zoom/old
	v.follow = false
}

func (c *scene) screen() {
	list := mapOrder(c.app.sessions)
	selected := c.app.session(c.sid)
	if selected == nil {
		c.sid = ""
		c.node = ""
		c.focusKey = ""
	}
	if selected == nil || c.follow && c.popup == "" && c.node == "" && c.focusUntil.Before(time.Now()) {
		for _, s := range c.app.sessions {
			if s.Status == "running" || s.Status == "waiting" {
				selected = s
				break
			}
		}
		if selected == nil && len(list) > 0 {
			selected = list[0]
		}
		if selected != nil {
			c.sid = selected.ID
		}
	}
	if c.node != "" && selected != nil {
		if selected.StateMachine == nil {
			c.node = ""
		} else if _, ok := stateNodeByID(selected.StateMachine, c.node); !ok {
			c.node = ""
		}
	}
	detailW := 0.
	if c.node != "" && c.w >= 790 {
		detailW = min(414., c.w*.33)
	}
	area := box{0, 150, c.w - detailW, max(60., c.h-220)}
	if c.h < 570 {
		area.y = 116
		area.h = max(40., c.h-174)
	}
	bands := make([]mapBand, 0, len(list))
	y := 0.
	waiting, index := 0, 0
	for i, s := range list {
		if s.Status == "waiting" {
			waiting++
		}
		g := layoutStates(s.StateMachine)
		bands = append(bands, mapBand{s, g, y})
		if selected == s {
			index = i
		}
		y += max(g.height, area.h/.82) + 184
	}
	cam := mapCamera{c.panX, c.panY, c.zoom}
	if selected != nil {
		b := bands[index]
		id := ""
		if selected.StateMachine != nil {
			id = selected.StateMachine.Current
		}
		key := fmt.Sprintf("%s/%s/%.1f/%.1f/%.1f/%.1f/%.1f", c.sid, id, b.top, c.w, c.h, b.graph.width, b.graph.height)
		if c.node != "" {
			// A temporary inspector must not overwrite a hand-positioned camera.
			cam = frameGraph(b, area, c.node)
		} else if c.focusKey == "" || c.follow && key != c.focusKey {
			cam = frameGraph(b, area, id)
			c.panX, c.panY, c.zoom = cam.x, cam.y, cam.z
			c.focusKey = key
		}
	}
	c.clipTo(area)
	c.dots(area)
	for i, b := range bands {
		top := cam.y + b.top*cam.z
		if top+b.graph.height*cam.z < area.y || top > area.y+area.h {
			continue
		}
		if i != index {
			c.label(36, top-28, area.w-72, 18, c.dim, b.task.Title, true)
		}
		m := b.task.StateMachine
		if m == nil {
			c.center(box{0, top - 20, area.w, 40}, 17, c.dim, L("等待工具登记步骤", "Waiting for the first step"), false)
			continue
		}
		for _, route := range b.graph.routes {
			c.edge(m, b.graph, route, cam, top)
		}
		for j, n := range m.States {
			pos := b.graph.positions[n.ID]
			r := box{cam.x + pos.x*cam.z, top + pos.y*cam.z, nodeWidth * cam.z, nodeHeight * cam.z}
			if r.x+r.w < 0 || r.x > area.w || r.y > area.y+area.h || r.y+r.h < area.y {
				continue
			}
			c.stateCard(b.task, n, j, r, area, cam.z)
		}
	}
	c.restore()
	c.mapHeader(selected, len(list), waiting, area.y, area.w)
	if selected == nil {
		c.center(box{10, c.h/2 - 42, c.w - 20, 44}, 24, c.ink, L("暂无上屏任务", "No tasks on screen"), true)
		c.center(box{10, c.h/2 + 5, c.w - 20, 30}, 15, c.dim, L("工具登记后会自动显示，也可以从归档召回任务。", "Start a task or recall one from the archive."), false)
	} else {
		c.mapControls(index, len(list), area)
	}
	if c.popup != "" || c.node != "" {
		c.screenPopup(selected, detailW)
	}
}

// One path per background, independent of the graph size or camera zoom.
func (c *scene) dots(area box) {
	var dots strings.Builder
	dx := max(27, int(area.w/55))
	for y := int(area.y) + 14; y < int(area.y+area.h); y += dx {
		for x := int(area.w/2) % dx; x < int(area.w); x += dx {
			fmt.Fprintf(&dots, "M%d %dh1.5", x, y)
		}
	}
	c.path(dots.String(), 1.5, blendInk(c.bg, c.ink, 10))
}

func (c *scene) mapHeader(s *Session, total, waiting int, h, contentW float64) {
	x := 16.
	if c.w >= 620 {
		c.brand(28, 34)
		x = max(120., (c.w-318)/2)
	}
	w := min(106., (c.w-x-60)/3)
	c.frost(box{x - 4, 12, w*3 + 8, 44}, 22)
	for _, tab := range []struct{ id, text string }{
		{"tasks", fmt.Sprintf(L("任务  %d", "Tasks  %d"), total)},
		{"waiting", fmt.Sprintf(L("等你  %d", "Waiting  %d"), waiting)},
		{"archive", L("归档", "Archive")},
	} {
		c.tab(box{x, 16, w, 36}, tab.id, tab.text, c.popup == tab.id || c.popup == "" && tab.id == "tasks", func() {
			c.node = ""
			c.scroll = 0
			if c.popup == tab.id {
				c.popup = ""
			} else {
				c.popup = tab.id
			}
		})
		x += w
	}
	if c.w >= 795 {
		now := time.Now()
		c.label(c.w-212, 34, 76, 14, c.dim, now.Format("01 / 02"), false)
		c.label(c.w-142, 34, 76, 22, c.ink, now.Format("15:04"), true)
	}
	c.frost(box{c.w - 57, 15, 38, 38}, 19)
	c.control(box{c.w - 57, 15, 38, 38}, "close", "close", false, func() { c.app.f.setScreen(false) })
	if s == nil {
		return
	}
	compact := h < 130 || contentW < 720
	right := contentW - 32
	if !compact {
		span := min(contentW*.4, 620.)
		right -= span + 32
		left := contentW - span - 32
		if len(s.Items) > 0 {
			c.progress(box{left, h - 30, span, 9}, s)
			c.label(left, h-52, span-90, 14, c.dim, L("清单进度", "Checklist"), true)
			c.center(box{contentW - 122, h - 70, 90, 34}, 21, c.ink, fmt.Sprintf("%d / %d", tally(s), len(s.Items)), false)
		} else {
			c.label(left, h-40, span, 16, c.dim, currentText(s), false)
		}
	}
	y := h - 53
	if compact {
		y = h - 26
	}
	status, tone := c.status(s.Status)
	c.label(30, y, right-36, 28, c.ink, s.Title, false)
	c.bind(box{24, y - 19, right - 26, 40}, "session"+s.ID, func() { f := c.app.f; openPanel(f.srv, f, "#"+s.ID) })
	if !compact {
		c.mark(s.Status, 39, h-21, 7, tone, c.bg)
		c.label(56, h-21, 85, 14, tone, status, true)
		x = 56 + textWidth(status, 14) + 19
		c.label(x, h-21, right-x, 14, c.dim, strings.Trim(strings.Join([]string{s.Agent, currentText(s)}, "   ·   "), " ·"), false)
	}
}

func (c *scene) mapControls(index, total int, area box) {
	y := c.h - 56
	if c.node != "" {
		c.center(box{14, y, area.w - 28, 40}, 14, c.dim, L("按 Esc 或点击画布返回", "Esc or click the canvas to return"), false)
		return
	}
	if total > 1 {
		c.frost(box{22, y, 142, 40}, 20)
		c.control(box{24, y + 2, 36, 36}, "previous", "prev", false, func() { c.follow = false; c.cycle(-1) })
		c.center(box{60, y, 66, 40}, 14, c.ink, fmt.Sprintf("%d / %d", index+1, total), true)
		c.control(box{126, y + 2, 36, 36}, "next", "next", false, func() { c.follow = false; c.cycle(1) })
	}
	if c.w < 496 {
		return
	}
	x := c.w - 305
	c.frost(box{x, y, 168, 40}, 20)
	for _, a := range []struct {
		name   string
		factor float64
	}{{"minus", 1 / 1.15}, {"plus", 1.15}} {
		c.control(box{x + 2, y + 2, 36, 36}, a.name, a.name, false, func() { c.zoomAt(area.w/2, area.y+area.h/2, a.factor) })
		if a.name == "minus" {
			c.center(box{x + 38, y, 56, 40}, 13, c.ink, fmt.Sprintf("%.0f%%", c.zoom*100), true)
			x += 92
		}
	}
	c.fill(box{x + 37, y + 10, 1, 20}, 0, c.rule)
	c.control(box{x + 39, y + 2, 36, 36}, "reset", "fit", false, func() { c.focusKey = "" })
	label := L("恢复跟随", "Follow")
	if c.follow {
		label = L("自动跟随", "Following")
	}
	c.button(box{c.w - 126, y, 104, 40}, "follow", label, c.follow, func() {
		c.follow = !c.follow
		c.focusUntil = time.Time{}
		if c.follow {
			c.focusKey = ""
		}
	})
	if c.w > 820 {
		if time.Now().Before(c.focusUntil) {
			c.center(box{175, y, c.w - 490, 40}, 14, c.accent, L("已从归档召回", "Recalled from archive"), true)
		} else {
			c.center(box{175, y, c.w - 490, 40}, 13, c.muted, L("拖动画布   ·   滚轮缩放   ·   点击节点查看详情", "Drag to pan   ·   Scroll to zoom   ·   Select a node for details"), false)
		}
	}
}

func (c *scene) stateCard(s *Session, n StateNode, index int, r, area box, z float64) {
	current := s.StateMachine.Current == n.ID
	status := nodeStatus(s, n.ID)
	label, tone := c.status(status)
	key := s.ID + "/" + n.ID
	line, fill, fg, dim := c.rule, c.panel, c.ink, c.dim
	if current {
		switch status {
		case "doing", "active", "running":
			fill, fg = c.inkPair()
			line = c.signal
			dim = blendInk(fill, fg, 78)
			tone = c.signal
			if c.bg == night.bg {
				tone = 0x6149ae
			}
		default:
			line = tone
			fill = blendInk(c.panel, tone, 10)
		}
		label = L("当前 · ", "Now · ") + label
	} else if status == "doing" {
		label = L("步骤执行中", "Step active")
	}
	border := 1.
	if current || c.node == n.ID && c.sid == s.ID {
		border = 2 * z
	}
	if c.hot == key || c.node == n.ID && c.sid == s.ID {
		line = c.ink
		border = 2 * z
	}
	if current || c.hot == key || c.node == n.ID && c.sid == s.ID {
		c.layer(r, 18*z, fill, .97, 0)
		c.layer(r, 18*z, line, .96, border)
	} else {
		c.frost(r, 18*z)
	}
	c.mark(status, r.x+22*z, r.y+21*z, 7.5*z, tone, fill)
	c.label(r.x+36*z, r.y+21*z, r.w-78*z, 12.5*z, tone, label, true)
	c.label(r.x+174*z, r.y+21*z, 33*z, 12*z, dim, fmt.Sprintf("%02d", index+1), false)
	c.label(r.x+15*z, r.y+50*z, r.w-30*z, 18*z, fg, n.Label, true)
	count, done := 0, 0
	sub := n.Note
	for _, it := range s.Items {
		if it.StateID == n.ID {
			count++
			if it.Status == "done" || it.Status == "skipped" {
				done++
			}
			if it.Status == "doing" && it.Text != n.Label {
				sub = it.Text
			}
		}
	}

	if (status == "waiting" || status == "blocked" || status == "paused") && current && s.StatusNote != "" {
		sub = s.StatusNote
	}
	if sub == "" && count != 0 {
		sub = fmt.Sprintf(L("%d / %d 步", "%d / %d steps"), done, count)
	}
	if sub == "" {
		sub = n.ID
	}
	c.label(r.x+15*z, r.y+78*z, r.w-30*z, 13*z, dim, sub, false)
	left, top := max(area.x, r.x), max(area.y, r.y)
	hitBox := box{left, top, min(area.x+area.w, r.x+r.w) - left, min(area.y+area.h, r.y+r.h) - top}
	c.bind(hitBox, key, func() { c.sid = s.ID; c.node = n.ID; c.popup = ""; c.scroll = 0 })
}

func (c *scene) edge(m *StateMachine, g stateLayout, route stateRoute, cam mapCamera, top float64) {
	i := route.first
	e := m.Transitions[i]
	event := e.Event
	a, ok := g.positions[e.From]
	if !ok {
		return
	}
	b, ok := g.positions[e.To]
	if !ok {
		return
	}
	z := cam.z
	x, y := cam.x+(a.x+nodeWidth)*z, top+(a.y+nodeHeight/2)*z
	ex, ey := cam.x+b.x*z, top+(b.y+nodeHeight/2)*z
	color := blendInk(c.bg, c.ink, 41)
	thick := 1.3
	for j, h := range m.History {
		if h.From == e.From && h.To == e.To && (slices.Contains(route.events, h.Event) || m.Source == "derived") {
			color = c.green
			event = h.Event
			if j == len(m.History)-1 {
				color = blendInk(c.signal, c.accent, 38)
				thick = 2.4
			}
		}
	}
	mx, my := (x+ex)/2, (y+ey)/2
	var path string

	arrow := fmt.Sprintf(" M%.1f %.1f l%.1f %.1f l%.1f %.1f", ex-7*z, ey-4*z, 7*z, 4*z, -7*z, 4*z)
	if lane, back := g.lanes[i]; back {
		my = top + (16+24*float64(lane))*z
		// Use the top ports if no sibling sits above this node. Otherwise
		// return along the outside of the column, clear of its labels.
		sx, sy := x-66*z, y-nodeHeight*z/2
		tx, ty := ex+66*z, ey-nodeHeight*z/2
		offset := (40+24*float64(len(g.lanes))+rowStep)*z + top
		start, end := "", ""
		if sy >= offset {
			sx = x + 12*z
			sy = y - 26*z
			start = fmt.Sprintf("M%.1f %.1f H%.1f ", x, sy, sx)
		}
		if ty >= offset {
			tx = ex - 12*z
			ty = ey - 26*z
			end = fmt.Sprintf(" H%.1f", ex)
			arrow = fmt.Sprintf(" M%.1f %.1f l%.1f %.1f l%.1f %.1f", ex-7*z, ty-4*z, 7*z, 4*z, -7*z, 4*z)
		} else {
			arrow = fmt.Sprintf(" M%.1f %.1f l%.1f %.1f l%.1f %.1f", tx-4*z, ty-7*z, 4*z, 7*z, 4*z, -7*z)
		}
		d := 12 * z
		path = start + fmt.Sprintf("M%.1f %.1f V%.1f Q%.1f %.1f %.1f %.1f H%.1f Q%.1f %.1f %.1f %.1f V%.1f", sx, sy, my+d, sx, my, sx-d, my, tx+d, tx, my, tx, my+d, ty) + end
		x, ex = sx, tx
		mx = (sx + tx) / 2
	} else {
		path = fmt.Sprintf("M%.1f %.1f C%.1f %.1f %.1f %.1f %.1f %.1f", x, y, mx, y, mx, ey, ex, ey)
	}
	if math.Min(x, ex) > c.w+30*z || math.Max(x, ex) < -30*z {
		return
	}
	c.path(path+arrow, thick*z, color)
	if m.Source == "explicit" && z > .52 {
		if len(route.events) > 1 {
			event = fmt.Sprintf("%s +%d", elide(event, 3.5), len(route.events)-1)
		}
		w := min(80., textWidth(event, 12)+18) * z
		b := box{mx - w/2, my - 11*z, w, 22 * z}
		c.layer(b, 11*z, c.panel, .96, 0)
		c.layer(b, 11*z, c.rule, .78, 1)
		ink := c.dim
		if thick > 2 {
			ink = c.accent
		}
		c.center(b, 12*z, ink, event, true)
	}
}

func (c *scene) screenPopup(selected *Session, detailW float64) {
	a := c.app
	// The top bar stays operable while a list or the inspector is open.
	c.hits = slices.DeleteFunc(c.hits, func(h hit) bool { return h.y >= 64 })
	closePopup := func() { c.popup = ""; c.node = ""; c.scroll = 0 }
	c.bind(box{0, 64, c.w, c.h - 64}, "dismiss", closePopup)
	shell := func(b box) {
		c.fill(b, 19, c.rule)
		c.fill(box{b.x + 1, b.y + 1, b.w - 2, b.h - 2}, 18, c.panel)
		c.bind(b, "dialog", nil)
		c.control(box{b.x + b.w - 48, b.y + 12, 34, 34}, "dismiss-button", "close", false, closePopup)
	}
	if c.node != "" && selected != nil && selected.StateMachine != nil {
		width := detailW - 16
		if detailW == 0 {
			width = min(c.w-32, 380.)
		}
		x, y := c.w-width-16, 74.
		shell(box{x, y, width, c.h - y - 16})
		m := selected.StateMachine
		names := map[string]string{}
		for _, n := range m.States {
			names[n.ID] = n.Label
		}
		status := nodeStatus(selected, c.node)
		label, tone := c.status(status)
		c.mark(status, x+27, y+28, 8, tone, c.panel)
		c.label(x+44, y+28, width-102, 14, tone, label, true)
		c.label(x+20, y+64, width-36, 21, c.ink, names[c.node], true)
		c.fill(box{x + 20, y + 91, width - 40, 1}, 0, c.rule)
		type line struct {
			text   string
			color  uint32
			header bool
		}
		var lines []line
		add := func(t string, color uint32, header bool) {
			if t != "" {
				for _, l := range wrap(t, (width-46)/14) {
					lines = append(lines, line{l, color, header})
				}
			}
		}
		n, _ := stateNodeByID(m, c.node)
		add(n.Note, c.dim, false)
		steps := false
		for _, it := range selected.Items {
			if it.StateID != c.node {
				continue
			}
			if !steps {
				add(L("关联步骤", "Steps"), c.muted, true)
				steps = true
			}
			title, _ := c.status(it.Status)
			add(title+"   ·   "+it.Text, c.ink, false)
			for _, part := range []string{it.Note, it.Result, it.Evidence} {
				add(part, c.dim, false)
			}
		}
		routes := false
		for _, e := range m.Transitions {
			if e.From == c.node {
				if !routes {
					add(L("可选迁移", "Transitions"), c.muted, true)
					routes = true
				}
				add(e.Event+"  →  "+names[e.To], c.ink, false)
				add(e.Guard, c.dim, false)
			}
		}
		add(L("迁移历史", "History"), c.muted, true)
		before := len(lines)
		for i := len(m.History) - 1; i >= 0; i-- {
			h := m.History[i]
			if h.From == c.node || h.To == c.node {
				add(time.UnixMilli(h.At).Format("15:04:05")+"    "+h.Event, c.accent, false)
				add(names[h.From]+"  →  "+names[h.To], c.ink, false)
			}
		}
		if len(lines) == before {
			add(L("暂无记录", "No transitions yet"), c.dim, false)
		}
		first, end := c.rowsIn(len(lines), box{x, y + 99, width - 8, c.h - y - 129}, 30)
		for i := first; i < end; i++ {
			l := lines[i]
			c.label(x+21, y+117+float64(i-first)*30, width-41, 14, l.color, l.text, l.header)
		}
		return
	}
	list := mapOrder(a.sessions)
	title := L("切换任务", "Switch task")
	if c.popup == "archive" {
		list = a.archived()
		title = L("归档 · 选择后召回", "Archive · select to recall")
	}
	if c.popup == "waiting" {
		list = nil
		title = L("等你处理", "Waiting for you")
		for _, s := range a.sessions {
			if s.Status == "waiting" {
				list = append(list, s)
			}
		}
	}
	width := min(430., c.w-32)
	x, y := max(16., (c.w-width)/2), 68.
	height := min(c.h-y-16, 68.+72.*float64(max(1, len(list))))
	shell(box{x, y, width, height})
	c.label(x+18, y+28, width-76, 16, c.ink, title, true)
	first, end := c.rowsIn(len(list), box{x, y + 54, width - 4, height - 58}, 72)
	if len(list) == 0 {
		c.label(x+20, y+86, width-40, 14, c.dim, L("这里暂时没有任务", "No tasks here"), false)
	}
	for i := first; i < end; i++ {
		s := list[i]
		c.row(s, box{x + 8, y + 52 + 72*float64(i-first), width - 16, 68}, func() {
			if s.Archived {
				if _, err := a.f.srv.store.ArchiveTree(s.ID, false); err != nil {
					c.check(err)
					return
				}
				c.focusUntil = time.Now().Add(4 * time.Second)
			}
			c.switchPage("", s.ID)
			c.follow = false
			c.focusKey = ""
			a.reload()
		})
	}
}
