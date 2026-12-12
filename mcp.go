package main

// MCP（Streamable HTTP，POST /mcp，GET 接收进度提醒）。
// 不支持 HTTP MCP 的客户端用 `tick mcp`（stdio 桥，见 bridge.go）。

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var mcpProtocols = []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}

var agentPatterns = []struct {
	re   *regexp.Regexp
	name string
}{
	{regexp.MustCompile(`(?i)claude`), "claude"}, {regexp.MustCompile(`(?i)cursor`), "cursor"},
	{regexp.MustCompile(`(?i)codex`), "codex"}, {regexp.MustCompile(`(?i)kiro`), "kiro"},
	{regexp.MustCompile(`(?i)copilot`), "copilot"}, {regexp.MustCompile(`(?i)windsurf|codeium`), "windsurf"},
}

const mcpInstructions = `Tick 是用户本机的任务看板和通知窗口，用户靠它看状态机进度、接收你的通知。
- 多步任务（2 步以上或预计超过 5 分钟）必须用：开工前 tick_start 写完整清单，记住返回的 session_id，本对话一直用它。
- 重连先用 tick_list 按 conversation_id 或 workspace 查未完成任务（含归档），再用 tick_show 核对。工具断连或超时会暂停执行计时，实际恢复时带原 session_id 调 tick_item status=doing。只读查询不会接管会话。
- 普通清单由 Tick 自动推导状态机。分支或循环任务在 tick_start / tick_plan 传 state_machine（initial、states、transitions）并用 stateId 绑定条目。仅显式图可用 tick_transition，按声明的边迁移到 waiting、blocked、terminal、error 会同步切换会话状态。
- 一个对话只有一个会话：同一对话来了新任务，用 tick_plan mode=append 追加到原会话，不要再 tick_start（原会话 finish 过也照样追加）。不要省略或伪造 conversation_id 来另开重复会话；tick_start 返回里列出的“没收尾的会话”只处理本对话自己开的。
- 目标实质变化时用 tick_rename 更新标题，保留稳定主题，例如 Tick · 展开与标题优化。标题简短，普通步骤、状态迁移和追问不改名；旧名保留供搜索，清单、状态及对话关联不变。
- 每完成一条马上 done，做完全部（或用户说不用做了）必须 tick_finish，不要让做完的会话挂在进行中。
- 清单要完整：从第一步到验证、提交，每条写清对象、动作和可检查的结果。多阶段复杂任务优先用 state_machine + stateId 组织状态机节点，不再为了展示在大屏拆虚假子会话。
- 每条开始前 tick_item status=doing，做完马上 status=done 并在 note 写结果或证据；显式图需要手动迁移时用 tick_transition 记下 event，条目已推进节点就不要重复迁移。长步骤用 note 更新真实阶段与证据入口，不能只改标题或编造百分比。不要攒到最后一起勾。
- 需要用户决定或操作时必须走 Tick：tick_notify kind=waiting，message 写成一眼能答的问题（给选项和建议）。卡在环境或权限上用 kind=blocked。
- 用户回答后的第一个动作就是更新 Tick：马上 tick_item status=doing（或 tick_transition）推进到下一步（会话自动回到进行中）；回答改变了计划就先 tick_plan 重发清单；只是追问就再 kind=waiting，不用做了就 tick_finish。
- 短周期自动归档与双向召回：Tick 默认在整组结束 3 分钟或子任务静默 15 分钟后自动归档移出大屏（不占用侧栏）；归档后如果你继续报进度、触发状态迁移或发通知，Tick 会自动召回该会话上屏并推送回调。
- 一条预计超过 10 分钟（全量编译、长测试）：doing 时在 note 写预计多久，跑完马上 done。
- 做完了只想问接下来做什么：只发一次 kind=waiting（先一句结论再给选项），不要先 tick_finish 再问。
- 你是被派出去的子 agent：tick_start 必须带 parent_session_id；不要自己 kind=waiting 问用户，要问的写进返回给主 agent 的结果；返回前 tick_finish 自己的会话。
- 结束本轮回复前，会话状态必须和实际一致：完成才 tick_finish；需要用户回答才 kind=waiting；等待依赖用 kind=blocked；暂时停下待续用 tick_pause 写恢复条件，暂停步骤计时。
- Tick 会通过 notifications/message 和工具响应提醒 30 分钟未更新的任务。同一连接可能有多个对话，只对本对话的 session_id 用 tick_show 核对，按真实进度及时 tick_item，确已结束再 tick_finish。收尾核对时保留显式结果与跳过原因，不编造进度。
- 其他值得用户知道的事用 tick_notify kind=info / success / warning。不要写密钥。Tick 连不上不影响主任务。`

// 每个 MCP 连接记住客户端名（推断 agent）和最近登记的会话；同一连接可能并发调用
type mcpConn struct {
	mcpReminderStream
	owner   uint64
	stdio   bool
	bridge  string    // 仅 stdio 可用，桥进程随机凭据的摘要
	touched time.Time // 仅 mcpSessions.mu 内访问，ping 不修改任务进度
	closed  atomic.Bool
	callMu  sync.Mutex // 同一连接的工具调用串行解析省略的 session_id
	id      string     // Mcp-Session-Id；没带会话头的客户端是 "-"，每次调用各算一个连接。只在日志里用
	mu      sync.Mutex
	agent   string
	last    string
}

func (c *mcpConn) get() (agent, last string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.agent, c.last
}

func (c *mcpConn) setAgent(a string) { c.mu.Lock(); c.agent = a; c.mu.Unlock() }
func (c *mcpConn) setLast(id string) { c.mu.Lock(); c.last = id; c.mu.Unlock() }

type mcpSessions struct {
	mu              sync.Mutex
	conns           map[string]*mcpConn
	serial          uint64
	started         time.Time
	auto            bool // 仅 stdio 桥自动拉起的进程允许在空闲后退出
	quit            func()
	pinned, closing bool
	requests        int
	idleSince       time.Time
}

func newMCPSessions() *mcpSessions {
	return &mcpSessions{conns: map[string]*mcpConn{}, serial: mcpStatelessOwner, started: time.Now()}
}

func (m *mcpSessions) create(id string, stdio bool, bridgeKey string) *mcpConn {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.serial++
	c := &mcpConn{id: id, agent: "agent", owner: m.serial, stdio: stdio, touched: time.Now()}
	if stdio {
		c.bridge = bridgeDigest(bridgeKey)
	}
	m.conns[id] = c
	return c
}

// lookup：没带会话头的客户端各次调用互不相关；带了但不认识（比如 Tick 重启过）返回 false，让客户端重新初始化
func (m *mcpSessions) lookup(id string) (*mcpConn, bool) {
	if id == "" {
		return &mcpConn{id: "-", agent: "agent", owner: mcpStatelessOwner}, true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.conns[id]
	if ok {
		c.touched = time.Now()
	}
	return c, ok
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (srv *Server) serveMCP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		srv.serveMCPReminders(w, r)
		return
	case http.MethodPost:
	case http.MethodDelete:
		sid := r.Header.Get("Mcp-Session-Id")
		srv.disconnectMCP(sid)
		log.Printf("[mcp] 断开 conn=%s 来源=%s", sid, r.RemoteAddr)
		w.WriteHeader(204)
		return
	default:
		w.Header().Set("Allow", "GET, POST, DELETE")
		writeJSON(w, 405, map[string]string{"error": "MCP 只接受 GET、POST 和 DELETE"})
		return
	}
	var req rpcRequest
	if err := decode(r, &req); err != nil {
		writeJSON(w, 400, rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{-32700, err.Error()}})
		return
	}
	var c *mcpConn
	if req.Method == "initialize" {
		sid := newID("m_", 8)
		w.Header().Set("Mcp-Session-Id", sid)
		c = srv.mcp.create(sid, r.Header.Get("X-Tick-Transport") == "stdio", r.Header.Get("X-Tick-Bridge-Key"))
	} else {
		var ok bool
		if c, ok = srv.mcp.lookup(r.Header.Get("Mcp-Session-Id")); !ok {
			log.Printf("[mcp] 会话已失效 conn=%s 方法=%s 来源=%s", r.Header.Get("Mcp-Session-Id"), req.Method, r.RemoteAddr)
			writeJSON(w, 404, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{-32001, "MCP 会话已失效（Tick 可能重启过），请重新初始化"}})
			return
		}
	}
	res := srv.mcpCall(c, req, r.RemoteAddr)
	if c.bridge != "" {
		if req.Method == "initialize" && time.Since(srv.mcp.started) < bridgeTTL {
			srv.store.restoreBridge(c, r.Header.Get("X-Tick-Bridge-Last"))
		}
		if _, last := c.get(); last != "" {
			w.Header().Set("X-Tick-Bridge-Last", last)
		}
	}
	if res == nil { // 通知类消息没有回复
		w.WriteHeader(202)
		return
	}
	writeJSON(w, 200, res)
}

// remote 只用来写日志（来源 IP:端口）
func (srv *Server) mcpCall(c *mcpConn, req rpcRequest, remote string) *rpcResponse {
	isRequest := len(req.ID) > 0 && string(req.ID) != "null"
	reply := func(result any) *rpcResponse { return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result} }
	fail := func(code int, msg string) *rpcResponse {
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{code, msg}}
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name string `json:"name"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(req.Params, &p)
		if name := p.ClientInfo.Name; name != "" {
			agent := clip(strings.ToLower(name), maxAgent-1)
			for _, ap := range agentPatterns {
				if ap.re.MatchString(name) {
					agent = ap.name
					break
				}
			}
			c.setAgent(agent)
		}
		pv := mcpProtocols[len(mcpProtocols)-1]
		if slices.Contains(mcpProtocols, p.ProtocolVersion) {
			pv = p.ProtocolVersion
		}
		agent, _ := c.get()
		log.Printf("[mcp] 连接 conn=%s 客户端=%q → agent=%s 协议=%s 来源=%s", c.id, p.ClientInfo.Name, agent, pv, remote)
		return reply(map[string]any{
			"protocolVersion": pv,
			"capabilities":    map[string]any{"tools": map[string]any{}, "logging": map[string]any{}},
			"serverInfo":      map[string]string{"name": "tick", "version": version},
			"instructions":    mcpInstructions,
		})
	case "logging/setLevel":
		if !c.setReminderLevel(req.Params) {
			return fail(-32602, "无效的 MCP 日志级别")
		}
		return reply(map[string]any{})
	case "ping":
		return reply(map[string]any{})
	case "tools/list":
		return reply(map[string]any{"tools": mcpTools})
	case "resources/list":
		return reply(map[string]any{"resources": []any{}})
	case "prompts/list":
		return reply(map[string]any{"prompts": []any{}})
	case "tools/call":
		c.callMu.Lock()
		defer c.callMu.Unlock()
		if c.closed.Load() {
			return fail(-32001, "MCP 会话已失效，请重新初始化")
		}
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return fail(-32602, "参数不是合法的 tools/call")
		}
		if _, ok := mcpHandlers[p.Name]; !ok {
			return fail(-32602, "没有工具 "+p.Name)
		}
		a := toolArgs(p.Arguments)
		var text string
		err := a.validateTypes(p.Name)
		if err == nil {
			text, err = mcpHandlers[p.Name](srv.store, c, a)
		}
		agent, last := c.get()
		sid := last // 没传 session_id 就是用本连接最近登记的；tick_start 之后 last 已是新会话
		if p.Name == "tick_list" {
			sid = "" // A list is not a read of the last task on a shared connection.
		} else if v := a.str("session_id"); v != nil && *v != "" {
			sid = *v
		}
		result := "成功"
		if err != nil {
			result = "失败：" + err.Error()
		}
		log.Printf("[mcp] %s conn=%s agent=%s 会话=%s%s %s 来源=%s", p.Name, c.id, agent, sid, a.brief(), result, remote)
		if err != nil {
			return reply(map[string]any{"content": []map[string]string{{"type": "text", "text": "Tick：" + err.Error()}}, "isError": true})
		}
		if reminder := srv.store.mcpReminders(c, sid, p.Name == "tick_finish", false, now()); reminder != "" {
			text += "\n\n" + reminder
		}
		return reply(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}})
	}
	if !isRequest {
		return nil
	}
	return fail(-32601, "不支持的方法 "+req.Method)
}

// ---------- 工具 ----------

type toolArgs map[string]any

// 省略和类型错误必须分开处理，尤其不能把非法 session_id 当成最近会话，
// 或把 mode / failed / event 的类型错误解释成默认值并提交写入。
func (a toolArgs) validateTypes(name string) error {
	for _, tool := range mcpTools {
		if tool["name"] != name {
			continue
		}
		props := tool["inputSchema"].(map[string]any)["properties"].(map[string]any)
		for key, value := range a {
			prop, ok := props[key].(map[string]any)
			if !ok {
				return fmt.Errorf("未知参数 %s", key)
			}
			switch prop["type"] {
			case "string":
				var str string
				str, ok = value.(string)
				if ok && key == "session_id" && strings.TrimSpace(str) == "" {
					return fmt.Errorf("session_id 不能为空")
				}
			case "boolean":
				_, ok = value.(bool)
			case "integer":
				n, number := value.(float64)
				ok = number && n == float64(int(n))
			case "object":
				_, ok = value.(map[string]any)
			case "array":
				_, ok = value.([]any)
			}
			if !ok {
				return fmt.Errorf("%s 必须是 %s 类型", key, prop["type"])
			}
		}
		return nil
	}
	return fmt.Errorf("没有工具 %s", name)
}

func (a toolArgs) str(key string) *string {
	if v, ok := a[key].(string); ok {
		return &v
	}
	return nil
}

// brief 写进日志的参数：只取序号、状态这类短字段，不记清单、备注、通知正文
func (a toolArgs) brief() string {
	var b strings.Builder
	for _, k := range []string{"n", "status", "kind", "mode", "failed", "parent_session_id", "conversation_id"} {
		if v, ok := a[k]; ok {
			fmt.Fprintf(&b, " %s=%v", k, v)
		}
	}
	if t := a.str("title"); t != nil {
		fmt.Fprintf(&b, " title=%q", clip(*t, 40))
	}
	return b.String()
}

func (a toolArgs) need(key string) (*string, error) {
	v := a.str(key)
	if v == nil || strings.TrimSpace(*v) == "" {
		return nil, fmt.Errorf("参数 %s 缺失或不是字符串", key)
	}
	return v, nil
}

func (a toolArgs) items() ([]json.RawMessage, error) {
	raw, ok := a["items"]
	if !ok || raw == nil {
		return nil, nil
	}
	list, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("items 必须是字符串数组")
	}
	out := make([]json.RawMessage, len(list))
	for i, x := range list {
		switch x.(type) {
		case string, map[string]any:
		default:
			return nil, fmt.Errorf("items[%d] 必须是字符串或条目对象", i)
		}
		out[i], _ = json.Marshal(x)
	}
	return out, nil
}

func (a toolArgs) session(c *mcpConn) (string, error) {
	if v := a.str("session_id"); v != nil && *v != "" {
		return *v, nil
	}
	_, last := c.get()
	if last == "" {
		return "", fmt.Errorf("还没有会话：先调用 tick_start，或传 session_id")
	}
	return last, nil
}

func describe(s *Session) string {
	done := 0
	for _, it := range s.Items {
		if it.Status == "done" || it.Status == "skipped" {
			done++
		}
	}
	marks := map[string]string{"todo": "[ ]", "doing": "[~]", "done": "[x]", "skipped": "[-]", "blocked": "[!]"}
	var b strings.Builder
	fmt.Fprintf(&b, "%s  %s\n%s · %s", s.ID, s.Title, s.Agent, statusLabel[s.Status])
	if s.StatusNote != "" {
		b.WriteString("：" + s.StatusNote)
	}
	if s.StateMachine != nil {
		label := s.StateMachine.Current
		if st, ok := stateNodeByID(s.StateMachine, label); ok && st.Label != "" {
			label = fmt.Sprintf("%s(%s)", st.Label, st.ID)
		}
		fmt.Fprintf(&b, " · 状态 %s", label)
	}
	fmt.Fprintf(&b, " · 清单 %d/%d", done, len(s.Items))
	group := ""
	for i, it := range s.Items {
		if it.Group != group {
			group = it.Group
			fmt.Fprintf(&b, "\n  # %s", group)
		}
		fmt.Fprintf(&b, "\n  %s %d. %s (id=%s)", marks[it.Status], i+1, it.Text, it.ID)
		if it.Result != "" {
			fmt.Fprintf(&b, " · result=%s", it.Result)
		}
		if it.Evidence != "" {
			b.WriteString("\n        evidence: " + it.Evidence)
		}
		if it.Note != "" {
			b.WriteString("\n        " + it.Note)
		}
	}
	if s.Summary != "" {
		b.WriteString("\n总结：" + s.Summary)
	}
	return b.String()
}

var statusLabel = map[string]string{"planning": "写清单", "running": "进行中", "waiting": "等你", "blocked": "受阻", "paused": "待续", "done": "完成", "failed": "失败", "cancelled": "已取消"}

func schema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

var sidProp = map[string]any{"type": "string", "description": "会话 ID（tick_start 返回的 s_ 开头那串）。省略时用本连接最近登记的会话。"}

const itemsDesc = "完整清单：从第一步到验证、提交，按执行顺序把整件事要做的每一步都写上，每条一个能检查的结果，不要只写几个大阶段。" +
	"多个流程或职责必须用 \"# 大模块 / 子模块\" 分段（例：[\"# 首轮验证 / 数据处理 / 二维处理\", \"调用二维傅里叶变换，核对输出矩阵尺寸\"]），让无限画布读出模块路径与当前步骤。步骤写清对象、动作和可检查的结果，先列已知模块范围，未来项保持todo。按实际工作单元分组，通常一至三层足够，简单短任务可不分组，不要每条步骤建一个模块；doing 标识当前步骤，标题行不算条目、不占序号，父模块自动汇总不重复登记"

var itemSchema = map[string]any{"oneOf": []any{map[string]any{"type": "string"}, schema(map[string]any{
	"id":       map[string]any{"type": "string", "description": "完整清单重命名/移动时填写已有稳定ID，新条目省略"},
	"text":     map[string]any{"type": "string"},
	"group":    map[string]any{"type": "string"},
	"stateId":  map[string]any{"type": "string", "description": "绑定到 stateMachine.states 中的状态 ID"},
	"status":   map[string]any{"type": "string", "enum": itemStatus},
	"note":     map[string]any{"type": "string"},
	"result":   map[string]any{"type": "string", "enum": itemResults},
	"evidence": map[string]any{"type": "string"},
}, "text")}}
var stateMachineSchema = schema(map[string]any{
	"initial": map[string]any{"type": "string", "description": "初始状态 ID"},
	"current": map[string]any{"type": "string", "description": "当前状态 ID（可选，默认等于 initial）"},
	"states": map[string]any{
		"type":        "array",
		"description": "状态节点列表（至少包含 initial 与一个 terminal/error 终态，最多 64 个）",
		"items": schema(map[string]any{
			"id":    map[string]any{"type": "string"},
			"label": map[string]any{"type": "string"},
			"kind":  map[string]any{"type": "string", "enum": stateKinds},
			"note":  map[string]any{"type": "string"},
		}, "id", "label"),
	},
	"transitions": map[string]any{
		"type":        "array",
		"description": "有向状态迁移边列表（必须保证从 initial 可达所有状态、非终态有出边且 (from, event) 唯一）",
		"items": schema(map[string]any{
			"id":    map[string]any{"type": "string"},
			"from":  map[string]any{"type": "string"},
			"to":    map[string]any{"type": "string"},
			"event": map[string]any{"type": "string"},
			"guard": map[string]any{"type": "string"},
		}, "from", "to", "event"),
	},
}, "initial", "states", "transitions")
var strArr = map[string]any{"type": "array", "items": itemSchema, "description": itemsDesc + "，最多1000条。对象可显式记录stateId/result/evidence，done不等于passed；重排改名用已有id保留结果与耗时。"}

var mcpTools = []map[string]any{
	{"name": "tick_start", "description": "登记一个任务会话并写下清单与可选状态机，用户的 Tick 小窗与大屏会立刻显示。多步任务开工前调用一次；同一对话里的后续任务用 tick_plan 追加，不另开会话。返回 session_id。",
		"inputSchema": schema(map[string]any{
			"title":             map[string]any{"type": "string", "description": "任务标题，一句话"},
			"items":             strArr,
			"state_machine":     stateMachineSchema,
			"goal":              map[string]any{"type": "string", "description": "完成标准（可选）"},
			"conversation_id":   map[string]any{"type": "string", "description": "你所在对话的 ID（能拿到就给）。同一 ID 再次调用会拿回原会话"},
			"link":              map[string]any{"type": "string", "description": "能回到这个对话的链接（可选），例如 codex://threads/<id>"},
			"workspace":         map[string]any{"type": "string", "description": "工作目录（可选）"},
			"parent_session_id": map[string]any{"type": "string", "description": "你是被派出去的子 agent 时，填派你出来的那个会话的 session_id；你的进度会显示在它下面"},
		}, "title")},
	{"name": "tick_rename", "description": "更新当前会话标题并保留旧名供搜索。任务目标实质变化时使用，标题保留稳定主题，例如 Tick · 展开与标题优化；普通步骤和追问不改名。不会新建会话或改变清单与状态。",
		"inputSchema": schema(map[string]any{"session_id": sidProp, "title": map[string]any{"type": "string", "description": "简短标题，保留主题并说明当前目标；最多 200 字"}}, "title")},
	{"name": "tick_plan", "description": "同一对话的新任务用 mode=append，以不同的 # 阶段名开头生成新节点，相关小步骤放在同组。更新旧步骤用 tick_item。mode=replace（默认）重发完整清单，保留必要历史、移除失效计划，文字相同的条目保留状态和耗时。显式图变更时一并重发 state_machine 和绑定。",
		"inputSchema": schema(map[string]any{"session_id": sidProp, "items": strArr, "state_machine": stateMachineSchema, "mode": map[string]any{"type": "string", "enum": []string{"replace", "append"}}}, "items")},
	{"name": "tick_item", "description": "更新清单条目。开始前 status=doing，做完 status=done（note 写结果或证据），决定不做 status=skipped（note 写原因）。可附带 event 同步推进状态机。耗时由 Tick 记录。",
		"inputSchema": schema(map[string]any{
			"session_id": sidProp,
			"n":          map[string]any{"type": "integer", "minimum": 1, "description": "条目序号，从 1 开始"},
			"item_id":    map[string]any{"type": "string", "description": "稳定条目ID，与n二选一；清单重排后仍指同一条"},
			"status":     map[string]any{"type": "string", "enum": []string{"doing", "done", "skipped", "todo", "blocked"}},
			"note":       map[string]any{"type": "string", "description": "当前真实阶段、结果、证据或原因，一句话；长步骤更新此处，不编造百分比"},
			"result":     map[string]any{"type": "string", "enum": itemResults, "description": "显式验收结果；done仅执行结束，不自动通过。可不改status只更新result/evidence"},
			"evidence":   map[string]any{"type": "string", "description": "证据或Run链接/路径，最多2000字符"},
			"event":      map[string]any{"type": "string", "description": "可选：同时触发的状态机迁移事件名"},
			"state_id":   map[string]any{"type": "string", "description": "可选：重新绑定该条目关联的状态节点 ID"},
		})},
	{"name": "tick_transition", "description": "仅用于显式状态机，按声明的迁移边推进。进入等待、受阻、终态会同步变更会话状态。自动推导的图请更新清单或会话。",
		"inputSchema": schema(map[string]any{
			"session_id": sidProp,
			"event":      map[string]any{"type": "string", "description": "触发的迁移事件名"},
			"to":         map[string]any{"type": "string", "description": "目标状态 ID（可与 event 二选一，同时传时校验一致）"},
			"note":       map[string]any{"type": "string", "description": "迁移说明（可选）"},
		})},
	{"name": "tick_pause", "description": "本轮暂停、稍后待续；保留清单和显式结果，暂停条目计时，不表示等用户或依赖受阻。继续执行doing时恢复。", "inputSchema": schema(map[string]any{"session_id": sidProp, "note": map[string]any{"type": "string", "description": "待续原因与下一步"}}, "note")},
	{"name": "tick_notify", "description": "给用户发通知：弹出系统通知，并在 Tick 小窗置顶显示。kind=waiting：需要用户决定或操作（会话转为“等你”）；kind=blocked：卡在环境、权限或依赖上；info / success / warning：其他值得知道的事。",
		"inputSchema": schema(map[string]any{
			"message":    map[string]any{"type": "string", "description": "通知内容。waiting 时写成用户一眼能答的问题"},
			"kind":       map[string]any{"type": "string", "enum": []string{"info", "success", "warning", "waiting", "blocked"}},
			"session_id": sidProp,
		}, "message")},
	{"name": "tick_finish", "description": "结束会话并通知用户。summary 写改动、验证结果和没覆盖的部分；没做成时 failed=true。",
		"inputSchema": schema(map[string]any{"session_id": sidProp, "summary": map[string]any{"type": "string"}, "failed": map[string]any{"type": "boolean"}}, "summary")},
	{"name": "tick_show", "description": "查看会话的清单和状态。上下文被压缩、不确定做到哪一步时用。",
		"inputSchema": schema(map[string]any{"session_id": sidProp})},
	{"name": "tick_list", "description": "只读查询当前 agent 的未完成会话，含主子任务和断线后自动归档的任务。按对话或工作区筛选，确认归属后用原 session_id 继续。",
		"inputSchema": schema(map[string]any{
			"conversation_id":  map[string]any{"type": "string", "description": "原对话 ID"},
			"workspace":        map[string]any{"type": "string", "description": "工作目录，精确匹配"},
			"include_archived": map[string]any{"type": "boolean", "default": true},
			"offset":           map[string]any{"type": "integer", "minimum": 0, "default": 0},
			"limit":            map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "default": 20},
		})},
}

type toolFn func(st *Store, c *mcpConn, a toolArgs) (string, error)

var mcpHandlers = map[string]toolFn{
	"tick_list": listMCPTasks,
	"tick_start": func(st *Store, c *mcpConn, a toolArgs) (string, error) {
		title, err := a.need("title")
		if err != nil {
			return "", err
		}
		items, err := a.items()
		if err != nil {
			return "", err
		}
		var smRaw json.RawMessage
		if raw, ok := a["state_machine"]; ok && raw != nil {
			smRaw, _ = json.Marshal(raw)
		}
		agent, _ := c.get()
		s, attached, err := st.Start(StartInput{mcp: c, Agent: &agent, Title: title, ExternalID: a.str("conversation_id"), Goal: a.str("goal"),
			Workspace: a.str("workspace"), Link: a.str("link"), ParentID: a.str("parent_session_id"), Items: items, StateMachine: smRaw})
		if err != nil {
			return "", err
		}
		c.setLast(s.ID)
		how := "新建"
		hint := ""
		if attached {
			how = "拿回了原会话"
		} else if s.ParentID == "" {
			if h := unfinishedHint(st.Unfinished(s.Agent, s.ID)); h != "" {
				hint = "\n" + h
			}
		}
		return fmt.Sprintf("session_id: %s（%s）。本对话后续调用都用它。\n%s%s", s.ID, how, describe(s), hint), nil
	},
	"tick_rename": func(st *Store, c *mcpConn, a toolArgs) (string, error) {
		id, err := a.session(c)
		if err != nil {
			return "", err
		}
		title, err := a.need("title")
		if err != nil {
			return "", err
		}
		s, err := st.Patch(id, PatchInput{mcp: c, Title: title})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("会话 %s 的标题已更新为「%s」，旧名保留供搜索。", s.ID, s.Title), nil
	},
	"tick_plan": func(st *Store, c *mcpConn, a toolArgs) (string, error) {
		id, err := a.session(c)
		if err != nil {
			return "", err
		}
		items, err := a.items()
		if err != nil {
			return "", err
		}
		if items == nil {
			return "", fmt.Errorf("缺少 items")
		}
		var smRaw json.RawMessage
		if raw, ok := a["state_machine"]; ok && raw != nil {
			smRaw, _ = json.Marshal(raw)
		}
		var s *Session
		switch mode := a.str("mode"); {
		case mode == nil || *mode == "replace":
			s, err = st.ReplacePlanWithSM(id, items, smRaw, false, c)
		case *mode == "append":
			if smRaw != nil {
				return "", fmt.Errorf("mode=append 不支持替换 state_machine，请用 mode=replace")
			}
			s, err = st.AppendItems(id, items, nil, false, c)
		default:
			return "", fmt.Errorf("mode 只能是 replace 或 append")
		}
		if err != nil {
			return "", err
		}
		return describe(s), nil
	},
	"tick_item": func(st *Store, c *mcpConn, a toolArgs) (string, error) {
		id, err := a.session(c)
		if err != nil {
			return "", err
		}
		n, hasN := a["n"].(float64)
		itemID := a.str("item_id")
		if (itemID == nil) == !hasN {
			return "", fmt.Errorf("n 和 item_id 必须且只能填一个")
		}
		ref := ""
		if itemID != nil {
			if strings.TrimSpace(*itemID) == "" {
				return "", fmt.Errorf("item_id不能为空")
			}
			ref = *itemID
		} else {
			if n < 1 || n != float64(int(n)) {
				return "", fmt.Errorf("n 是从 1 开始的整数")
			}
			ref = fmt.Sprint(int(n))
		}
		s, err := st.PatchItem(id, ref, ItemPatch{mcp: c, ExactID: itemID != nil, Status: a.str("status"), Note: a.str("note"), Result: a.str("result"), Evidence: a.str("evidence"), StateEvent: a.str("event"), StateID: a.str("state_id")})
		if err != nil {
			return "", err
		}
		index := int(n) - 1
		if itemID != nil {
			index = slices.IndexFunc(s.Items, func(it *Item) bool { return it.ID == ref })
		}
		it := s.Items[index]
		done := 0
		next := -1
		for i, x := range s.Items {
			if x.Status == "done" || x.Status == "skipped" {
				done++
			}
			if next < 0 && x.Status == "todo" {
				next = i
			}
		}
		out := fmt.Sprintf("#%d %s → %s · 清单 %d/%d · %s · id=%s", index+1, it.Text, it.Status, done, len(s.Items), statusLabel[s.Status], it.ID)
		if it.Result != "" {
			out += " · result=" + it.Result
		}
		if it.Evidence != "" {
			out += "\nevidence: " + it.Evidence
		}
		if next >= 0 && it.Status == "done" {
			out += fmt.Sprintf("\n下一条：#%d %s", next+1, s.Items[next].Text)
		}
		return out, nil
	},
	"tick_transition": func(st *Store, c *mcpConn, a toolArgs) (string, error) {
		id, err := a.session(c)
		if err != nil {
			return "", err
		}
		ev, to, note := "", "", ""
		if v := a.str("event"); v != nil {
			ev = *v
		}
		if v := a.str("to"); v != nil {
			to = *v
		}
		if v := a.str("note"); v != nil {
			note = *v
		}
		s, err := st.Transition(id, ev, to, note, c)
		if err != nil {
			return "", err
		}
		return describe(s), nil
	},
	"tick_pause": func(st *Store, c *mcpConn, a toolArgs) (string, error) {
		id, err := a.session(c)
		if err != nil {
			return "", err
		}
		note, err := a.need("note")
		if err != nil {
			return "", err
		}
		status := "paused"
		s, err := st.Patch(id, PatchInput{mcp: c, Status: &status, Note: note})
		if err != nil {
			return "", err
		}
		return describe(s), nil
	},
	"tick_notify": func(st *Store, c *mcpConn, a toolArgs) (string, error) {
		msg, err := a.need("message")
		if err != nil {
			return "", err
		}
		kind := "info"
		if k := a.str("kind"); k != nil {
			kind = *k
		}
		if isWaiting(kind) {
			id, err := a.session(c)
			if err != nil {
				return "", err
			}
			s, err := st.Patch(id, PatchInput{mcp: c, Status: &kind, Note: msg})
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("已通知用户，会话转为「%s」。用户回复后接着做即可（doing 下一条会自动恢复）。", statusLabel[s.Status]), nil
		}
		in := NotifyInput{mcp: c, Kind: &kind, Text: msg}
		agent, last := c.get()
		if v := a.str("session_id"); v != nil && *v != "" {
			in.SessionID = v
		} else if last != "" {
			in.SessionID = &last
		} else {
			in.Agent = &agent
		}
		if _, err := st.Notify(in); err != nil {
			return "", err
		}
		return "已通知用户。", nil
	},
	"tick_finish": func(st *Store, c *mcpConn, a toolArgs) (string, error) {
		id, err := a.session(c)
		if err != nil {
			return "", err
		}
		summary, err := a.need("summary")
		if err != nil {
			return "", err
		}
		status := "done"
		if f, _ := a["failed"].(bool); f {
			status = "failed"
		}
		s, err := st.Patch(id, PatchInput{mcp: c, Status: &status, Summary: summary})
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("会话已结束（%s），用户会收到通知。\n%s", statusLabel[s.Status], describe(s)), nil
	},
	"tick_show": func(st *Store, c *mcpConn, a toolArgs) (string, error) {
		id, err := a.session(c)
		if err != nil {
			return "", err
		}
		s, err := st.Session(id)
		if err != nil {
			return "", err
		}
		return describe(s), nil
	},
}
