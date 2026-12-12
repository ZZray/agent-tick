//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"strings"
	"time"
	"unicode"
	"unsafe"
)

// Coordinates are device-independent pixels. A frame contains visible rows
// only. Action closures stay in Go and are never part of the drawing data.
type box struct{ x, y, w, h float64 }

func (b box) contains(x, y float64) bool { return x >= b.x && x < b.x+b.w && y >= b.y && y < b.y+b.h }

type hit struct {
	box
	key    string
	action func()
}
type paintOp struct {
	Alpha  float64     `json:"alpha,omitempty"`
	Kind   string      `json:"kind"`
	Color  uint32      `json:"color"`
	Rect   *[4]float64 `json:"rect,omitempty"`
	Radius float64     `json:"radius"`
	X      float64     `json:"x"`
	Y      float64     `json:"y"`
	Font   string      `json:"font,omitempty"`
	Text   string      `json:"text,omitempty"`
	Path   string      `json:"path,omitempty"`
	Width  float64     `json:"width,omitempty"`
}
type scene struct {
	*nativeView
	palette
	ops []paintOp
}

func (c *scene) fill(b box, r float64, color uint32) {
	if b.w > 0 && b.h > 0 && b.x < c.w && b.y < c.h && b.x+b.w >= 0 && b.y+b.h >= 0 {
		c.ops = append(c.ops, paintOp{Kind: "box", Color: color, Rect: &[4]float64{b.x, b.y, b.w, b.h}, Radius: r})
	}
}
func (c *scene) clipTo(b box) {
	c.ops = append(c.ops, paintOp{Kind: "clip", Rect: &[4]float64{b.x, b.y, b.w, b.h}})
}
func (c *scene) restore() { c.ops = append(c.ops, paintOp{Kind: "restore"}) }
func (c *scene) path(d string, width float64, color uint32) {
	c.ops = append(c.ops, paintOp{Kind: "path", Path: d, Width: width, Color: color})
}

func runeWidth(ch rune) float64 {
	switch {
	case ch > 0xff:
		return 1.03
	case strings.ContainsRune(" .ilIj|()[]-:,", ch):
		return .35
	case unicode.IsUpper(ch) || ch == 'm' || ch == 'w':
		return .77
	default:
		return .58
	}
}
func elide(s string, maxEm float64) string {
	width := 0.0
	end := 0
	for i, ch := range s {
		if width <= maxEm-1 {
			end = i
		}
		width += runeWidth(ch)
		if width > maxEm {
			return s[:end] + "…"
		}
	}
	return s
}
func (c *scene) label(x, y, w, size float64, color uint32, s string, bold bool) {
	if w < size || s == "" || y < -size || y > c.h+size {
		return
	}
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return
	}
	weight := "400"
	if bold {
		weight = "600"
	} else if size >= 20 {
		weight = "300"
	}
	font := fmt.Sprintf("%s %.1fpx Segoe UI", weight, size)
	c.ops = append(c.ops, paintOp{Kind: "text", X: x, Y: y, Color: color, Font: font, Text: elide(s, w/size)})
}
func (c *scene) bind(b box, key string, fn func()) { c.hits = append(c.hits, hit{b, key, fn}) }
func (c *scene) button(b box, key, title string, active bool, fn func()) {
	color, tone := c.panel, c.ink
	if c.hot == key {
		color = c.raised
	}
	if active {
		color, tone = c.inkPair()
	}
	if color == c.panel {
		c.frost(b, b.h/2)
	} else {
		c.fill(b, b.h/2, color)
	}
	c.center(b, 13, tone, title, true)
	c.bind(b, key, fn)
}
func (c *scene) status(status string) (string, uint32) {
	switch status {
	case "planning":
		return L("计划中", "Planning"), c.dim
	case "running", "doing", "active":
		if c.bg == day.bg {
			return L("进行中", "Running"), 0x624ab8
		}
		return L("进行中", "Running"), 0xc0b2ff
	case "visited":
		return L("已访问", "Visited"), c.dim
	case "cancelled":
		return L("已取消", "Cancelled"), c.muted
	case "paused":
		return L("待续", "Paused"), c.dim
	case "waiting":
		return L("等你", "Waiting"), c.amber
	case "blocked":
		return L("受阻", "Blocked"), c.red
	case "done", "terminal":
		return L("已完成", "Done"), c.green
	case "failed", "error":
		return L("失败", "Failed"), c.red
	case "skipped":
		return L("跳过", "Skipped"), c.muted
	default:
		return L("待做", "Pending"), c.muted
	}
}
func currentText(s *Session) string {
	if isWaiting(s.Status) || s.Status == "paused" {
		if s.StatusNote != "" {
			return s.StatusNote
		}
	}
	if isEnded(s.Status) && s.Summary != "" {
		return s.Summary
	}
	if m := s.StateMachine; m != nil && m.Source == "explicit" && !isEnded(s.Status) {
		for _, it := range s.Items {
			if it.StateID == m.Current && it.Status == "doing" {
				return it.Text
			}
		}
		if n, ok := stateNodeByID(m, m.Current); ok {
			return n.Label
		}
	}
	for _, it := range s.Items {
		if it.Status == "doing" {
			return it.Text
		}
	}
	if m := s.StateMachine; m != nil {
		for _, n := range m.States {
			if n.ID == m.Current {
				return n.Label
			}
		}
	}
	return s.Goal
}
func age(at int64) string {
	if at <= 0 {
		return ""
	}
	d := max(time.Duration(0), time.Since(time.UnixMilli(at)))
	if d >= 24*time.Hour {
		return time.UnixMilli(at).Format("01/02")
	}
	if d >= time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	if d >= time.Minute {
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return L("刚刚", "now")
}

func (v *nativeView) draw() {
	if v.drawing || v.w < 1 || v.h < 1 || v.app.views[v.id] != v {
		return
	}
	v.drawing = true
	defer func() { v.drawing = false }()
	clear(v.hits)
	v.hits = v.hits[:0]
	a := v.app
	a.f.mu.Lock()
	light := a.f.set.Light
	a.f.mu.Unlock()
	p := nativePalette(light, a.f.theme())
	c := scene{nativeView: v, palette: p}
	v.setMaterial(light)
	c.background()
	switch v.id {
	case "screen":
		c.screen()
	case "float":
		c.floatPanel()
	case "panel":
		c.fullPanel()
	case "menu", "settings":
		c.menu()
	case "peek", "toast", "marquee", "card":
		c.notification()
	default:
		c.task()
	}
	if v.editor != nil {
		c.fieldDialog()
	}
	if v.errText != "" {
		b := box{8, v.h - 44, v.w - 16, 36}
		c.fill(b, 8, c.raised)
		c.label(16, v.h-26, v.w-32, 13, c.red, v.errText, true)
		c.bind(b, "error", func() { v.errText = "" })
	}
	data, err := json.Marshal(c.ops)
	c.ops = nil
	if err != nil {
		log.Printf("[NSH] %s: %v", v.id, err)
		return
	}
	ok, _, _ := a.frame.Call(v.child, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
	if ok == 0 {
		log.Printf("[NSH] frame rejected: %s", v.id)
	}
}
func (v *nativeView) pick(x, y float64) hit {
	for i := len(v.hits) - 1; i >= 0; i-- {
		if v.hits[i].contains(x, y) {
			return v.hits[i]
		}
	}
	return hit{}
}
func (v *nativeView) cycle(dir int) {
	list := v.app.sessions
	if v.id == "screen" {
		list = mapOrder(list)
	}
	if len(list) == 0 {
		return
	}
	i := 0
	for j, s := range list {
		if s.ID == v.sid {
			i = j
			break
		}
	}
	v.sid = list[(i+len(list)+dir)%len(list)].ID
	v.focusKey = ""
	v.popup = ""
	v.node = ""
	v.scroll = 0
}
func (v *nativeView) check(err error) {
	if err != nil {
		v.errText = err.Error()
		log.Printf("[NSH] %s: %v", v.id, err)
	}
}
func (v *nativeView) input(m winMessage) bool {
	a := v.app
	if e := v.editor; e != nil {
		if m.msg == 0x100 && (m.wp == 27 || m.wp == 13) {
			v.finishEdit(m.wp == 13)
			v.draw()
			return true
		}
		if m.hwnd == e.hwnd {
			return false
		}
		if m.msg != 0x200 && m.msg != 0x201 && m.msg != 0x202 {
			return true
		}
	}
	var r rect
	pt := m.pos
	pGetWindowRect.Call(v.child, uintptr(unsafe.Pointer(&r)))
	x, y := float64(pt.X-r.Left)/v.scale, float64(pt.Y-r.Top)/v.scale
	target := v.pick(x, y)
	switch m.msg {
	case 0x100:
		a.f.srv.keepDesktop()
		switch m.wp {
		case 0x1b:
			if v.popup != "" || v.node != "" {
				v.popup = ""
				v.node = ""
				v.scroll = 0
			} else if v.query != "" {
				v.query = ""
				v.scroll = 0
			} else if v.id == "panel" && v.sid != "" {
				v.sid = ""
				v.scroll = 0
			} else {
				a.closeView(v.id)
				return true
			}
		case 0xdb, 0xdd:
			if v.id != "screen" {
				return false
			}
			v.follow = false
			if m.wp == 0xdb {
				v.cycle(-1)
			} else {
				v.cycle(1)
			}
		case 'T':
			if v.id != "screen" {
				return false
			}
			if v.popup == "tasks" {
				v.popup = ""
			} else {
				v.popup = "tasks"
			}
			v.node = ""
			v.scroll = 0
		case 0x25, 0x27:
			if v.id != "screen" && v.id != "float" {
				return false
			}
			v.follow = false
			if m.wp == 0x25 {
				v.cycle(-1)
			} else {
				v.cycle(1)
			}
		case 0x26:
			v.scroll = max(0, v.scroll-1)
		case 0x28:
			v.scroll = min(v.limit, v.scroll+1)
		case '0', 'F':
			if v.id != "screen" {
				return false
			}
			v.follow = true
			v.focusKey = ""
			v.focusUntil = time.Time{}
			v.popup, v.node, v.scroll = "", "", 0
		default:
			return false
		}
	case 0x102:
		if v.id != "panel" || v.sid != "" || v.popup != "" {
			return false
		}
		if m.wp == 8 && v.query != "" {
			runes := []rune(v.query)
			v.query = string(runes[:len(runes)-1])
		} else if m.wp >= 32 && m.wp != 127 {
			v.query += string(rune(m.wp))
		}
		v.scroll = 0
	case 0x20a:
		delta := int(int16(m.wp >> 16))
		if v.id == "screen" && v.popup == "" && v.node == "" {
			v.zoomAt(x, y, math.Pow(1.12, float64(delta)/120))
		} else {
			if delta < 0 {
				v.scroll = min(v.limit, v.scroll+2)
			} else {
				v.scroll = max(0, v.scroll-2)
			}
		}
	case 0x201:
		a.f.srv.keepDesktop()
		v.pressed = target.key
		v.px, v.py = x, y
		setCapture.Call(v.child)
		switch target.key {
		case "move":
			pReleaseCapture.Call()
			pSendMessage.Call(v.hwnd, wmNCLButtonDown, htCaption, 0)
			if v.id == "float" {
				a.f.inDock(a.f.afterDrag)
			}
			v.rememberBounds()
			return true
		case "left", "right":
			if _, err := a.f.resizeStart(target.key); err != nil {
				v.check(err)
			} else {
				v.drag = "width"
			}
		default:
			if v.id == "screen" && v.popup == "" && v.node == "" && y > 110 && y < v.h-58 && (target.key == "" || strings.Contains(target.key, "/")) {
				v.drag = "pan"
			}
		}
		return true
	case 0x200:
		if v.drag != "" && m.wp&1 == 0 {
			v.stopDrag()
		}
		if v.drag == "width" {
			_, err := a.f.resizeStep()
			v.check(err)
		} else if v.drag == "pan" {
			dx, dy := x-v.px, y-v.py
			if math.Abs(dx)+math.Abs(dy) < 3 && v.pressed != "" {
				return true
			}
			v.panX += dx
			v.panY += dy
			v.px, v.py = x, y
			v.follow = false
			v.pressed = ""
		} else {
			if v.hot == target.key {
				return true
			}
			v.hot = target.key
			if v.id == "float" && a.f.tucked.Load() && target.key != "" {
				a.preview(target.key)
			}
		}
	case 0x202:
		pReleaseCapture.Call()
		p := v.pressed
		v.pressed = ""
		v.stopDrag()
		if target.key == p && target.action != nil {
			target.action()
		} else if p == "" && v.editor == nil {
			v.popup = ""
			v.node = ""
			v.scroll = 0
		}
	default:
		return false
	}
	v.draw()
	return true
}
func (v *nativeView) stopDrag() {
	if v.drag == "width" {
		_, e := v.app.f.resizeEnd()
		v.check(e)
	}
	v.drag = ""
}
func (c *scene) rows(count int, start, step float64) (int, int) {
	return c.rowsIn(count, box{0, start, c.w, c.h - start}, step)
}
func (c *scene) rowsIn(count int, area box, step float64) (int, int) {
	capacity := max(1, int(area.h/step))
	c.limit = max(0, count-capacity)
	c.scroll = min(c.limit, max(0, c.scroll))
	if c.limit > 0 {
		h := max(22., area.h*float64(capacity)/float64(count))
		y := area.y + (area.h-h)*float64(c.scroll)/float64(c.limit)
		c.fill(box{area.x + area.w - 5, y, 3, h}, 2, c.muted)
	}
	return c.scroll, min(count, c.scroll+capacity)
}
