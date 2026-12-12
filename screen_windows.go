//go:build windows

package main

import (
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"
)

var screenHandle atomic.Uintptr
var (
	pEnumDisplayMonitors = user32.NewProc("EnumDisplayMonitors")
	pGetForegroundWindow = user32.NewProc("GetForegroundWindow")
)

// enumExtra 在 EnumDisplayMonitors 里同步回调：记下第一块非主屏
var enumExtra struct {
	mu    sync.Mutex
	found bool
	rc    rect
}

var enumExtraCB = syscall.NewCallback(func(mon, hdc, rc, lp uintptr) uintptr {
	mi := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
	pGetMonitorInfo.Call(mon, uintptr(unsafe.Pointer(&mi)))
	if mi.Flags&1 == 0 { // MONITORINFOF_PRIMARY
		enumExtra.found, enumExtra.rc = true, mi.Monitor
		return 0 // 找到就停
	}
	return 1
})

// screenRect 大屏铺哪块屏：有扩展屏用扩展屏，否则用悬浮窗现在所在的那块
func screenRect(f *floatWin) (rect, string) {
	enumExtra.mu.Lock()
	enumExtra.found = false
	pEnumDisplayMonitors.Call(0, 0, enumExtraCB, 0)
	found, rc := enumExtra.found, enumExtra.rc
	enumExtra.mu.Unlock()
	if found {
		return rc, "扩展屏"
	}
	mon, _, _ := pMonitorFromWindow.Call(f.hwnd, 2)
	mi := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
	pGetMonitorInfo.Call(mon, uintptr(unsafe.Pointer(&mi)))
	return mi.Monitor, "悬浮窗所在的屏"
}

func screenOn() bool { return screenHandle.Load() != 0 }
func screenForeground() bool {
	h := screenHandle.Load()
	fg, _, _ := pGetForegroundWindow.Call()
	return h != 0 && fg == h
}

// The main window queue serializes rapid open/close/open requests.
func (f *floatWin) setScreen(on bool) {
	f.srv.keepDesktop()
	f.dispatch(func() {
		if !on {
			f.app.closeView("screen")
			return
		}
		if screenOn() {
			return
		}
		rc, _ := screenRect(f)
		if v := f.app.open("screen", "Tick · "+L("大屏", "Screen"), rc, wsPopup, wsExToolWindow); v != nil {
			screenHandle.Store(v.hwnd)
			v.follow = true
			v.show(true)
		}
	})
}
