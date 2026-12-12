# Tick

Tick 记录本机 agent 的会话进度并发送通知，运行在 Windows 上。Claude Code、Codex、Cursor、Kiro 等 agent 开工时登记一份清单，做完一项勾一项；需要你拍板、卡住或做完时发通知。所有会话显示在一个置顶小窗里。一个对话对应一个会话，子 agent 挂在主会话下面。

当前源码的 Windows 桌面使用 [Native Shell](https://nsh.dev/zh-CN/docs/windows/)。Go 和 Rust 原生组件打包成一个 `tick.exe`，首次使用桌面时会把匹配架构的组件解到 `%LOCALAPPDATA%\Tick\native`。已发布版本的界面可能不同。

- HTTP API、SSE 推送和 MCP 服务（`/mcp`），只监听 127.0.0.1；
- 给只能跑 shell 的 agent 用的命令行子命令；
- Windows 托盘、置顶悬浮窗、原生面板、大屏、右下角提醒卡和提示音；
- 安装到各个 agent（`tick install`）、自动更新、崩溃自动重启。

## 快速开始

1. 从 [Releases](https://github.com/ZZray/agent-tick/releases/latest) 下载 `tick-windows-amd64.exe`（ARM 设备选 `arm64`）。
2. 在下载目录运行：

   ```powershell
   .\tick-windows-amd64.exe install --dry-run   # 先看会改哪些文件
   .\tick-windows-amd64.exe install             # 安装并启动
   ```

3. 重开 agent，在对话里说“用 tick 记录进度”，或者直接 `@tick`。

## 桌面与通知

用悬浮窗查看执行中的步骤和进度。点击一行展开清单，点击右侧箭头可以把任务单独钉在桌面。拖动完整悬浮窗两边可以调整宽度。`Ctrl+Alt+T` 显示或收起窗口，`Ctrl+Alt+←/→` 切换任务。

面板宽度足够时，右侧显示一份清单预览。等待答复的任务优先，其次是正在执行的任务。点击预览中的步骤即可查看备注、结果和证据。进度按已完成和已跳过的步骤合计，状态机的当前位置单独标出，重试时仍能看清尚未完成的工作。

Windows 11 22H2 及以上版本的悬浮窗、独立任务、托盘菜单和通知使用 NSH 的 Windows 背景模糊画刷和系统亚克力背景，实际效果受系统透明效果设置影响。启动前设置环境变量 `TICK_NO_GLASS=1` 可关闭，下一次启动生效。面板与大屏使用自绘背景。默认强调色为柠黄，已有的显式主题选择继续生效。

右击托盘图标，在「显示与通知」中调整主题色、明暗、紧凑模式、贴边、自动归档、提示音、通知时长、屏幕跑马灯等设置。设置较多时可以滚动。自定义声音放在 `%APPDATA%\Tick\sounds` 下，使用 WAV 文件。开启勿扰会暂停弹窗和声音，仍可从「消息」查看记录。等你回复的消息会优先显示。

## 工具断开和进度提醒

- 工具通过 `tick mcp` 接入时，关掉输入管道或退出父进程会触发断开。正在执行或规划的任务转为待续、暂停计时。自动归档打开时会同时收起，记录仍在。明确等人答复、受阻、已暂停或已结束的任务保留原状。
- 只有 MCP 自动拉起的实例会在最后一个连接断开、请求结束且没有仍需处理的任务后自动退出。空闲宽限期 30 秒，每 5 秒检查一次。手动启动或主动操作过的桌面会保留。HTTP 客户端应在退出前发送 `DELETE /mcp`。失联兜底时间分别为 stdio 90 秒和 HTTP 1 小时。
- 已接入的工具可以用 `tick_list` 查找原任务，用 `tick_show` 确认，再用 `tick_item status=doing` 继续。30 分钟没有更新的执行项会触发[进度提醒](docs/knowledge/agent-reminders.md)，提醒只发送给持有任务的连接。客户端是否把日志交给模型取决于客户端实现。

## 出错时

- **崩溃自动重启：** 桌面模式下 `tick.exe` 分成守护进程和干活的子进程。子进程崩溃、被结束或界面线程卡死时，守护进程按 1、2、5、10、30 秒的间隔重启它；10 分钟内崩溃 5 次就停下来弹窗提示，不再反复重启。崩溃时的错误输出（Go 的 panic 堆栈）追加到 `%APPDATA%\Tick\crash.log`，超过 1 MB 只留后一半。从托盘退出是正常退出，不会被重启。
- 桌面提示缺少 NSH 组件时，按开发步骤先生成对应架构的 DLL，再编译 Go 程序。`-headless` 不加载桌面。
- **数据：** 会话数据先写临时文件再改名替换，写到一半崩溃不会损坏 `sessions.json`。
- **日志：** `%APPDATA%\Tick\tick.log` 记启动和报错，也记发生过的事，每行带时间（含小数秒）和标签，超过 2 MB 只留后一半。排查“谁对哪个会话做了什么”时按标签搜：
  - `[mcp]` 连接、断开、每次工具调用：`conn` 是连接号（没带会话头的客户端是 `-`），带客户端名、会话、`status`/`n` 这类参数和来源端口。来源端口可以用 `Get-NetTCPConnection -RemotePort <端口>` 对上是哪个进程在连。
  - `[api]` 命令行和页面发来的写请求，`(界面)` 表示来自 Tick 自己的页面。
  - `[会话]` 登记、状态变化（`waiting → running` 等）。
  - `[通知]` 新通知、已读、过期。
  - `[贴边]` 松手时离四条边的距离和吸附阈值、收起、展开。
  - 日志可能包含标题、目录和参数摘要，分享前请脱敏。
- **未读过期：** 没读的通知放满 24 小时自动算已读；会话还在“等你 / 受阻”的，等你通知放满 72 小时才算。通知历史和会话都还在，只是不再算未读、不再闪。启动时清一遍，之后每 10 分钟一次。

## 面板

在悬浮窗或托盘里点「面板」，或执行 `tick panel [会话]`。在任务列表直接输入标题、历史标题、工具名或目录进行查找。进入任务可改标题、添加步骤、改步骤文字或备注、调整状态和查看证据。打开「归档」查找已收起的任务。浏览器面板保留高级筛选、历史与删除等入口，托盘选择「在浏览器打开」即可进入。桌面不会加载内嵌浏览器。

## 大屏模式

用悬浮窗或托盘的「大屏」打开独立窗口。优先使用第一块扩展屏，没有扩展屏时用悬浮窗所在屏幕。桌面服务也接受 `POST /api/desktop/screen`，请求体为 `{"on":true}` 或 `{"on":false}`。浏览器可单独访问 `http://127.0.0.1:7357/?view=screen`。

状态图从左向右显示阶段，重试路径从上方返回。点击节点查看绑定步骤、证据、出口事件和迁移历史。普通清单自动生成状态图。需要分支、等待或重试时，按[协议](AGENT_PROTOCOL.md)提供 `state_machine`。

| 原生大屏操作 | 效果 |
|---|---|
| `[`、`]` 或左右方向键 | 切换任务 |
| `T` 或顶栏「任务」 | 展开或关闭临时任务列表 |
| 「等你」与「归档」 | 定位等待答复的任务，或召回已归档任务 |
| 拖动画布、滚轮缩放 | 暂停跟随，缩放范围 25% 到 250% |
| `F` 或 `0` | 恢复自动跟随，按可用空间适配当前图 |
| `Esc` | 先关闭浮层，再退出大屏 |

自动归档默认开启。整组结束并静默 3 分钟后收起。主任务已结束、仅剩静默分支时等待 15 分钟，每 30 秒检查一次。近期有活动、等待答复、受阻、待续和仍由 MCP 工具执行的分支受到保护。断线处理独立检查每张任务，不连带归档其他工具的工作。详见[设计和验证记录](docs/knowledge/screen-state-machine-impl-20261210.md)。

## 安装与更新

```powershell
tick.exe install --dry-run   # 列出要做的事，不改文件
tick.exe install             # 复制程序、给本机已装的 agent 写 skill 和 MCP 配置，然后启动 Tick
tick.exe uninstall           # 撤掉 skill 和 MCP 配置（会话数据不删）
tick.exe update              # 检查并更新
tick.exe version             # 当前版本和更新源
```

`install` 不需要任何配置：

- 程序复制到 `%LOCALAPPDATA%\Programs\Tick\tick.exe`，所有配置都指向这里。旧版正在运行、文件被占用时沿用旧文件，提示你退出后再装或用 `tick update`。
- 只给本机装了的 agent 配，依据是配置目录是否存在：Claude Code、Codex、Kiro、Cursor、Gemini CLI，以及通用的 `~/.agents`。
- 每个 agent 得到两样东西：
  - **skill**（`skills/tick/SKILL.md`）：写明怎么登记清单、勾选、通知和派子 agent；
  - **MCP**：stdio 方式（`tick.exe mcp`），服务没开时自动拉起。Claude Code 通过 `claude mcp add --scope user` 添加，其余直接改配置文件。
- 改已有配置前先备份成 `*.bak-tick-时间`；已经配过 tick 的跳过；不是标准 JSON 的文件（比如带注释）不改，会提示你手动加。

自动更新：

- 更新源是本仓库的 GitHub Releases，校验 SHA256 通过才替换；校验不过时原程序不动。
- 启动 1 分钟后检查一次，之后每 12 小时检查一次。托盘里可以手动检查，也可以关掉自动更新。
- GitHub 接口被限流（未登录每个出口 IP 每小时 60 次，走代理时常见）时，改从 Releases 网页的跳转拿最新版本号，不影响更新。
- 新版下载好后，等到没有会话在跑时才重启：子进程用退出码通知守护进程，守护进程用新文件重新启动。
- 自己编译、没有设置更新源的版本不会自动更新。

## 接入 agent（手动）

用了 `tick install` 就不用手动配。想自己配，浏览器面板里的“接入 agent”可以复制下面这些配置，里面是本机的实际地址：

```text
Claude Code：  claude mcp add --transport http tick http://127.0.0.1:7357/mcp
Cursor / Kiro：{"mcpServers": {"tick": {"url": "http://127.0.0.1:7357/mcp"}}}
Codex：        [mcp_servers.tick]
               url = "http://127.0.0.1:7357/mcp"
只支持 stdio： {"mcpServers": {"tick": {"command": "C:\\path\\to\\tick.exe", "args": ["mcp"]}}}
```

MCP 初始化时会把用法交给 agent：开工写清单、逐条勾选、需要你时通知、做完写总结。agent 名称从客户端信息自动识别。完整约定见 [AGENT_PROTOCOL.md](AGENT_PROTOCOL.md)，服务启动后也能从 `/protocol` 读取，其中有不用 MCP 时的 HTTP 接口。

## 另一台电脑上的 agent

从 0.5.17 起，在显示 Tick 的电脑启动 `tick gateway --listen <本机局域网IP>:7358 --token-file <私有令牌文件>`，另一台电脑的 agent 即可通过 `http://<Tick电脑IP>:7358/mcp` 携带 Bearer 令牌上报任务，远端无需安装 Tick。

网关只提供 MCP；会话数据和窗口仍在原电脑，网页与桌面管理接口保持本机访问规则。启动方式、令牌保存和 Codex/Cursor/Kiro 配置见[远端接入说明](docs/knowledge/remote-agents.md)。

## 命令行

没接 MCP、只能跑 shell 的 agent 用同一个 `tick.exe`。中文参数直接传，不经过 JSON，所以不会遇到 PowerShell 5.1 的编码乱码：

```powershell
$sid = tick.exe start "修复重连后状态不刷新" "复现" "修复" "编译验证" --agent codex --ext <对话ID> | Select-Object -First 1
tick.exe doing $sid 1
tick.exe done $sid 1 --note "本机复现，日志键 session.refresh"
tick.exe wait $sid --note "要推送到 dev1 吗？"
tick.exe finish $sid --summary "改了 2 个文件，单测 3/3，未上真机"
# 派子 agent 时把 $sid 交给它，它登记时加 --parent $sid
```

`start` 输出的第一行是会话 ID；其他写操作只输出一行（会话、状态、进度），要看完整清单用 `tick show`。`tick.exe` 是窗口程序，PowerShell 里要把输出接到管道（`| Select-Object -First 1`、`| Out-String`）才拿得到，直接写 `$x = tick.exe …` 或 `(tick.exe …)[0]` 拿到的是空值。全部子命令见 `tick.exe help`。退出码：0 成功，1 用法或接口错误，2 连不上 Tick。

## 计时口径

- **条目耗时：** 从 doing 到 done 的累计时间；会话处于等你、受阻或已结束时暂停。
- **会话总耗时：** 从登记到结束。结束后同一对话又来了新任务、会话被重新打开时，中间空着的时间不算。
- **等你：** 处于 waiting / blocked 的累计时间。
- **干活：** 总耗时减去等你。

## 安全

- 只绑定 127.0.0.1，并校验 `Host` 头，防 DNS rebinding。
- 写请求必须是 `application/json`；带 `Origin` 时必须是本机地址，防别的网页跨站提交。
- **没有鉴权**：本机任何进程都能读写会话和发通知。不要在清单和通知里写密钥。
- 链接只接受 `scheme://`，拒绝 `javascript:`、`data:`、`file:` 等；打开链接时宿主侧会再查一遍。
- 不写系统通知相关的注册表。勾选“开机启动”会写 `HKCU\...\Run\Tick`。

## 数据与参数

| 参数 / 环境变量 | 默认值 | 作用 |
|---|---|---|
| `-port` / `TICK_PORT` | 7357 | 端口（命令行子命令和 `tick mcp` 只认 `TICK_PORT`） |
| `-data` / `TICK_DATA_DIR` | `%APPDATA%\Tick` | 数据目录：会话 `sessions.json`、窗口设置 `desktop.json`、日志 `tick.log`、自定义提示音 `sounds\` |
| `-headless` | 关 | 只开服务，不开托盘和窗口，在浏览器里看 |

再次运行 `tick.exe` 不会开第二份，只会把已有的悬浮窗叫出来。

## 开发

Windows 需要 Go（版本见 `go.mod`）、Rust MSVC 工具链与 Windows SDK。按目标架构先运行 `scripts/build-native.ps1`。锁文件固定 NSH 0.9.0，默认 WebView 和脚本功能关闭。Rust 产物不入库。只编译 Go 仍可运行命令行和无界面服务，缺少原生组件时桌面会给出构建提示。

```powershell
$env:CGO_ENABLED = '0'
./scripts/build-native.ps1 -Jobs 3
go build -ldflags "-H windowsgui -s -w" -o tick.exe .
go vet ./...
go test ./...
node --test web/*.test.cjs
```

测试覆盖：
- 会话新建与重新关联；计时（等待暂停、重开不计空档）；重发清单保留状态；删除；子会话；
- 通知生成与自动已读、agent 主动通知；
- 输入校验，Host / Origin / Content-Type 拦截；SSE 推送；持久化；MCP 全流程；
- 安装时的配置合并；
- 自动更新：版本比较、校验通过才替换（校验不过或缺资产时原文件不动）、GitHub API 限流时的网页兜底；
- 各种状态和尺寸的图标绘制。

定向测试使用临时数据、回环端口和独立测试窗口。以下示例在 Windows PowerShell 中运行，浏览器路径按本机调整。实机托盘操作、声音和多显示器仍需单独验收。

```powershell
$env:TICK_NATIVE_SHOTS = "$PWD/.shots/native"
go test -count=1 -run '^TestNativeSurface$' -v .
$env:TICK_TEST_NATIVE_IDLE = '1'
go test -count=1 -timeout 65s -run '^TestNativeMCPIdleQuit$' -v .
npm install --ignore-scripts --no-save --prefix .shots/runner playwright-core@1.56.1 ajv@8.17.1
$env:NODE_PATH = "$PWD/.shots/runner/node_modules"
$env:TICK_TEST_CHROME = 'C:/Program Files/Google/Chrome/Application/chrome.exe'
go test -count=1 -run '^TestScreenBrowserSSE$' -v .
```

推送 `vX.Y.Z` 标签会触发 `.github/workflows/release.yml`：测试、编译 amd64 和 arm64、生成 `SHA256SUMS` 并发布到 Releases。

## 许可证

[MIT](LICENSE) · [Native Shell 的 Apache 2.0 许可及版权声明](native/bin/NSH-LICENSE.txt)
