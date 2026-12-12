//go:build windows

package main

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:generate powershell -NoProfile -File scripts/build-native.ps1
//go:embed native/bin/*
var nativeAssets embed.FS

// Keep the updater's single-exe contract. Never search the working directory
// or PATH for UI code. A different build can be in use during an update.
func loadNSH() (*windows.DLL, error) {
	asset := "native/bin/tick_nsh_" + runtime.GOARCH + ".dll"
	payload, err := nativeAssets.Open(asset)
	if err != nil {
		return nil, fmt.Errorf("缺少 NSH 原生组件，请先运行 scripts/build-native.ps1 再编译 Tick (%w)", err)
	}
	defer payload.Close()
	hash := sha256.New()
	if _, err = io.Copy(hash, payload); err != nil {
		return nil, err
	}
	digest := hash.Sum(nil)
	root, err := os.UserCacheDir()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, "Tick", "native")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, fmt.Sprintf("tick-%x.dll", digest[:16]))
	// Stream the embedded image and cache verification instead of keeping
	// two DLL-sized copies in the Go heap on every desktop launch.
	matches := func() bool {
		file, err := os.Open(path)
		if err != nil {
			return false
		}
		defer file.Close()
		hash.Reset()
		_, err = io.Copy(hash, file)
		return err == nil && bytes.Equal(hash.Sum(nil), digest)
	}
	if !matches() {
		src, e := nativeAssets.Open(asset)
		if e != nil {
			return nil, e
		}
		defer src.Close()
		tmp, e := os.CreateTemp(dir, "*.tmp")
		if e != nil {
			return nil, e
		}
		defer os.Remove(tmp.Name())
		_, e = io.Copy(tmp, src)
		closeErr := tmp.Close()
		if e != nil {
			return nil, e
		}
		if closeErr != nil {
			return nil, closeErr
		}
		if e = os.Rename(tmp.Name(), path); e != nil {
			if !matches() {
				return nil, e
			}
		}
	}
	h, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return nil, err
	}
	return &windows.DLL{Name: path, Handle: h}, nil
}

var (
	createHost       = user32.NewProc("CreateWindowExW")
	destroyHost      = user32.NewProc("DestroyWindow")
	moveChild        = user32.NewProc("MoveWindow")
	dispatchMessage  = user32.NewProc("DispatchMessageW")
	getMessage       = user32.NewProc("GetMessageW")
	translateMessage = user32.NewProc("TranslateMessage")
	postQuit         = user32.NewProc("PostQuitMessage")
	defWindow        = user32.NewProc("DefWindowProcW")
	setCapture       = user32.NewProc("SetCapture")
	getAncestor      = user32.NewProc("GetAncestor")

	hostProc uintptr
)

const wmDispatch = 0x8000 + 421

type desktopApp struct {
	icons                 [2]uintptr
	f                     *floatWin
	main                  *nativeView
	tray                  *tray
	views                 map[string]*nativeView
	byHandle              map[uintptr]*nativeView
	mount, frame, unmount *windows.Proc
	mu                    sync.Mutex
	queue                 []func()
	stopped               chan struct{}
	sessions, archive     []*Session
	notices               []*Notice
	unread                int
}
type nativeView struct {
	editor                           *fieldEditor
	app                              *desktopApp
	id                               string
	hwnd, child                      uintptr
	nshProc                          uintptr
	glass, frameLight, frameSet      bool
	w, h, scale                      float64
	hits                             []hit
	hot, pressed                     string
	drag                             string
	px, py                           float64
	sid, node, popup, query, errText string
	scroll, limit                    int
	zoom, panX, panY                 float64
	follow                           bool
	focusKey                         string
	focusUntil                       time.Time
	notice                           *Notice
	pendingNotices                   []*Notice
	movingSince                      time.Time
	tickScheduled                    bool
	deadline                         time.Time
	drawing                          bool
	menuState                        *trayState
}
type winMessage struct {
	hwnd    uintptr
	msg     uint32
	wp, lp  uintptr
	at      uint32
	pos     point
	private uint32
}

func init() { hostProc = syscall.NewCallback(handleHostMessage) }
func startDesktop(f *floatWin) (*desktopApp, error) {
	dll, err := loadNSH()
	if err != nil {
		return nil, err
	}
	a := &desktopApp{f: f, views: map[string]*nativeView{}, byHandle: map[uintptr]*nativeView{}, stopped: make(chan struct{})}
	for name, slot := range map[string]**windows.Proc{"tick_mount": &a.mount, "tick_frame": &a.frame, "tick_unmount": &a.unmount} {
		if *slot, err = dll.FindProc(name); err != nil {
			return nil, err
		}
	}
	a.main = a.open("float", "Tick", rect{0, 0, 340, 160}, wsPopup, wsExToolWindow)
	if a.main == nil {
		return nil, fmt.Errorf("无法创建 NSH 窗口，请检查 Tick 日志")
	}
	return a, nil
}

func (a *desktopApp) open(id, title string, r rect, style, ex uintptr) *nativeView {
	if v := a.views[id]; v != nil {
		return v
	}
	class := windows.StringToUTF16Ptr("STATIC")
	name, err := windows.UTF16PtrFromString(strings.ReplaceAll(title, "\x00", "�"))
	if err != nil {
		log.Printf("[NSH] title: %v", err)
		return nil
	}
	// Acrylic requires an alpha-bearing DirectComposition surface. NSH's
	// child HWND is always opaque. Make the persistent float the first
	// composed AppView so closing a transient can never quit NSH's loop.
	v := &nativeView{app: a, id: id, zoom: 1}
	if id != "screen" && id != "panel" && ((id == "float" && glassAvailable()) || (a.main != nil && a.main.nshProc != 0)) {
		h, _, _ := a.mount.Call(0)
		if h != 0 {
			v.hwnd, v.child = h, h
			pSetWindowLongPtr.Call(h, uintptr(gwlStyleU()), style)
			pSetWindowLongPtr.Call(h, uintptr(gwlExStyleU()), ex|wsExNoRedirection)
			user32.NewProc("SetWindowTextW").Call(h, uintptr(unsafe.Pointer(name)))
			after, flags := uintptr(0), uintptr(swpNoActivate|swpNoZOrder|swpFrameChanged)
			if ex&wsExTopmost != 0 {
				after = ^uintptr(0)
				flags &^= swpNoZOrder
			}
			pSetWindowPos.Call(h, after, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), flags)
			v.nshProc, _, err = pSetWindowLongPtr.Call(h, uintptr(gwlpWndProcU()), hostProc)
			if v.nshProc == 0 {
				log.Printf("[NSH] cannot attach the window procedure for %s: %v", id, err)
				destroyHost.Call(h)
				a.unmount.Call(h)
				return nil
			}
		}
	}
	if v.hwnd == 0 {
		h, _, err := createHost.Call(ex, uintptr(unsafe.Pointer(class)), uintptr(unsafe.Pointer(name)), style|wsClipChildren, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), 0, 0, 0, 0)
		if h == 0 {
			log.Printf("[NSH] CreateWindow %s: %v", id, err)
			return nil
		}
		pSetWindowLongPtr.Call(h, uintptr(gwlpWndProcU()), hostProc)
		child, _, _ := a.mount.Call(h)
		if child == 0 {
			log.Printf("[NSH] AppView 创建失败 %s", id)
			destroyHost.Call(h)
			return nil
		}

		v.hwnd, v.child = h, child
	}
	h := v.hwnd
	a.views[id], a.byHandle[h] = v, v
	v.resize()
	round := int32(2)
	if id != "screen" {
		pDwmSetWindowAttribute.Call(h, 33, uintptr(unsafe.Pointer(&round)), 4)
	}
	if id == "panel" || id == "screen" {
		for i, size := range []int{16, 32} {
			if a.icons[i] == 0 {
				a.icons[i] = hicon(size)
			}
			pSendMessage.Call(h, wmSetIcon, uintptr(i), a.icons[i])
		}
	}
	return v
}

func (v *nativeView) resize() {
	var r rect
	pGetClientRect.Call(v.hwnd, uintptr(unsafe.Pointer(&r)))
	dpi, _, _ := pGetDpiForWindow.Call(v.hwnd)
	v.scale = math.Max(1, float64(dpi)/96)
	v.w, v.h = float64(r.Right)/v.scale, float64(r.Bottom)/v.scale
	if v.child != v.hwnd {
		moveChild.Call(v.child, 0, 0, uintptr(r.Right), uintptr(r.Bottom), 1)
	}
}
func (v *nativeView) show(active bool) {
	v.draw()
	how := uintptr(swShowNoActivate)
	if active {
		how = swShow
	}
	if iconic, _, _ := pIsIconic.Call(v.hwnd); iconic != 0 {
		how = swRestore
	}
	pShowWindow.Call(v.hwnd, how)
	if active {
		pSetForegroundWindow.Call(v.hwnd)
	}
}

func (a *desktopApp) closeView(id string) {
	v := a.views[id]
	if v == nil {
		return
	}
	if (id == "toast" || id == "marquee") && v.nextNotice() {
		return
	}
	if id == "float" {
		a.f.hide()
		return
	}
	if id == "screen" {
		screenHandle.Store(0)
	}
	if id == "menu" {
		a.closeView("settings")
	}
	if id == "panel" {
		v.rememberBounds()
	}
	if strings.HasPrefix(id, "task:") {
		a.f.pinDel(v.sid)
	}
	a.destroy(v)
	if strings.HasPrefix(id, "task:") {
		a.main.draw()
	}
}
func (a *desktopApp) destroy(v *nativeView) {
	// Restore the NSH procedure before WM_DESTROY/WM_NCDESTROY so it
	// releases the renderer, window reference and presence observers.
	if v.nshProc != 0 {
		pSetWindowLongPtr.Call(v.hwnd, uintptr(gwlpWndProcU()), v.nshProc)
	}
	delete(a.views, v.id)
	delete(a.byHandle, v.hwnd)
	destroyHost.Call(v.hwnd)
	a.unmount.Call(v.child)
}

func handleHostMessage(h, msg, wp, lp uintptr) uintptr {
	if f := theFloat; f != nil && f.app != nil {
		a := f.app
		if v := a.byHandle[h]; v != nil {
			switch msg {
			case 0x84: // WM_NCHITTEST. Go owns the float's resize handles and dock strip.
				if v.nshProc != 0 {
					return 1
				} // HTCLIENT
			case wmClose:
				a.Dispatch(func() {
					if a.views[v.id] == v {
						a.closeView(v.id)
					}
				})
				return 0
			case wmSize:
				if v.nshProc != 0 {
					pCallWindowProc.Call(v.nshProc, h, msg, wp, lp)
				}
				if wp != sizeMinimized {
					v.resize()
					v.draw()
				}
				return 0
			case 0x02E0: // WM_DPICHANGED
				if v.nshProc != 0 {
					break
				}
				if v.id != "screen" {
					var r rect
					n := unsafe.Sizeof(r)
					if windows.ReadProcessMemory(windows.CurrentProcess(), lp, (*byte)(unsafe.Pointer(&r)), n, nil) == nil {
						pSetWindowPos.Call(h, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), swpNoActivate|swpNoZOrder)
					}
				}
				return 0
			case wmExitSizeMove:
				v.rememberBounds()
			case 0x06: // WM_ACTIVATE
				if wp&0xffff == 0 && (v.id == "menu" || v.id == "settings") {
					a.Dispatch(func() {
						front, _, _ := pGetForegroundWindow.Call()
						if other := a.byHandle[front]; other == nil || (other.id != "settings" && other.id != "menu") {
							a.closeView("menu")
						}
					})
				}
			case wmDispatch:
				a.mu.Lock()
				work := a.queue
				a.queue = nil
				a.mu.Unlock()
				for _, fn := range work {
					fn()
				}
				return 0
			case 0x14:
				return 1 // NSH covers the client area
			}
			if v.nshProc != 0 {
				r, _, _ := pCallWindowProc.Call(v.nshProc, h, msg, wp, lp)
				return r
			}
		}
	}
	r, _, _ := defWindow.Call(h, msg, wp, lp)
	return r
}
func (a *desktopApp) Dispatch(fn func()) {
	a.mu.Lock()
	select {
	case <-a.stopped:
		a.mu.Unlock()
		return
	default:
	}
	a.queue = append(a.queue, fn)
	if len(a.queue) == 1 {
		pPostMessage.Call(a.main.hwnd, wmDispatch, 0, 0)
	}
	a.mu.Unlock()
}
func (a *desktopApp) Terminate() { a.Dispatch(func() { postQuit.Call(0) }) }
func (a *desktopApp) run() {
	var m winMessage
	for {
		ok, _, err := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(ok) <= 0 {
			if int32(ok) < 0 {
				log.Printf("[NSH] GetMessage: %v", err)
			}
			break
		}
		if (m.msg >= 0x100 && m.msg <= 0x109) || (m.msg >= 0x200 && m.msg <= 0x20e) {
			h, _, _ := getAncestor.Call(m.hwnd, 2)
			if v := a.byHandle[h]; v != nil && v.input(m) {
				continue
			}
		}
		translateMessage.Call(uintptr(unsafe.Pointer(&m)))
		dispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
	close(a.stopped)
	for _, v := range a.views {
		v.rememberBounds()
		a.destroy(v)
	}
	for _, icon := range a.icons {
		if icon != 0 {
			user32.NewProc("DestroyIcon").Call(icon)
		}
	}
}

// Subscribe before reading. Coalesce bursts, and refresh from the store even
// on a resync marker so a slow window never depends on an unbroken delta list.
func (a *desktopApp) subscribe() {
	ch, stop := a.f.srv.store.Subscribe()
	a.reload()
	go func() {
		defer func() { stop() }()
		var pending <-chan time.Time
		var recall string
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-a.stopped:
				return
			case frame, ok := <-ch:
				if !ok {
					stop()
					ch, stop = a.f.srv.store.Subscribe()
				}
				if frame.Event == "recall" {
					var recalled struct{ Session Session }
					if json.Unmarshal(frame.Data, &recalled) == nil && recalled.Session.ID != "" {
						recall = recalled.Session.ID
					}
				}
				if pending == nil {
					pending = time.After(45 * time.Millisecond)
				}
			case <-pending:
				pending = nil
				id := recall
				recall = ""
				a.Dispatch(func() { a.reloadAndFocus(id) })
			case now := <-tick.C:
				a.Dispatch(func() { a.tick(now) })
			}
		}
	}()
}
func (a *desktopApp) reload() { a.reloadAndFocus("") }
func (a *desktopApp) reloadAndFocus(id string) {
	st := a.f.srv.store
	a.archive = nil
	a.sessions = st.Sessions(false)
	a.notices = st.Notices()
	a.unread = st.UnreadNotices()
	if v := a.views["screen"]; v != nil {
		if id != "" && a.session(id) != nil {
			v.switchPage("", id)
			v.focusKey = ""
			v.follow = true
			v.focusUntil = time.Now().Add(4 * time.Second)
		} else if v.node != "" {
			s := a.session(v.sid)
			valid := false
			if s != nil {
				_, valid = stateNodeByID(s.StateMachine, v.node)
			}
			if !valid {
				v.node = ""
				v.scroll = 0
			}
		}
	}
	a.refresh()
}
func (a *desktopApp) refresh() {
	for _, v := range a.views {
		v.menuState = nil
		if strings.HasPrefix(v.id, "task:") && a.session(v.sid) == nil {
			a.closeView(v.id)
			continue
		}
		if visible, _, _ := pIsWindowVisible.Call(v.hwnd); visible != 0 {
			v.draw()
		}
	}
}
func (a *desktopApp) session(id string) *Session {
	for _, s := range a.sessions {
		if s.ID == id {
			return s
		}
	}
	return nil
}
func (a *desktopApp) tick(now time.Time) {
	for _, v := range a.views {
		if !v.deadline.IsZero() && now.After(v.deadline) && !v.underCursor() {
			a.closeView(v.id)
			continue
		}
		if visible, _, _ := pIsWindowVisible.Call(v.hwnd); visible == 0 {
			continue
		}
		if minimized, _, _ := pIsIconic.Call(v.hwnd); minimized != 0 {
			continue
		}
		if v.id == "screen" {
			if now.Second() == 0 || (!v.focusUntil.IsZero() && now.After(v.focusUntil)) {
				v.focusUntil = time.Time{}
				v.draw()
			}
		} else if v.sid != "" {
			if s := a.session(v.sid); s != nil {
				for _, it := range s.Items {
					if it.StartedAt > 0 {
						v.draw()
						break
					}
				}
			}
		}
	}
}
