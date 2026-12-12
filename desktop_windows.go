//go:build windows

package main

// Windows 桌面端：托盘图标、原生置顶悬浮窗（NSH，无边框、圆角、跟随内容调高度）、系统通知。

import (
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"fyne.io/systray"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const desktopSupported = true

func init() { runtime.LockOSThread() } // 悬浮窗的消息循环必须在创建它的线程上

var (
	user32                 = windows.NewLazySystemDLL("user32.dll")
	dwmapi                 = windows.NewLazySystemDLL("dwmapi.dll")
	pSetWindowLongPtr      = user32.NewProc("SetWindowLongPtrW")
	pGetWindowLongPtr      = user32.NewProc("GetWindowLongPtrW")
	pCallWindowProc        = user32.NewProc("CallWindowProcW")
	pSetWindowPos          = user32.NewProc("SetWindowPos")
	pShowWindow            = user32.NewProc("ShowWindow")
	pIsWindowVisible       = user32.NewProc("IsWindowVisible")
	pGetWindowRect         = user32.NewProc("GetWindowRect")
	pGetClientRect         = user32.NewProc("GetClientRect")
	pReleaseCapture        = user32.NewProc("ReleaseCapture")
	pPostMessage           = user32.NewProc("PostMessageW")
	pSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	pMessageBox            = user32.NewProc("MessageBoxW")
	pSetDpiAwareness       = user32.NewProc("SetProcessDpiAwarenessContext")
	pGetDpiForWindow       = user32.NewProc("GetDpiForWindow")
	pMonitorFromWindow     = user32.NewProc("MonitorFromWindow")
	pGetMonitorInfo        = user32.NewProc("GetMonitorInfoW")
	pDwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")
	pGetCursorPos          = user32.NewProc("GetCursorPos")
	pRegisterHotKey        = user32.NewProc("RegisterHotKey")
)

const (
	gwlStyle, gwlExStyle, gwlpWndProc = -16, -20, -4
	wsPopup, wsClipChildren           = 0x80000000, 0x02000000
	wsExToolWindow, wsExTopmost       = 0x80, 0x8
	swpNoSize, swpNoMove, swpNoZOrder = 0x1, 0x2, 0x4
	swpNoActivate, swpFrameChanged    = 0x10, 0x20
	wmClose, wmNCLButtonDown          = 0x10, 0xA1
	wmHotkey                          = 0x312
	wmExitSizeMove                    = 0x232
	htCaption                         = 2
	swHide, swShowNoActivate, swShow  = 0, 4, 5
)

type rect struct{ Left, Top, Right, Bottom int32 }

type monitorInfo struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
}

// 悬浮窗的偏好，存在数据目录 desktop.json
type deskSettings struct {
	Light            bool
	X, Y             int32
	HasPos           bool
	Pinned           bool
	Hidden           bool
	Compact          bool
	Dock             string    // ""、"left"、"right"、"top"
	NoAutoHide       bool      // 停靠后不自动收起（默认收起）
	NoFullscreenHide bool      // 全屏时不让开（默认让开）
	DndUntil         int64     // 勿扰到这个时间（毫秒）；期间不弹系统通知和气泡
	Panel            panelRect // 完整面板窗口上次的位置和大小
	Pins             []pinRec  // 钉住的任务浮窗：重启后按这里恢复；关掉浮窗 = 取消钉住，记录删掉
	NoAutoUpdate     bool      // 关掉自动更新（默认每天检查一次，有新版就在空闲时更新）
	NoAutoArchive    bool      // 关掉自动归档结束或残留会话组（默认开启，短周期自动归档并支持新进展回调恢复）
	NoTrayFlash      bool      // 仅关闭托盘闪烁，静态进度不受影响
	NoBadge          bool      // 仅关闭悬浮窗与胶囊未读角标，不影响提醒卡
	Sound            string    // 通知提示音：""（默认，不响）、内置 ID，或 "file:名字.wav"（数据目录 sounds 里）
	Theme            string    // 主题色 ID，取 themes 里的一个；"" = 默认柠黄
	Lang             string    // 界面语言："" 跟系统、"zh"、"en"（启动时在 main 里读，见 langPref）
	Strip            bool      // 贴边收起时缩成贯穿屏幕边缘的长条（每个任务一段颜色，悬停出子步骤卡片）；默认关，用小环标签
	Marquee          bool      // 屏幕跑马灯通知：提醒同时在屏幕上方以光带滚动显示（默认关）
	ToastLen         string    // 右下角提醒卡停留多久："short"（一半）、""（标准）、"long"（两倍）
	Width            float64   // 正常悬浮面板的用户偏好宽度（CSS px）；0 沿用默认 340
}

// toastLens 提醒卡停留时长的可选值（按倍数计算，存进设置前按这个校验）
var toastLens = []string{"short", "", "long"}

func (f *floatWin) toastLen() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.set.ToastLen
}

func (f *floatWin) strip() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.set.Strip
}

// colorTheme 主题色：进度条、进度环、未读角标、开关、流光和“进行中”点阵都用它。
// 表示状态的颜色（做完绿、等你橙、出错红）不跟着变
type colorTheme struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Brand string `json:"brand"`
	Hi    string `json:"hi"`
	Lo    string `json:"lo"`
}

var themes = []colorTheme{
	{"lemon", "柠黄", "#F6D454", "#F6D454", "#785900"},
	{"green", "翠绿", "#4CB782", "#6EE0A6", "#2C9C66"},
	{"blue", "湖蓝", "#4EA7FC", "#8CC8FF", "#2F7FD6"},
	{"violet", "紫罗兰", "#8B7CF6", "#B4A9FF", "#6654D9"},
	{"pink", "樱粉", "#F472B6", "#FBA3D0", "#D9468F"},
	{"amber", "琥珀", "#F2B33D", "#FFD27A", "#C98A14"},
	{"cyan", "青碧", "#2DD4BF", "#7DEBDD", "#14A493"},
}

func (f *floatWin) theme() colorTheme {
	f.mu.Lock()
	id := f.set.Theme
	f.mu.Unlock()
	if i := slices.IndexFunc(themes, func(t colorTheme) bool { return t.ID == id }); i >= 0 {
		return themes[i]
	}
	return themes[0]
}

func (f *floatWin) dnd() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return now() < f.set.DndUntil
}

// setDnd 开关勿扰；开启时持续 1 小时，到点自动关掉并通知窗口和托盘
func (f *floatWin) setDnd(on bool) error {
	until := int64(0)
	if on {
		until = now() + int64(time.Hour/time.Millisecond)
	}
	f.mu.Lock()
	f.set.DndUntil = until
	f.mu.Unlock()
	err := f.saveSettings()
	f.pushHostState()
	f.changed()
	if on {
		time.AfterFunc(time.Hour+time.Second, func() {
			if !f.dnd() {
				f.pushHostState()
				f.changed()
			}
		})
	}
	return err
}

func (f *floatWin) pushHostState() { f.dispatch(func() { f.app.refresh() }) }

type floatWin struct {
	srv *Server
	w   interface {
		Dispatch(func())
		Terminate()
	}
	app       *desktopApp
	hwnd      uintptr
	orig      uintptr
	file      string
	mu        sync.Mutex
	set       deskSettings
	cssW      float64 // 当前内容宽高（CSS 像素）
	cssH      float64
	widthDrag *floatWidthDrag // 只在悬浮窗 UI 线程读写，见 float_width_windows.go
	// 临时固定和预留状态下禁止启动新拖宽手势。

	anchorOn bool
	// 清单展开预留高度与生长方向，只在界面线程读写

	resH  int32
	resUp bool
	shown bool

	// 停靠：dock 只在 dockLoop 里读写，别的线程通过 dockReq 投递；tucked 窗口和 fit 也要读，用原子量
	hotkey   string // 注册成功的全局快捷键，空表示没注册上
	onChange func()
	dock     dockRuntime
	dockReq  chan func()
	tucked   atomic.Bool
	// 长条：窗口现在是不是贯穿屏幕边缘的长条形态（无圆角、无边框、透明底）；
	// 从长条展开成面板的最初一小会儿，面板要围着鼠标在长条上的位置长出来，下面三个量记着那一点和有效期
	stripLook        atomic.Bool
	stripAnchorX     atomic.Int32
	stripAnchorY     atomic.Int32
	stripAnchorUntil atomic.Int64 // UnixMilli
	fsHidden         atomic.Bool  // 因全屏让开了

}

// inDock 把一个操作交给 dockLoop 执行；队列满了就丢，下一轮轮询会自己纠正
func (f *floatWin) inDock(fn func()) {
	select {
	case f.dockReq <- fn:
	default:
	}
}

func (f *floatWin) setOnChange(fn func()) {
	f.mu.Lock()
	f.onChange = fn
	f.mu.Unlock()
}

func (f *floatWin) changed() {
	f.mu.Lock()
	fn := f.onChange
	f.mu.Unlock()
	if fn != nil {
		fn()
	}
}

var theFloat *floatWin

func runDesktop(srv *Server, serve func()) {

	pSetDpiAwareness.Call(^uintptr(3)) // per-monitor DPI v2
	dir := filepath.Dir(srv.store.file)
	f := &floatWin{srv: srv, file: filepath.Join(dir, "desktop.json"), set: deskSettings{Pinned: true}, cssW: 340, cssH: 160, dockReq: make(chan func(), 16)}
	if b, err := os.ReadFile(f.file); err == nil {
		_ = json.Unmarshal(b, &f.set)
	}
	srv.store.SetArchiveEnabled(!f.set.NoAutoArchive)
	f.cssW = f.preferredWidth()
	theFloat = f
	srv.showFloat = func() { srv.keepDesktop(); f.dispatch(f.summon) }
	srv.showPanel = func(hash string) { openPanel(srv, f, hash) }
	srv.setScreen = f.setScreen
	srv.theme = func() any { return f.theme() }

	app, err := startDesktop(f)
	if err != nil {
		fatal(err.Error())
		return
	}
	f.app, f.w, f.hwnd = app, app, app.main.hwnd
	f.style()
	srv.mcp.quit = app.Terminate
	// 全局快捷键 Ctrl+Alt+T（必须在拥有窗口的线程上注册）；被别的程序占了就不用，托盘里会写明
	if ok, _, err := pRegisterHotKey.Call(f.hwnd, 1, 0x1|0x2|0x4000, 'T'); ok != 0 { // MOD_ALT|MOD_CONTROL|MOD_NOREPEAT
		f.hotkey = "Ctrl+Alt+T"
	} else {
		log.Printf("全局快捷键 Ctrl+Alt+T 注册失败（可能被占用）：%v", err)
	}
	// Ctrl+Alt+→ / ← 在进行中的任务之间切换（收着时露出那个任务的进度卡）
	for id, vk := range map[uintptr]uintptr{2: 0x27, 3: 0x25} {
		if ok, _, err := pRegisterHotKey.Call(f.hwnd, id, 0x1|0x2|0x4000, vk); ok == 0 {
			log.Printf("切换任务的快捷键注册失败（可能被占用）：%v", err)
		}
	}
	setupNotices(srv, f)
	app.subscribe()
	f.ready()
	restoreTasks(f)
	serve()
	go runTray(srv, f)
	go f.dockLoop()
	app.run()
	f.saveSettings()
}

func (f *floatWin) dispatch(fn func()) { f.w.Dispatch(fn) }

// style 把 主窗口改成：无边框、不进任务栏、圆角、深色、按偏好置顶
func (f *floatWin) style() {
	h := f.hwnd
	pShowWindow.Call(h, swHide)
	pSetWindowLongPtr.Call(h, uintptr(gwlStyleU()), wsPopup|wsClipChildren)
	ex := uintptr(wsExToolWindow)
	if f.app.main.nshProc != 0 {
		ex |= wsExNoRedirection
	}
	pSetWindowLongPtr.Call(h, uintptr(gwlExStyleU()), ex)
	f.app.main.frameSet = false
	f.orig, _, _ = pGetWindowLongPtr.Call(h, uintptr(gwlpWndProcU()))
	pSetWindowLongPtr.Call(h, uintptr(gwlpWndProcU()), syscall.NewCallback(floatProc))
	f.cssW = f.floatWidth()
	x, y := f.defaultPos()
	if f.set.HasPos {
		x, y = f.set.X, f.set.Y
	}
	w, hh := f.physical(f.cssW, f.cssH)
	pSetWindowPos.Call(h, f.zorder(), uintptr(x), uintptr(y), uintptr(w), uintptr(hh), swpNoActivate|swpFrameChanged)
}

// go 的常量是无类型的负数，转成 uintptr 需要先过 int
func gwlStyleU() int   { return gwlStyle }
func gwlExStyleU() int { return gwlExStyle }
func gwlpWndProcU() int {
	return gwlpWndProc
}

func floatProc(hwnd, msg, wp, lp uintptr) uintptr {
	f := theFloat
	switch msg {
	case wmClose: // Alt+F4 只是收起，退出走托盘
		f.hide()
		return 0
	case wmHotkey:
		f.srv.keepDesktop() // 全局快捷键：1 = 叫出或收起；2 / 3 = 切到下一个 / 上一个任务
		switch wp {
		case 2, 3:
			dir := 1
			if wp == 3 {
				dir = -1
			}
			f.app.main.cycle(dir)
			f.summon()
		default:
			f.toggle()
		}
		return 0
	case wmExitSizeMove:
		f.rememberPos()
	}
	r, _, _ := pCallWindowProc.Call(f.orig, hwnd, msg, wp, lp)
	return r
}

func (f *floatWin) zorder() uintptr {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.set.Pinned {
		return ^uintptr(0) // HWND_TOPMOST = -1
	}
	return ^uintptr(1) // HWND_NOTOPMOST = -2
}

func (f *floatWin) scale() float64 {
	dpi, _, _ := pGetDpiForWindow.Call(f.hwnd)
	if dpi == 0 {
		return 1
	}
	return float64(dpi) / 96
}

func (f *floatWin) physical(w, h float64) (int32, int32) {
	s := f.scale()
	return int32(math.Round(w * s)), int32(math.Round(h * s))
}

func (f *floatWin) workArea() rect {
	mon, _, _ := pMonitorFromWindow.Call(f.hwnd, 2) // MONITOR_DEFAULTTONEAREST
	mi := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
	pGetMonitorInfo.Call(mon, uintptr(unsafe.Pointer(&mi)))
	return mi.Work
}

// 默认放在工作区右侧、偏上：右下角是 Windows 通知弹出的位置，会被盖住；
// 放在上半部分，窗口随内容向下长，也避开浏览器右上角的关闭按钮
func (f *floatWin) defaultPos() (int32, int32) {
	wa := f.workArea()
	w, _ := f.physical(f.cssW, f.cssH)
	m := int32(math.Round(16 * f.scale()))
	return wa.Right - w - m, wa.Top + (wa.Bottom-wa.Top)*16/100
}

func (f *floatWin) windowRect() rect {
	var r rect
	pGetWindowRect.Call(f.hwnd, uintptr(unsafe.Pointer(&r)))
	return r
}

func (f *floatWin) rememberPos() {
	r := f.windowRect()
	f.mu.Lock()
	f.set.X, f.set.Y, f.set.HasPos = r.Left, r.Top, true
	f.mu.Unlock()
	f.saveSettings()
}

// pinRec 一个钉住的任务浮窗：会话 ID 和上次摆的位置（Has 为假表示还没摆过，按默认位置放）
type pinRec struct {
	SID  string
	X, Y int32
	Has  bool
}

// pinGet 取这个任务钉住的记录；没钉住返回 false
func (f *floatWin) pinGet(sid string) (pinRec, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.set.Pins {
		if p.SID == sid {
			return p, true
		}
	}
	return pinRec{}, false
}

// pinSet 新增或更新一条钉住记录并存盘
func (f *floatWin) pinSet(p pinRec) {
	f.mu.Lock()
	i := slices.IndexFunc(f.set.Pins, func(x pinRec) bool { return x.SID == p.SID })
	if i >= 0 {
		f.set.Pins[i] = p
	} else {
		f.set.Pins = append(f.set.Pins, p)
	}
	f.mu.Unlock()
	f.saveSettings()
}

// pinDel 取消钉住：删记录并存盘
func (f *floatWin) pinDel(sid string) {
	f.mu.Lock()
	f.set.Pins = slices.DeleteFunc(f.set.Pins, func(x pinRec) bool { return x.SID == sid })
	f.mu.Unlock()
	f.saveSettings()
}

func (f *floatWin) saveSettings() error {
	f.mu.Lock()
	b, _ := json.Marshal(f.set)
	f.mu.Unlock()
	if err := os.WriteFile(f.file, b, 0o644); err != nil {
		log.Printf("悬浮窗设置没存上：%v", err)
		return err
	}
	return nil
}

// fit 按内容调窗口大小。窗口在屏幕下半部分时保持底边不动往上长，否则保持顶边
func (f *floatWin) fit(cssW, cssH float64) error {
	// 下限放到 6：长条只有 6px 粗
	// 上限 720 宽：通知抽屉拉开时是主面板加抽屉的宽度；长条贯穿整条屏幕边缘，上限放到工作区大小
	wa := f.workArea()
	limW, limH := 720.0, 720.0
	if d := f.widthDrag; d != nil {
		wa, cssW = d.work, d.width
	}
	f.mu.Lock()
	edge, compact := f.set.Dock, f.set.Compact
	f.mu.Unlock()
	long := edge != "" && f.tucked.Load() && f.strip()
	if long {
		s := f.scale()
		limW, limH = float64(wa.Right-wa.Left)/s, float64(wa.Bottom-wa.Top)/s
	}
	if f.widthDrag != nil || !compact && !f.tucked.Load() && !f.anchorOn {
		limW = math.Min(limW, math.Max(1, float64(wa.Right-wa.Left)/f.scale()))
	}
	f.cssW, f.cssH = math.Max(6, math.Min(cssW, limW)), math.Max(6, math.Min(cssH, limH))
	old := f.windowRect()
	w, h := f.physical(f.cssW, f.cssH)
	x, y := old.Left, old.Top
	up := (old.Top+old.Bottom)/2 > (wa.Top+wa.Bottom)/2
	if f.resH > 0 {
		up = f.resUp // 动画中途窗口中心越过中线也不换生长方向，免得窗口跳一下
	}
	if up {
		y = old.Bottom - h
	}
	if right := old.Right; (old.Left+old.Right)/2 > (wa.Left+wa.Right)/2 {
		x = right - w // 靠右放时保持右边缘不动
	}
	if d := f.widthDrag; d != nil {
		x, y = d.position(w, h)
	}
	x = max(wa.Left, min(x, wa.Right-w))
	y = max(wa.Top, min(y, wa.Bottom-h))
	// 停靠时尺寸变了也要继续贴着边（收起状态下保持只露窄边）
	if edge != "" {
		// 贴边时：顶边固定（左右停靠）或左边固定（上停靠），从标签原地长出面板，再贴齐那条边
		base := rect{old.Left, old.Top, old.Left + w, old.Top + h}
		if f.widthDrag != nil {
			base = rect{x, y, x + w, y + h}
		}
		// 从长条展开：面板围着鼠标在长条上的那一点长出来（沿边居中），别从长条的一头冒出来
		if f.useStripAnchor(long) {
			ax, ay := f.stripAnchorX.Load(), f.stripAnchorY.Load()
			if edge == "top" || edge == "bottom" {
				base.Left, base.Right = ax-w/2, ax-w/2+w
			} else {
				base.Top, base.Bottom = ay-h/2, ay-h/2+h
			}
		}
		x, y = f.dockPos(edge, base)
	}
	if ok, _, err := pSetWindowPos.Call(f.hwnd, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), swpNoZOrder|swpNoActivate); ok == 0 {
		return fmt.Errorf("调整悬浮窗尺寸失败：%w", err)
	}
	return nil
}

type point struct{ X, Y int32 }

var dragging sync.Mutex

func (f *floatWin) ready() {
	if f.widthDrag != nil {
		if _, err := f.resizeEnd(); err != nil {
			log.Printf("重新加载时结束拖宽失败：%v", err)
		}
	}
	f.pushHostState()
	if f.shown {
		return
	}
	f.shown = true
	f.mu.Lock()
	hidden := f.set.Hidden
	f.mu.Unlock()
	if !hidden {
		f.show(false)
	}
	f.notifyDock()
}

func (f *floatWin) visible() bool {
	v, _, _ := pIsWindowVisible.Call(f.hwnd)
	return v != 0
}

func (f *floatWin) show(activate bool) {
	cmd := uintptr(swShowNoActivate)
	if activate {
		cmd = swShow
	}
	pShowWindow.Call(f.hwnd, cmd)
	pSetWindowPos.Call(f.hwnd, f.zorder(), 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
	if activate {
		pSetForegroundWindow.Call(f.hwnd)
	}
	f.setHidden(false)
	f.app.main.draw()
}

func (f *floatWin) hide() {
	if f.widthDrag != nil {
		if _, err := f.resizeEnd(); err != nil {
			log.Printf("隐藏时结束拖宽失败：%v", err)
		}
	}
	pShowWindow.Call(f.hwnd, swHide)
	f.setHidden(true)

}

func (f *floatWin) setHidden(v bool) {
	f.mu.Lock()
	changed := f.set.Hidden != v
	f.set.Hidden = v
	f.mu.Unlock()
	if changed {
		f.saveSettings()
		f.changed()
	}
}

// toggle 托盘左键：显示时隐藏；隐藏或收在边上时叫出来
func (f *floatWin) toggle() {
	f.dispatch(func() {
		if f.visible() && !f.tucked.Load() {
			f.hide()
		} else {
			f.summon()
		}
	})
}

// summon 从托盘叫回：显示、滑出边缘、播一次出现动画，停留几秒再按自动隐藏规则处理
func (f *floatWin) summon() {
	f.show(true)

	f.inDock(func() { f.peek(false, 3*time.Second) })
}

func (f *floatWin) setPinned(on bool) {
	f.mu.Lock()
	f.set.Pinned = on
	f.mu.Unlock()
	f.saveSettings()
	pSetWindowPos.Call(f.hwnd, f.zorder(), 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoActivate)
	f.pushHostState()
	f.changed()
}

func (f *floatWin) pinned() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.set.Pinned
}

// openExternal 用系统默认程序打开链接（浏览器、codex:// 等）；拒绝本地文件和脚本协议
func openExternal(url string) error {
	if !linkAllowed(url) { // 和存储时同一份白名单，防止页面传来别的协议
		return fmt.Errorf("不支持的链接")
	}
	verb, _ := windows.UTF16PtrFromString("open")
	target, err := windows.UTF16PtrFromString(url)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, verb, target, nil, nil, windows.SW_SHOWNORMAL)
}

// ---------- 托盘 ----------

func runTray(srv *Server, f *floatWin) {
	runtime.LockOSThread()
	systray.Run(func() {
		systray.SetIcon(iconICO(iconState{Progress: 1}))
		systray.SetTooltip("Tick")
		t := &tray{f: f, srv: srv}
		// 系统菜单只在宫格弹窗建不出来时才会出现（后备）；动作和弹窗共用 t.act
		mShow := systray.AddMenuItem(L("收到托盘", "Hide to tray"), "")
		mPin := systray.AddMenuItemCheckbox(L("悬浮窗置顶", "Keep on top"), "", f.pinned())
		mAutoHide := systray.AddMenuItemCheckbox(L("贴边后自动隐藏", "Auto-hide when docked"), L("拖到屏幕左、右、上边缘松手即可贴边", "Drag to the left, right or top edge to dock"), f.autoHide())
		mFS := systray.AddMenuItemCheckbox(L("全屏时让开", "Hide in fullscreen"), L("游戏、视频、演示全屏时自动隐藏", "Hide while games, videos or slides are fullscreen"), f.fullscreenHide())
		mDnd := systray.AddMenuItemCheckbox(L("勿扰 1 小时", "Do not disturb, 1 hour"), L("不弹提醒卡和气泡；悬浮窗里照常记录", "No alerts or bubbles; the window still records everything"), f.dnd())
		mSound := systray.AddMenuItem(L("通知声音", "Notification sound"), "")
		soundOpts := append([]soundOpt{{"", L("无", "None")}}, f.sounds()...)
		soundItems := make([]*systray.MenuItem, len(soundOpts))
		for i, o := range soundOpts {
			soundItems[i] = mSound.AddSubMenuItemCheckbox(o.Name, "", o.ID == f.soundID())
			go func(i int, id string) {
				for range soundItems[i].ClickedCh {
					t.act("sound", true, id)
				}
			}(i, o.ID)
		}
		mSoundDir := mSound.AddSubMenuItem(L("打开声音文件夹…", "Open sound folder…"), L("把自己的 .wav 放进去，重开 Tick 后出现在这里", "Put your own .wav files here; they show up after restarting Tick"))
		systray.AddSeparator()
		mPanel := systray.AddMenuItem(L("打开面板", "Open panel"), L("完整面板：历史、搜索、编辑", "Full panel: history, search, editing"))
		mBrowser := systray.AddMenuItem(L("在浏览器里打开", "Open in browser"), "")
		mMCP := systray.AddMenuItem(L("复制 MCP 地址", "Copy MCP address"), "")
		mAuto := systray.AddMenuItemCheckbox(L("开机启动", "Start with Windows"), "", autostartEnabled())
		mUpdate := systray.AddMenuItem(L("检查更新（当前 ", "Check for updates (current ")+version+L("）", ")"), "")
		mAutoUp := systray.AddMenuItemCheckbox(L("自动更新", "Auto-update"), L("每 12 小时检查一次，空闲时重启到新版本", "Checks every 12 hours and restarts into the new version when idle"), !f.set.NoAutoUpdate)
		mAutoArchive := systray.AddMenuItemCheckbox(L("自动归档结束/残留任务", "Auto-archive ended/inactive groups"), L("整组结束 3 分钟，或父任务结束且整组 15 分钟无活动；等待、受阻和待续保留，新进度自动回调恢复", "After 3 minutes for ended groups, or 15 quiet minutes after the parent ended; waiting, blocked and paused are kept, and new progress recalls automatically"), !f.set.NoAutoArchive)
		mTrayFlash := systray.AddMenuItemCheckbox(L("托盘闪烁", "Tray flashing"), "", !f.set.NoTrayFlash)
		mBadge := systray.AddMenuItemCheckbox(L("未读角标", "Unread badges"), "", !f.set.NoBadge)
		t.up = &updater{f: f, srv: srv, menu: mUpdate}
		srv.restart = func(force bool) { t.up.setPending(L("新版本", "new version")); t.up.restartWhenIdle(force) }
		go t.up.loop()
		systray.AddSeparator()
		mQuit := systray.AddMenuItem(L("退出 Tick", "Quit Tick"), "")
		key := ""
		if f.hotkey != "" {
			key = "\t" + f.hotkey // 菜单里右对齐显示快捷键
		}
		check := func(m *systray.MenuItem, on bool) {
			if on {
				m.Check()
			} else {
				m.Uncheck()
			}
		}
		t.refresh = func() {
			st := t.state()
			if st.Visible {
				mShow.SetTitle(L("收到托盘", "Hide to tray") + key)
			} else {
				mShow.SetTitle(L("显示悬浮窗", "Show window") + key)
			}
			check(mDnd, st.Dnd)
			check(mPin, st.Pinned)
			check(mAutoHide, st.AutoHide)
			check(mFS, st.FsHide)
			check(mAuto, st.Autostart)
			check(mAutoUp, st.AutoUpdate)
			check(mAutoArchive, st.AutoArchive)
			check(mTrayFlash, st.TrayFlash)
			check(mBadge, st.NotificationBadge)
			for i, o := range soundOpts {
				check(soundItems[i], o.ID == st.Sound)
			}
		}
		f.setOnChange(t.refresh)
		t.refresh()
		f.dispatch(func() { f.app.tray = t; f.app.refresh() })
		settings := desktopSettingsHandler(t.settings)
		srv.settings.Store(&settings)
		systray.SetOnTapped(func() { // 左键开关悬浮窗；点了就是看过了：通知全部算已读，托盘停闪，未读预览收起
			srv.keepDesktop()
			f.dispatch(func() { f.app.closeView("peek") })
			if srv.store.UnreadNotices() > 0 {
				_, _ = srv.store.ReadNotices(ReadInput{All: true})
			}
			f.toggle()
		})
		systray.SetOnSecondaryTapped(func() {
			if t.fallback.Load() {
				systray.SetOnSecondaryTapped(nil)
				return
			}
			srv.keepDesktop()
			var at point
			pGetCursorPos.Call(uintptr(unsafe.Pointer(&at)))
			f.dispatch(func() { f.app.popup(at) })
		})
		go func() {
			for {
				select {
				case <-mShow.ClickedCh:
					t.act("float", true, "")
				case <-mPin.ClickedCh:
					t.act("pin", !mPin.Checked(), "")
				case <-mAutoHide.ClickedCh:
					t.act("autohide", !mAutoHide.Checked(), "")
				case <-mDnd.ClickedCh:
					t.act("dnd", !f.dnd(), "")
				case <-mFS.ClickedCh:
					t.act("fs", !mFS.Checked(), "")
				case <-mSoundDir.ClickedCh:
					t.act("sounddir", true, "")
				case <-mPanel.ClickedCh:
					t.act("panel", true, "")
				case <-mBrowser.ClickedCh:
					t.act("browser", true, "")
				case <-mMCP.ClickedCh:
					t.act("mcp", true, "")
				case <-mUpdate.ClickedCh:
					t.act("update", true, "")
				case <-mAutoUp.ClickedCh:
					t.act("autoupdate", !mAutoUp.Checked(), "")
				case <-mAutoArchive.ClickedCh:
					t.act("autoarchive", !mAutoArchive.Checked(), "")
				case <-mTrayFlash.ClickedCh:
					t.act("trayflash", !mTrayFlash.Checked(), "")
				case <-mBadge.ClickedCh:
					t.act("notificationbadge", !mBadge.Checked(), "")
				case <-mAuto.ClickedCh:
					t.act("autostart", !mAuto.Checked(), "")
				case <-mQuit.ClickedCh:
					t.act("quit", true, "")
					return
				}
			}
		}()
		go trayStatus(srv, f)
		go trayHover(srv, f)
	}, nil)
}

// trayFlash 让托盘图标闪 n 下（亮帧和平常帧交替）；n = 0 表示马上停
var trayFlash = make(chan int, 4)

// trayCounts 进行中 / 等你的会话数，以及它们清单的完成数 / 总条数
func trayCounts(srv *Server) (running, waiting, done, total int) {
	for _, s := range srv.store.Sessions(false) {
		switch s.Status {
		case "waiting":
			waiting++
		case "running":
			running++
		default:
			continue
		}
		total += len(s.Items)
		done += tally(s)
	}
	return
}

// traySummary 托盘提示和未读预览里的一行摘要，比如“8 进行中 · 1 等你 · 清单 158/192”
func traySummary(running, waiting, done, total int) string {
	if running+waiting == 0 {
		return L("没有进行中的会话", "nothing running")
	}
	s := fmt.Sprintf(L("%d 进行中", "%d running"), running)
	if waiting > 0 {
		s += fmt.Sprintf(L(" · %d 等你", " · %d waiting"), waiting)
	}
	if total > 0 {
		s += fmt.Sprintf(L(" · 清单 %d/%d", " · %d/%d done"), done, total)
	}
	return s
}

// trayStatus 跟着数据变化更新托盘提示和图标，并负责闪动。
// 图标上的环是活的：弧长 = 进行中会话的总完成比例（按 1/24 取整，免得每勾一项都重画），有人在等你时变橙
func trayStatus(srv *Server, f *floatWin) {
	ch, unsubscribe := srv.store.Subscribe()
	defer func() { unsubscribe() }()
	// 有没读的通知就一直闪（像微信），读完 / 清空 / 开了勿扰就停；勿扰到点了也要重新判断
	dndCheck := time.NewTicker(30 * time.Second)
	defer dndCheck.Stop()
	nag := false
	cache := map[iconState][]byte{}
	base := iconState{Progress: 1}
	shown := iconState{Progress: -1}
	set := func(k iconState) {
		if k == shown {
			return
		}
		b, ok := cache[k]
		if !ok {
			b = iconICO(k)
			cache[k] = b
		}
		systray.SetIcon(b)
		shown = k
	}
	flash := iconState{Progress: 1, Tone: toneFlash}
	lastTip := ""
	var blink *time.Ticker
	var tickC <-chan time.Time
	left := 0
	stop := func() {
		if blink != nil {
			blink.Stop()
			blink, tickC = nil, nil
		}
		left = 0
		set(base)
	}
	update := func() {
		f.mu.Lock()
		flashEnabled := !f.set.NoTrayFlash
		f.mu.Unlock()
		running, waiting, done, total := trayCounts(srv)
		tip := "Tick · " + traySummary(running, waiting, done, total)
		// 有未读（且没开勿扰）时鼠标停在图标上会弹自己的未读预览（摘要行写在预览里），
		// 这时再留系统原生提示就是同时出现两个重复的提示框，所以清空
		if srv.store.UnreadNotices() > 0 && !f.dnd() {
			tip = ""
		}
		if tip != lastTip {
			log.Printf("[托盘] 提示文字 → %q", tip)
			systray.SetTooltip(tip)
			lastTip = tip
		}
		base = iconState{Progress: 1}
		if running+waiting > 0 {
			base.Progress = 0
			if total > 0 {
				base.Progress = math.Round(float64(done)/float64(total)*24) / 24
			}
		}
		if waiting > 0 {
			base.Tone = toneOrange
		}
		nag = flashEnabled && srv.store.UnreadNotices() > 0 && !f.dnd()
		if !flashEnabled {
			stop()
		}
		switch {
		case nag && blink == nil:
			blink = time.NewTicker(520 * time.Millisecond)
			tickC = blink.C
			left = 1
			set(flash)
		case !nag && blink != nil && left < 0:
			stop() // 读完了：停在平常的图标上
		case blink == nil:
			set(base)
		}
		if nag {
			left = -1 // 一直闪，直到 nag 变成 false
		}
	}
	update()
	// 一阵推送合成一次刷新：多个 agent 同时勾选时不必每条都遍历所有会话、调系统托盘接口
	var coalesce <-chan time.Time
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				unsubscribe()
				ch, unsubscribe = srv.store.Subscribe()
				update()
				continue
			}
			if coalesce == nil {
				coalesce = time.After(200 * time.Millisecond)
			}
		case <-coalesce:
			coalesce = nil
			update()
		case <-dndCheck.C:
			update()
		case n := <-trayFlash:
			f.mu.Lock()
			flashEnabled := !f.set.NoTrayFlash
			f.mu.Unlock()
			if !flashEnabled {
				stop()
				continue
			}
			if n <= 0 {
				if !nag {
					stop()
				}
				continue
			}
			if left < 0 {
				continue // 已经在一直闪
			}
			left = max(left, n*2) // 正在闪就接着闪，不叠加
			if blink == nil {
				blink = time.NewTicker(420 * time.Millisecond)
				tickC = blink.C
				set(flash)
				left--
			}
		case <-tickC:
			if left < 0 { // 有未读：亮帧和平常帧来回换
				if shown == flash {
					set(base)
				} else {
					set(flash)
				}
				continue
			}
			if left == 0 {
				stop()
				continue
			}
			left--
			if left%2 == 1 {
				set(flash)
			} else {
				set(base)
			}
		}
	}
}

func copyText(s string) {
	cmd := exec.Command("clip")
	cmd.Stdin = strings.NewReader(s)
	hideConsole(cmd)
	if err := cmd.Run(); err != nil {
		log.Printf("复制到剪贴板失败：%v", err)
	}
}

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`

func autostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue("Tick")
	return err == nil
}

func setAutostart(on bool) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !on {
		return k.DeleteValue("Tick")
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue("Tick", `"`+exe+`"`)
}

// ---------- 通知 ----------
// 不用 Windows 系统通知：提醒卡（右下角）、托盘闪动和提示音见 toast_windows.go。
// 这里只管“等你 / 受阻”时把收到托盘的悬浮窗叫出来（不抢焦点）。
// 勿扰期间不叫出来，悬浮窗里照常记下
func setupNotices(srv *Server, f *floatWin) {
	srv.store.SetOnNotice(func(n *Notice) {
		if f.dnd() || f.fsHidden.Load() {
			return
		}
		f.dispatch(func() {
			f.app.notify(n)
			if isWaiting(n.Kind) && !f.visible() && !f.fsHidden.Load() {
				f.show(false)
			}
		})
	})
}

// ---------- 杂项 ----------

// showExisting：第二次启动时，叫已在运行的那个把悬浮窗显示出来
func showExisting(port int) error {
	c := http.Client{Timeout: 2 * time.Second}
	r, err := c.Post(fmt.Sprintf("http://127.0.0.1:%d/api/desktop/show", port), "application/json", strings.NewReader("{}"))
	if err != nil {
		return err
	}
	return r.Body.Close()
}

// attachConsole：tick.exe 是窗口程序，从终端直接运行命令行时没有标准输出。
// 输出被管道接走（agent 调用的情况）就不用管；否则接到父进程的控制台上
func attachConsole() {
	if h, _ := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE); h != 0 && h != windows.InvalidHandle {
		return
	}
	if r, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole").Call(^uintptr(0)); r == 0 {
		return
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
}

func execCommand(name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	hideConsole(cmd)
	return cmd
}

func hideConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}

func fatal(msg string) {
	log.Print(msg)
	t, _ := windows.UTF16PtrFromString(msg)
	c, _ := windows.UTF16PtrFromString("Tick")
	pMessageBox.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), 0x10)
	if isWorker() {
		os.Exit(exitFatal) // 已经告诉用户了，守护进程别再重启弹同一个窗
	}
	os.Exit(1)
}
