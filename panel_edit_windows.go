//go:build windows

package main

import (
	"golang.org/x/sys/windows"
	"strings"
	"unsafe"
)

// The system EDIT control handles IME composition, selection, clipboard and
// undo for a single field. The NSH panel remains mounted under the editor.
type fieldEditor struct {
	hwnd  uintptr
	title string
	apply func(string) error
}

func (v *nativeView) editField(title, value string, apply func(string) error) {
	if v.editor != nil {
		return
	}
	wide, err := windows.UTF16PtrFromString(strings.ReplaceAll(value, "\x00", "�"))
	if err != nil {
		v.check(err)
		return
	}
	cls := windows.StringToUTF16Ptr("EDIT")
	const style = 0x40000000 | 0x10000000 | 0x00800000 | 0x0080 // child, visible, border, auto-hscroll
	h, _, err := createHost.Call(0, uintptr(unsafe.Pointer(cls)), uintptr(unsafe.Pointer(wide)), style, 0, 0, 1, 1, v.hwnd, 0, 0, 0)
	if h == 0 {
		v.check(err)
		return
	}
	v.editor = &fieldEditor{h, title, apply}
	font, _, _ := windows.NewLazySystemDLL("gdi32.dll").NewProc("GetStockObject").Call(17) // DEFAULT_GUI_FONT
	pSendMessage.Call(h, 0x30, font, 1)
	pSendMessage.Call(h, 0xb1, 0, ^uintptr(0))
	v.errText = ""
	v.draw()
	user32.NewProc("SetFocus").Call(h)
}

func (v *nativeView) finishEdit(save bool) {
	e := v.editor
	if e == nil {
		return
	}
	if save {
		length, _, _ := user32.NewProc("GetWindowTextLengthW").Call(e.hwnd)
		text := make([]uint16, length+1)
		user32.NewProc("GetWindowTextW").Call(e.hwnd, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)))
		if err := e.apply(windows.UTF16ToString(text)); err != nil {
			v.check(err)
			return
		}
	}
	v.editor = nil
	v.errText = ""
	destroyHost.Call(e.hwnd)
	user32.NewProc("SetFocus").Call(v.hwnd)
}

func (c *scene) fieldDialog() {
	e := c.editor
	clear(c.hits)
	c.hits = c.hits[:0]
	width := min(540., c.w-20)
	x, y := (c.w-width)/2, max(4, (c.h-182)/2)
	c.fill(box{x, y, width, 158}, 12, c.rule)
	c.fill(box{x + 1, y + 1, width - 2, 156}, 11, c.panel)
	c.label(x+18, y+25, width-36, 15, c.ink, e.title, true)
	c.button(box{x + width - 190, y + 108, 80, 32}, "cancel", L("取消", "Cancel"), false, func() { c.finishEdit(false) })
	c.button(box{x + width - 100, y + 108, 80, 32}, "save", L("保存", "Save"), true, func() { c.finishEdit(true) })
	scaled := func(d float64) uintptr { return uintptr(max(1, d*c.scale)) }
	pSetWindowPos.Call(e.hwnd, 0, scaled(x+18), scaled(y+52), scaled(width-36), scaled(34), swpNoActivate)
}
