//go:build windows

package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Signal is a surface colour. Accent is foreground ink on a neutral surface.
type palette struct{ bg, panel, raised, rule, ink, dim, muted, accent, soft, green, amber, red, signal uint32 }

var night = palette{0x18181b, 0x252528, 0x343438, 0x414147, 0xf1f1ee, 0xc2c2c8, 0xa3a3ad, 0xf6d454, 0x383529, 0x88daa1, 0xffb870, 0xff9597, 0xf6d454}
var day = palette{0xeceeed, 0xfbfbf9, 0xe3e5e4, 0xd4d5d4, 0x1f1f22, 0x55555c, 0x64646c, 0x755600, 0xffefb1, 0x306f32, 0x95480a, 0xaf343d, 0xf6d454}

func blendInk(bg, fg uint32, percent int) uint32 {
	var result uint32
	for shift := 0; shift <= 16; shift += 8 {
		a, b := int(bg>>shift&255), int(fg>>shift&255)
		result |= uint32((a*(100-percent)+b*percent)/100) << shift
	}
	return result
}

func nativePalette(light bool, t colorTheme) palette {
	p := night
	if light {
		p = day
	}
	if t.ID == "lemon" || t.ID == "" {
		return p
	}
	hi, err := strconv.ParseUint(strings.TrimPrefix(t.Hi, "#"), 16, 32)
	if err != nil {
		return p
	}
	p.signal, p.accent = uint32(hi), uint32(hi)
	if light {
		p.accent = blendInk(p.signal, 0, 55)
	}
	p.soft = blendInk(p.panel, p.signal, 15)
	if light {
		p.soft = blendInk(p.panel, p.signal, 35)
	}
	return p
}

func textWidth(s string, size float64) float64 {
	w := 0.
	for _, r := range s {
		w += runeWidth(r) * size
	}
	return w
}
func (c *scene) center(b box, size float64, tone uint32, text string, bold bool) {
	text = elide(text, (b.w-4)/size)
	pad := max(2., (b.w-textWidth(text, size))/2)
	c.label(b.x+pad, b.y+b.h/2, b.w-pad, size, tone, text, bold)
}

// All paths are drawn in a 16px square around the control's centre.
var symbols = map[string]string{
	"close": "m3 3 l10 10 m0 -10 l-10 10",
	"plus":  "m2 8 h12 m-6 -6 v12", "minus": "m2 8 h12",
	"prev": "m10 3 l-5 5 l5 5", "next": "m6 3 l5 5 l-5 5",
	"jump":     "m3 13 l10 -10 m-9 0 h9 v9",
	"panel":    "m1 2 h14 v12 h-14 z m5 0 v12 m3 -8 h4 m-4 4 h4",
	"screen":   "m1 2 h14 v10 h-14 z m7 10 v3 m-4 0 h8",
	"inbox":    "m1 9 l2 -7 h10 l2 7 v5 h-14 z m0 0 h4 l1 2 h4 l1 -2 h4",
	"search":   "m12 7 a5 5 0 1 0 -10 0 a5 5 0 1 0 10 0 m-1 4 l4 4",
	"fit":      "m2 6 v-4 h4 m4 0 h4 v4 m0 4 v4 h-4 m-4 0 h-4 v-4",
	"settings": "m1 4 h4 m3 0 h7 m-14 8 h8 m3 0 h3 m-7 -8 a1.8 1.8 0 1 1 -3.6 0 a1.8 1.8 0 1 1 3.6 0 m4 8 a1.8 1.8 0 1 1 -3.6 0 a1.8 1.8 0 1 1 3.6 0",
	"float":    "m1 3 h14 v10 h-14 z m3 3 h8 m-8 3 h4",
	"dnd":      "m14 10 a6 6 0 0 1 -8 -8 a6.5 6.5 0 1 0 8 8 z",
	"mcp":      "m5 4 h-3 v10 h9 v-3 m-5 -9 h8 v8 h-8 z",
	"browser":  "m15 8 a7 7 0 1 0 -14 0 a7 7 0 1 0 14 0 h-14 m7 -7 q-6 7 0 14 q6 -7 0 -14",
	"update":   "m14 7 a6 6 0 1 0 -1 5 m-3 -5 h4 v-5",
	"quit":     "m5 3 a6.4 6.4 0 1 0 6 0 m-3 -2 v7",
	"check":    "m3 8 l3 3 l7 -7",
}

func (c *scene) symbol(name string, x, y float64, color uint32) {
	if d, ok := symbols[name]; ok {
		c.path(fmt.Sprintf("M%.1f %.1f %s", x-8, y-8, d), 1.55, color)
	}
}
func (c *scene) control(b box, key, name string, active bool, fn func()) {
	tone := c.dim
	if active {
		c.fill(b, b.h/2, c.signal)
		tone = 0x171716
	} else if c.hot == key {
		c.fill(b, b.h/2, c.rule)
		tone = c.ink
	}
	c.symbol(name, b.x+b.w/2, b.y+b.h/2, tone)
	c.bind(b, key, fn)
}
func (c *scene) brand(x, y float64) {
	c.fill(box{x, y - 14, 28, 28}, 10, c.signal)
	c.path(fmt.Sprintf("M%.1f %.1f a8 8 0 1 0 8 8 m-12 0 l3 3 l8 -9", x+14, y-8), 2, 0x171714)
	c.label(x+36, y, 60, 19, c.ink, "Tick", true)
}

func (c *scene) mark(status string, x, y, r float64, tone, bg uint32) {
	c.fill(box{x - r, y - r, 2 * r, 2 * r}, r, tone)
	inner := func(radius float64, col uint32) {
		c.fill(box{x - radius, y - radius, 2 * radius, 2 * radius}, radius, col)
	}
	switch status {
	case "done", "terminal", "success":
		c.path(fmt.Sprintf("M%.1f %.1f l%.1f %.1f l%.1f %.1f", x-r*.54, y, r*.37, r*.37, r*.72, -r*.78), max(1.5, r*.2), bg)
	case "waiting", "paused":
		for _, dx := range []float64{-.33, .13} {
			c.fill(box{x + dx*r, y - .4*r, r * .22, r * .8}, .6, bg)
		}
	case "failed", "blocked", "error", "warning":
		c.fill(box{x - .1*r, y - .6*r, .2 * r, .7 * r}, .5, bg)
		c.fill(box{x - .12*r, y + .28*r, .24 * r, .24 * r}, .8, bg)
	case "doing", "active", "running":
		inner(.76*r, bg)
		inner(.44*r, tone)
	case "skipped", "cancelled":
		c.fill(box{x - .52*r, y - 1, r * 1.04, 2}, 1, bg)
	default:
		inner(.78*r, bg)
	}
}
func tally(s *Session) int {
	done := 0
	for _, it := range s.Items {
		if it.Status == "done" || it.Status == "skipped" {
			done++
		}
	}
	return done
}
func (c *scene) progress(b box, s *Session) {
	n := len(s.Items)
	if n == 0 {
		return
	}
	if n > min(48, int(b.w/9)) {
		c.fill(b, b.h/2, c.rule)
		c.fill(box{b.x, b.y, b.w * float64(tally(s)) / float64(n), b.h}, b.h/2, c.accent)
		return
	}
	gap := min(5., b.h)
	w := (b.w+gap)/float64(n) - gap
	for i, it := range s.Items {
		color := c.rule
		switch it.Status {
		case "done", "skipped":
			color = c.ink
		case "doing":
			color = c.accent
		case "blocked":
			color = c.red
		}
		c.fill(box{b.x + float64(i)*(w+gap), b.y, w, b.h}, b.h/2, color)
	}
}

func (c *scene) ring(x, y, r, frac float64, track, tone uint32) {
	var ticks strings.Builder
	for i := 0; i < 40; i++ {
		angle := float64(i) * math.Pi / 20
		dx, dy := math.Sin(angle), -math.Cos(angle)
		fmt.Fprintf(&ticks, "M%.1f %.1f l%.1f %.1f", x+dx*(r-2), y+dy*(r-2), dx*4, dy*4)
	}
	c.path(ticks.String(), 1.4, blendInk(track, tone, 25))
	part := frac
	if part <= 0 {
		return
	}
	angle := min(.9999, part) * math.Pi * 2
	flag := 0
	if angle > math.Pi {
		flag = 1
	}
	d := fmt.Sprintf("M%.3f %.3f a%.3f %.3f 0 %d 1 %.3f %.3f", x, y-r, r, r, flag, r*math.Sin(angle), r*(1-math.Cos(angle)))
	c.path(d, r*.15, tone)
}

// Frame light is painted by two native radial gradients. Only floating
// surfaces expose the desktop behind them, never the full-screen map.
func (c *scene) background() {
	b := box{0, 0, c.w, c.h}
	alpha := 1.
	if c.glass {
		alpha = .78
	}
	c.layer(b, 0, c.bg, alpha, 0)
	strength := .12
	tint := c.signal
	if c.bg == day.bg {
		strength = .78
		tint = blendInk(0xfffcf3, c.signal, 45)
	}
	if c.id != "panel" && c.id != "screen" {
		strength *= .50
	}
	for _, g := range []struct{ cy, r, opacity float64 }{{c.h, .62, strength}, {0, .37, strength * .48}} {
		c.ops = append(c.ops, paintOp{Kind: "glow", Color: tint, Rect: &[4]float64{0, 0, c.w, c.h}, X: c.w, Y: g.cy, Radius: max(c.w, c.h) * g.r, Alpha: g.opacity})
	}
}
func (c *scene) layer(b box, r float64, color uint32, alpha, width float64) {
	if b.w > 0 && b.h > 0 && alpha > 0 {
		c.ops = append(c.ops, paintOp{Kind: "box", Rect: &[4]float64{b.x, b.y, b.w, b.h}, Color: color, Radius: r, Alpha: alpha, Width: width})
	}
}
func (c *scene) frost(b box, r float64) {
	face, edge := .05, .075
	if c.bg == day.bg {
		face, edge = .62, .78
	}
	c.layer(b, r, 0xffffff, face, 0)
	c.layer(box{b.x + .5, b.y + .5, b.w - 1, b.h - 1}, max(0., r-.5), 0xffffff, edge, 1)
}
func (c *scene) inkPair() (uint32, uint32) {
	if c.bg == day.bg {
		return 0x232326, 0xf3f3f0
	}
	return 0xecebe6, 0x1f1f22
}
func (c *scene) tab(b box, key, text string, selected bool, fn func()) {
	fg := c.dim
	if selected {
		bg, ink := c.inkPair()
		c.fill(b, b.h/2, bg)
		fg = ink
	} else if c.hot == key {
		c.fill(b, b.h/2, c.panel)
		fg = c.ink
	}
	c.center(b, 14, fg, text, selected)
	c.bind(b, key, fn)
}
