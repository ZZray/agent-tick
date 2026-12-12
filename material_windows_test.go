//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"golang.org/x/sys/windows"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
	"unsafe"
)

func TestNativeMapFitAndManualCamera(t *testing.T) {
	m := &StateMachine{Initial: "a", Current: "b", States: []StateNode{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}},
		Transitions: []StateEdge{{From: "a", To: "b"}, {From: "b", To: "c"}, {From: "b", To: "d"}, {From: "c", To: "b"}}}
	s := &Session{ID: "test", Status: "running", StateMachine: m}
	a := &desktopApp{sessions: []*Session{s}}
	for _, width := range []float64{1024, 1280, 1920} {
		v := &nativeView{app: a, id: "screen", sid: s.ID, w: width, h: width * .5625, follow: true, zoom: 1}
		draw := func() { v.hits = nil; c := scene{nativeView: v, palette: night}; c.screen() }
		draw()
		g := layoutStates(m)
		if math.Abs(2*v.panX+v.zoom*g.width-v.w) > 1 || v.panX < 1 {
			t.Fatalf("map not centred %+v", v)
		}
		pos := g.positions["b"]
		target := v.pick(v.panX+(pos.x+nodeWidth/2)*v.zoom, v.panY+(pos.y+nodeHeight/2)*v.zoom)
		if target.key != "test/b" {
			t.Fatalf("missing node %q", target.key)
		}
		v.zoomAt(400, 230, 1.35)
		v.panX += 35
		before := mapCamera{v.panX, v.panY, v.zoom}
		target.action()
		draw()
		if v.pick(width-80, 110).key != "dialog" {
			t.Fatal("inspector lacks input boundary")
		}
		v.pick(8, 180).action()
		draw()
		if before != (mapCamera{v.panX, v.panY, v.zoom}) || v.node != "" {
			t.Fatal("lost manual viewport")
		}
		v.panY = 136 - pos.y*v.zoom
		draw()
		x := v.panX + (pos.x+nodeWidth/2)*v.zoom
		if v.pick(x, 144).key == "test/b" || v.pick(x, 155).key != "test/b" {
			t.Error("graph hit region escaped its clip")
		}
		v.popup = "tasks"
		draw()
		if v.pick(width/2, 32).key != "waiting" {
			t.Error("top bar blocked by popup")
		}
	}
}

func TestNativeThemeAndList(t *testing.T) {
	for _, light := range []bool{false, true} {
		for _, theme := range themes {
			p := nativePalette(light, theme)
			if p.signal == p.ink || p.accent == p.bg || p.signal == p.bg {
				t.Fatal(theme)
			}
		}
	}
	v := &nativeView{w: 900, h: 600, scroll: 99}
	c := scene{nativeView: v, palette: day}
	first, end := c.rowsIn(9, box{12, 10, 300, 220}, 70)
	if first != 6 || end != 9 || v.limit != 6 {
		t.Fatal(first, end)
	}
	c.rowsIn(1, box{12, 10, 300, 220}, 70)
	if v.scroll != 0 || v.limit != 0 {
		t.Fatal("stale scroll offset")
	}
}

// This opt-in compositor check shows two small non-activating test HWNDs.
// PrintWindow does not include DWM backdrop pixels. Read only known
// sample points through our own foreground HWND, never save desktop pixels.
func TestNativeGlass(t *testing.T) {
	if os.Getenv("TICK_TEST_GLASS") != "1" || !glassAvailable() {
		t.Skip("requires an interactive Win11 desktop with acrylic")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pSetDpiAwareness.Call(^uintptr(3))
	st, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Flush()
	f := &floatWin{cssW: 340, cssH: 160, srv: &Server{store: st, mcp: newMCPSessions()}, file: filepath.Join(t.TempDir(), "desktop.json"), dockReq: make(chan func(), 16)}
	theFloat = f
	defer func() { theFloat = nil }()
	a, err := startDesktop(f)
	if err != nil {
		t.Fatal(err)
	}
	f.app, f.w, f.hwnd = a, a, a.main.hwnd
	f.style()
	if a.main.nshProc == 0 {
		a.destroy(a.main)
		t.Fatal("no composed root")
	}
	// Solid calibration backdrop, under the toast. Neither window takes focus.
	work := f.workArea()
	x, y := work.Right-490, work.Bottom-258
	bg := a.open("screen", "Tick test pattern", rect{x, y, x + 462, y + 222}, wsPopup, wsExToolWindow|wsExTopmost|wsExNoActivate)
	if bg == nil {
		a.destroy(a.main)
		t.Fatal("background")
	}
	bg.show(false)
	fg := a.open("toast", "Tick blur test", rect{x + 46, y + 49, x + 416, y + 173}, wsPopup, wsExToolWindow|wsExTopmost|wsExNoActivate)
	if fg == nil {
		a.destroy(bg)
		a.destroy(a.main)
		t.Fatal("acrylic mount")
	}
	fg.presentNotice(&Notice{ID: "glass", Kind: "waiting", Title: "核对报告", Text: "等待确认", Agent: "Tick"})
	fg.show(false)
	go func() {
		defer a.Terminate()
		run := func(fn func()) {
			ready := make(chan struct{})
			a.Dispatch(func() { defer close(ready); fn() })
			<-ready
		}
		windowsPixel := windows.NewLazySystemDLL("gdi32.dll").NewProc("GetPixel")
		var baseline [2][2]int
		var values [2][5]int
		for phase := 0; phase < 2; phase++ {
			run(func() {
				c := scene{nativeView: bg, palette: night}
				colors := [2]uint32{0x102240, 0xffeaa0}
				c.fill(box{0, 0, bg.w, bg.h}, 0, colors[phase])
				c.fill(box{bg.w / 2, 0, bg.w / 2, bg.h}, 0, colors[1-phase])
				data, e := json.Marshal(c.ops)
				if e != nil {
					t.Error(e)
					return
				}
				ok, _, _ := a.frame.Call(bg.child, uintptr(unsafe.Pointer(&data[0])), uintptr(len(data)))
				if ok == 0 {
					t.Error("pattern rejected")
				}
				ex, _, _ := pGetWindowLongPtr.Call(fg.hwnd, uintptr(gwlExStyleU()))
				if ex&wsExTopmost == 0 {
					t.Error("notice did not stay on top")
				}
			})
			time.Sleep(780 * time.Millisecond)
			run(func() {
				packed := uintptr(uint16(x+48)) | uintptr(uint16(y+97))<<16
				if hit, _, _ := pSendMessage.Call(fg.hwnd, 0x84, 0, packed); hit != 1 {
					t.Errorf("edge hit %d", hit)
				}
				if !fg.glass || fg.hwnd != fg.child {
					t.Error("backdrop unavailable")
					return
				}
				var attr int32
				hr, _, _ := dwmapi.NewProc("DwmGetWindowAttribute").Call(fg.hwnd, 38, uintptr(unsafe.Pointer(&attr)), 4)
				if int32(hr) < 0 || attr != 3 {
					t.Errorf("unexpected DWM backdrop %d", attr)
				}
				dc, _, _ := user32.NewProc("GetDC").Call(0)
				defer user32.NewProc("ReleaseDC").Call(0, dc)
				for i, dx := range []int32{-44, 44} {
					pt := point{x + 231 + dx, y + 18}
					h, _, _ := user32.NewProc("WindowFromPoint").Call(*(*uintptr)(unsafe.Pointer(&pt)))
					if h != bg.hwnd && h != bg.child {
						t.Error("background covered")
						return
					}
					rgb, _, _ := windowsPixel.Call(dc, uintptr(pt.X), uintptr(pt.Y))
					baseline[phase][i] = int(rgb&255) + int(rgb>>8&255) + int(rgb>>16&255)
				}
				for i, dx := range []int32{-44, -3, 0, 3, 44} {
					pt := point{x + 231 + dx, y + 103}
					h, _, _ := user32.NewProc("WindowFromPoint").Call(*(*uintptr)(unsafe.Pointer(&pt)))
					if h != fg.hwnd {
						t.Error("test sample covered or not interactive")
						return
					}
					rgb, _, _ := windowsPixel.Call(dc, uintptr(pt.X), uintptr(pt.Y))
					if uint32(rgb) == 0xffffffff {
						t.Error("GetPixel failed")
						return
					}
					values[phase][i] = int(rgb&255) + int(rgb>>8&255) + int(rgb>>16&255)
				}
			})
		}
		t.Logf("DWM input %v, backdrop samples (RGB sums) %v", baseline, values)
		if baseline[0][0] > 200 || baseline[0][1] < 580 || baseline[1][0] < 580 || baseline[1][1] > 200 {
			t.Error("background control did not switch")
		}
		diff := [5]int{}
		for i := range diff {
			diff[i] = values[1][i] - values[0][i]
		}
		if diff[0] < 6 || diff[4] > -6 || math.Abs(float64(diff[1]-diff[3])) >= float64(diff[0]-diff[4])*.85 {
			t.Errorf("blur not established, edge response %v", diff)
		}
		run(func() {
			for i := 0; i < 4; i++ {
				h := fg.hwnd
				a.closeView("toast")
				if alive, _, _ := user32.NewProc("IsWindow").Call(h); alive != 0 {
					t.Error("composed window survived close")
				}
				fg = a.open("toast", fmt.Sprintf("test %d", i), rect{-4900, -2700, -4530, -2576}, wsPopup, wsExToolWindow)
				if fg == nil {
					t.Error("remount")
					return
				}
			}
			a.closeView("toast")
			a.closeView("screen")
		})
		run(func() {
			if len(a.views) != 1 {
				t.Error("transients retained")
			}
		})
	}()
	a.run()
	if len(a.views) != 0 {
		t.Error("composed root retained")
	}
}
