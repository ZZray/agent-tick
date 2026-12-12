//go:build windows

package main

import (
	"slices"
	"unsafe"
)

var pMonitorFromPoint = user32.NewProc("MonitorFromPoint")

// monitorWork 包含点 pt（或离它最近）的那块显示器的工作区
func monitorWork(pt point) rect {
	mon, _, _ := pMonitorFromPoint.Call(uintptr(uint32(pt.X))|uintptr(uint32(pt.Y))<<32, 2)
	mi := monitorInfo{Size: uint32(unsafe.Sizeof(monitorInfo{}))}
	pGetMonitorInfo.Call(mon, uintptr(unsafe.Pointer(&mi)))
	return mi.Work
}

// restoreTasks 启动后把上次钉住的任务浮窗按记住的位置恢复；会话已经没了的记录删掉
func restoreTasks(f *floatWin) {
	f.mu.Lock()
	pins := slices.Clone(f.set.Pins)
	f.mu.Unlock()
	for _, p := range pins {
		if s, err := f.srv.store.Session(p.SID); err != nil || s.Archived {
			f.pinDel(p.SID)
			continue
		}
		detachTask(f, p.SID, 0)
	}
}

func detachTask(f *floatWin, sid string, cy float64) {
	if f.app.session(sid) == nil {
		return
	}
	id := "task:" + sid
	if v := f.app.views[id]; v != nil {
		v.show(true)
		return
	}
	r := f.windowRect()
	w, h := f.physical(380, 430)
	x, y := r.Right+12, r.Top+int32(cy*f.scale())
	area := f.workArea()
	if x+w > area.Right {
		x = r.Left - w - 12
	}
	if saved, ok := f.pinGet(sid); ok && saved.Has {
		x, y = saved.X, saved.Y
		area = monitorWork(point{x, y})
	}
	x = max(area.Left, min(x, area.Right-w))
	y = max(area.Top, min(y, area.Bottom-h))
	if v := f.app.open(id, "Tick · "+f.app.session(sid).Title, rect{x, y, x + w, y + h}, wsPopup, wsExToolWindow|wsExTopmost); v != nil {
		v.sid = sid
		v.show(false)
		v.rememberBounds()
		f.app.main.draw()
	}
}
func (c *scene) task() {
	s := c.app.session(c.sid)
	if s == nil {
		return
	}
	c.bind(box{0, 0, c.w, 52}, "move", nil)
	c.label(16, 25, c.w-74, 16, c.ink, s.Title, true)
	c.control(box{c.w - 44, 10, 34, 30}, "close", "close", false, func() { c.app.closeView(c.id) })
	c.progress(box{16, 52, c.w - 32, 4}, s)
	c.items(s.Items, 76, 16, c.w-32, s)
}
