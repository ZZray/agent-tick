//go:build windows

package main

import (
	"fmt"
	"math"
	"strings"
	"time"
)

func (c *scene) floatPanel() {
	a, f := c.app, c.app.f
	f.mu.Lock()
	compact, badge := f.set.Compact, !f.set.NoBadge
	f.mu.Unlock()
	list := make([]*Session, 0, len(a.sessions))
	for _, s := range a.sessions {
		if a.views["task:"+s.ID] == nil {
			list = append(list, s)
		}
	}
	width := f.floatWidth()
	height := math.Min(588, 60+float64(max(1, len(list)))*76)
	if c.sid != "" && a.session(c.sid) != nil {
		height = 420
	}
	if f.tucked.Load() {
		width, height = 52, 52
		if f.strip() {
			width, height = f.stripGeom()
			if e := f.dockEdge(); e == "left" || e == "right" {
				width, height = height, width
			}
		}
	} else if compact {
		width, height = 210, 48
	}
	if math.Abs(c.w-width) > .6 || math.Abs(c.h-height) > .6 {
		c.check(f.fit(width, height))
	}
	if f.tucked.Load() && f.strip() {
		for i, s := range list {
			n := float64(len(list))
			b := box{0, 0, c.w, c.h}
			if c.w > c.h {
				b.x = float64(i) * c.w / n
				b.w = c.w/n - 1
			} else {
				b.y = float64(i) * c.h / n
				b.h = c.h/n - 1
			}
			_, tone := c.status(s.Status)
			c.fill(b, 0, tone)
			c.bind(b, s.ID, func() { c.sid = s.ID; f.summon() })
		}
		if len(list) == 0 {
			c.fill(box{0, 0, c.w, c.h}, 0, c.accent)
			c.bind(box{0, 0, c.w, c.h}, "show", f.summon)
		}
		return
	}
	if f.tucked.Load() || compact {
		id := "show"
		title := L("暂无任务", "No tasks")
		if len(list) > 0 {
			id = list[0].ID
			title = list[0].Title
			c.progress(box{10, c.h - 7, c.w - 20, 3}, list[0])
		}
		if c.w > 100 {
			c.label(44, 22, c.w-55, 13, c.ink, title, true)
		}
		c.label(15, 22, 35, 16, c.accent, fmt.Sprint(len(list)), true)
		c.bind(box{0, 0, c.w, c.h}, id, func() { f.mu.Lock(); f.set.Compact = false; f.mu.Unlock(); c.check(f.saveSettings()); f.summon() })
		return
	}
	c.bind(box{0, 0, c.w, 48}, "move", nil)
	c.brand(15, 24)
	for i, action := range []struct {
		key, icon string
		click     func()
	}{
		{"inbox", "inbox", func() { openPanel(f.srv, f, "#notices") }},
		{"panel", "panel", func() { openPanel(f.srv, f, "") }},
		{"screen", "screen", func() { f.setScreen(!screenOn()) }},
		{"hide", "minus", f.hide},
	} {
		left := c.w - 168 + float64(i)*40
		b := box{left, 7, 34, 34}
		c.control(b, action.key, action.icon, action.key == "screen" && screenOn(), action.click)
		if i == 0 && badge && a.unread > 0 {
			c.fill(box{left + 21, 5, 18, 15}, 7, c.signal)
			c.center(box{left + 21, 5, 18, 15}, 10, 0x181811, fmt.Sprint(min(99, a.unread)), true)
		}
	}
	if s := a.session(c.sid); s != nil {
		c.button(box{12, 51, 60, 28}, "back", L("返回", "Back"), false, func() { c.sid = ""; c.scroll = 0 })
		c.label(82, 65, c.w-148, 14, c.ink, s.Title, true)
		c.button(box{c.w - 62, 51, 50, 28}, "full", L("详情", "All"), false, func() { openPanel(f.srv, f, "#"+s.ID) })
		c.items(s.Items, 90, 14, c.w-28, s)
	} else {
		if len(list) == 0 {
			c.label(18, 84, c.w-36, 14, c.dim, L("还没有任务。工具登记后会在这里显示。", "Tasks appear when an agent checks in."), false)
		}
		first, end := c.rows(len(list), 50, 76)
		for i := first; i < end; i++ {
			s := list[i]
			y := 50 + float64(i-first)*76
			c.row(s, box{10, y, c.w - 20, 72}, func() { c.sid = s.ID; c.scroll = 0 })
			c.control(box{c.w - 52, y + 28, 34, 31}, "detach"+s.ID, "jump", false, func() { detachTask(f, s.ID, y) })
		}
	}
	for _, side := range []string{"left", "right"} {
		if side != f.dockEdge() {
			x := 0.
			if side == "right" {
				x = c.w - 5
			}
			c.bind(box{x, 0, 5, c.h}, side, nil)
			if c.hot == side {
				c.fill(box{x, 5, 4, c.h - 10}, 2, c.accent)
			}
		}
	}
}
func (c *scene) row(s *Session, b box, click func()) {
	key := "row" + s.ID
	bg := c.panel
	if c.hot == key || s.ID == c.sid {
		bg = c.raised
	}
	if bg == c.panel {
		c.frost(b, 18)
	} else {
		c.fill(b, 18, bg)
	}
	c.bind(b, key, click)
	label, tone := c.status(s.Status)
	mid := b.y + b.h*.3
	c.mark(s.Status, b.x+22, mid, 7, tone, bg)
	tagW := max(48., textWidth(label, 12)+20)
	right := b.x + b.w - 14
	if b.w > 430 {
		c.label(right-42, mid, 48, 12, c.dim, age(s.UpdatedAt), false)
		right -= 56
	}
	if b.w > 398 && len(s.Items) > 0 {
		c.center(box{right - 66, mid - 12, 60, 24}, 13, c.dim, fmt.Sprintf("%d / %d", tally(s), len(s.Items)), false)
		right -= 69
	}
	tag := box{right - tagW, mid - 11, tagW, 22}
	c.layer(tag, 11, tone, .12, 0)
	c.center(tag, 12, tone, label, false)
	c.label(b.x+38, mid, tag.x-b.x-46, 15, c.ink, s.Title, true)
	room := b.w - 34
	if c.id == "float" {
		room -= 42
	}
	text := strings.Trim(s.Agent+"  ·  "+currentText(s), " ·")
	c.label(b.x+16, b.y+b.h*.64, room, 13, c.dim, text, false)
	c.progress(box{b.x + 16, b.y + b.h - 10, b.w - 32, 4}, s)
}
func (c *scene) items(items []*Item, y, x, width float64, s *Session) {
	first, end := c.rows(len(items), y, 62)
	for i := first; i < end; i++ {
		it := items[i]
		label, tone := c.status(it.Status)
		key := "item/" + s.ID + "/" + it.ID
		b := box{x, y, width, 58}
		bg := c.panel
		if it.Status == "doing" {
			bg = c.soft
		}
		if c.hot == key {
			bg = c.raised
		}
		if bg == c.panel {
			c.frost(b, 15)
		} else {
			c.fill(b, 15, bg)
		}
		meta := []string{}
		if it.Group != "" {
			meta = append(meta, it.Group)
		}
		if it.Result != "" {
			meta = append(meta, it.Result)
		}
		if it.Note != "" {
			meta = append(meta, it.Note)
		}
		if it.Evidence != "" {
			meta = append(meta, it.Evidence)
		}
		ms := it.SpentMs
		if it.StartedAt > 0 {
			ms += max(int64(0), now()-it.StartedAt)
		}
		if ms > 0 {
			meta = append(meta, (time.Duration(ms) * time.Millisecond).Round(time.Second).String())
		}
		cy := y + 29
		if len(meta) > 0 {
			cy = y + 18
			c.label(x+38, y+40, width-50, 12, c.dim, strings.Join(meta, "   ·   "), false)
		}
		c.mark(it.Status, x+19, cy, 7, tone, bg)
		c.label(x+38, cy, width-123, 14, c.ink, it.Text, true)
		c.label(x+width-74, cy, 68, 12, tone, label, true)
		c.bind(b, key, func() {
			if c.id == "panel" {
				c.popup = "item"
				c.node = it.ID
				c.scroll = 0
			} else {
				openPanel(c.app.f.srv, c.app.f, "#"+s.ID+"/"+it.ID)
			}
		})
		y += 62
	}
}
func (a *desktopApp) preview(sid string) {
	if s := a.session(sid); s != nil {
		f := a.f
		r := f.windowRect()
		wa := f.workArea()
		w, h := f.physical(340, 108)
		x, y := r.Right+8, r.Top
		if x+w > wa.Right {
			x = r.Left - w - 8
		}
		if r.Right-r.Left > w {
			x = wa.Left + (wa.Right-wa.Left-w)/2
			y = r.Bottom + 8
			if y+h > wa.Bottom {
				y = r.Top - h - 8
			}
		}
		y = min(wa.Bottom-h, max(wa.Top, y))
		if v := a.open("card", "Tick", rect{x, y, x + w, y + h}, wsPopup, wsExToolWindow|wsExTopmost|wsExNoActivate); v != nil {
			v.sid = sid
			v.deadline = time.Now().Add(3 * time.Second)
			v.show(false)
		}
	}
}
