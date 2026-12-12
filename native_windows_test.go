//go:build windows

package main

import (
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Opt-in Windows integration. No production port, autostart, tray, updater,
// installed data or browser profile. Only capture this test's own HWND.
func TestNativeSurface(t *testing.T) {
	// PrintWindow reads the redirection bitmap. Composed windows do not
	// have one and are covered by TestNativeGlass separately.
	t.Setenv("TICK_NO_GLASS", "1")
	dir := os.Getenv("TICK_NATIVE_SHOTS")
	if dir == "" {
		t.Skip("set TICK_NATIVE_SHOTS to an isolated output directory")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	pSetDpiAwareness.Call(^uintptr(3))
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Flush()
	title, agent := "导出报告与校验", "codex"
	var items []json.RawMessage
	if err = json.Unmarshal([]byte(`[{"text":"准备数据","stateId":"a","status":"done"},{"text":"检查文件内容","stateId":"b","status":"doing"},{"text":"修复格式","stateId":"c"},{"text":"发布报告","stateId":"d"}]`), &items); err != nil {
		t.Fatal(err)
	}
	graph := json.RawMessage(`{"initial":"a","current":"b","states":[{"id":"a","label":"准备数据","kind":"initial"},{"id":"b","label":"核对内容","kind":"active"},{"id":"c","label":"调整格式","kind":"active"},{"id":"d","label":"报告已导出","kind":"terminal"}],"transitions":[{"from":"a","to":"b","event":"ready"},{"from":"b","to":"c","event":"revise"},{"from":"b","to":"d","event":"publish"},{"from":"c","to":"b","event":"retry"}]}`)
	task, _, err := store.Start(StartInput{Agent: &agent, Title: &title, Items: items, StateMachine: graph})
	if err != nil {
		t.Fatal(err)
	}
	title = "工作区 · 备份索引"
	if _, _, err = store.Start(StartInput{Agent: &agent, Title: &title, Items: []json.RawMessage{json.RawMessage(`"备份索引"`), json.RawMessage(`"对比条目"`)}}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: store, mcp: newMCPSessions()}
	f := &floatWin{cssW: 340, cssH: 160, srv: srv, file: filepath.Join(t.TempDir(), "desktop.json"), dockReq: make(chan func(), 16)}
	theFloat = f
	defer func() { theFloat = nil }()
	nativeMemory(t, "before mount")
	a, err := startDesktop(f)
	if err != nil {
		t.Fatal(err)
	}
	f.app, f.w, f.hwnd = a, a, a.main.hwnd
	f.style()
	a.tray = &tray{f: f, srv: srv, up: &updater{f: f, srv: srv}}
	a.subscribe()
	// SW_SHOWNOACTIVATE, off the visible desktop. PrintWindow asks just this
	// window for its rendered client area, never the user's desktop.
	open := func(id string, w, h int32) *nativeView {
		v := a.open(id, "Tick test", rect{-6000, -3600, -6000 + w, -3600 + h}, wsPopup, wsExToolWindow)
		if v == nil {
			t.Fatalf("open %s", id)
		}
		v.sid = task.ID
		v.follow = id == "screen"
		v.show(false)
		return v
	}
	v := open("screen", 1280, 720)
	if v.child == 0 || len(v.hits) < 6 {
		t.Fatal("native screen did not mount")
	}
	go func() {
		defer a.Terminate()
		run := func(fn func()) {
			done := make(chan struct{})
			a.Dispatch(func() { defer close(done); fn() })
			<-done
		}
		shot := func(v *nativeView, name string) {
			// A cold Direct2D surface can still be blank on the first
			// PrintWindow. Wait for paint without blocking the message loop.
			until := time.Now().Add(7 * time.Second)
			for {
				time.Sleep(380 * time.Millisecond)
				var captureErr error
				run(func() { captureErr = captureWindow(v.hwnd, filepath.Join(dir, name+".png")) })
				if captureErr == nil {
					return
				}
				if !strings.Contains(captureErr.Error(), "insufficient detail") || time.Now().After(until) {
					t.Error(name, captureErr)
					return
				}
				t.Logf("%s awaiting first painted frame", name)
			}
		}
		shot(v, "screen")
		nativeMemory(t, "float + 1280x720 screen")
		if _, e := store.Transition(task.ID, "revise", "", ""); e != nil {
			t.Error(e)
		}
		time.Sleep(200 * time.Millisecond)
		run(func() {
			if a.session(task.ID).StateMachine.Current != "c" || currentText(a.session(task.ID)) != "调整格式" {
				t.Error("event did not reach native view")
			}
			v.input(winMessage{msg: 0x100, wp: 'T'})
			if v.popup != "tasks" {
				t.Error("keyboard navigation")
			}
			v.input(winMessage{msg: 0x100, wp: 27})
			if v.popup != "" {
				t.Error("Escape did not dismiss tasks")
			}
			v.input(winMessage{msg: 0x100, wp: 0xdd})
			if v.sid == task.ID || v.popup != "" || v.follow {
				t.Error("] must switch tasks without opening a panel")
			}
			v.input(winMessage{msg: 0x100, wp: 0xdb})
			if v.sid != task.ID {
				t.Error("[ must cycle back")
			}
			v.node = "c"
			v.draw()
		})
		shot(v, "history")
		run(func() { v.node = ""; f.mu.Lock(); f.set.Light = true; f.mu.Unlock(); v.draw() })
		shot(v, "light")
		if _, err := store.ArchiveTree(task.ID, true); err != nil {
			t.Error(err)
		}
		if _, err := store.Transition(task.ID, "retry", "", ""); err != nil {
			t.Error(err)
		}
		time.Sleep(300 * time.Millisecond)
		run(func() {
			if v.sid != task.ID || v.node != "" || v.popup != "" || !v.follow || v.focusUntil.IsZero() {
				t.Error("recall retained previous detail or lost focus")
			}
		})
		run(func() {
			a.closeView("screen")
			pSetWindowPos.Call(f.hwnd, 0, ^uintptr(5999), ^uintptr(3599), 0, 0, swpNoSize|swpNoActivate)
			a.main.draw()
			pSetWindowPos.Call(f.hwnd, 0, ^uintptr(5999), ^uintptr(3599), 0, 0, swpNoSize|swpNoActivate)
			a.main.show(false)
		})
		shot(a.main, "float")
		nativeMemory(t, "float only")
		run(func() { v = open("panel", 870, 590); v.sid = ""; v.draw() })
		shot(v, "panel")
		run(func() {
			preview := v.pick(v.w-130, 134+181+27+46)
			if preview.key != "preview-item/"+task.ID+"/i2" {
				t.Errorf("checklist click %s", preview.key)
			} else {
				preview.action()
				if v.sid != task.ID || v.node != "i2" || v.popup != "item" {
					t.Error("checklist item mismatch")
				}
				v.draw()
			}
		})
		shot(v, "step")
		run(func() {
			v.switchPage("", task.ID)
			v.draw()
		})
		shot(v, "detail")
		run(func() {
			v.sid = task.ID
			v.draw()
			change := v.pick(v.w-250, 25)
			if change.key != "rename" {
				t.Error("missing rename")
				return
			}
			change.action()
			if v.editor == nil {
				t.Error("editor did not mount")
				return
			}
			title := windows.StringToUTF16Ptr("导出报告 · 已核对")
			user32.NewProc("SetWindowTextW").Call(v.editor.hwnd, uintptr(unsafe.Pointer(title)))
			v.input(winMessage{hwnd: v.editor.hwnd, msg: 0x100, wp: 13})
			current, _ := store.Session(task.ID)
			if v.editor != nil || current.Title != "导出报告 · 已核对" {
				t.Error("native title editing failed")
			}
		})
		run(func() { a.closeView("panel"); v = open("screen", 1024, 630); v.popup = "tasks"; v.draw() })
		shot(v, "tasks")
		run(func() {
			a.closeView("screen")
		})
		for _, id := range []string{"menu", "settings", "card", "task:" + task.ID, "toast", "marquee", "peek"} {
			run(func() {
				w, h := int32(380), int32(416)
				switch id {
				case "toast":
					w, h = 372, 124
				case "marquee":
					w, h = 880, 46
				case "card":
					w, h = 350, 105
				case "peek":
					w, h = 352, 114
					a.notices = []*Notice{{ID: "n_preview", Title: "核对结果", Text: "已经导出两份文件"}}
				case "settings":
					w, h = 326, 622
				case "menu":
					w, h = 312, 412
				}
				v = open(id, w, h)
				if id == "toast" || id == "marquee" {
					v.presentNotice(&Notice{ID: "n_demo", Kind: "waiting", Title: "等待确认", Text: "核对报告后继续", Agent: agent})
				}
			})
			shot(v, strings.Split(id, ":")[0])
			run(func() { a.closeView(id) })
		}
		// Only the test host's presentation snapshot is varied. No production
		// data or global desktop preferences are written.
		savedLang := curLang()
		run(func() {
			f.mu.Lock()
			f.set.Light = false
			f.mu.Unlock()
			sample := *a.session(task.ID)
			sample.Title = strings.Repeat("核对导出报告 · 数据来源、输出格式和目标目录  ", 4)
			sample.Status = "waiting"
			sample.StatusNote = "等待确认最终报告的收件人和交付位置"
			a.sessions = []*Session{&sample}
			v = open("screen", 1920, 1080)
		})
		shot(v, "waiting")
		run(func() {
			a.closeView("screen")
			v = open("panel", 870, 590)
			v.sid = ""
			v.draw()
		})
		shot(v, "dark-panel")
		run(func() {
			a.closeView("panel")
			setLang("en")
			v = open("panel", 344, 440)
			v.sid = ""
			v.draw()
		})
		shot(v, "narrow")
		run(func() {
			a.closeView("panel")
			setLang(savedLang)
			f.mu.Lock()
			f.set.Light = true
			f.mu.Unlock()
			a.sessions = stagedPanelSessions()
			v = open("panel", 960, 666)
			v.sid = ""
			v.draw()
		})
		shot(v, "overview")
		run(func() {
			v.input(winMessage{msg: 0x102, wp: 'Z'})
			v.draw()
		})
		shot(v, "no-results")
		run(func() {
			a.closeView("panel")
			setLang(savedLang)
			a.sessions = nil
			v = open("screen", 1024, 600)
		})
		shot(v, "empty")
		run(func() {
			a.closeView("screen")
			a.reload()
		})
		for i := 0; i < 10; i++ {
			run(func() {
				v = open("screen", 1024, 630)
				h, ch := v.hwnd, v.child
				a.closeView("screen")
				for _, handle := range []uintptr{h, ch} {
					if live, _, _ := user32.NewProc("IsWindow").Call(handle); live != 0 {
						t.Error("HWND survived close")
					}
				}
			})
		}
		time.Sleep(300 * time.Millisecond)
		nativeMemory(t, "after 10 screen open/close cycles")
		run(func() {
			if len(a.views) != 1 || len(a.byHandle) != 1 {
				t.Error("closed surfaces retained")
			}
		})
	}()
	a.run()
	if len(a.views) != 0 || len(a.byHandle) != 0 {
		t.Fatal("native host leak")
	}
}

func captureWindow(h uintptr, path string) error {
	gdi := windows.NewLazySystemDLL("gdi32.dll")
	var r rect
	pGetClientRect.Call(h, uintptr(unsafe.Pointer(&r)))
	w, ht := r.Right, r.Bottom
	if w <= 0 || ht <= 0 {
		return fmt.Errorf("empty client %+v", r)
	}
	dc, _, _ := user32.NewProc("GetDC").Call(h)
	defer user32.NewProc("ReleaseDC").Call(h, dc)
	mem, _, _ := gdi.NewProc("CreateCompatibleDC").Call(dc)
	defer gdi.NewProc("DeleteDC").Call(mem)
	info := [10]int32{40, w, -ht, 32<<16 | 1}
	var bits unsafe.Pointer
	bm, _, err := gdi.NewProc("CreateDIBSection").Call(dc, uintptr(unsafe.Pointer(&info)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if bm == 0 {
		return err
	}
	defer gdi.NewProc("DeleteObject").Call(bm)
	old, _, _ := gdi.NewProc("SelectObject").Call(mem, bm)
	defer gdi.NewProc("SelectObject").Call(mem, old)
	ok, _, err := user32.NewProc("PrintWindow").Call(h, mem, 3)
	if ok == 0 {
		return err
	}
	raw := unsafe.Slice((*byte)(bits), w*ht*4)
	dst := image.NewRGBA(image.Rect(0, 0, int(w), int(ht)))
	contrast := 0
	for i := 0; i < len(raw); i += 4 {
		c := color.RGBA{raw[i+2], raw[i+1], raw[i], 255}
		dst.SetRGBA(i/4%int(w), i/4/int(w), c)
		if raw[i] != raw[0] {
			contrast++
		}
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	if err = png.Encode(file, dst); err != nil {
		return err
	}
	if contrast < 500 {
		return fmt.Errorf("capture has insufficient detail (%d pixels)", contrast)
	}
	return nil
}

func TestNativeLayoutCycle(t *testing.T) {
	m := &StateMachine{Initial: "a", States: []StateNode{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}}, Transitions: []StateEdge{{From: "a", To: "b"}, {From: "a", To: "c"}, {From: "b", To: "d"}, {From: "c", To: "a"}, {From: "c", To: "c"}, {From: "a", To: "b", Event: "repeat"}}}
	g := layoutStates(m)
	if len(g.routes) != 5 || len(g.routes[0].events) != 2 || len(g.lanes) != 2 || len(g.positions) != 4 {
		t.Fatal(g)
	}
	for id, p := range g.positions {
		for other, q := range g.positions {
			if id != other && (box{p.x, p.y, nodeWidth, nodeHeight}).contains(q.x, q.y) {
				t.Fatal("overlap", id, other)
			}
		}
	}
	if !strings.HasSuffix(elide("导出报告与校验", 4), "…") {
		t.Fatal("long label not elided")
	}
}

func TestNativeNoticePriorityAndLimit(t *testing.T) {
	v := &nativeView{notice: &Notice{ID: "first"}, pressed: "open-first", w: 350}
	for i := 0; i < 18; i++ {
		v.queueNotice(&Notice{ID: fmt.Sprint(i)})
	}
	v.enqueueNotice(&Notice{ID: "user", Kind: "waiting"})
	if v.notice.ID != "first" || len(v.pendingNotices) != 8 || v.pendingNotices[0].ID != "user" || v.pendingNotices[7].ID != "17" {
		t.Fatal(v.pendingNotices)
	}
	v.notice.Text = strings.Repeat("实际进度", 15)
	if _, d := v.marqueeLine(); d <= 0 {
		t.Fatal("long marquee does not scroll")
	}
}

func nativeMemory(t *testing.T, stage string) {
	t.Helper()
	// PROCESS_MEMORY_COUNTERS_EX, from the test process only. GC releases
	// dead Go frame buffers before taking comparable snapshots.
	runtime.GC()
	var m struct {
		size, faults                                                                          uint32
		peakWS, ws, peakPaged, paged, peakNonpaged, nonpaged, pageFile, peakPageFile, private uintptr
	}
	m.size = uint32(unsafe.Sizeof(m))
	ok, _, err := windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo").Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&m)), uintptr(m.size))
	if ok == 0 {
		t.Error(err)
		return
	}
	t.Logf("%s: working set %.1f MiB, private %.1f MiB", stage, float64(m.ws)/(1<<20), float64(m.private)/(1<<20))
}

// Exercise the actual bridge, store, 5s sweeper, 30s idle grace and NSH
// message loop. No installation, supervisor, tray, hotkey or production port.
func TestNativeMCPIdleQuit(t *testing.T) {
	if os.Getenv("TICK_TEST_NATIVE_IDLE") != "1" {
		t.Skip("opt-in real-time desktop lifecycle test")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	h := newHarness(t, t.TempDir())
	f := &floatWin{srv: h.srv, file: filepath.Join(h.dir, "desktop.json"), cssW: 340, cssH: 160, dockReq: make(chan func(), 16)}
	theFloat = f
	defer func() { theFloat = nil }()
	a, err := startDesktop(f)
	if err != nil {
		t.Fatal(err)
	}
	f.app, f.w, f.hwnd = a, a, a.main.hwnd
	h.srv.mcp.auto = true
	h.srv.mcp.quit = a.Terminate
	a.subscribe()
	in, out, cmd := startMCPBridge(t, h.srv.port)
	bridgeStartTask(t, in, out)
	tasks := h.srv.store.Sessions(false)
	if len(tasks) != 1 || tasks[0].Status != "running" {
		t.Fatal("missing active task")
	}
	go h.srv.watchMCP()
	begin := time.Now()
	if err := in.Close(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	task, err := h.srv.store.Session(tasks[0].ID)
	if err != nil || task.Status != "paused" || !task.Archived || task.Items[0].StartedAt != 0 {
		t.Fatalf("not paused on EOF: %v %v", task, err)
	}
	t.Logf("bridge returned, task paused and archived after %v", time.Since(begin))
	timeout := time.AfterFunc(46*time.Second, a.Terminate)
	a.run()
	if !timeout.Stop() || time.Since(begin) < mcpIdleGrace {
		t.Fatal("idle shutdown failed or was premature")
	}
	if len(a.views) != 0 || len(a.byHandle) != 0 {
		t.Fatal("surfaces survived shutdown")
	}
	t.Logf("native loop returned after %v", time.Since(begin))
}

// Mixed-status visual fixture. These records never enter a running store.
func stagedPanelSessions() []*Session {
	makeTask := func(i int, title, agent, status, note string, n, done int) *Session {
		s := &Session{ID: fmt.Sprintf("sample%d", i), Title: title, Agent: agent, Status: status, StatusNote: note, UpdatedAt: now() - int64(i)*97000}
		if status == "planning" {
			s.Goal = note
		}
		if status == "done" {
			s.Summary = note
		}
		for j := 0; j < n; j++ {
			state := "todo"
			if j < done {
				state = "done"
			} else if j == done && status == "running" {
				state = "doing"
			}
			s.Items = append(s.Items, &Item{ID: fmt.Sprint("i", j+1), Text: note, Status: state})
		}
		return s
	}
	w := makeTask(1, "整理项目周报", "Codex", "waiting", "请确认这周的报告是否包含试运行数据", 5, 3)
	for i, title := range []string{"收集项目进度", "核对交付记录", "生成周报草稿", "确认数据范围", "导出最终版本"} {
		w.Items[i].Text = title
	}
	return []*Session{
		w,
		makeTask(2, "工作区备份", "Codex", "running", "核对文件校验值", 6, 2),
		makeTask(3, "整理会议记录", "Kiro", "running", "提取待办事项与负责人", 4, 1),
		makeTask(4, "更新开发指南", "Codex", "planning", "梳理目录结构", 3, 0),
		makeTask(5, "校验归档文件", "Kiro", "done", "已完成全部校验", 5, 5)}
}
