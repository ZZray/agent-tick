# 项目大屏改造规划：可视化状态机与自动归档回调

- **状态**：规划与边界已确认（已决定产品方向 / 建议技术设计 / 待实施后验证）
- **基线版本**：`agent-tick` `main@a4042ed`
- **日期**：2026-12-10
- **需求契约**：[.agents/specs/20261210-screen-state-machine.md](../../.agents/specs/20261210-screen-state-machine.md)

## 1. 结论与现状差距

当前项目大屏在 `web/index.html` 中采用「左侧任务栏 `.scr-side` + 清单 `# 模块 / 子模块` 树形卡片 `cvFlowNodes`」渲染，自动归档则仅在桌面端 `desktop_windows.go` 的托盘循环中按 30/60 分钟周期可选执行，`.github/workflows/ci.yml` 只运行了 Go 侧的 `go vet` 与 `go test`。

本次改造有三个已确认的产品边界：

1. **淘汰旧的大屏模块流程，改为可视化状态机**：Agent 写清单时支持提交结构化 `stateMachine`（状态节点 + 有向迁移边 + 条目绑定 `stateId`），历史纯清单客户端自动退化推导为线性状态机。
2. **实现大屏短周期自动归档与双向回调**：结束/静默会话在大屏与列表按较短周期自动归档；有新进度/状态变化时自动召回上屏，同时开放归档与状态迁移回调钩子。
3. **取消侧边任务常驻占用**：移除大屏左侧 `.scr-side` / `.cv-rail` 固定栏，画布占满全屏，任务切换、等待跳转与已归档召回改为顶栏胶囊触发的临时浮层和快捷键。

整套方案按照「代码结构 → 静态分析 → 测试 → 形式化验证 → 运行时监控 → CI 反馈回路 → 规则提示词 → 人工 Review」八层顺序逐层兜底，把结构安全与正确性前移到代码和自动化门禁中，将提示词约束和人工审阅压到最后一环。

---

## 2. 逐层兜底改造规划

### 第 1 层：代码结构（先定数据形状与模块边界）

#### 1.1 状态机数据契约（`store.go` / `mcp.go` / `api.go`）

- **Session 扩展**：
  - `StateMachine *StateMachine`（`version`、`initial`、`current`、`states: []StateNode`、`transitions: []StateEdge`、`source: "explicit" | "derived"`、`updatedAt`）。
  - `StateNode`：`id`、`label`、`kind`（`initial` / `active` / `waiting` / `blocked` / `terminal` / `error`）、`meta?`。
  - `StateEdge`：`id`、`from`、`to`、`event`（或触发条件）、`guard?`。
  - `StateHistory []StateTransitionLog`：记录 `at`、`from`、`to`、`trigger`（`itemId` / `event` / `status`）。
- **Item 绑定**：在 `Item` 中增加 `StateID string`（`json:"stateId,omitempty"`）。条目状态切到 `doing` / `done` / `blocked` 时，自动依据 `Item.StateID` 及状态机边推进 `Session.StateMachine.Current` 并追加 `StateHistory`；同时支持显式状态迁移接口（或在 `tick_item` / `tick_plan` 中声明当前状态）。
- **向后兼容退化**：当 Agent 只提交旧式纯文本清单或 `# 模块` 时，由 `deriveStateMachine(items)` 生成顺序状态节点与线性迁移边（`source: "derived"`），保证所有会话在大屏上统一以状态机形态渲染。

#### 1.2 自动归档与双向回调（`archive.go` / `store.go` / `api.go` / `desktop_windows.go`）

- **统一自动归档调度**：把 `AutoArchive` 定时扫描从 `desktop_windows.go` 的托盘循环移入 `Server` / `Store` 生命周期，使 `-headless` 与桌面端行为一致；缩短大屏及常规已结束/静默会话的归档周期（配置化阈值，默认值需区分「正常结束」与「静默子任务残留」），继续严格保护 `waiting`、`blocked`、`paused` 与存在近期对话活动（`theTranscripts`）的会话组。
- **入向召回（Agent → 大屏）**：强化现有 `unarchive(s)` 路径，当已归档会话收到 `PatchItem`、`Patch`、`AppendItems`、`ReplacePlan` 或 `Start` 重连时，在同一 `Store.change` 事务内取消归档、记录 `recall` 事件、刷新状态机当前节点并推送 SSE，大屏收到后自动召回节点并触发轻量关注提示。
- **出向回调（Tick → 外部/桌面）**：新增只读事件分发器（锁外异步执行，带 3 秒超时与失败日志）：
  - 支持注册本地回调 Hook（如 HTTP Webhook URL、桌面聚焦/跳转 `link`、以及 SSE 语义事件 `session.archived` / `session.recalled` / `state.transition`）；
  - 严格遵守「锁外投递、有界队列、失败不阻塞 Store 状态写入」原则。

#### 1.3 大屏无侧栏重构与前端拆分（`web/index.html` → 独立前端模块）

- **移除 `.scr-side` 与 `cvFlowNodes`**：
  - 删除 `.scr-side`、`.cv-rail` 及其固定列宽占位（`15.5em` / `4.4em`），保留全屏 `.cv-stage` 画布和精简顶栏 `.scr-h`。
  - 顶栏增加**任务与归档胶囊**（显示运行中/等你/已归档计数），点击或按快捷键（`[` / `]` / `T`）弹出临时浮层抽屉切换根任务、查看等待清单或手动召回已归档任务，选择或失焦/`Esc` 后立即收起，0px 常驻占用。
  - 状态机画布为每个活跃会话渲染状态图（支持拓扑分层与有向弧线排布、当前节点流光 `edgeBeam`、已走过路径与活跃迁移边脉冲、点击状态节点打开详情抽屉查看绑定条目与迁移日志）。
- **前端模块化**：将状态机图校验、DAG/有向图自动排版、相机与视口避让、归档召回逻辑从 `web/index.html` 抽离为独立 JS/TS 模块，Go 构建期注入或静态打包，消除 `web/screen.test.cjs` 通过 `html.slice(...)` 截断源码的脆弱写法。

---

### 第 2 层：静态分析

| 对象 | 落地工具与规则 | 兜底目标 |
|---|---|---|
| Go 后端 | `go vet ./...` + `staticcheck ./...` | 拦截空指针、无效分支、锁复制、未处理返回值 |
| 前端代码 | TypeScript `tsc --noEmit`（`checkJs: true` + `strict: true`）+ ESLint/Biome | 保证状态机节点/边结构、DOM 空值保护、事件监听清理类型安全 |
| 协议与 Schema | 单一 Schema 源校验脚本（对比 `mcp.go` `mcpTools`、`api.go` 结构体与 `AGENT_PROTOCOL.md`） | 防止 MCP 参数、HTTP 接口与文档说明漂移 |

---

### 第 3 层：测试

1. **Go 后端单测与并发竞态测试**：
   - `StateMachine` 解析、线性退化推导、条目绑定推进与显式迁移测试。
   - 短周期自动归档、保护谓词（`waiting` / `blocked` / `paused` / 近期对话活动）、入向自动召回与出向 Webhook 超时隔离测试。
   - 启用 `-race` 并发验证多 Agent 并发写进度与定时归档扫描无竞争。
2. **前端模块单测（`web/*.test.cjs`）**：
   - 直接导入拆分后的状态机布局与渲染模块，测试多节点有向图/带环图排版无重叠、实时 SSE 增量迁移更新、无 `.scr-side` 常驻元素、顶栏临时浮层开关与召回交互。
3. **无头浏览器端到端回归**：
   - 使用真实 SSE 驱动 `view=screen`：验证 Agent 提交状态机 → 实时更新激活节点 → 任务结束自动归档退场 → 新进度触发自动召回上屏 → 全程视口无侧栏占用。

---

### 第 4 层：形式化验证（不变量与图性质校验）

把“状态机写得对不对、会不会写死或并发乱序”变成**写入门禁与自动证明**：

1. **写入时确定性图检验（`validateStateMachine`，在 `Store` 信任边界同步执行）**：
   - **引用完整性**：每条 `Transition.from` / `to` 和 `Item.stateId` 必须指向已定义的 `State.id`，`initial` 必须存在。
   - **可达性（Reachability）**：从 `initial` 出发做有向遍历，必须能覆盖所有状态节点（拒绝孤立不可达子图）。
   - **无死锁（Deadlock Freedom）**：至少存在一个 `terminal` 终态；除 `terminal` / `error` 外，每个非终态节点至少有一条出边，避免任务走到中间无路可走。
   - **确定性（Determinism）**：同一 `(from, event)` 不允许指向两个不同的 `to` 目标。
2. **并发与生命周期不变量检验（属性测试 / 状态空间穷举）**：
   - **I1（归档与状态正交）**：任意归档或自动归档操作只改 `Archived`，不改变 `Status`、`StateMachine.Current` 与条目耗时。
   - **I2（召回收敛）**：处于 `Archived=true` 的会话收到任何有效进展后，必在同一事务结束时满足 `Archived=false` 且状态机保持一致性。
   - **I3（锁外副作用）**：`Store.mu` 持锁期间绝不执行网络回调或磁盘转录本扫描。

---

### 第 5 层：运行时监控与自愈

1. **后端诊断端点与结构化事件（`/api/diagnostics` 或扩展 `/api/health`）**：
   - 统计并暴露：状态机校验拒绝次数、线性退化使用率、自动归档与自动召回次数、出向回调成功/失败计数与最近错误摘要、SSE 客户端丢帧次数。
2. **前端画布运行时哨兵**：
   - 节点渲染前执行一致性核对（孤儿边、无效 `NaN` 坐标、状态机版本滞后）；发现增量 SSE 与本地快照失步时自动发起一次全量 `/api/sessions` 重同步并提示轻量状态条，避免画布卡死或空白。

---

### 第 6 层：CI 反馈回路

改造 `.github/workflows/ci.yml`，形成阻断式自动化闭环：

1. **PR / Push 必跑门禁**（Windows + Ubuntu 矩阵）：
   - Go：`go vet ./...`、`staticcheck ./...`、Linux 端 `CGO_ENABLED=1 go test -race -count=1 ./...`、Windows 端 `go test -count=1 ./...`。
   - Web：`tsc --noEmit`、ESLint/语法检查、`node --test web/*.test.cjs`。
   - 形式化与契约：状态机图检验及属性测试套件、MCP/HTTP/文档契约一致性检查脚本。
2. **失败证据回传**：测试失败自动上传属性测试反例种子、无头浏览器控制台日志与渲染截图 Artifact，缩短排查路径。

---

### 第 7 层：规则提示词（收敛精简）

前 6 层全部到位后，同步收紧并简化 `mcpInstructions`、`AGENT_PROTOCOL.md` 与 `skill/SKILL.md`：

- 去掉繁琐的 `# 大模块 / 子模块` 手动排版教条；
- 明确一条核心约定：多阶段/分支任务在 `tick_start` / `tick_plan` 中声明 `stateMachine` 并给条目填 `stateId`（纯线性小任务可直接写普通清单由服务端推导）；执行时实时更新条目状态即可驱动大屏节点流转；收尾正常调 `tick_finish`，自动归档与回调由 Tick 托管。

---

### 第 8 层：人工 Review（压到最后）

仅由人工在真实大屏上做最终体验把关：

1. 多会话状态机同时上屏时的图密度、边交叉可读性与流光动画克制度；
2. 短周期自动归档的等待秒数/分钟数，以及召回时是否过于抢焦点；
3. 顶栏任务胶囊与临时浮层切换是否顺手、不遮挡主画布关键节点；
4. 现有老 Agent 只发普通清单时的线性退化展示观感。

---

## 3. 分阶段实施路线（供授权后执行）

1. **阶段 A（契约与后端基座）**：定义 `StateMachine` / `StateID` 数据结构、写入时形式化图检验器、线性退化推导器、`AutoArchive` 统一后台调度与双向回调分发器，并补齐 Go 单测与 `-race` 属性测试。
2. **阶段 B（前端拆分与无侧栏状态机大屏）**：从 `web/index.html` 抽离状态机画布核心模块，加入 `tsc` + ESLint，删除 `.scr-side` 与 `cvFlowNodes`，上线状态机节点图渲染、SSE 实时节点驱动与顶栏临时浮层/召回入口。
3. **阶段 C（运行时监控、CI 回路与提示词收口）**：接入 `/api/diagnostics` 与前端失步自愈，升级 `.github/workflows/ci.yml` 全层门禁，最后更新 `mcpInstructions` / `AGENT_PROTOCOL.md` / `skill/SKILL.md` 并进行人工大屏实机 Review。
