//go:build windows

package main

import (
	"slices"
	"time"
	"unsafe"
)

const wsExNoActivate = 0x08000000

func (a *desktopApp) notify(n *Notice) {
	f := a.f
	if f.dnd() || f.fsHidden.Load() {
		return
	}
	go f.playNotice()
	if isWaiting(n.Kind) {
		f.inDock(func() { f.peek(true, 0) })
	}
	wa := f.workArea()
	w, h := f.physical(372, 124)
	x, y := wa.Right-w-16, wa.Bottom-h-16
	v := a.open("toast", "Tick", rect{x, y, x + w, y + h}, wsPopup, wsExToolWindow|wsExTopmost|wsExNoActivate)
	if v != nil {
		v.enqueueNotice(n)
	}
	a.marquee(n)
}

// A burst must not replace the message underneath a mouse press. Waiting
// notices take priority. Only the preview queue is bounded; the inbox remains.
func (v *nativeView) queueNotice(n *Notice) {
	q := v.pendingNotices
	if isWaiting(n.Kind) {
		i := 0
		for i < len(q) && isWaiting(q[i].Kind) {
			i++
		}
		q = slices.Insert(q, i, n)
	} else {
		q = append(q, n)
	}
	if len(q) > 8 {
		i := slices.IndexFunc(q, func(item *Notice) bool { return !isWaiting(item.Kind) })
		q = slices.Delete(q, max(i, 0), max(i, 0)+1)
	}
	v.pendingNotices = q
}

func (v *nativeView) enqueueNotice(n *Notice) {
	if v.notice == nil {
		v.presentNotice(n)
		return
	}
	if isWaiting(n.Kind) && !isWaiting(v.notice.Kind) && v.pressed == "" {
		v.queueNotice(v.notice)
		v.presentNotice(n)
		return
	}
	v.queueNotice(n)
}

func (v *nativeView) nextNotice() bool {
	if len(v.pendingNotices) == 0 || v.app.f.dnd() || v.app.f.fsHidden.Load() || (v.id == "marquee" && !v.app.f.marqueeOn()) {
		return false
	}
	n := v.pendingNotices[0]
	v.pendingNotices = slices.Delete(v.pendingNotices, 0, 1)
	v.presentNotice(n)
	return true
}

func (v *nativeView) presentNotice(n *Notice) {
	v.notice = n
	v.movingSince = time.Now()
	stay := 6 * time.Second
	if v.id == "marquee" {
		_, distance := v.marqueeLine()
		stay = max(7*time.Second, time.Duration(distance/marqueeSpeed*float64(time.Second))+3*time.Second)
	} else {
		if isWaiting(n.Kind) {
			stay *= 2
		}
		switch v.app.f.toastLen() {
		case "short":
			stay /= 2
		case "long":
			stay *= 2
		}
	}
	v.deadline = v.movingSince.Add(stay)
	v.show(false)
}

func (a *desktopApp) peek(at rect) {
	if a.views["menu"] != nil || a.unread == 0 {
		return
	}
	pt := point{at.Right, at.Top}
	r := menuBounds(352, min(4, float64(a.unread))*66+48, a.f.scale(), pt, monitorWork(pt))
	v := a.open("peek", "Tick", r, wsPopup, wsExToolWindow|wsExTopmost|wsExNoActivate)
	if v != nil {
		v.deadline = time.Now().Add(4 * time.Second)
		v.show(false)
	}
}

func (c *scene) notification() {
	a := c.app
	switch c.id {
	case "card":
		if s := a.session(c.sid); s != nil {
			c.row(s, box{8, 10, c.w - 16, c.h - 20}, func() { openPanel(a.f.srv, a.f, "#"+s.ID); a.closeView("card") })
		}
	case "peek":
		c.symbol("inbox", 24, 22, c.accent)
		c.label(44, 22, c.w-60, 14, c.ink, L("未读消息", "Unread"), true)
		c.fill(box{16, 43, c.w - 32, 1}, 0, c.rule)
		y := 44.
		for _, n := range a.notices {
			if n.Read {
				continue
			}
			if y > c.h-58 {
				break
			}
			c.label(16, y+12, c.w-32, 14, c.ink, n.Title, true)
			c.label(16, y+36, c.w-32, 13, c.dim, n.Text, false)
			c.bind(box{0, y, c.w, 60}, n.ID, func() { a.readNotice(n); a.closeView("peek") })
			y += 66
		}
	case "toast", "marquee":
		n := c.notice
		if n == nil {
			return
		}
		_, tone := c.status(n.Kind)
		switch n.Kind {
		case "success":
			tone = c.green
		case "warning":
			tone = c.amber
		case "info":
			tone = c.accent
		}
		c.bind(box{0, 0, c.w, c.h}, "open-"+n.ID, func() { a.readNotice(n); a.closeView(c.id) })
		if c.id == "marquee" {
			c.fill(box{0, 0, 4, c.h}, 0, tone)
			c.scrollMarquee(tone)
			return
		}
		c.mark(n.Kind, 25, 23, 8, tone, c.bg)
		meta := n.Agent
		if meta == "" {
			meta = "Tick"
		}
		if task := a.session(n.SessionID); task != nil {
			meta += "   ·   " + task.Title
		}
		c.label(44, 23, c.w-100, 13, c.dim, meta, true)
		title, body := n.Title, n.Text
		if title == "" {
			title, body = body, ""
		}
		c.label(17, 54, c.w-52, 17, c.ink, title, true)
		c.symbol("jump", c.w-27, 54, c.dim)
		lines := wrap(body, (c.w-38)/14)
		for i, l := range lines {
			if i >= 2 {
				break
			}
			if i == 1 && len(lines) > 2 {
				l = elide(l+"…", (c.w-38)/14)
			}
			c.label(17, 82+float64(i)*21, c.w-38, 14, c.dim, l, false)
		}
		c.control(box{c.w - 43, 6, 34, 32}, "close-"+n.ID, "close", false, func() { a.closeView(c.id) })
	}
}
func (a *desktopApp) readNotice(n *Notice) {
	_, err := a.f.srv.store.ReadNotices(ReadInput{IDs: []string{n.ID}})
	a.main.check(err)
	dest := "#notices"
	if n.SessionID != "" {
		dest = "#" + n.SessionID
	}
	openPanel(a.f.srv, a.f, dest)
}
func (v *nativeView) underCursor() bool {
	var p point
	var r rect
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
	pGetWindowRect.Call(v.hwnd, uintptr(unsafe.Pointer(&r)))
	return p.X >= r.Left && p.X < r.Right && p.Y >= r.Top && p.Y < r.Bottom
}
