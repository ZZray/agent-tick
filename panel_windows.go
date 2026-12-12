//go:build windows

package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"unsafe"
)

type panelRect struct{ X, Y, W, H int32 }

var (
	pCreateIconFromResourceEx = user32.NewProc("CreateIconFromResourceEx")
	pSendMessage              = user32.NewProc("SendMessageW")
	pIsIconic                 = user32.NewProc("IsIconic")
	pIsZoomed                 = user32.NewProc("IsZoomed")
)

const (
	wmSetIcon     = 0x80
	wmSize        = 0x05
	wmNCCalcSize  = 0x83
	swMinimize    = 6
	swMaximize    = 3
	swRestore     = 9
	sizeMinimized = 1
)

// hicon 用内存里的 PNG 做窗口图标（Vista 起 CreateIconFromResourceEx 直接认 PNG）
func hicon(size int) uintptr {
	b := iconPNG(size, appIcon)
	h, _, _ := pCreateIconFromResourceEx.Call(uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 1, 0x30000, uintptr(size), uintptr(size), 0)
	return h
}

func openPanel(srv *Server, f *floatWin, hash string) {
	srv.keepDesktop()
	f.dispatch(func() {
		a := f.app
		f.mu.Lock()
		saved := f.set.Panel
		f.mu.Unlock()
		wa := f.workArea()
		w, h := f.physical(900, 690)
		w, h = min(w, wa.Right-wa.Left), min(h, wa.Bottom-wa.Top)
		x, y := wa.Left+(wa.Right-wa.Left-w)/2, wa.Top+(wa.Bottom-wa.Top-h)/2
		if saved.W >= 320 && saved.H >= 260 {
			area := monitorWork(point{saved.X, saved.Y})
			if saved.X+saved.W > area.Left && saved.X < area.Right && saved.Y >= area.Top && saved.Y < area.Bottom-80 {
				x, y, w, h = saved.X, saved.Y, saved.W, saved.H
			}
		}
		v := a.open("panel", "Tick", rect{x, y, x + w, y + h}, 0x00cf0000, 0)
		if v == nil {
			return
		}
		v.finishEdit(false)
		hash = strings.TrimPrefix(hash, "#")
		v.sid, v.popup, v.node, v.query, v.scroll = "", "", "", "", 0
		if strings.HasPrefix(hash, "s_") {
			v.sid, v.node, _ = strings.Cut(hash, "/")
			if v.node != "" {
				v.popup = "item"
			}
		} else if hash == "notices" || hash == "archive" {
			v.popup = hash
		}
		v.show(true)
	})
}

func (v *nativeView) rememberBounds() {
	f := v.app.f
	if v.id != "panel" && !strings.HasPrefix(v.id, "task:") {
		return
	}
	if minimized, _, _ := pIsIconic.Call(v.hwnd); minimized != 0 {
		return
	}
	if maximized, _, _ := pIsZoomed.Call(v.hwnd); maximized != 0 {
		return
	}
	var r rect
	pGetWindowRect.Call(v.hwnd, uintptr(unsafe.Pointer(&r)))
	if v.id == "panel" {
		f.mu.Lock()
		f.set.Panel = panelRect{r.Left, r.Top, r.Right - r.Left, r.Bottom - r.Top}
		f.mu.Unlock()
		v.check(f.saveSettings())
	} else {
		f.pinSet(pinRec{SID: v.sid, X: r.Left, Y: r.Top, Has: true})
	}
}

func (c *nativeView) switchPage(page, id string) {
	c.sid = id
	c.popup = page
	c.node = ""
	c.scroll = 0
	c.query = ""
	c.errText = ""
}
func (c *scene) fullPanel() {
	a, f := c.app, c.app.f
	if c.sid != "" {
		s := a.session(c.sid)
		if s == nil {
			s, _ = f.srv.store.Session(c.sid)
		}
		if s == nil {
			c.switchPage("", "")
		} else {
			c.button(box{16, 14, 76, 32}, "back", L("‹ 全部", "‹ Back"), false, func() { c.switchPage("", "") })
			available := c.w - 234
			if !s.Archived && c.w >= 500 {
				available -= 166
				c.button(box{c.w - 276, 14, 76, 32}, "rename", L("改标题", "Rename"), false, func() {
					c.editField(L("任务标题", "Task title"), s.Title, func(text string) error {
						_, err := f.srv.store.Patch(s.ID, PatchInput{Title: &text})
						return err
					})
				})
				c.button(box{c.w - 194, 14, 76, 32}, "add", L("加一步", "Add"), false, func() {
					c.editField(L("添加步骤", "Add step"), "", func(text string) error {
						_, err := f.srv.store.AppendItems(s.ID, nil, &text, true)
						return err
					})
				})
			}
			c.label(104, 30, available, 18, c.ink, s.Title, true)
			c.button(box{c.w - 110, 14, 94, 32}, "archive", map[bool]string{true: L("召回", "Recall"), false: L("归档", "Archive")}[s.Archived], false, func() {
				_, err := f.srv.store.ArchiveTree(s.ID, !s.Archived)
				if err != nil {
					c.check(err)
					return
				}
				c.switchPage("", "")
				a.reload()
			})
			status, tone := c.status(s.Status)
			c.label(20, 72, 90, 14, tone, status, true)
			meta := s.ID
			if s.Agent != "" {
				meta = s.Agent + "   ·   " + meta
			}
			if s.Workspace != "" {
				meta += "   ·   " + s.Workspace
			}
			room := c.w - 132
			if s.Link != "" {
				room -= 104
			}
			c.label(112, 72, room, 13, c.dim, meta, false)
			if s.Link != "" {
				c.button(box{c.w - 110, 56, 94, 30}, "link", L("回到工具", "Open link"), false, func() { c.check(openExternal(s.Link)) })
			}
			message := currentText(s)
			if c.popup == "item" {
				message = fmt.Sprintf(L("清单进度   %d / %d", "Checklist   %d / %d"), tally(s), len(s.Items))
			}
			c.label(20, 106, c.w-40, 14, c.ink, message, false)
			c.progress(box{20, 130, c.w - 40, 4}, s)
			if c.popup == "item" {
				for index, it := range s.Items {
					if it.ID == c.node {
						c.itemDetail(s, it, index+1)
						return
					}
				}
				c.popup = ""
			}
			c.items(s.Items, 150, 16, c.w-32, s)
			return
		}
	}
	x := 12.
	if c.w >= 565 {
		c.brand(20, 32)
		x = (c.w - 252) / 2
	}
	w := min(84., max(44., (c.w-x-96)/3))
	c.frost(box{x - 4, 12, w*3 + 8, 40}, 20)
	for _, tab := range []struct{ id, label string }{{"", L("任务", "Tasks")}, {"notices", L("消息", "Inbox")}, {"archive", L("归档", "Archive")}} {
		label := tab.label
		if tab.id == "notices" && a.unread > 0 && w >= 76 {
			label += fmt.Sprintf(" %d", a.unread)
		}
		c.tab(box{x, 16, w, 32}, "tab-"+tab.id, label, c.popup == tab.id, func() { c.switchPage(tab.id, "") })
		x += w
	}
	for i, name := range []string{"screen", "settings"} {
		b := box{c.w - 90 + float64(i)*40, 14, 36, 36}
		if b.x < x+4 {
			continue
		}
		c.frost(b, 18)
		if name == "screen" {
			c.control(b, name, name, screenOn(), func() { f.setScreen(!screenOn()) })
		} else {
			c.control(b, name, name, false, func() {
				var r rect
				pGetWindowRect.Call(c.hwnd, uintptr(unsafe.Pointer(&r)))
				a.popup(point{r.Right, r.Top + int32(58*c.scale)})
			})
		}
	}
	if c.popup == "notices" {
		c.label(20, 79, c.w-180, 20, c.ink, L("消息", "Inbox"), true)
		c.button(box{c.w - 142, 65, 124, 30}, "read", L("全部已读", "Read all"), false, func() { _, err := f.srv.store.ReadNotices(ReadInput{All: true}); c.check(err) })
		first, end := c.rows(len(a.notices), 104, 76)
		for i := first; i < end; i++ {
			n := a.notices[i]
			y := 104 + 76*float64(i-first)
			color := c.ink
			if !n.Read {
				color = c.accent
			}
			bg := c.panel
			if c.hot == n.ID {
				bg = c.raised
			}
			if bg == c.panel {
				c.frost(box{16, y, c.w - 32, 70}, 16)
			} else {
				c.fill(box{16, y, c.w - 32, 70}, 16, bg)
			}
			if !n.Read {
				c.fill(box{22, y + 17, 6, 6}, 3, c.accent)
			}
			c.label(32, y+20, c.w-64, 14, color, n.Title+"  ·  "+age(n.At), true)
			c.label(32, y+47, c.w-64, 13, c.dim, n.Text, false)
			c.bind(box{16, y, c.w - 32, 70}, n.ID, func() {
				_, err := f.srv.store.ReadNotices(ReadInput{IDs: []string{n.ID}})
				c.check(err)
				if n.SessionID != "" {
					c.switchPage("", n.SessionID)
				}
			})
		}
		if len(a.notices) == 0 {
			c.label(20, 138, c.w-40, 14, c.dim, L("暂无消息", "No notifications"), false)
		}
		return
	}
	list := a.sessions
	if c.popup == "archive" {
		list = a.archived()
	}

	if c.query != "" && c.popup == "" {
		list = nil
		q := strings.ToLower(c.query)
		for _, s := range a.sessions {
			if strings.Contains(strings.ToLower(s.Title+" "+s.Agent+" "+s.Workspace+" "+strings.Join(s.TitleHistory, " ")), q) {
				list = append(list, s)
			}
		}
	}
	wide := c.w >= 735 && c.h >= 440 && c.popup == "" && len(list) > 0
	title := L("任务概览", "Tasks")
	if c.popup == "archive" {
		title = L("任务归档", "Archive")
	}
	top := 66.
	if c.h >= 385 {
		top = 134
		c.label(20, 95, c.w-40, 29, c.ink, title, false)
		if c.popup == "" && c.w >= 555 {
			running, waiting := 0, 0
			for _, s := range list {
				switch s.Status {
				case "running":
					running++
				case "waiting":
					waiting++
				}
			}
			for i, m := range []struct {
				name string
				n    int
			}{{L("全部", "Total"), len(list)}, {L("进行中", "Running"), running}, {L("等你", "Waiting"), waiting}} {
				left := c.w - 310 + float64(i)*100
				if i > 0 {
					c.fill(box{left - 12, 81, 1, 36}, 0, c.rule)
				}
				c.label(left, 87, 94, 29, c.ink, fmt.Sprintf("%02d", m.n), false)
				c.label(left, 113, 90, 12, c.dim, m.name, false)
			}
		}
	}
	width := c.w - 36
	var focus *Session
	if wide {
		aside := min(356., c.w*.365)
		width -= aside + 14
		focus = list[0]
		for _, s := range list {
			if s.Status == "waiting" {
				focus = s
				break
			}
			if s.Status == "running" && focus.Status != "running" {
				focus = s
			}
		}
		c.checklist(focus, box{c.w - aside - 18, top, aside, c.h - top - 18})
	}
	if c.popup == "" {
		c.frost(box{18, top, width, 40}, 20)
		c.symbol("search", 40, top+20, c.dim)
		text := L("键入搜索任务、工具或路径", "Type to search tasks, tools or paths")
		if c.query != "" {
			text = c.query + "▏"
			c.control(box{width - 20, top + 3, 34, 34}, "clear", "close", false, func() { c.query = ""; c.scroll = 0 })
		}
		c.label(59, top+20, width-90, 13, c.dim, text, false)
	} else {
		c.label(22, top+20, width-8, 14, c.dim, L("打开任务可召回清单和历史", "Open a task to recall its checklist and history"), false)
	}
	top += 52
	if len(list) == 0 {
		msg := L("工具登记后，任务会显示在这里", "Tasks appear when an agent checks in")
		if c.query != "" {
			msg = L("没有匹配的任务", "No matching tasks")
		} else if c.popup == "archive" {
			msg = L("还没有归档任务", "No archived tasks")
		}
		c.center(box{18, (top+c.h)/2 - 22, width, 40}, 15, c.dim, msg, false)
	}
	step := 90.
	if c.h < 400 {
		step = 76
	}
	first, end := c.rowsIn(len(list), box{18, top, width + 10, c.h - top - 8}, step)
	for i := first; i < end; i++ {
		s := list[i]
		y := top + step*float64(i-first)
		c.row(s, box{18, y, width, step - 8}, func() { c.switchPage("", s.ID) })
	}
}

// The preview shares the list's data. Open the actual task for edits and
// history. Prefer tasks waiting on the user, then the latest running task.
func (c *scene) checklist(s *Session, b box) {
	x, y := b.x+20, b.y
	bg, _ := c.inkPair()
	c.layer(b, 26, bg, .975, 0)
	c.bind(b, "preview"+s.ID, func() { c.switchPage("", s.ID) })
	p := night
	tone := c.signal
	if c.bg == night.bg {
		p = day
		tone = blendInk(c.signal, 0, 56)
	}
	title := L("当前清单", "Checklist")
	if isEnded(s.Status) {
		title = L("最近结束", "Recently closed")
	}
	if s.Status == "waiting" {
		tone = p.amber
		title = L("等你处理", "Needs you")
	}
	c.label(x, y+28, b.w-76, 14, tone, title, true)
	c.symbol("jump", b.x+b.w-28, y+28, p.ink)
	c.label(x, y+65, b.w-40, 18, p.ink, s.Title, true)
	n, done := len(s.Items), tally(s)
	if s.Status == "waiting" && s.StatusNote != "" {
		for _, line := range wrap(s.StatusNote, (b.w-44)/13) {
			if y+300 >= b.y+b.h {
				break
			}
			c.label(x, y+94, b.w-40, 13, p.dim, line, false)
			y += 21
			if y-b.y >= 42 {
				break
			}
		}
	}
	top := y + 91
	if n > 0 {
		cx := x + 34
		frac := float64(done) / float64(n)
		c.ring(cx, y+127, 31, frac, p.rule, tone)
		c.center(box{cx - 30, y + 107, 60, 40}, 15, p.ink, fmt.Sprintf("%.0f%%", frac*100), true)
		c.label(x+88, y+113, b.w-126, 22, p.ink, fmt.Sprintf("%d / %d", done, n), false)
		c.label(x+88, y+141, b.w-126, 13, p.dim, L("清单进度", "Checklist progress"), false)
		top = y + 181
	}
	c.fill(box{x, top, b.w - 40, 1}, 0, p.rule)
	if n == 0 {
		c.label(x, top+30, b.w-40, 14, p.dim, currentText(s), false)
		return
	}
	visible := min(n, max(1, int((b.h-(y-b.y)-197)/46)))
	first := 0
	for i, it := range s.Items {
		if it.Status == "doing" || it.Status == "blocked" {
			first = min(max(0, i-min(1, visible-1)), n-visible)
			break
		}
	}
	for i := first; i < first+visible; i++ {
		it := s.Items[i]
		cy := top + 27 + float64(i-first)*46
		key := "preview-item/" + s.ID + "/" + it.ID
		row := box{x - 10, cy - 20, b.w - 20, 40}
		fill := bg
		if it.Status == "doing" || c.hot == key {
			fill = blendInk(bg, p.ink, 9)
			c.fill(row, 12, fill)
		}
		ink, fg := p.dim, p.muted
		switch it.Status {
		case "doing":
			ink, fg = p.ink, tone
		case "done":
			fg = p.green
		case "blocked":
			fg = p.red
			ink = p.ink
		}
		c.mark(it.Status, x+10, cy, 8, fg, fill)
		c.label(x+32, cy, b.w-82, 14, ink, it.Text, it.Status == "doing")
		c.bind(row, key, func() { c.switchPage("item", s.ID); c.node = it.ID })
	}
}

// The archive is read only when requested. Drop event and result history
// from the navigation list. Details are loaded by stable session ID.
func (a *desktopApp) archived() []*Session {
	if a.archive != nil {
		return a.archive
	}
	a.archive = []*Session{}
	st := a.f.srv.store
	st.mu.Lock()
	for _, s := range st.sessions {
		if !s.Archived {
			continue
		}
		a.archive = append(a.archive, &Session{ID: s.ID, Title: s.Title, Agent: s.Agent, Status: s.Status, StatusNote: s.StatusNote, Summary: s.Summary, UpdatedAt: s.UpdatedAt, Archived: true})
	}
	st.mu.Unlock()
	slices.SortFunc(a.archive, func(s, t *Session) int { return cmp.Compare(t.UpdatedAt, s.UpdatedAt) })
	return a.archive
}

func (c *scene) itemDetail(s *Session, it *Item, position int) {
	c.button(box{18, 150, 108, 30}, "items", L("‹ 返回清单", "‹ Checklist"), false, func() { c.popup = ""; c.node = ""; c.scroll = 0 })
	available := c.w - 156
	if !s.Archived && c.w >= 350 {
		available -= 166
		for i, n := range []string{L("改步骤", "Edit step"), L("备注", "Note")} {
			c.button(box{c.w - 180 + float64(i)*82, 150, 76, 30}, "edit-"+n, n, false, func() {
				value := it.Text
				if i == 1 {
					value = it.Note
				}
				c.editField(n, value, func(text string) error {
					patch := ItemPatch{ByUser: true, ExactID: true}
					if i == 0 {
						patch.Text = &text
					} else {
						patch.Note = &text
					}
					_, err := c.app.f.srv.store.PatchItem(s.ID, it.ID, patch)
					return err
				})
			})
		}
	}
	step := fmt.Sprintf(L("第 %d 步", "Step %d"), position)
	if it.Group != "" {
		step += "   ·   " + it.Group
	}
	c.label(140, 165, available, 13, c.dim, step, true)
	type itemLine struct {
		text  string
		size  float64
		color uint32
	}
	var lines []itemLine
	for _, field := range []struct{ name, text string }{{"", it.Text}, {L("备注", "Notes"), it.Note}, {L("结果", "Result"), it.Result}, {L("证据", "Evidence"), it.Evidence}} {
		if field.text == "" {
			continue
		}
		size := 14.
		if field.name != "" {
			lines = append(lines, itemLine{field.name, 13, c.dim})
		} else {
			size = 18
		}
		for _, part := range wrap(field.text, (c.w-80)/size) {
			lines = append(lines, itemLine{part, size, c.ink})
		}
	}
	cols := max(1, int((c.w-34)/82))
	bottom := c.h - 10
	if !s.Archived {
		bottom -= float64((5+cols-1)/cols) * 40
	}
	height := max(66., min(bottom-201, 38+float64(len(lines))*29))
	c.frost(box{18, 191, c.w - 36, height}, 18)
	first, end := c.rowsIn(len(lines), box{18, 206, c.w - 40, height - 30}, 29)
	for i := first; i < end; i++ {
		row := lines[i]
		c.label(36, 222+float64(i-first)*29, c.w-74, row.size, row.color, row.text, row.size != 14)
	}
	y := 201 + height
	if !s.Archived {
		x := 20.
		for _, status := range []string{"todo", "doing", "done", "blocked", "skipped"} {
			title, _ := c.status(status)
			if x+76 > c.w-14 {
				x = 20
				y += 40
			}
			c.button(box{x, y, 76, 32}, status, title, it.Status == status, func() {
				_, err := c.app.f.srv.store.PatchItem(s.ID, it.ID, ItemPatch{Status: &status, ByUser: true, ExactID: true})
				c.check(err)
			})
			x += 82
		}
	}
}
func wrap(s string, maxWidth float64) []string {
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		start := 0
		w := 0.
		for i, ch := range line {
			if w+runeWidth(ch) > maxWidth && i > start {
				lines = append(lines, line[start:i])
				start = i
				w = 0
			}
			w += runeWidth(ch)
		}
		lines = append(lines, line[start:])
	}
	return lines
}
