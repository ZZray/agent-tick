# 大屏可视化状态机、自动归档回调与零侧栏实现记录（2026-12-10）

Ray Zhang (Ray) · 2026-12-12 复核。基线为 `main@a4042ed` 和 12 月 10 日未提交的状态机改版。以下结论适用于本地源码。

## CASE-20261212-Tick-MCP 工具退出后任务仍在运行

旧 stdio 桥读到 EOF 就返回，没有释放 MCP 会话。服务端即使删除连接也不会停止任务计时。父进程退出后其他进程还可能持有输入管道，桥一直等不到 EOF。需要分别处理任务归属和桌面进程寿命。

| 事件 | 处理 |
|---|---|
| stdio EOF、父进程退出或显式 `DELETE /mcp` | 停止订阅，关闭连接，拒绝迟到写入。立即暂停该连接仍在执行或规划的任务，保留计时、节点和证据 |
| stdio 桥被直接终止 | 正常每 15 秒心跳。90 秒未续租后，每 5 秒一次的扫描会检查失联。对话仍有近期活动时延后判断 |
| HTTP 客户端没有主动断开 | 空闲 1 小时后检查。正常的 GET 提醒流或 ping 可续租。无会话头的写入按任务更新时间计 |
| 自动拉起的桌面暂时无人使用 | 无连接、无在途请求、没有仍需处理的可见任务时等待 30 秒，下一次检查触发退出。手动启动或用户已接手的实例保留 |

开启自动归档时只收起失联工具的任务。关闭时待续卡留在列表。等待、受阻、待续、终态、其他工具接管的任务和没有归属标记的历史记录不会因本次断线被改写。等待答复的任务会阻止空闲退出。普通整组归档也跳过仍由 MCP 工具执行的分支，避免静默 15 分钟先于 30 分钟提醒触发归档。

`sessions.json` 的 `mcpActive` 保存重启后需要核对的任务 ID，`mcpBridges` 只保存桥凭据摘要。服务重启后 90 秒内，原桥和同名 agent 可接回仍活跃且未被接管的任务。只读查询、改标题、补证据和用户手工编辑不接管。重连用 `tick_list`、`tick_show` 核对，恢复工作后按原任务报告 `doing`。见[主动提醒](agent-reminders.md)。

## 状态机审查与修正

- 每个状态必须从起点可达，且能到达终态。仅检查出边会放过没有出口的循环。保留带出口的重试、自环和分支。候选边不唯一时须指定事件。批量写入按一次快照处理，不推断执行顺序或完成。普通清单由条目推进，不能手动迁移。
- 显式图的等待、受阻、恢复和终态与会话计时同步。兼容旧客户端时，直接结束或重开会话可以跨过未上报的阶段，历史记录用 `session:` 标明来源。`guard` 只作说明，不执行表达式。已访问不代表验证通过。
- 回调只发事件元数据，队列满时计数，失败不回滚任务。默认仅回环地址，不跟随重定向。允许远端地址需启动前显式设置 `TICK_ALLOW_REMOTE_CALLBACKS=1`。订阅和通过归档 API 修改的延时仅在进程内有效。Windows 的 `desktop.json` 可用 `NoAutoArchive` 关闭自动归档。
- 大屏先订阅再读快照。浏览器首次连接和重连收到 hello 后刷新，缓冲快照在途的更新。慢订阅触发重同步。原生窗口直接订阅同一 Store，45 ms 内的变化合并刷新。召回时清除旧详情并提示 4 秒。

## 原生桌面

Windows 用 [NSH 0.9.0 AppView](https://nsh.dev/zh-CN/docs/windows/)。Go 管理窗口生命周期、消息队列和业务数据，Rust 把绘制指令交给 NSH Canvas。同一 UI 线程先销毁窗口再释放视图与 OLE。DLL 按摘要缓存，加载前流式校验。保留浏览器入口和 `-headless`，旧 WebView 的第三方源码未接入桌面构建。

状态卡按距起点的最少步数排列，回边从上方绕行。同一对节点间多条同向边共用路径，详情列出所有事件和条件。拖动、缩放或切换任务可暂停跟随。面板编辑采用 Windows 输入框。高级筛选、删除以及浏览器大屏的小地图、自由摆卡和横竖方向仍在独立浏览器版。

### 12 月 12 日界面复核

用户要求保留原版 Tick 的模糊透光感和 Reach 的层次。对照原版 `glass_windows.go`、`web/index.html`、RayWorkbench 的 `docs/ui/README.md` 与 Reach 的 `src/admin/tokens.css`、`admin.css`。新增页面参考 [HR 看板](https://dribbble.com/shots/25121521-HR-Management-Dashboard-Design) 的顶栏、分区、细体数字和清单侧栏，[Kora](https://dribbble.com/shots/27597590-Kora-Cardiovascular-Risk-Analyzer-Mobile-App) 的刻度和局部高亮，以及[节点画布第 7 张图](https://x.com/Kyosukey1010/article/2129400901982896329/media/2129240379476123648) 的进度与状态标记。[设计讨论](https://x.com/Kyosukey1010/status/2129441555194814589)用于取舍组件，未采用外部组件库。原稿没有提供 Tick 分支切换、召回或键盘操作的可运行原型。

- 大屏保留任务地图，映射为稳定的创建时间顺序。顶栏进度以真实清单为分母，执行位置由状态机决定。当前节点用反色材质和细线标出，保留文字和形状提示。普通图居中，超长图优先保证当前节点可读。打开详情时临时缩放，返回后还原手动视口。方向键切换，右下角适配按钮只重排视口，`F` 或 `0` 重新跟随。
- 主面板宽 735、高 440 个逻辑像素以上显示两列。左侧是搜索与任务，右侧是等待答复或最近执行任务的步骤。清单预览与任务共用稳定 ID。小窗、托盘和通知以摘要、开关或当前动作优先，保留原来的置顶和不抢焦点行为。
- 旧版以透明 WebView 叠加 Windows Acrylic。NSH 0.9.0 的 `AppView::make` 仅为无父窗口的透明视图建立 DirectComposition。浮层直接使用该顶层窗口，保留原始窗口过程处理绘制、尺寸与销毁。常驻悬浮窗先创建，避免最后一个临时顶层视图关闭触发消息循环退出。NSH 用 `WindowsBackdrop` 在内容下方创建系统背景模糊画刷，系统层同时请求 [DWMSBT_TRANSIENTWINDOW](https://learn.microsoft.com/windows/win32/api/dwmapi/ne-dwmapi-dwm_systembackdrop_type)，再叠 78% 底色。旧系统或明确关闭使用不透明视图。面板和大屏保持稳定底色，在 NSH 上画径向渐变、半透明卡和内描边。空闲时没有为材质增加逐帧刷新。

### 原生界面定向复验

Windows amd64，系统版本 10.0.26300，透明效果开启。测试宿主使用隔离数据，未替换正在使用的 Tick。以下文件保存在本机 `.shots/ui-1212/`，不入库。

| 检查 | 观察 |
|---|---|
| 玻璃效果 | 首次仅启用系统 Acrylic，即使属性 38 返回 3，交换底色后五个采样点仍无变化。再开启非客户区渲染，`glass.log` 确认底图两侧 RGB 和从 114、649 互换，前景仍不变。改用 NSH `WindowsBackdrop` 后，`brush.log` 记录通知内横向 −44、−3、0、3、44 像素处的 RGB 和分别从 93、144、149、152、203 变到 193、151、146、142、102。两侧能透出底色，交界处变化平缓。测试未保存桌面像素。同时核对通知置顶、距边缘 2px 的命中和四次重挂。仅对这个真实通知窗口做了像素测量 |
| 画面与操作 | `race-final.log` 中 27 个受影响的顶层竞态测试通过。`final/` 下 21 张图覆盖 1280×720 明暗状态图、1920×1080 等待、临时详情、空列表、960×666 多任务、窄屏英文等。离屏 PrintWindow 测试显式关闭系统玻璃，验证布局、点击、快捷键、编辑、召回与十次开关。初跑一次冷启动截得空帧，改成在 7 秒内等待画面实际出现，保留空白失败检查。独立复查首轮图后，修正了屏外卡片点击、步骤切换、空路径、浅色进度、等待原因及托盘计数 |
| 退出 | 新 DLL 的 `idle.log` 中，真实 stdio 输入关闭后约 40 ms 桥退出、停表、待续并归档，35.02 秒后原生消息循环退出。没有启动发行版守护进程 |
| 静态检查 | NSH 组件按 Cargo.lock 编译，`go vet -p 3 .`、Staticcheck 0.8.2、Go 格式和 Git 差异检查通过。竞态进程占用包含检测器及截图缓冲，不作常驻内存结论 |

在交互式 Windows 桌面复现时，先按 README 构建原生组件。`TICK_TEST_GLASS=1` 的测试会短暂显示一组不激活的小窗。录制图像与系统合成是两项独立检查。

```powershell
$env:TICK_NATIVE_SHOTS = "$PWD/.shots/ui-1212/final"
go test -p 3 -race -count=1 -timeout 150s -run '^Test(Native|Screen|Float|Tray|Menu|Submenu|Desktop|Marquee|Icon)' -skip '^Test(NativeGlass|ScreenBrowserSSE|NativeMCPIdleQuit)$' -v .
$env:TICK_TEST_GLASS = '1'
go test -count=1 -run '^TestNativeGlass$' -v .
$env:TICK_TEST_NATIVE_IDLE = '1'
go test -count=1 -run '^TestNativeMCPIdleQuit$' -v .
```

## 12 月 12 日验证

测试使用临时数据和回环端口。[README](../../README.md#开发) 记录复现方式。日志和截图保存在本机 `.shots/native-1212/`，不入库。

| 模块 | 观察与证据 |
|---|---|
| 连接和失效 | `TestBridgeDisconnectsOwnedTask` 覆盖 EOF、最后响应、输出阻塞、父进程退出而输入管道仍开着、桥被终止。TTL 用传入时间测试。`TestNativeMCPIdleQuit` 用实际时钟，关 stdin 后约 14 ms 桥退出、任务已暂停并归档，35.01 s 后窗口循环退出。见 `idle.log` |
| 主动提醒 | `TestMCPReminderStdioWhileIdle` 在子进程没有发新请求时收到提醒。用回拨的条目时间覆盖 30 分钟边界、多任务、隔离和限频。没有让真实用户任务超时 |
| 状态与接口 | Windows 定向 `go test -race` 通过 101 个顶层用例（含子进程入口）。另 3 个需环境变量的测试分别运行。`go vet`、Windows 及 Linux 构建配置的 Staticcheck、TypeScript 和协议检查通过。Linux 静态检查发现两个仅 Windows 使用的重启函数，按平台拆开后复查通过，并补跑更新相关测试。见 `race-final.log` |
| 浏览器 | 93 个相关前端用例通过。Ajv 编译 10 个 MCP 工具 Schema。真实 Chrome 在首次快照返回前推进任务，再验证回边、键盘、归档和 SSE 召回。见 `web-final.log` 和 `sse.log` |
| 窗口 | `TestNativeSurface` 创建九类窗口，输出 13 张图。验证编辑、快捷键、迁移、召回及连续 10 次关闭大屏后父子 HWND 都失效。首轮测试漏设悬浮窗初始高度，按正式入口修正后普通和竞态测试都通过 |
| 内存 | 同机 Windows amd64，两个任务、挂载悬浮窗和 1280×720 大屏。非竞态测试进程以 K32GetProcessMemoryInfo 读取私有字节。整份读入 DLL 和缓存时为 127.3 MiB，流式校验后三次为 97.4、97.5 和 97.0 MiB。最后一轮反复关闭大屏 10 次后为 97.7 MiB。见 `render-pre-stream.log`、`render-stream.log`、`render-stream2.log` 和 `render.log`。该数据只比较原生加载器，不能估算相对旧版 WebView 的降幅或长期占用 |

审查基线为工作区相对 `a4042ed` 的差异。OCR 最后一次预览共 79 个文件，51 个可审。本次检查其中 50 个相关文件（98%），跳过原有的 `docs/working/marquee-preview.html` 设计草稿。工具默认排除 28 个文件，包含 12 个默认路径、13 个不支持的扩展名、2 个删除项和 1 个二进制文件。相关测试、文档、依赖清单和移除的桌面脚本另行核对。独立复核指出了迟到写入、父进程退出、归档时序、召回残留和通知替换误点等问题，修正后增加定向回归。OCR 预览只用于界定范围。

本轮按用户选择仅运行受影响模块和原生窗口定向测试。未编译运行主程序，未验收守护进程、升级安装、真实客户端对日志的响应、实际多屏 DPI、托盘点击、声音、Windows ARM64 和远端 CI。没有可比的人工定位耗时。

## 12 月 10 日的实现范围

1. **后端状态机与形式化验证（`statemachine.go` / `store.go` / `api.go` / `mcp.go` / `cli.go`）**
   - `Session` 新增 `StateMachine`（`States` / `Transitions` / `Initial` / `Current` / `History` / `Source`），`Item` 新增 `StateID`。
   - `validateStateMachine` 在写入与迁移前静态核对：唯一状态 ID、`initial`/`current` 有效、引用完整性、从 `initial` 全图可达、至少存在一个 `terminal`/`error` 终态、非终态无死锁出边、`(from, event)` 确定性。
   - 未显式传 `stateMachine` 时，通过 `deriveStateMachine` 确定性退化为线性状态机（兼容纯文本清单与 `# 分组` 旧清单）。
   - 新增 `tick_transition` MCP 工具、`POST /api/sessions/{id}/transition` HTTP 接口及 `tick transition` CLI 子命令。

2. **短周期自动归档与双向回调（`archive.go` / `callbacks.go` / `main.go` / `desktop_*.go`）**
   - `AutoArchive` 在桌面模式与 `-headless` 下统一启用 30s 调度：整组结束后 **3 分钟**、主任务已结束而未收尾子分支静默 **15 分钟**自动归档（仍跳过近期活动、等待、受阻与明确 `paused` 任务）。桌面设置改以 `NoAutoArchive` 默认开启。
   - 任何 Agent 进展、状态迁移或通知命中已归档会话时，`unarchiveWithReason` 自动解除归档、向 `/api/stream` 广播 `recall` 事件并派发出向回调。
   - `CallbackManager`（`callbacks.go`）在 `Store.mu` 锁外通过 128 容量有界队列异步投递 `state.transition`、`session.waiting`、`session.blocked`、`session.ended`、`session.archived`、`session.recalled`，提供 `GET/POST /api/callbacks`、`DELETE /api/callbacks/{id}`、`GET/PUT /api/archive/policy` 与 `GET /api/diagnostics`。

3. **无侧栏可视化状态机大屏（`web/state-machine.js` / `web/index.html`）**
   - 完全移除 `.scr-side` 与 `.cv-rail`（侧栏占用 `0px`），改由顶栏任务切换胶囊（`.cv-task-pill`、`[` / `]` 切换，`T` 打开 `.cv-tasks-pop`）与归档胶囊（`.cv-archive-pill` 打开 `.cv-archived-pop` 支持手动召回）及居中 `.cv-recall-pill` 自动召回提示条承担导航与召回。
   - 抽出纯模块 `web/state-machine.js`（`// @ts-check` + JSDoc 类型）提供拓扑分层布局、跨列回边与自环弧线几何及 `inspectStateMachine` 运行期不变量哨兵，辅以 `tsconfig.json` 与 `scripts/check_contracts.mjs` 写入 `.github/workflows/ci.yml`。
