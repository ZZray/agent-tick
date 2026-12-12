//go:build windows

package main

import (
	"strings"
	"time"
)

func (f *floatWin) marqueeOn() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.set.Marquee
}
func (a *desktopApp) marquee(n *Notice) {
	if !a.f.marqueeOn() || n.Kind == "item" {
		return
	}
	wa := a.f.workArea()
	w, h := a.f.physical(880, 46)
	w = min(w, wa.Right-wa.Left)
	x, y := wa.Left+(wa.Right-wa.Left-w)/2, wa.Top+16
	v := a.open("marquee", "Tick", rect{x, y, x + w, y + h}, wsPopup, wsExToolWindow|wsExTopmost|wsExNoActivate)
	if v != nil {
		v.enqueueNotice(n)
	}
}

const marqueeSpeed = 82.0

func (v *nativeView) marqueeLine() (string, float64) {
	text := strings.Join(strings.Fields(clip(v.notice.Title+" · "+v.notice.Text, 220)), " ")
	w := 0.
	for _, r := range text {
		w += runeWidth(r) * 15
	}
	return text, max(0, w-v.w+40)
}

func (c *scene) scrollMarquee(tone uint32) {
	v := c.nativeView
	text, distance := v.marqueeLine()
	offset := min(distance, max(0, time.Since(v.movingSince).Seconds()-1)*marqueeSpeed)
	c.clipTo(box{12, 0, c.w - 24, c.h})
	c.label(20-offset, 23, c.w+distance, 15, tone, text, true)
	c.restore()
	if offset >= distance || v.tickScheduled {
		return
	}
	v.tickScheduled = true
	time.AfterFunc(40*time.Millisecond, func() {
		v.app.Dispatch(func() {
			v.tickScheduled = false
			if v.app.views[v.id] == v {
				v.draw()
			}
		})
	})
}
