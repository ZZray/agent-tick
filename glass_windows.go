//go:build windows

package main

import (
	"golang.org/x/sys/windows"
	"os"
	"unsafe"
)

const wsExNoRedirection = 0x00200000

var pDwmExtendFrame = dwmapi.NewProc("DwmExtendFrameIntoClientArea")

func glassAvailable() bool {
	return os.Getenv("TICK_NO_GLASS") != "1" && windows.RtlGetVersion().BuildNumber >= 22621
}

// Use DWM for desktop blur. The compositor owns the pixels below Tick.
// A failed backdrop request leaves the same UI on an opaque canvas.
func (v *nativeView) setMaterial(light bool) {
	if v.frameSet && v.frameLight == light {
		return
	}
	v.frameSet, v.frameLight = true, light
	dark := int32(1)
	border := uint32(0x00403837)
	if light {
		dark = 0
		border = 0x00dadbd9
	}
	pDwmSetWindowAttribute.Call(v.hwnd, 20, uintptr(unsafe.Pointer(&dark)), 4)
	if v.id != "screen" {
		pDwmSetWindowAttribute.Call(v.hwnd, 34, uintptr(unsafe.Pointer(&border)), 4)
	}
	if v.nshProc == 0 {
		return
	}
	// NSH creates a bare transparent AppView with non-client rendering
	// disabled. DWM accepts attribute 38 even when no material is visible.
	policy := int32(2) // DWMNCRP_ENABLED
	nc, _, _ := pDwmSetWindowAttribute.Call(v.hwnd, 2, uintptr(unsafe.Pointer(&policy)), 4)
	margins := [4]int32{-1, -1, -1, -1}
	hr, _, _ := pDwmExtendFrame.Call(v.hwnd, uintptr(unsafe.Pointer(&margins)))
	kind := int32(3) // DWMSBT_TRANSIENTWINDOW
	backdrop, _, _ := pDwmSetWindowAttribute.Call(v.hwnd, 38, uintptr(unsafe.Pointer(&kind)), 4)
	v.glass = int32(nc) >= 0 && int32(hr) >= 0 && int32(backdrop) >= 0
}
