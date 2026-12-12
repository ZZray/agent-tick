//go:build windows

package main

import (
	"fmt"
	"fyne.io/systray"
	"log"
	"sync/atomic"
	"unsafe"
)

type tray struct {
	fallback atomic.Bool
	f        *floatWin
	srv      *Server
	up       *updater
	refresh  func() // 同步系统菜单里的勾选状态
}

// trayState 弹窗要显示的一切：开关状态、版本、会话统计
type trayState struct {
	Visible           bool         `json:"visible"`
	Pinned            bool         `json:"pinned"`
	AutoHide          bool         `json:"autoHide"`
	FsHide            bool         `json:"fsHide"`
	Dnd               bool         `json:"dnd"`
	DndUntil          int64        `json:"dndUntil"`
	Autostart         bool         `json:"autostart"`
	AutoUpdate        bool         `json:"autoUpdate"`
	AutoArchive       bool         `json:"autoArchive"`
	TrayFlash         bool         `json:"trayFlash"`
	NotificationBadge bool         `json:"notificationBadge"`
	Sound             string       `json:"sound"`
	Sounds            []soundOpt   `json:"sounds"`
	Theme             colorTheme   `json:"theme"`
	Lang              string       `json:"lang"` // 用户选的语言，"" = 跟系统
	Strip             bool         `json:"strip"`
	Screen            bool         `json:"screen"` // 大屏窗口开着
	ToastLen          string       `json:"toastLen"`
	Marquee           bool         `json:"marquee"`
	Themes            []colorTheme `json:"themes"`
	Version           string       `json:"version"`
	Pending           string       `json:"pending"`
	Hotkey            string       `json:"hotkey"`
	Running           int          `json:"running"`
	Waiting           int          `json:"waiting"`
	Done              int          `json:"done"`
	Total             int          `json:"total"`
	Glass             bool         `json:"glass"`

	Restart       bool   `json:"restart,omitempty"`
	EffectiveLang string `json:"effectiveLang"`
}

func (t *tray) state() trayState {
	f := t.f
	f.mu.Lock()
	st := trayState{Pinned: f.set.Pinned, AutoHide: !f.set.NoAutoHide, FsHide: !f.set.NoFullscreenHide, DndUntil: f.set.DndUntil,
		AutoUpdate: !f.set.NoAutoUpdate, AutoArchive: !f.set.NoAutoArchive, TrayFlash: !f.set.NoTrayFlash, NotificationBadge: !f.set.NoBadge, Sound: f.set.Sound, Lang: f.set.Lang, Strip: f.set.Strip, ToastLen: f.set.ToastLen, Marquee: f.set.Marquee}
	f.mu.Unlock()
	st.Visible = f.visible() && !f.tucked.Load()
	st.Screen = screenOn()
	st.Dnd = f.dnd()
	st.Theme, st.Themes = f.theme(), themes
	st.Autostart = autostartEnabled()
	st.Sounds = f.sounds()
	st.Version, st.Pending, st.Hotkey, st.Glass = version, t.up.pending(), f.hotkey, false
	st.EffectiveLang = curLang()
	st.Running, st.Waiting, st.Done, st.Total = trayCounts(t.srv)
	return st
}

// act 执行一个菜单动作。on 是开关的目标状态，val 是附带的值（比如提示音 ID）
func (t *tray) act(name string, on bool, val string) {
	f, srv := t.f, t.srv
	srv.keepDesktop()
	setFlag := func(p *bool, v bool) {
		f.mu.Lock()
		*p = v
		f.mu.Unlock()
		f.saveSettings()
	}
	switch name {
	case "float":
		f.toggle()
	case "pin":
		f.dispatch(func() { f.setPinned(on) })
	case "autohide":
		setFlag(&f.set.NoAutoHide, !on)
		if !on && f.tucked.Load() {
			f.inDock(func() { f.setTucked(false) })
		}
	case "fs":
		setFlag(&f.set.NoFullscreenHide, !on)
	case "dnd", "autostart", "toastlen", "sound", "lang", "theme", "autoarchive", "trayflash", "notificationbadge", "marquee":
		restart, err := t.applySetting(name, on, val)
		if err != nil {
			log.Printf("设置 %s 失败：%v", name, err)
		} else if restart {
			go t.up.restartWhenIdle(true)
		}
	case "autoupdate":
		setFlag(&f.set.NoAutoUpdate, !on)
	case "strip":
		setFlag(&f.set.Strip, on)
		f.inDock(func() { f.applyStripLook(); f.notifyDock() }) // 已经收着时马上在长条和小环之间换
		f.pushHostState()
	case "screen":
		f.setScreen(on)
	case "update":
		if t.up.pending() != "" {
			go t.up.restartWhenIdle(true)
		} else {
			go t.up.check(true)
		}
	case "panel":
		openPanel(srv, f, "")
	case "browser":
		_ = openExternal(fmt.Sprintf("http://127.0.0.1:%d/", srv.port))
	case "mcp":
		copyText(fmt.Sprintf("http://127.0.0.1:%d/mcp", srv.port))
	case "sounddir":
		f.openSoundDir()
	case "quit":
		f.dispatch(func() {
			f.saveSettings()
			f.w.Terminate()
		})
		systray.Quit()
		return
	}
	if t.refresh != nil {
		t.refresh()
	}
}

// menuBounds keeps the whole popup inside the anchor monitor's work area.
// Oversized content scrolls in the page; the native window never covers the taskbar.
func menuBounds(cw, ch, scale float64, c point, wa rect) rect {
	gap := int32(10*scale + 0.5)
	pw := min(int32(cw*scale+0.5), max(1, wa.Right-wa.Left-2*gap))
	ph := min(int32(ch*scale+0.5), max(1, wa.Bottom-wa.Top-2*gap))
	x := min(max(c.X-pw+gap*3, wa.Left+gap), wa.Right-pw-gap)
	y := c.Y - ph - gap
	if y < wa.Top+gap {
		y = c.Y + gap
	}
	y = min(max(y, wa.Top+gap), wa.Bottom-ph-gap)
	return rect{Left: x, Top: y, Right: x + pw, Bottom: y + ph}
}

// submenuBounds prefers the right side and flips left without moving the parent.
func submenuBounds(cw, ch, scale, rowY float64, parent, work rect) rect {
	gap := int32(8*scale + 0.5)
	margin := int32(10*scale + 0.5)
	pw := min(int32(cw*scale+0.5), max(1, work.Right-work.Left-2*margin))
	ph := min(int32(ch*scale+0.5), max(1, work.Bottom-work.Top-2*margin))
	x := parent.Right + gap
	if x+pw > work.Right-margin {
		x = parent.Left - gap - pw
	}
	x = min(max(x, work.Left+margin), work.Right-pw-margin)
	y := min(max(parent.Top+int32(rowY*scale+0.5), work.Top+margin), work.Bottom-ph-margin)
	return rect{Left: x, Top: y, Right: x + pw, Bottom: y + ph}
}

func (a *desktopApp) popup(at point) {
	if a.tray == nil {
		return
	}
	a.closeView("peek")
	a.closeView("menu")
	r := menuBounds(312, 412, a.f.scale(), at, monitorWork(at))
	v := a.open("menu", "Tick", r, wsPopup, wsExToolWindow|wsExTopmost)
	if v != nil {
		v.show(true)
	} else {
		a.tray.fallback.Store(true)
	}
}
func (a *desktopApp) settingsPopup(parent *nativeView) {
	if a.views["menu"] != parent {
		return
	}
	if a.views["settings"] != nil {
		a.closeView("settings")
		return
	}
	var r rect
	pGetWindowRect.Call(parent.hwnd, uintptr(unsafe.Pointer(&r)))
	b := submenuBounds(326, 622, parent.scale, 70, r, monitorWork(point{r.Left, r.Top}))
	v := a.open("settings", "Tick", b, wsPopup, wsExToolWindow|wsExTopmost)
	if v != nil {
		v.show(true)
	}
}
func (c *scene) menu() {
	a := c.app
	t := a.tray
	if t == nil {
		return
	}
	if c.menuState == nil {
		snapshot := t.state()
		c.menuState = &snapshot
	}
	st := c.menuState
	if c.id == "menu" {
		c.brand(16, 24)
		c.label(109, 24, c.w-120, 12, c.dim, traySummary(st.Running, st.Waiting, st.Done, st.Total), false)
	} else {
		c.symbol("settings", 25, 24, c.dim)
		c.label(48, 24, c.w-64, 16, c.ink, L("显示与通知", "Settings"), true)
	}
	c.fill(box{14, 47, c.w - 28, 1}, 0, c.rule)
	type option struct {
		name, title string
		on          bool
		value       string
	}
	list := []option{
		{"float", map[bool]string{true: L("收起悬浮窗", "Hide window"), false: L("显示悬浮窗", "Show window")}[st.Visible], false, ""},
		{"panel", L("打开面板", "Open panel"), false, ""},
		{"screen", L("大屏模式", "Screen"), st.Screen, ""},
		{"settings", L("显示与通知", "Settings"), a.views["settings"] != nil, ""},
		{"dnd", L("勿扰 1 小时", "Do not disturb 1h"), st.Dnd, ""},
		{"mcp", L("复制 MCP 地址", "Copy MCP address"), false, ""},
		{"browser", L("在浏览器打开", "Open in browser"), false, ""},
		{"update", L("检查更新", "Check for updates") + "   " + st.Version, false, ""},
		{"quit", L("退出 Tick", "Quit Tick"), false, ""},
	}
	if c.id == "settings" {
		f := a.f
		f.mu.Lock()
		light, compact := f.set.Light, f.set.Compact
		f.mu.Unlock()
		list = []option{
			{"light", L("浅色模式", "Light mode"), light, ""},
			{"compact", L("紧凑模式", "Compact mode"), compact, ""},
			{"pin", L("悬浮窗置顶", "Keep on top"), st.Pinned, ""},
			{"autohide", L("贴边后自动隐藏", "Auto-hide when docked"), st.AutoHide, ""},
			{"strip", L("贴边进度条", "Edge strip"), st.Strip, ""},
			{"fs", L("全屏时让开", "Hide in fullscreen"), st.FsHide, ""},
			{"autoarchive", L("自动归档", "Auto archive"), st.AutoArchive, ""},
			{"marquee", L("屏幕跑马灯", "Marquee"), st.Marquee, ""},
			{"trayflash", L("托盘闪烁", "Tray flash"), st.TrayFlash, ""},
			{"notificationbadge", L("未读角标", "Unread badge"), st.NotificationBadge, ""},
			{"autostart", L("开机启动", "Start with Windows"), st.Autostart, ""},
			{"autoupdate", L("自动更新", "Auto update"), st.AutoUpdate, ""},
			{"sounddir", L("打开声音文件夹", "Sound folder"), false, ""},
		}
		for _, o := range append([]soundOpt{{"", L("静音", "Silent")}}, st.Sounds...) {
			list = append(list, option{"sound", L("提示音 · ", "Sound · ") + o.Name, o.ID == st.Sound, o.ID})
		}
		for _, th := range themes {
			list = append(list, option{"theme", L("强调色 · ", "Accent · ") + L(th.Name, th.ID), st.Theme.ID == th.ID, th.ID})
		}
		for i, d := range toastLens {
			list = append(list, option{"toastlen", L("提醒时长 · ", "Duration · ") + []string{L("短", "Short"), L("标准", "Normal"), L("长", "Long")}[i], st.ToastLen == d, d})
		}
		for _, lang := range []string{"", "zh", "en"} {
			list = append(list, option{"lang", map[string]string{"": L("跟随系统", "System language"), "zh": "简体中文", "en": "English"}[lang], lang == st.Lang, lang})
		}
	}
	first, end := c.rows(len(list), 48, 40)
	for i := first; i < end; i++ {
		o := list[i]
		y := 48 + 40*float64(i-first)
		key := o.name + o.value
		b := box{10, y + 2, c.w - 20, 36}
		if c.hot == key {
			c.fill(b, 10, c.raised)
		}
		x := 22.
		tone := c.ink
		toggle := o.name == "screen" || o.name == "dnd"
		if c.id == "menu" {
			if o.name == "quit" {
				tone = c.red
			}
			c.symbol(o.name, 29, y+20, tone)
			x = 54
			if o.name == "settings" {
				c.symbol("next", c.w-33, y+20, c.dim)
			}
			if i == 3 || i == 5 || i == 8 {
				c.fill(box{20, y, c.w - 40, 1}, 0, c.rule)
			}
		} else {
			switch o.name {
			case "lang", "toastlen", "sound", "theme":
				if o.on {
					c.symbol("check", c.w-36, y+20, c.accent)
				}
				if o.name == "theme" {
					for _, t := range themes {
						if t.ID == o.value {
							c.fill(box{x, y + 13, 14, 14}, 7, nativePalette(false, t).signal)
							break
						}
					}
					x += 26
				}
			case "sounddir":
				c.symbol("jump", c.w-36, y+20, c.dim)
			default:
				toggle = true
			}
		}
		if toggle {
			track, knob, offset := c.rule, c.panel, 3.
			if o.on {
				track, knob, offset = c.signal, 0x21211f, 17
			}
			c.fill(box{c.w - 58, y + 11, 34, 18}, 9, track)
			c.fill(box{c.w - 58 + offset, y + 14, 12, 12}, 6, knob)
		}
		c.label(x, y+20, c.w-x-62, 14, tone, o.title, false)
		c.bind(b, key, func() {
			switch o.name {
			case "settings":
				a.settingsPopup(c.nativeView)
				return
			case "light", "compact":
				f := a.f
				f.mu.Lock()
				if o.name == "light" {
					f.set.Light = !o.on
				} else {
					f.set.Compact = !o.on
				}
				f.mu.Unlock()
				c.check(f.saveSettings())
				a.refresh()
			default:
				t.act(o.name, !o.on, o.value)
				c.menuState = nil
				if c.id == "menu" {
					a.closeView("menu")
				}
			}
		})
	}
}
