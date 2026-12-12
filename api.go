package main

// HTTP 层：REST、SSE、内嵌前端、协议文档。只接受本机访问。

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web/index.html web/state-machine.js AGENT_PROTOCOL.md
var assets embed.FS

const maxBody = 256 << 10

type Server struct {
	store       *Store
	port        int
	desktop     bool // 有托盘和原生悬浮窗时，网页不再自己弹系统通知
	mcp         *mcpSessions
	floatStream string // Per-launch marker for the host's own passive EventSource.
	cbOnce      sync.Once
	callbacks   *CallbackManager
	// showFloat 让桌面端显示悬浮窗（第二次启动 tick.exe 时调用）；没有桌面端时为 nil
	showFloat func()
	// restart 让桌面端在空闲时重启到新版本（tick update 换好文件后调用）；没有桌面端时为 nil
	restart func(force bool)
	// showPanel 打开本地完整面板窗口，hash 定位到会话（"#s_xxx"）
	showPanel func(hash string)
	// setScreen 开 / 关全屏大屏窗口（只做总览，给扩展屏挂着看）；没有桌面端时为 nil
	setScreen func(on bool)
	// theme 返回当前主题色（桌面端设置里存的）；没有桌面端时为 nil，页面用默认色
	theme func() any
	// settings 在托盘准备好后原子发布；nil 表示 headless 或桌面尚未就绪。
	settings atomic.Pointer[desktopSettingsHandler]
}

type desktopSettingsInput struct {
	Name string  `json:"name"`
	On   *bool   `json:"on"`
	Val  *string `json:"val"`
}

// The embedded Session keeps the existing JSON shape; finish intent is local to
// this request, so renaming an already ended session cannot masquerade as finish.
type sessionPatchResult struct {
	*Session
	finished bool
}

type sessionStartResult struct {
	*Session
	Attached bool   `json:"attached"`
	Hint     string `json:"hint,omitempty"`
}

type desktopSettingsHandler func(context.Context, *desktopSettingsInput) (state any, afterReply func(), err error)

func (in desktopSettingsInput) validate() error {
	switch in.Name {
	case "float", "dnd", "autostart", "autoarchive", "trayflash", "notificationbadge", "marquee":
		if in.On == nil || in.Val != nil {
			return bad("%s 需要布尔值 on，不接受 val", in.Name)
		}
	case "sound", "toastlen", "lang", "theme":
		if in.Val == nil || in.On != nil {
			return bad("%s 需要字符串 val，不接受 on", in.Name)
		}
	default:
		return bad("不支持的设置动作：%s", in.Name)
	}
	return nil
}

func (srv *Server) origins() []string {
	return []string{fmt.Sprintf("http://127.0.0.1:%d", srv.port), fmt.Sprintf("http://localhost:%d", srv.port)}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	var ae *apiError
	if errors.As(err, &ae) {
		writeJSON(w, ae.Status, map[string]string{"error": ae.Msg})
		return
	}
	log.Printf("内部错误：%v", err)
	writeJSON(w, 500, map[string]string{"error": "服务内部错误：" + err.Error()})
}

// byUser 请求来自 Tick 自己的界面（用户手动勾选、改清单），不是 agent 报的进度
func byUser(r *http.Request) bool { return r.Header.Get("X-Tick-User") == "1" }

// decode 读取 JSON 对象请求体；空体当作 {}
func decode(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return bad("读请求体失败：%v", err)
	}
	if len(b) > maxBody {
		return &apiError{413, "请求体超过 256KB"}
	}
	b = []byte(strings.TrimPrefix(string(b), "\uFEFF"))
	if len(strings.TrimSpace(string(b))) == 0 {
		b = []byte("{}")
	}
	if !strings.HasPrefix(strings.TrimSpace(string(b)), "{") {
		return bad("请求体必须是 JSON 对象")
	}
	if err := json.Unmarshal(b, v); err != nil {
		return bad("请求体不是合法 JSON：%v", err)
	}
	return nil
}

// guard：Host 必须是本机地址（防 DNS rebinding）；写请求再校验 Origin 和 JSON 类型（防网页跨站提交）
func (srv *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origins := srv.origins()
		if !slices.Contains(origins, "http://"+r.Host) {
			writeJSON(w, 403, map[string]string{"error": "Host 不在允许范围"})
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
			if o := r.Header.Get("Origin"); o != "" && !slices.Contains(origins, o) {
				writeJSON(w, 403, map[string]string{"error": "Origin 不在允许范围"})
				return
			}
			if r.Method != http.MethodDelete && !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
				writeJSON(w, 415, map[string]string{"error": "请求体须为 application/json"})
				return
			}
			// 写请求记一行日志（读请求太多，不记；/mcp 在 serveMCP 里自己记）。GET 不包装，免得挡住 SSE 的 Flush
			if r.URL.Path != "/mcp" {
				rec := &statusRecorder{ResponseWriter: w, code: 200}
				next.ServeHTTP(rec, r)
				from := ""
				if byUser(r) {
					from = "(界面)"
				}
				log.Printf("[api] %s %s → %d 来源=%s%s", r.Method, r.URL.Path, rec.code, r.RemoteAddr, from)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.code = code
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (srv *Server) ensureCallbacks() *CallbackManager {
	srv.cbOnce.Do(func() {
		if srv.callbacks == nil {
			srv.callbacks = newCallbackManager()
		}
		if srv.store != nil {
			srv.store.SetOnCallback(srv.callbacks.Emit)
		}
	})
	return srv.callbacks
}

func (srv *Server) Handler() http.Handler {
	st := srv.store
	cm := srv.ensureCallbacks()
	mux := http.NewServeMux()
	handle := func(pattern string, fn func(r *http.Request) (int, any, error)) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			status, v, err := fn(r)
			if err != nil {
				writeErr(w, err)
				return
			}
			if r.Header.Get("X-Tick-Agent-Request") == "1" && !byUser(r) {
				var s *Session
				finishing := false
				switch result := v.(type) {
				case *Session:
					s = result
				case sessionPatchResult:
					s, finishing = result.Session, result.finished
				case sessionStartResult:
					s = result.Session
				}
				if s != nil {
					if reminder := st.AgentReminder(s.ID, finishing, now()); reminder != "" {
						w.Header().Set("X-Tick-Reminder", url.QueryEscape(reminder))
					}
				}
			}
			writeJSON(w, status, v)
		})
	}

	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		b, _ := assets.ReadFile("web/index.html")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /state-machine.js", func(w http.ResponseWriter, r *http.Request) {
		b, _ := assets.ReadFile("web/state-machine.js")
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /protocol", func(w http.ResponseWriter, r *http.Request) {
		b, _ := assets.ReadFile("AGENT_PROTOCOL.md")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(strings.ReplaceAll(string(b), "{{BASE}}", srv.origins()[0])))
	})
	// 技能全文：agent 可以自己 GET 这一页，按“接入说明”里的路径存成 SKILL.md
	mux.HandleFunc("GET /skill", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(renderSkill(skillExe(), srv.port)))
	})
	mux.HandleFunc("GET /api/stream", srv.stream)
	mux.Handle("/mcp", http.HandlerFunc(srv.serveMCP))

	handle("GET /api/health", func(*http.Request) (int, any, error) {
		exe, _ := os.Executable()
		h := map[string]any{"ok": true, "name": "tick", "version": version, "desktop": srv.desktop, "mcp": srv.origins()[0] + "/mcp", "exe": exe, "diagnostics": st.Diagnostics(cm)}
		if srv.theme != nil {
			h["theme"] = srv.theme()
		}
		return 200, h, nil
	})
	handle("GET /api/diagnostics", func(*http.Request) (int, any, error) {
		return 200, st.Diagnostics(cm), nil
	})
	handle("GET /api/archive/policy", func(*http.Request) (int, any, error) {
		return 200, st.ArchivePolicy(), nil
	})
	handle("PUT /api/archive/policy", func(r *http.Request) (int, any, error) {
		var in ArchivePolicy
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		p, err := st.SetArchivePolicy(in)
		return 200, p, err
	})
	handle("GET /api/callbacks", func(*http.Request) (int, any, error) {
		return 200, cm.List(), nil
	})
	handle("POST /api/callbacks", func(r *http.Request) (int, any, error) {
		var in struct {
			URL    string   `json:"url"`
			Events []string `json:"events"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		sub, err := cm.Register(in.URL, in.Events)
		return 201, sub, err
	})
	handle("DELETE /api/callbacks/{id}", func(r *http.Request) (int, any, error) {
		return 200, map[string]bool{"ok": true}, cm.Delete(r.PathValue("id"))
	})
	// 对话活跃度：很久没报进度的会话，它的对话记录最近有没有写入（见 liveness.go）
	handle("GET /api/activity", func(*http.Request) (int, any, error) {
		return 200, st.Activity(), nil
	})
	handle("GET /api/skills", func(*http.Request) (int, any, error) {
		return 200, map[string]any{"skills": skillStatus(skillExe(), srv.port), "url": srv.origins()[0] + "/skill"}, nil
	})
	// 一键更新：把这一版技能和常驻规则写给本机装了的每个 agent（和 tick install 写的是同一份）
	handle("POST /api/skills", func(*http.Request) (int, any, error) {
		n, err := updateSkills(skillExe(), srv.port)
		return 200, map[string]any{"updated": n, "skills": skillStatus(skillExe(), srv.port)}, err
	})
	handle("GET /api/sessions", func(r *http.Request) (int, any, error) {
		q := r.URL.Query()
		if q.Get("archived") == "1" && q.Get("view") == "screen" {
			return 200, st.screenSnapshot(), nil
		}
		return 200, st.Sessions(q.Get("archived") == "1"), nil
	})
	handle("POST /api/sessions", func(r *http.Request) (int, any, error) {
		var in StartInput
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		s, attached, err := st.Start(in)
		if err != nil {
			return 0, nil, err
		}
		status := 201
		if attached {
			status = 200
		}
		var hint string
		if !attached && s.ParentID == "" {
			hint = unfinishedHint(st.Unfinished(s.Agent, s.ID))
		}
		return status, sessionStartResult{s, attached, hint}, nil
	})
	handle("GET /api/sessions/{id}", func(r *http.Request) (int, any, error) {
		s, err := st.Session(r.PathValue("id"))
		return 200, s, err
	})
	handle("PATCH /api/sessions/{id}", func(r *http.Request) (int, any, error) {
		var in PatchInput
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		s, err := st.Patch(r.PathValue("id"), in)
		return 200, sessionPatchResult{s, in.Status != nil && *in.Status == "done"}, err
	})
	handle("POST /api/sessions/{id}/archive", func(r *http.Request) (int, any, error) {
		var in struct {
			Archived *bool `json:"archived"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		if in.Archived == nil {
			return 0, nil, bad("archived 需要布尔值")
		}
		result, err := st.ArchiveTree(r.PathValue("id"), *in.Archived)
		return 200, result, err
	})
	handle("PUT /api/sessions/{id}/items", func(r *http.Request) (int, any, error) {
		var in struct {
			Items        []json.RawMessage
			StateMachine json.RawMessage `json:"stateMachine"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		s, err := st.ReplacePlanWithSM(r.PathValue("id"), in.Items, in.StateMachine, byUser(r))
		return 200, s, err
	})
	handle("POST /api/sessions/{id}/transition", func(r *http.Request) (int, any, error) {
		var in struct {
			Event string `json:"event"`
			To    string `json:"to"`
			Note  string `json:"note"`
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		s, err := st.Transition(r.PathValue("id"), in.Event, in.To, in.Note)
		return 200, s, err
	})
	handle("POST /api/sessions/{id}/items", func(r *http.Request) (int, any, error) {
		var in struct {
			Items []json.RawMessage
			Text  *string
		}
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		s, err := st.AppendItems(r.PathValue("id"), in.Items, in.Text, byUser(r))
		return 200, s, err
	})
	handle("PATCH /api/sessions/{id}/items/{ref}", func(r *http.Request) (int, any, error) {
		var in ItemPatch
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		in.ByUser = byUser(r)
		s, err := st.PatchItem(r.PathValue("id"), r.PathValue("ref"), in)
		return 200, s, err
	})
	handle("DELETE /api/sessions/{id}", func(r *http.Request) (int, any, error) {
		ids, err := st.Delete(r.PathValue("id"))
		return 200, map[string][]string{"deleted": ids}, err
	})
	handle("DELETE /api/sessions/{id}/items/{ref}", func(r *http.Request) (int, any, error) {
		s, err := st.DeleteItem(r.PathValue("id"), r.PathValue("ref"))
		return 200, s, err
	})
	handle("POST /api/sessions/{id}/log", func(r *http.Request) (int, any, error) {
		var in struct{ Text *string }
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		s, err := st.Log(r.PathValue("id"), in.Text)
		return 200, s, err
	})
	settings := func(w http.ResponseWriter, r *http.Request) {
		owner := srv.settings.Load()
		if !srv.desktop || owner == nil {
			writeErr(w, &apiError{503, "桌面设置尚未就绪，或服务以 headless 模式运行"})
			return
		}
		var in *desktopSettingsInput
		if r.Method == http.MethodPost {
			in = &desktopSettingsInput{}
			if err := decode(r, in); err != nil {
				writeErr(w, err)
				return
			}
			if err := in.validate(); err != nil {
				writeErr(w, err)
				return
			}
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		state, afterReply, err := (*owner)(ctx, in)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, 200, state)
		if afterReply != nil {
			if err := http.NewResponseController(w).Flush(); err != nil {
				log.Printf("设置已应用，但回复未能刷新，未执行后续重启：%v", err)
				return
			}
			afterReply()
		}
	}
	mux.HandleFunc("GET /api/desktop/settings", settings)
	mux.HandleFunc("POST /api/desktop/settings", settings)
	handle("POST /api/desktop/panel", func(r *http.Request) (int, any, error) {
		var in struct{ Session *string }
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		if srv.showPanel == nil {
			return 0, nil, &apiError{404, "没有桌面端，在浏览器打开 " + srv.origins()[0]}
		}
		hash := ""
		if in.Session != nil && *in.Session != "" {
			hash = "#" + *in.Session
		}
		srv.showPanel(hash)
		return 200, map[string]bool{"ok": true}, nil
	})
	// {"on": true}：打开大屏窗口（有扩展屏铺扩展屏）；{"on": false}：关掉。和托盘菜单「大屏模式」同一个开关
	handle("POST /api/desktop/screen", func(r *http.Request) (int, any, error) {
		var in struct{ On bool }
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		if srv.setScreen == nil {
			return 0, nil, &apiError{404, "没有桌面端，大屏只能在桌面端打开"}
		}
		srv.setScreen(in.On)
		return 200, map[string]bool{"ok": true}, nil
	})
	// {"force": true}：不等会话空闲，马上重启（会话都存在磁盘上，重启只断开几秒）。
	// 发版后在本机装好新程序时用，不然有 agent 在跑就一直等着，跑着的还是旧版
	handle("POST /api/desktop/restart", func(r *http.Request) (int, any, error) {
		var in struct{ Force bool }
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		if srv.restart == nil {
			return 0, nil, &apiError{404, "没有桌面端，手动重启服务即可"}
		}
		go srv.restart(in.Force)
		return 200, map[string]bool{"ok": true}, nil
	})
	handle("POST /api/desktop/show", func(*http.Request) (int, any, error) {
		if srv.showFloat == nil {
			return 0, nil, &apiError{404, "没有桌面悬浮窗（服务以 -headless 启动）"}
		}
		srv.showFloat()
		return 200, map[string]bool{"ok": true}, nil
	})
	handle("GET /api/notices", func(*http.Request) (int, any, error) {
		return 200, st.Notices(), nil
	})
	handle("POST /api/notices", func(r *http.Request) (int, any, error) {
		var in NotifyInput
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		n, err := st.Notify(in)
		return 201, n, err
	})
	handle("POST /api/notices/read", func(r *http.Request) (int, any, error) {
		var in ReadInput
		if err := decode(r, &in); err != nil {
			return 0, nil, err
		}
		n, err := st.ReadNotices(in)
		return 200, map[string]int{"updated": n}, err
	})
	handle("DELETE /api/notices", func(*http.Request) (int, any, error) {
		return 200, map[string]int{"deleted": st.ClearNotices()}, nil
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 404, map[string]string{"error": "没有这个接口：" + r.Method + " " + r.URL.Path})
	})
	return srv.guard(mux)
}

func (srv *Server) stream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, 500, map[string]string{"error": "不支持推送"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	ch, cancel := srv.store.Subscribe()
	defer cancel()
	fmt.Fprintf(w, "retry: 3000\nevent: hello\ndata: {\"version\":%q}\n\n", version)
	flusher.Flush()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case f := <-ch:
			// EventSource reconnects on EOF. Its next hello triggers a full
			// snapshot, including deletes that were lost on a slow connection.
			if f.Event == "resync" {
				return
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", f.Event, f.Data); err != nil {
				return
			}
			flusher.Flush()
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
