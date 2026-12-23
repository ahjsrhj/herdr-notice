# herdr-notice

`herdr-notice` 是一个零 CGO 的单二进制守护进程：监听 `hc events --json`，按规则判断主 Agent、子 Agent 与普通 Shell 的状态，将重要变化通过 Bark 推送到 iPhone，并自动镜像到 Apple Watch。

## 特性

- 主 Agent 完成、阻塞、出错、异常退出与失联通知。
- 子 Agent 异常、阻塞与静默卡住兜底；子 Agent 正常结束保持静默。
- 默认 `local` 多机防重：每台机器只负责本机终端，避免中心机与逐机实例重复通知。
- 支持 `herdr.notice` 标签覆盖：`mute`、`stuck-only`、`all`。
- 首帧快照、重连快照与心跳不会补发历史通知。
- 有界发送队列、多 Bark endpoint、指数退避与独立重试；日志与错误不输出 Bark Key。
- Linux systemd user、macOS LaunchAgent、Windows 任务计划程序统一管理。

运行前请先安装并配置好 `hc` / `herdr-core`；`herdr-notice` 不负责部署它们。

## 安装与更新

下面两条命令同时用于首次安装和后续更新。

### Linux / macOS 一行安装/更新

```sh
curl -fsSL https://github.com/ahjsrhj/herdr-notice/releases/latest/download/install.sh | sh
```

### Windows 一行安装/更新

```powershell
powershell -c "irm https://github.com/ahjsrhj/herdr-notice/releases/latest/download/install.ps1 | iex"
```

安装脚本优先从 GitHub `releases/latest` 的重定向地址解析最新版本，失败时再尝试 GitHub API；若两者都无法解析，则直接从 `releases/latest/download` 下载并用 `checksums.txt` 校验。解析到版本时，会与已安装的 `herdr-notice version` 比较：

- 已是相同版本时打印最新版本并跳过下载。
- 有新版本时下载对应平台二进制，使用 Release 中的 `checksums.txt` 校验 SHA-256，再原子替换。
- 首次安装且配置文件不存在时自动进入交互式 `herdr-notice init`；Linux / macOS 会从 `/dev/tty` 读取交互输入。
- 已有配置时保留配置，不重跑初始化，并自动尝试重启正在运行的守护进程；自动重启失败时会给出 `herdr-notice service restart` 提示。
- Linux / macOS 默认安装到 `~/.local/bin/herdr-notice`；Windows 默认安装到 `%LOCALAPPDATA%\herdr-notice\herdr-notice.exe`。

重复执行上面的安装命令即可检测并升级到最新版本。

### 强制重装与指定版本

Linux / macOS：

```sh
curl -fsSL https://github.com/ahjsrhj/herdr-notice/releases/latest/download/install.sh | sh -s -- --force
curl -fsSL https://github.com/ahjsrhj/herdr-notice/releases/latest/download/install.sh | sh -s -- --version v0.1.0
```

Windows PowerShell：

```powershell
& ([scriptblock]::Create((irm https://github.com/ahjsrhj/herdr-notice/releases/latest/download/install.ps1))) -Force
& ([scriptblock]::Create((irm https://github.com/ahjsrhj/herdr-notice/releases/latest/download/install.ps1))) -Version v0.1.0
```

两套脚本也支持环境变量 `HERDR_NOTICE_VERSION`、`HERDR_NOTICE_FORCE=1` 与 `HERDR_NOTICE_NO_INIT=1`。Linux / macOS 可使用 `--no-init`，Windows 可使用 `-NoInit`，用于跳过首次安装向导。

### 本地构建与安装

Linux / macOS：

```sh
go test ./...
go build -trimpath -o herdr-notice ./cmd/herdr-notice
install -m 0755 herdr-notice ~/.local/bin/herdr-notice
~/.local/bin/herdr-notice init
```

Windows PowerShell：

```powershell
go build -trimpath -o herdr-notice.exe .\cmd\herdr-notice
New-Item -ItemType Directory -Force "$env:LOCALAPPDATA\herdr-notice" | Out-Null
Copy-Item .\herdr-notice.exe "$env:LOCALAPPDATA\herdr-notice\herdr-notice.exe" -Force
& "$env:LOCALAPPDATA\herdr-notice\herdr-notice.exe" init
```

构建全部六个发布目标（`linux`、`darwin`、`windows` 的 `amd64`/`arm64`）并生成校验文件：

```sh
./scripts/build-all.sh
```

产物位于 `dist/`，校验文件为 `dist/checksums.txt`。脚本使用 `CGO_ENABLED=0`，并通过 ldflags 注入 `main.version`、`main.commit`、`main.buildDate`。

## 初始化

```sh
herdr-notice init
```

交互式向导依次执行：

1. 选择 Bark 服务器：官方 `https://api.day.app`（默认）或自建服务器。
2. 输入 Bark API Key。也可以直接粘贴完整 Bark URL，程序会自动拆分服务器、路径前缀与 Key；空值会重新提示。
3. 确认本机设备名（默认 hostname，直接回车沿用）。
4. 选择多机范围：`local`（默认，推荐，多机不重复）或 `all`。
5. 设置子 Agent 静默卡住超时分钟数（默认 `10`，填 `0` 关闭）。
6. 原子写入配置文件。
7. 询问是否立即发送测试通知验证手机和手表（默认 `Y`）。
8. 询问是否立即安装并启动开机自启守护进程（默认 `Y`）；Linux 会提示 `loginctl enable-linger`。

非交互式示例（适合脚本）：

```sh
herdr-notice init --non-interactive \
  --bark-key "$BARK_KEY" \
  --bark-server "https://api.day.app" \
  --machine-name "$(hostname)" \
  --scope local \
  --stuck-timeout 10 \
  --send-test=false \
  --install-service=false
```

`--bark-key` 也接受完整 Bark URL；`--send-test=true` 会立即验证推送，`--install-service=true` 会安装并启动守护进程。

## 配置路径

- Linux / macOS：`~/.config/herdr-notice/config.toml`
- Windows：`%APPDATA%\herdr-notice\config.toml`
- Windows 兼容读取：主路径不存在时检查 `%USERPROFILE%\.config\herdr-notice\config.toml`

读取优先级为 `--config` > `HERDR_NOTICE_CONFIG` > 平台主路径（Windows 再回退兼容路径）。`init` 始终写入平台主路径（或显式 `--config` / 环境变量指定的位置）。配置以 `0600` 权限原子写入；完整示例见 `configs/config.example.toml`。

## 核心规则

### 角色与通知

- **主 Agent**：`working -> done` 或 `working -> idle` 且工作周期达到 `min_working_seconds`（默认 15 秒）时发送 `active`；进入 `blocked` 后默认先等待 10 秒确认窗口，仍阻塞才发送 `timeSensitive`；`error`、异常退出或 `lost` 立即发送 `timeSensitive`；正常退出和 `reason=killed` 不通知。
- **委托中的主 Agent**：`suppress_main_done_with_active_subagents = true`（默认）时，只要仍有运行/未停止的子 Agent（含多级后代），主 Agent 的停止与正常完成补报会暂缓通知；待后代全部停止后，下一次停止才发送最终完成通知，并按首次委托开始计算总耗时。主 Agent 的 `blocked` 仍遵守确认窗口，`error`、异常退出和 `lost` 立即通知。
- **子 Agent**：`done`、`idle`、正常退出与 `reason=killed` 永不通知；进入 `blocked` 后默认等待 10 秒确认窗口；`error`、异常退出与 `lost` 发送 `timeSensitive`。连续无活动超过 `subagent_stuck_timeout_minutes`（默认 10，`0` 关闭）时，引擎仅在当前状态仍为 `working` 时按需执行 `hc read` 读取完整屏幕快照（去除 ANSI、归一化行尾空白，不复用通知正文的 3 行/280 字摘要）：首次建立屏幕指纹基线，下一巡检周期完整屏幕仍不变才确认卡住；屏幕变化会刷新活动时间，终端消失/退出或读取错误会保守取消或延后，确认后的提醒遵守冷却时间。
- **普通 Shell**：默认静默，不凭空推断 blocked/error。
- 角色判定顺序：`herdr.subagent=true` 或存在 `parent` 为子 Agent；无 `parent` 且曾持有 Agent status 为主 Agent；其余为普通 Shell。

`blocked_auth_confirmation_seconds`（沿用历史字段名）控制所有需要用户处理的 `blocked` 状态（`permission`、`question`、`auth` 及未知 kind）的确认窗口，默认 `10`，设为 `0` 表示立即通知。窗口内状态恢复、切换为其他 blocked 原因、终端退出/移除，或同步快照不再显示同一 blocked 状态时会取消待发通知；重复的同一状态不会重置计时器。这样首次启动时的信任文件夹确认、授权、提问或登录在用户及时处理后不会再发送通知。

### 多机防重

- `scope = "local"` 是默认值。每台机器各运行一个实例，只处理不含 `/` 的本机终端，不处理 `box/t7` 这样的远端镜像。
- `scope = "all"` 只应在一台中心机运行，用于监听所有挂载机器。`machines.allow` 为空表示不限制，`machines.deny` 始终优先。
- 不要在同一组机器上同时启用中心 `all` 和逐机 `local`，否则会重复通知。

### 通知冷却与静默汇总

- 同一来源机器（本机 `machine_name`/hostname 或远端终端地址前缀）两次通知之间的最小间隔由 `notification.cooldown_seconds` 控制，默认 `60` 秒，设为 `0` 关闭冷却。所有由 Engine 产生的通知（包括紧急/高优先级、`blocked`、卡住和 Shell 通知）都受该限制；`herdr-notice test` 直接发送，不受冷却影响。
- 冷却期内到达的通知保留在内存中，不会在冷却到期时自动补发；冷却结束后的下一条通知会作为触发点，把静默期保留的消息与本次通知合并成 1 条汇总发送。
- 单条首发（没有待发消息）保持原通知不变。汇总保留批次中最高的 Bark Level（`critical` > `timeSensitive` > `active` > `passive`）及对应提醒属性（`sound`、`call` 等），按优先级和最新时间排序，相同 `terminal+kind+state` 折叠并标注重覆次数，超过展示条数/长度时保留“另有 N 条”省略计数。
- 每台机器最多保留 64 个折叠条目；超出时优先保留更高优先级和更新的条目，其余计入省略计数。冷却状态和待发内容仅存在于内存，进程重启后不会保留。

### `herdr.notice` 标签覆盖

- `mute`：抑制该终端全部通知，包括卡住兜底。
- `stuck-only`：只允许子 Agent 静默卡住通知。
- `all`：普通 Shell 的显式通知开关；正常结束且退出码为 0 发 `active`，异常退出或 `lost` 发 `timeSensitive`。

`all` 不会突破硬约束：子 Agent 的 `done`、`idle`、正常退出和 `reason=killed` 仍然不通知。

### 摘要与可靠性

正文优先级为 `status.msg` → `status.title` → `hc read <terminal> --lines 15`（2 秒超时，摘要保持最后 3 条非空行/280 字上限）→ 固定降级文本；仅当标题完整显示在最终 subtitle 中且正文与其完全相同时才去重，超过 60 字、多行标题或因项目名/终端地址导致 subtitle 总长 120 字截断时保留正文。通知通过有界队列发送，支持多 endpoint 独立重试；进程退出时会在宽限期内尽量排空队列。派发和最终发送会记录 INFO 级审计日志（终端、类型、状态、标题、静默时长、触发原因和结果），Bark Key 与完整 endpoint URL 不会出现在日志、错误或 `status` 输出中。

## 命令

```text
herdr-notice run [--config PATH] [--verbose]
herdr-notice init [--config PATH] [--non-interactive] [选项]
herdr-notice test [--config PATH] [--kind done|stuck|all]
herdr-notice status [--config PATH] [--json]
herdr-notice service <install|uninstall|start|stop|restart|status> [--config PATH]
herdr-notice version
```

- `run`：前台运行，监听 `SIGINT` / `SIGTERM`，收到信号后停止接入并排空通知队列。
- `test`：同步发送测试推送；默认发送一条主 Agent 完成和一条子 Agent 卡住通知。
- `status`：显示配置路径、设备名、scope、脱敏 Bark endpoint、守护进程状态；`hc` 可达时展示经引擎识别后的终端、角色和生效策略。
- `service`：安装、卸载、启动、停止、重启或查看守护进程。`uninstall` 不会删除二进制和配置。
- `version` / `--version`：显示版本、commit、buildDate 与 `os/arch`。

Linux 无登录会话也需要运行时，请执行：

```sh
loginctl enable-linger "$USER"
```

守护进程管理示例：

```sh
herdr-notice service install
herdr-notice service status
herdr-notice service restart
herdr-notice service stop
herdr-notice service uninstall
```
