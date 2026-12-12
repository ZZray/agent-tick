//go:build windows

package main

import (
	"log"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	pShellNotifyIconGetRect   = shell32.NewProc("Shell_NotifyIconGetRect")
	pFindWindowEx             = user32.NewProc("FindWindowExW")
	pGetWindowThreadProcessID = user32.NewProc("GetWindowThreadProcessId")
)

const (
	trayCallbackMsg = 0x0400 + 1 // fyne systray 的 wmSystrayMessage（WM_USER+1）
	trayIconID      = 100        // fyne systray 的图标 ID
	wmMouseMove     = 0x0200
)

var (
	trayOrig uintptr
	trayHWND uintptr
	hoverAt  time.Time // 最近一次鼠标在图标上移动
	hoverMu  sync.Mutex
)

// trayProc 只建一次（NewCallback 的槽位不释放）
var trayProc = syscall.NewCallback(func(h, msg, wp, lp uintptr) uintptr {
	if msg == trayCallbackMsg && lp == wmMouseMove {
		hoverMu.Lock()
		first := time.Since(hoverAt) > 400*time.Millisecond
		hoverAt = time.Now()
		hoverMu.Unlock()
		if first {
			select {
			case hoverPing <- struct{}{}:
			default:
			}
		}
	}
	r, _, _ := pCallWindowProc.Call(trayOrig, h, msg, wp, lp)
	return r
})

var hoverPing = make(chan struct{}, 1)

// trayHover 找到 systray 的隐藏窗口挂上钩子，然后等“鼠标停到图标上”的信号
func trayHover(srv *Server, f *floatWin) {
	h := findTrayWindow()
	if h == 0 {
		log.Printf("没找到托盘窗口，悬停预览不可用")
		return
	}
	trayHWND = h
	trayOrig, _, _ = pGetWindowLongPtr.Call(h, uintptr(gwlpWndProcU()))
	pSetWindowLongPtr.Call(h, uintptr(gwlpWndProcU()), trayProc)
	for range hoverPing {
		// 停一下再弹（划过去不弹）；勿扰、没有未读时不弹
		time.Sleep(350 * time.Millisecond)
		hoverMu.Lock()
		still := time.Since(hoverAt) < 450*time.Millisecond
		hoverMu.Unlock()
		if !still || f.dnd() || srv.store.UnreadNotices() == 0 {
			continue
		}
		at := iconRect()
		f.dispatch(func() { f.app.peek(at) })
	}
}

func findTrayWindow() uintptr {
	cls, _ := syscall.UTF16PtrFromString("SystrayClass")
	pid := uint32(os.Getpid())
	var h uintptr
	for i := 0; i < 50; i++ { // systray 的窗口在 onReady 之前就建好了；保险起见等一会儿
		h = 0
		for {
			h, _, _ = pFindWindowEx.Call(0, h, uintptr(unsafe.Pointer(cls)), 0)
			if h == 0 {
				break
			}
			var p uint32
			pGetWindowThreadProcessID.Call(h, uintptr(unsafe.Pointer(&p)))
			if p == pid {
				return h
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return 0
}

// iconRect 托盘图标在屏幕上的位置；拿不到（图标在溢出区收起时）就用光标周围一小块
func iconRect() rect {
	id := struct {
		Size uint32
		Wnd  uintptr
		ID   uint32
		GUID [16]byte
	}{Wnd: trayHWND, ID: trayIconID}
	id.Size = uint32(unsafe.Sizeof(id))
	var r rect
	if hr, _, _ := pShellNotifyIconGetRect.Call(uintptr(unsafe.Pointer(&id)), uintptr(unsafe.Pointer(&r))); hr == 0 && r.Right > r.Left {
		return r
	}
	var c point
	pGetCursorPos.Call(uintptr(unsafe.Pointer(&c)))
	return rect{c.X - 16, c.Y - 16, c.X + 16, c.Y + 16}
}
