# herdr-notice 施工方案

> 文档状态：实施基线
>
> 目标协议：`hc 0.1.23`
>
> 构建基线：Go `1.26.8`，发布产物统一使用 `CGO_ENABLED=0`

本文档用于直接指导 `herdr-notice` 的编码、测试、打包和发布。文中的“必须”“不得”是验收约束，“应当”“可以”是默认实现建议。实现不得通过猜测协议字段绕过本文档列出的实测事实；与 `hc` 交互的细节必须先固化为 `hc 0.1.23` 的黄金样例测试。

## 1. 产品决策与边界

### 1.1 总体路线

- 放弃自建 iOS App 和 watchOS App。通知统一交给 Bark，由 Bark 锁屏通知自动镜像到 Apple Watch，利用震动和文字提醒用户。
- 使用 Go 编写单个可执行文件 `herdr-notice`，不依赖系统解释器运行。发布矩阵覆盖：
  - Linux：`amd64`、`arm64`
  - macOS：`amd64`、`arm64`
  - Windows：`amd64`、`arm64`
- 所有发布产物使用 `CGO_ENABLED=0` 交叉编译，避免目标机器缺少 C 运行库。
- 通过子进程运行 `hc events --json` 获取事件；只有摘要缺失时才按需运行 `hc read <terminal> --lines 15`。程序不直接连接 Unix Socket、Windows Named Pipe 或实现 `hc` 传输层，因此由 `hc` 自动兼容 Linux/macOS 的 Unix Socket 与 Windows 的 Named Pipe。
- 每个操作系统只保留一个主可执行文件。安装脚本、systemd unit、LaunchAgent plist 和 Windows 隐藏启动脚本都是部署时生成的附属文件，不是第二套应用。

### 1.2 非目标

- 不开发 Web UI、移动端 App、数据库或账号系统。
- 不负责部署 `hc`、`herdr-core` 或其远程机器挂载。
- 不在多个 `herdr-notice` 实例之间建立点对点通信。
- 不承诺通知“恰好一次”。Bark 请求在“服务端已处理但响应丢失”时重试，可能产生重复通知；实现应避免内部重复入队，并保证失败可重试。
- 不在首帧快照或重连后补推历史事件。

### 1.3 强制不变量

1. 每一条 Bark 通知都必须包含设备名。设备名不得为空，也不得通过配置关闭。
2. 默认 `scope = "local"`，不把 `address` 含 `/` 的远端镜像终端当作本机终端通知。
3. 普通 Shell 默认静默；子 agent 的正常结束、正常退出和父 `hc kill` 永远不通知。
4. 首帧快照、重连快照、15 秒心跳和 `missed` 恢复过程不得触发历史通知。
5. 日志、错误输出和 `service status` 不得泄露 Bark API Key 或完整 Bark 推送 URL。

## 2. 总体架构

```text
hc events --json
      │  JSON 行流
      ▼
协议解码器 ──► 终端归一化模型 ──► scope/machine 过滤
                                         │
                                         ▼
                             角色判定 + 状态机 + 去重/冷却
                                         │
                           ┌─────────────┴─────────────┐
                           ▼                           ▼
                    摘要异步补齐                 静默卡住巡检器
                    (status.msg/title             (子 agent 定时器)
                     → hc read 2s)
                           └─────────────┬─────────────┘
                                         ▼
                                通知决策 / 消息
                                         │
                                         ▼
                            有界发送队列 + 指数退避
                                         │
                                         ▼
                         Bark HTTP POST（多 endpoint 独立重试）
```

运行入口由四层组成：

1. **接入层**：启动和管理 `hc events --json` 子进程，解析快照、JSON-RPC 事件与心跳，负责断线重连。
2. **判定层**：维护终端状态、角色、`last_status`、`working_since`、活动时间、状态跃迁去重、冷却和卡住兜底。
3. **通知层**：生成 Watch 友好的标题、副标题和正文，异步补齐摘要，并可靠发送到一个或多个 Bark endpoint。
4. **部署层**：配置加载、交互式初始化、安装脚本和操作系统自启动管理。

各层之间只通过纯数据结构交互。接入层不得直接调用 Bark；状态机锁内不得执行 `hc read` 或网络 I/O，屏幕探测由引擎在释放锁后执行，再持锁复核状态；发送层不得反向改变终端状态。

## 3. `hc 0.1.23` 协议接入

### 3.1 已确认的协议事实

实现必须以以下行为为基线：

- `hc events --json` 第一行是非 JSON-RPC 快照：

  ```json
  {"channel":null,"seq":0,"terminals":[]}
  ```

  其中 `seq` 的实际值和 `terminals` 内容随运行状态变化。首行之后的记录才是 JSON-RPC 2.0，`method = "event"`。

- 事件集合至少包括 `status`、`turn`、`title`、`labels`、`finished`、`lost`、`restarted`、`created`、`removed`、`missed`，并有约每 15 秒一次的心跳。
- `status` 来源于 OSC 7501，状态值 `state = idle | working | done | blocked | error`；阻塞类型 `kind = permission | question | auth`；可带 `app`、`title`、`msg`、`progress`。
- `finished` 触发前，`hc` 会先发送清空 status 的事件。因此状态机不能把“清空”当作普通的 `idle`，必须缓存 `last_status` 与 `working_since`。
- `hc kill` 回收子终端时，退出原因 `reason = "killed"`。该原因与普通异常退出必须分开处理。
- 断线或收到 `missed` 后，以指数退避重连。重连后的首帧快照只重建当前状态，不补推断线期间的历史。

### 3.2 子进程启动

- 固定执行语义：`<hc.binary> events --json`。默认 `<hc.binary>` 为 `hc`，按 `PATH` 查找；配置可以写绝对路径。
- 使用 `os/exec` 的参数数组启动，不经过 `sh`、`cmd.exe` 或 PowerShell，避免终端名、路径和标签值形成命令注入。
- 标准输出专用于 JSON 行协议；标准错误单独采集到有界日志，不得混入标准输出解析。
- 一行可能因快照包含大量终端而较长。使用带上限的逐行读取器，单行上限建议 8 MiB；超过上限视为协议错误并重连，禁止无界 `Scanner` 分配。
- 每个事件携带接收时间。事件时间只用于排序和日志；判定统一使用可注入时钟，便于测试卡住、最短工作时长和冷却。

### 3.3 首帧与 JSON-RPC 解码

1. 跳过空行，第一条非空行必须能解码为快照。它不是 JSON-RPC，不能走事件分支。
2. 后续行必须能解码为 JSON-RPC 2.0，且 `method = "event"`。心跳、无法识别的未来事件和未知附加字段不得导致进程退出。
3. 用独立解码器把协议对象归一化为 `NormalizedEvent`。事件名、终端地址、父节点、标签、status、退出码和退出原因的 JSON 路径，由 `hc 0.1.23` 实际抓包形成黄金样例后锁定。不得散落字符串匹配或依赖 map 遍历顺序。
4. 已知但当前无需通知的事件仍要更新元数据或活动时间；真正未知的事件只更新连接活性并记录调试日志。
5. 第一条记录不是快照、JSON 截断、协议字段类型错误时，关闭该子进程并按重连策略处理。不能把后续第一行误认成快照。

### 3.4 进程生命周期与重连

- 子进程异常退出、EOF、协议错误、读超时或收到 `missed` 时，关闭旧管道并回收进程，再以指数退避启动新进程。建议延迟为 1、2、4、8、16、30 秒上限，并加入少量随机抖动，避免多台机器同时重试。
- 连续稳定运行一段时间（例如获得有效快照并保持 30 秒）后，才把退避重置到初值。单纯收到一个心跳不应立即清零，否则快速 EOF 会形成忙循环。
- 心跳约 15 秒一次。连续 3 个心跳周期没有任何输出（默认 45 秒）视为连接失效并重连。
- 收到 `missed` 时不能继续假设本地状态完整。应丢弃未完成的旧事件处理，重新连接并执行快照基线流程。
- 重连期间的退出、阻塞或丢失不得从快照差异中反推并补发。

### 3.5 快照重建规则

重连和首次连接使用同一套“静默重建”规则：

1. 暂停该数据源的新通知判定，防止重建过程与旧事件交叉。
2. 用快照中的终端集合替换当前终端集合；快照里消失的终端只删除，不合成 `lost`、`removed` 或异常退出通知。
3. 用快照里的标签、父节点、标题和当前 status 重建角色与状态。如果快照显示 `working`，把 `working_since` 和活动基线设为快照接收时刻，不猜测它在重连前已工作多久。
4. 把 `last_activity` 设为当前时刻，避免重连后立即触发卡住通知。
5. 不调用 `hc read`，不入队通知。
6. 把每个终端的“已观察状态”设为当前快照状态，作为后续真实状态跃迁的起点。保留尚未过期的冷却记录，但清除“待完成事件”等瞬态字段。
7. 重建完成后才恢复处理事件。此后快照中的 `working` 终端若在达到最短阈值后进入 `done` 或 `idle`，按新观察到的工作周期处理。

### 3.6 终端身份与 `hc read`

- 终端稳定键使用完整的 machine-qualified 地址，例如 `t7`、`box/t7`。不能只用 `t7`，否则不同机器上的同名终端会碰撞。
- 终端地址传给 `hc read` 时保持完整。已确认的调用形式为：

  ```text
  hc read <terminal> --lines 15
  ```

- 只在通知已判定需要发送且 `status.msg`、`status.title` 都为空时调用 `hc read`。
- 每次调用使用 2 秒超时，超时后必须终止子进程并回收，不允许遗留僵尸进程。并发读取数设有上限，默认 4。
- 读取失败、超时或输出为空不能取消通知，应使用不泄露控制字符的降级正文。

## 4. 多设备范围与设备名

### 4.1 `scope = "local"`（默认）

- 每台运行 `hc` 的机器各自运行一个 `herdr-notice`。
- 仅处理本机终端。`hc` 会聚合挂载机器的终端，因此凡 `address` 含 `/` 的终端都视为远端镜像终端，例如 `box/t7`，必须在接入层或判定层入口过滤掉。
- 过滤必须发生在调用 `hc read`、建立活动计时器和状态去重之前，确保远端终端既不通知，也不产生额外子进程。
- 该模式的目的，是让每台机器对自己的终端负责，避免多机同时监听全部终端导致重复推送。

### 4.2 `scope = "all"`（可选中心模式）

- 只在一台中心机上运行一个实例，监听该 `hc` 能看到的所有本机及已挂载机器终端。
- `machines.allow` 为空表示不设白名单；非空时只允许其中设备。`machines.deny` 始终优先于白名单。
- 过滤使用归一化后的设备名，而不是完整终端地址。白名单/黑名单只对 `scope = "all"` 生效。
- 部署文档必须明确提醒：不要在同一组机器上同时启用中心 `scope = "all"` 和逐机 `scope = "local"`，否则会重复通知。

### 4.3 设备名规则

- 本机终端的设备名：`machine_name` 非空时使用该值，否则使用操作系统 hostname。
- 远端终端的设备名：取 `address` 中第一个 `/` 之前的前缀。例如 `box/t7` 的设备名是 `box`，即使中心机配置了 `machine_name = "center"`。
- 如果 hostname 获取失败或为空，使用固定非空值 `unknown-host`，但仍需记录错误日志。通知格式化器最终还要执行一次非空断言。
- 设备名用于通知标题、机器过滤和日志。标题格式必须始终带设备名，例如 `✅ 主 Agent 完成 · devbox`。

## 5. 终端角色与通知判定

### 5.1 归一化终端状态

每个终端至少维护以下字段：

| 字段 | 含义 |
| --- | --- |
| `key` | 完整地址，如 `box/t7` |
| `machine` | 本机配置名/hostname，或远端地址前缀 |
| `parent` | 原始父节点；只有缺失或 JSON `null` 才表示无父节点 |
| `labels` | 字符串标签表 |
| `current_status` | 当前 status；清空事件后为 `nil` |
| `last_status` | 最近一次非清空 status，清空事件不得覆盖 |
| `working_since` | 最近一次进入 `working` 的时间；清空事件不得清零 |
| `delegated_started_at` | 主 Agent 因仍有活跃后代而暂缓完成通知时保留的最早 `working_since`；最终完成通知发出、主终端退出或移除后清空 |
| `last_activity` | 最近一次非心跳终端事件时间 |
| `lifecycle` | `created`/`restarted` 递增的生命周期编号 |
| `terminated` | 已因 finished、lost 或异常退出结束 |

### 5.2 角色判定顺序

每次终端元数据或 status 变化后重新计算角色，顺序固定：

1. 标签 `herdr.subagent=true`，或 `parent != null`：**子 agent**。
2. 否则，`parent == null` 且曾收到或当前持有 agent status：**主 agent**。
3. 否则：**普通 Shell**。

标签值按字符串去首尾空白并忽略大小写后与 `true` 比较。子 agent 条件优先于主 agent 条件。仅有 `turn`、`title`、`labels` 而没有 status 的终端仍是普通 Shell。

角色因标签更新而改变时，只重置该终端的“已观察状态”基线，不因为角色变化本身发通知。

### 5.3 `herdr.notice` 覆盖策略

标签 `herdr.notice` 接受 `mute`、`stuck-only`、`all`，非法值记录警告并按默认策略处理：

| 值 | 语义 |
| --- | --- |
| `mute` | 抑制该终端的全部通知，包括卡住兜底；仍维护状态，便于解除标签后继续判断 |
| `stuck-only` | 只允许子 agent 的静默卡住兜底；关闭即时通知和正常完成通知 |
| `all` | 主 agent、子 agent 仍执行各自规则；普通 Shell 从默认静默改为“显式启用”：正常结束且退出码为 0 发 `active`，非零异常退出或 `lost` 发 `timeSensitive` |

`all` 不得突破“子 agent 的 done、idle、正常退出、`reason = killed` 永不通知”的硬约束。普通 Shell 没有 agent status，无法产生 blocked/error 语义，因此 `all` 也不凭空推断这些状态。

### 5.4 主 agent 规则

| 跃迁或事件 | 条件 | 通知 |
| --- | --- | --- |
| `working -> done` | 同一工作周期持续达到最短阈值，默认 15 秒 | 立即发 `active` |
| `working -> idle` | 同一工作周期持续达到最短阈值，默认 15 秒 | 立即发 `active` |
| 进入 `blocked` | permission、question、未知 kind | 立即发 `timeSensitive` |
| 进入 `blocked/auth` | 默认持续 10 秒确认窗口后仍为 auth | 发 `timeSensitive` |
| 进入 `error` | 任意 error | 立即发 `timeSensitive` |
| 异常退出 | `reason != "killed"` 且 `exit_code != 0` | 立即发 `timeSensitive` |
| `lost` | 主 agent 尚未终止 | 立即发 `timeSensitive` |
| 正常退出 | 正常 finished 或 `exit_code = 0` | 不通知 |
| 被 `hc kill` | `reason = "killed"` | 不按异常退出通知 |

最短阈值由 `min_working_seconds` 控制，默认 15，允许设为 0。`working_since` 在首次进入 `working` 时设置；清空 status、`turn`、`title`、`labels` 和心跳都不能重置它。只有离开工作周期并再次进入 `working` 才创建新的工作周期。

`blocked/auth` 的确认窗口由 `blocked_auth_confirmation_seconds` 控制，默认 10 秒，允许设为 0 表示立即通知。进入 auth 后先挂起通知；窗口内离开 `blocked/auth`、切换为其他 blocked kind、终端 finished/lost/removed，或快照同步后不再处于 auth 时立即取消。重复的同一 auth 状态不重置计时器；到期时再次校验终端、生命周期、当前状态和策略，仍处于同一次 auth 周期才进入原有去重、冷却和发送流程。其他 blocked 类型不受影响。

当 `suppress_main_done_with_active_subagents = true`（默认）时，主 Agent 的 `working -> done`、启用 `notify_on_idle` 时的 `working -> idle` 以及正常 `finished` 补报都要先检查其所有后代终端（沿 `parent` 链递归，兼容 `scope = "all"` 下的 `machine/` 前缀）。只要存在仍活跃的后代——未被移除、状态不是 `finished`，且 `status` 为空或状态为 `working`、`blocked`、`error`——就抑制本次完成通知，并把本次 `working_since` 保留到 `delegated_started_at`（已有更早值时不覆盖）。子 Agent 汇报唤醒主 Agent 后，即使最后一轮收尾不足 `min_working_seconds`，最终完成通知仍按 `delegated_started_at` 计算总耗时；发出最终完成通知或主终端退出/移除后清空该字段。主 Agent 的 `blocked`、`error`、异常退出和 `lost` 不受此抑制影响。

### 5.5 清空 status 与 `finished` 的合并判定

这是状态机最容易出错的路径，必须单独测试：

1. 收到 `working` 后记录 `last_status = working` 和 `working_since`。
2. 收到清空 status 时只把 `current_status` 置空，保留 `last_status` 和 `working_since`。
3. 随后的 `finished` 根据缓存解析结果：
   - 缓存为 `working`：按“工作后完成”处理，只有达到最短阈值才发主 agent 完成通知。
   - 缓存为 `done` 或 `idle`：按对应完成状态处理，但同样要求存在达到阈值的当前工作周期。
   - 缓存为 `blocked` 或 `error`：即时通知已在进入该状态时处理（`blocked/auth` 在确认窗口后处理），不额外发“完成”通知。
   - 没有工作周期或从未观察到 agent status：不发完成通知。
4. 发过完成通知后把该终端标为已结束；重复 `finished`、随后 `removed` 不得再次通知。

完成判定若发现仍有活跃后代，则先按 5.4 的规则抑制并记录 `delegated_started_at`，不得设置 `already_notified_done`；待后代全部停止后，下一次主 Agent 完成判定才可发出最终通知。

### 5.6 子 agent 规则

| 跃迁或事件 | 条件 | 通知 |
| --- | --- | --- |
| `done`、`idle` | 任意 | 永不通知 |
| 正常退出 | `finished` 或 `exit_code = 0` | 永不通知 |
| 被父进程回收 | `reason = "killed"` | 永不通知 |
| 进入 `blocked` | 当前 kind 为 permission、question、未知 kind | 立即发 `timeSensitive` |
| 进入 `blocked/auth` | 默认持续 10 秒确认窗口后仍为 auth | 发 `timeSensitive` |
| 进入 `error` | 任意 error | 立即发 `timeSensitive` |
| 异常退出 | `reason != "killed"` 且 `exit_code != 0` | 立即发 `timeSensitive` |
| `lost` | 子 agent 尚未终止 | 立即发 `timeSensitive` |
| 静默卡住 | 启用兜底，连续无活动达到配置分钟数 | 发 `timeSensitive` |

为兼容后续 `hc` 版本，若未来出现未知的 `blocked.kind`，默认按 `timeSensitive` 处理并记录警告，而不是静默丢弃。未知 kind 不能被当作普通 Shell 处理。

### 5.7 子 agent 静默卡住兜底

- 配置键为 `subagent_stuck_timeout_minutes`，默认 10 分钟；设为 0 表示完全关闭。
- 目的不是替代 OSC 7501，而是捕获没有 status 上报的死锁、子进程仍在但不再产生事件，以及首次进入目录时的 trust 弹窗。
- 只对未终止、未 `mute`、当前角色仍为子 agent，且 `current_status != nil && normalize_state(current_status.state) == "working"` 的终端启用；不得回退到陈旧的 `last_status`。
- `last_activity` 在 `created`、`restarted`、`status`、`turn`、`title`、`labels`、`finished`、`lost` 等真实终端事件到达时刷新；心跳、连接读超时和后台重试不得刷新它。
- 只有 `now - last_activity >= timeout` 后才按需在引擎锁外执行 `hc read <terminal> --lines N` 获取完整可读屏幕快照。快照去除 ANSI 转义并归一化行尾空白，不套用通知正文的 3 行/280 字摘要限制，再计算 SHA-256 指纹；生产 reader 通过可选的 `ScreenSnapshotReader` 能力走完整屏幕路径，仅实现基础 `ScreenReader` 的外部/测试 reader 回退到摘要读取以保持兼容。
- 首次探测只建立屏幕指纹基线，不立即通知；经过至少一个巡检确认间隔后，完整屏幕内容发生变化则刷新 `last_activity` 和基线，只有连续两次探测内容完全相同且锁内复查仍为活跃的 `working` 子 agent 时才通知。
- 探测期间收到新的 hc 事件、状态切出 `working`、终端被重建/移除，或 `hc read` 报告终端不存在/已退出时取消本次通知；瞬时读取错误记录日志并清空基线，必须重新完成两次成功探测，避免误报。
- 当前状态已经是 `idle`、`done`、`blocked`、`error` 或已清空时不由该巡检器推断卡住；它们分别按正常结束、即时异常或状态机规则处理。
- 重连快照把活动时间重置为当前时刻，避免把服务停机时间误算为卡住时间。
- 首次触发后进入该终端的“卡住状态”。只要仍处于相同无进展状态，后续提醒必须经过 `stuck_cooldown_seconds`（默认 300 秒）并再次确认屏幕仍与基线一致；收到新活动、状态改变或终端结束后清除卡住状态。
- `herdr.notice=stuck-only` 时只保留这条路径；`mute` 连这条路径也关闭。

## 6. 去重、冷却与事件合并

### 6.1 跃迁去重

- 判定以“该终端上一次已确认的归一化状态”与“本次状态”比较，不按收到的事件条数判断。重复的 status 更新、心跳和元数据事件不能再次触发同一跃迁。
- 即时通知键至少包含：完整终端地址、生命周期编号、通知类别、目标状态、阻塞 kind。这样不同机器、重启后的新生命周期、不同阻塞类型不会互相吞掉。
- 普通完成通知按工作周期去重。一个 `working_since` 对应至多一次 `active` 完成通知；重复 `finished` 不得再次入队。
- 已因 `lost` 或异常退出标记结束的终端，后续 `removed`、重复 `finished` 不再通知；新 `created`/`restarted` 才创建新生命周期。
- 状态跃迁去重与发送队列重试是两件事。同一条已创建消息在队列中重试时，应复用同一内部消息 ID，不能回到判定层重新生成事件。

### 6.2 同卡住状态冷却

- 默认冷却为 300 秒，作用于相同终端的相同卡住指纹：角色、状态/无状态、`blocked.kind` 或卡住原因。
- 冷却期内相同指纹的重复 `blocked`、重复 `error` 或持续卡住巡检只记调试日志，不再入队。
- 状态真正离开再重新进入，或标签/角色改变时，旧指纹失效；这属于新的状态进入，但仍需经过普通跃迁去重。
- 重连时保留尚未过期的冷却记录，避免刚恢复就重复提醒；不保留待完成工作周期和活动时间。

### 6.3 设备级通知冷却与静默汇总

- 在“摘要完成之后、Bark `Enqueue` 之前”挂载实现 Engine `Notifier` 接口的设备级装饰器；`herdr-notice test` 直接调用 Bark `Notify`，显式绕过该装饰器。
- 冷却按来源机器（本机 `machine_name`/hostname 或远端终端地址前缀）分桶，最小间隔由 `notification.cooldown_seconds` 控制，默认 60 秒，设为 0 关闭。所有 Engine 通知（包括紧急/高优先级、`blocked/auth`、卡住和 Shell 通知）统一受限。
- 设备标识必须来自结构化的 `NotificationAudit.Machine`（未截断），不能解析 `Title` 或 `Group` 反推；Engine 所有通知路径都填充 `Machine` 与 `Timestamp`，空值回退本机名或 `unknown-host`。
- 冷却状态为每台设备的内存态 `{lastSentAt, pending}`，使用可注入时钟；不同设备互不阻塞。冷却期内只入 `pending`，不启动定时器自动补发；冷却结束后的下一次通知才把 `pending` 与本次通知合并成 1 条汇总发送。
- 单条首发（无 `pending`）保持原通知不变。汇总保留批次最高 Bark Level（`critical` > `timeSensitive` > `active` > `passive`）及其 `sound`、`call` 等提醒属性；按严重度优先、最新优先排序，相同 `terminal+kind+state` 折叠并标注重覆次数。
- 每台设备最多保留 64 个折叠条目，并维护总计数与省略计数；满时优先保留更高优先级和更新的条目。正文严格受 `summary_max_lines` / `summary_max_chars` 约束，继续复用 ANSI 清理与 rune 安全截断，超出时保留“另有 N 条”省略计数。
- 只有下游 `Enqueue` 成功才更新 `lastSentAt` 并清空 `pending`；失败时保留 `pending` 且不推进冷却窗口。冷却与 `pending` 仅存内存，进程重启后丢失。

### 6.4 必须覆盖的状态序列

至少用表驱动测试覆盖以下序列：

| 序列 | 预期 |
| --- | --- |
| `working(20s) -> 清空 -> finished`，主 agent | 一次 `active` |
| `working(5s) -> 清空 -> finished`，主 agent | 不通知 |
| `working -> blocked(permission)`，主 agent | 一次 `timeSensitive` |
| `working -> blocked(question)`，子 agent | 一次 `timeSensitive` |
| 子 agent `done`、`idle`、正常退出、`reason=killed` | 均不通知 |
| 子 agent `working`、屏幕持续变化超过 10 分钟 | 不通知，刷新活动时间 |
| 子 agent `working`、屏幕连续两次探测完全不变 | 一次卡住 `timeSensitive` |
| 探测期间切出 `working`、收到新事件或 `hc read` 返回 not_found | 不通知 |
| 子 agent `current_status` 为空但旧 `last_status=working` | 不通知 |
| 同一子 agent 卡住，冷却内重复巡检 | 不通知 |
| 主/子 agent `lost` | 一次 `timeSensitive`，随后 `removed` 不重复 |
| 首帧或重连快照包含 blocked 终端 | 不通知 |
| `blocked/auth` 窗口内恢复 idle/working/done | 不通知，旧 timer 失效 |
| `blocked/auth` 持续超过确认窗口 | 仅通知一次 |
| 窗口内切换为 blocked(permission) | 取消 auth timer，permission 立即通知 |
| 心跳持续到达，子 agent 无其他活动 | 心跳不重置卡住计时 |
| 本地模式收到 `box/t7` | 不进入状态机，不调用 `hc read` |

## 7. 摘要生成与 Bark 通知

### 7.1 摘要优先级

正文摘要严格按以下顺序取得：

1. 当前或刚结束的 `status.msg`。
2. `status.title`。
3. 异步执行 `hc read <terminal> --lines 15`，总超时 2 秒。
4. 读取失败、超时或无有效内容时，使用固定降级文本，例如“终端状态已更新，详情请在 herdr 中查看”。

`hc read` 必须异步执行，不能阻塞事件读取和状态机。使用固定数量的工作协程和有界等待队列；高优先级异常通知优先获得摘要工作位。读取失败不能取消原通知。

### 7.2 文本净化

- 先移除 ANSI CSI、OSC、DCS 等转义序列，再删除除换行、制表符外的控制字符。
- 合并行内连续空白和连续空行，保留最近 2 到 3 条非空有效行。若内容来自屏幕底部，优先保留最后几行，但不要把单行提示符误当完整摘要。
- 按 Unicode rune 截断，不得切断 UTF-8 字符。默认正文上限 3 行、约 280 个字符（仅用于通知正文；卡住检测使用 5.7 的完整屏幕快照指纹）；标题和副标题分别保持短小，避免 Apple Watch 上被截成无意义前缀。
- Bark 使用纯文本字段，不把终端输出解释为 HTML 或 Markdown。

### 7.3 Apple Watch 友好格式

每条通知使用 Bark 的 `title`、`subtitle`、`body`、`group`、`level`、`sound`：

- `title`：状态图标、角色/原因和设备名。设备名是强制项。
- `subtitle`：项目/标题、终端地址、agent 标题的简短组合；缺失字段直接省略，不输出空分隔符。
- `body`：净化后的 2 到 3 行摘要。
- `subtitle`/`body` 去重以最终生成的 `subtitle` 为准：仅当正文标准化文本与 `subtitle` 中某个未被 60 字分段限制或 120 字总长限制截断的完整段完全相等时才去重。标题超过 60 字、包含多行，或因项目名/终端地址较长导致 `subtitle` 在 120 字处截断时，必须保留完整正文（仍受正文 3 行/280 字摘要限制），不得替换为通用兜底文本；`stuck` 类型去重后回退到卡住时长说明。
- `group`：默认 `herdr-notice/<device>`，让同一设备的通知聚合。
- `level`：正常完成用 `active`；阻塞、错误、异常退出、`lost`、卡住用 `timeSensitive`。
- `sound`：默认 `default`，允许配置为空以静音，但不得影响通知文本中的设备名。

示例：

```text
title:    ✅ 主 Agent 完成 · devbox
subtitle: project-alpha · t7 · 修复构建
body:     构建已通过，正在等待下一步指令。
group:    herdr-notice/devbox
level:    active
sound:    default
```

```text
title:    ⛔ 主 Agent 需要授权 · devbox
subtitle: project-alpha · t7 · permission
body:     需要允许访问工作区外的目录。
group:    herdr-notice/devbox
level:    timeSensitive
sound:    default
```

### 7.4 Bark endpoint 与请求

- 配置支持多个 endpoint，每个 endpoint 独立包含名称、服务器基址、设备 Key 和启用状态。
- 官方默认服务器为 `https://api.day.app`；自建服务可使用任意 `http` 或 `https` 基址，并允许带路径前缀。推送地址为 `<server>/push`，拼接时不得丢失自建服务路径。
- 使用 HTTP POST JSON，把 `device_key` 放在 JSON 正文中，不拼进 URL。正文包含上述 Bark 字段及 `device_key`。
- 每个 endpoint 独立发送和重试。一个 endpoint 失败不能阻塞或取消其他 endpoint；日志只写 endpoint 名称，不写 Key。
- HTTP 客户端超时默认 10 秒，不跟随跨主机重定向，避免把 Key 转发到非预期主机。自建 HTTP 地址在初始化和校验时给出明文传输警告。
- 2xx 视为成功。网络错误、超时、`408`、`429`、`5xx` 可重试；其他 4xx 为永久失败。`429` 或 `503` 带 `Retry-After` 时取等待时间与指数退避的较大值。

### 7.5 有界队列与重试

- 发送队列必须有界，默认容量 256。入队不得阻塞事件读取；队列满时优先保留 `timeSensitive`，丢弃最旧的 `active` 并记录丢弃原因。若只能丢弃高优先级消息，也必须明确记录日志。
- 初始退避默认 1 秒，每次翻倍，上限 60 秒，加入随机抖动；默认最多尝试 8 次。具体 endpoint 的重试状态互不影响。
- 正常退出时停止接收新任务，并在有限宽限期（例如 5 秒）内尽力排空队列。进程被强杀时允许丢失内存队列；启动后不补推重启前通知。
- 不实现跨进程锁或磁盘 outbox。这样可保持单二进制和无数据库部署；可靠性边界是“进程存活期间持久重试、多 endpoint 冗余、内部不重复入队”。

## 8. 配置文件

### 8.1 路径与优先级

路径是硬约束：

| 平台 | 主配置路径 | 兼容检测路径 |
| --- | --- | --- |
| Linux | `~/.config/herdr-notice/config.toml` | 无 |
| macOS | `~/.config/herdr-notice/config.toml` | 无 |
| Windows | `%APPDATA%\herdr-notice\config.toml` | `%USERPROFILE%\.config\herdr-notice\config.toml` |

实现要求：

- Linux 和 macOS 统一使用用户目录下的 `.config`，macOS 不得改用 `~/Library/Application Support`。
- Windows 先检查 `%APPDATA%\herdr-notice\config.toml`；该文件不存在时才检查兼容路径。`init` 始终写入 `%APPDATA%` 主路径。
- 选择顺序固定为：`--config` > `HERDR_NOTICE_CONFIG` > 平台主路径 > Windows 兼容路径。
- `--config` 或环境变量指向不存在的文件时必须直接报错，不得悄悄回退到默认路径。
- `init` 发现只存在 Windows 兼容配置时，应提示将配置导入并写到主路径，不能静默覆盖。
- 配置写入使用同目录临时文件、刷新和原子替换；Unix 权限为 `0600`。配置错误只输出字段路径和原因，不回显 Key。

### 8.2 完整配置示例

```toml
schema_version = 1

# 留空时使用 hostname；远端终端始终使用 address 的前缀作为设备名。
machine_name = ""

# local：每台机器只处理本机终端；all：中心机处理所有已挂载机器。
scope = "local"

min_working_seconds = 15
subagent_stuck_timeout_minutes = 10
stuck_cooldown_seconds = 300
blocked_auth_confirmation_seconds = 10
suppress_main_done_with_active_subagents = true

[machines]
# 仅在 scope = "all" 时生效；allow 为空表示不限制，deny 始终优先。
allow = []
deny = []

[hc]
binary = "hc"
heartbeat_timeout_seconds = 45
reconnect_initial_seconds = 1
reconnect_max_seconds = 30
read_lines = 15
read_timeout_seconds = 2
read_max_parallel = 4

[notification]
active_level = "active"
urgent_level = "timeSensitive"
sound = "default"
group_prefix = "herdr-notice"
cooldown_seconds = 60
summary_max_lines = 3
summary_max_chars = 280

[delivery]
timeout_seconds = 10
queue_capacity = 256
max_attempts = 8
initial_backoff_seconds = 1
max_backoff_seconds = 60

[[bark.endpoints]]
name = "primary"
server = "https://api.day.app"
device_key = "replace-with-bark-key"
enabled = true

# 多 endpoint 或自建 Bark 服务示例；启用前替换名称、地址和 Key。
[[bark.endpoints]]
name = "self-hosted"
server = "https://bark.example.com/bark"
device_key = "replace-with-another-key"
enabled = false
```

校验规则：

- `schema_version` 当前只接受 `1`；未知字段按配置错误处理，防止拼写错误被静默忽略。
- `scope` 只能是 `local` 或 `all`；`min_working_seconds`、超时和退避不得为负；卡住超时为 0 时明确关闭该功能；`blocked_auth_confirmation_seconds` 为 0 时立即通知 auth。
- `queue_capacity >= 1`，读取行数必须为正，endpoint 名称必须唯一。
- `run`、`notify --test` 和 `service install` 至少要求一个启用的 endpoint。`config validate` 可以报告该问题而不写配置。
- 服务器只接受 `http` 或 `https`，不得在 URL 中携带用户名密码。`device_key` 非空，并在日志中脱敏。
- 设备名包含逻辑不在配置中开关；格式化时始终生成非空设备名。

## 9. CLI 与交互式初始化

### 9.1 CLI 表面

```text
herdr-notice run [--config PATH]
herdr-notice init
herdr-notice notify --test [--config PATH]
herdr-notice config validate [--config PATH]
herdr-notice service install|uninstall|start|stop|restart|status
herdr-notice version
```

- `run` 在前台运行事件接入、判定和发送循环，适合调试和由服务管理器启动。
- `notify --test` 绕过状态机和冷却，发送一条明确标记为“测试通知”的 Bark 消息，用于验证锁屏和 Apple Watch。
- `config validate` 打印最终使用的配置路径和校验结果，不打印 Key。
- `--config` 和环境变量对所有读取配置的命令生效；`init` 写入后立即沿用同一目标路径。
- 收到 `SIGINT`、`SIGTERM` 或 Windows 停止事件时，停止接入新事件，取消 `hc read` 子进程，并在宽限期内排空发送队列。

### 9.2 `herdr-notice init` 向导

向导必须按以下顺序完成，默认值可直接回车接受：

1. 检测已有配置并显示实际路径。若存在，先询问覆盖、保留并退出或编辑；未确认不得覆盖。
2. 选择 Bark 服务器：
   - 官方：`https://api.day.app`
   - 自建：输入基址，可包含路径前缀。
3. 输入 Bark API Key。也允许直接粘贴完整 Bark URL：
   - 必须是 `http`/`https` URL。
   - 去掉末尾斜杠，取最后一个非空路径段作为 Key。
   - 把其父路径作为服务器基址，保留自建服务前缀，移除查询串和片段。
   - 如果解析出的服务器与刚选择的不同，显示两者并确认使用完整 URL 中的服务器。
   - 若输入只是 Key，则使用上一步选择的服务器。
4. 显示并确认设备名，默认是本机 hostname；提示用户远端终端会使用其地址前缀，不受该值影响。
5. 选择 `scope`，默认 `local`。选择 `all` 时可选填写 `machines.allow` 和 `machines.deny`。
6. 选择子 agent 静默卡住超时，默认 10 分钟，输入 0 表示关闭。
7. 展示配置摘要，不显示完整 Key，确认后原子写入目标配置。
8. 立即发送测试通知，并提示用户确认锁屏和 Apple Watch 是否收到。失败时显示不含 Key 的错误，并允许重试或稍后使用 `herdr-notice notify --test`。
9. 确认后调用等价于 `service install` 的操作：安装自启动定义、启用并启动守护进程，最后显示 `service status`。

测试通知成功前不自动跳过配置写入；服务安装失败时配置和已安装二进制保留，向导给出具体 `service` 命令和状态，不伪装成成功。

向导使用终端回显控制隐藏或遮蔽 Key。检测不到交互式终端时以非零退出并打印“请在终端中运行 `herdr-notice init`”，不得在管道环境中读取脚本正文作为答案。

## 10. 一行安装脚本

发布页最终提供稳定安装地址；仓库文档使用以下形式：

```sh
curl -fsSL <install.sh URL> | sh
```

```powershell
irm <install.ps1 URL> | iex
```

脚本必须能通过 `HERDR_NOTICE_VERSION` 选择版本，默认安装最新稳定版；下载地址必须来自受控发布地址。版本和下载地址在发布流程中固化，不能在脚本里请求任意重定向目标后无校验执行。

### 10.1 Linux 与 macOS

`install.sh` 的执行流程：

1. 用 `uname -s` 和 `uname -m` 映射到受支持 OS/Arch；`x86_64 -> amd64`，`aarch64/arm64 -> arm64`，不支持时给出明确错误。
2. 下载对应归档和 `SHA256SUMS`，校验失败立即退出，不安装。
3. 在受控临时目录解压，只接受预期文件名；使用 `trap` 在成功、失败和中断时清理临时目录。
4. 以原子替换方式安装到 `~/.local/bin/herdr-notice`，赋予可执行权限，不要求 `sudo`。
5. 检查 `~/.local/bin` 是否在 `PATH`。若不在，打印适用于当前 shell 的 `export PATH="$HOME/.local/bin:$PATH"`，不擅自修改用户 shell 配置。
6. 若存在可读写的 `/dev/tty`，执行：

   ```sh
   "$HOME/.local/bin/herdr-notice" init </dev/tty
   ```

   因为 `curl | sh` 的标准输入是脚本管道，不能直接让向导读标准输入。没有控制终端时跳过向导，成功安装并打印手动运行 `herdr-notice init` 的提示。

### 10.2 Windows PowerShell

`install.ps1` 的执行流程：

1. 用 `[RuntimeInformation]::OSArchitecture` 映射 `X64 -> amd64`、`Arm64 -> arm64`。
2. 下载归档与校验文件，校验 SHA-256，使用临时目录并在 `finally` 中清理。
3. 安装到 `%LOCALAPPDATA%\herdr-notice\herdr-notice.exe`。升级时若服务正在运行，先停止再替换，成功后再恢复运行。
4. 检查并幂等加入用户级 `PATH`；不修改系统级 PATH，不要求管理员权限。更新当前进程环境并尽量广播环境变更，提示旧终端可能需要重开。
5. 在当前交互式 PowerShell 中直接运行 `herdr-notice init`。`irm | iex` 不占用控制台键盘输入，因此向导可以正常读取；若宿主没有交互控制台，则跳过并打印手动命令。

### 10.3 发布产物

每次发布固定构建六个目标：

```text
linux/amd64    linux/arm64
darwin/amd64   darwin/arm64
windows/amd64  windows/arm64
```

CI 固定 Go `1.26.8`，构建时设置 `CGO_ENABLED=0`、`-trimpath` 和版本信息注入，并生成所有归档的 `SHA256SUMS`。安装脚本只负责下载、校验、安装和进入 `init`，不安装 Go 或 `hc`。

## 11. 守护进程与开机自启

`herdr-notice service` 在 Linux、macOS 和 Windows 上提供统一语义：

| 命令 | 语义 |
| --- | --- |
| `install` | 写入并启用平台自启动定义，然后启动；重复执行保持幂等 |
| `uninstall` | 停止、移除自启动定义和平台辅助启动文件；保留二进制和用户配置 |
| `start` | 启动已安装实例 |
| `stop` | 停止实例且不自动拉起；再次启动仍可用 |
| `restart` | 停止后启动 |
| `status` | 输出安装状态、运行状态和平台定义路径；无 Key |

`service install` 前必须校验配置和 endpoint。生成的命令使用可执行文件及配置文件的绝对路径，避免登录环境工作目录和相对路径不确定。

### 11.1 Linux：systemd 用户服务

- 写入 `~/.config/systemd/user/herdr-notice.service`。
- 服务类型为 `simple`，`ExecStart` 使用绝对路径运行 `herdr-notice run --config <absolute-path>`。
- 设置 `Restart=on-failure` 和短重启延迟，例如 5 秒；日志由 systemd journal 管理。
- 执行 `systemctl --user daemon-reload`、启用并启动服务。
- 提示执行 `loginctl enable-linger <user>`，说明这样无需登录桌面也能在开机后运行。安装器可以尝试执行；因权限或策略失败时只给明确提示，不将已成功安装的服务判为失败。
- `uninstall` 执行停止、禁用并删除该 unit，然后重新加载 systemd。

### 11.2 macOS：LaunchAgent

- 写入 `~/Library/LaunchAgents/com.herdr.notice.plist`。
- `ProgramArguments` 使用 `herdr-notice` 和 `run --config <absolute-path>` 的绝对路径参数。
- 必须同时设置 `RunAtLoad = true` 和 `KeepAlive = true`，确保登录后启动且异常退出后重启。
- launchd 的 PATH 很短，必须在 `EnvironmentVariables.PATH` 中补齐常见目录，包括 `$HOME/.local/bin`、`/opt/homebrew/bin`、`/usr/local/bin`、`/usr/bin`、`/bin`、`/usr/sbin`、`/sbin`。若配置的 `hc` 可解析为绝对路径，优先固化该路径。
- 使用现代 `launchctl bootstrap gui/$UID` 加载，卸载时先 `bootout` 再删除 plist；所有 XML 特殊字符必须转义。
- 标准输出和错误写入用户日志目录，避免 launchd 丢弃诊断信息。

### 11.3 Windows：任务计划程序

- 创建当前用户登录触发的任务 `herdr-notice`，不使用管理员账户或系统级服务。
- 为了无黑窗且仍能获得真实退出码，安装时生成一个隐藏启动脚本（例如 `%LOCALAPPDATA%\herdr-notice\run-hidden.vbs`）。任务动作运行：

  ```text
  wscript.exe //B //NoLogo "<run-hidden.vbs>"
  ```

  脚本以窗口样式 0 启动 `herdr-notice.exe run --config <absolute-path>`，同步等待，并把子进程退出码作为自己的退出码返回。因此任务计划程序能识别失败并重启，控制台也不会闪现。
- 任务设置包括：登录触发、仅运行一个实例、取消执行时间限制、失败后按固定间隔自动重启、启动失败后可用时重试。守护进程正常运行时不得自行以 0 退出；致命错误必须返回非零。
- `stop` 先停止任务，再根据守护进程写出的 PID 文件核验可执行文件路径，终止遗留的进程树，避免仅结束 `wscript.exe` 而留下后台进程。
- `uninstall` 停止并删除任务和隐藏启动脚本，不删除配置与主可执行文件。
- `status` 同时检查计划任务状态和 PID/进程是否真实存在，不能只显示任务已注册。

Windows 登录自启依赖计划任务，不依赖当前 PowerShell 的 PATH；任务和隐藏脚本均使用绝对路径。后台运行不创建控制台窗口。

## 12. 仓库目录规划

建议从空仓库按以下边界组织，避免接入、判定和发送互相引用：

```text
.
├── cmd/
│   └── herdr-notice/
│       └── main.go
├── internal/
│   ├── cli/                 # 子命令、退出码、交互式 init
│   ├── config/              # 平台路径、解析、校验、原子写入
│   ├── model/               # 终端、状态、角色、通知决策数据结构
│   ├── hcproto/             # 快照/JSON-RPC 解码和黄金样例适配
│   ├── source/              # hc events 子进程、心跳、退避重连
│   ├── engine/              # 状态机、规则、去重、冷却、卡住巡检
│   ├── summary/             # hc read、超时、ANSI 清理和截断
│   ├── bark/                # endpoint、HTTP 客户端、payload 格式
│   ├── delivery/            # 有界队列、优先级、重试
│   ├── service/             # 三平台服务定义和生命周期
│   └── logx/                # 脱敏日志辅助
├── scripts/
│   ├── install.sh
│   └── install.ps1
├── testdata/
│   └── hc-0.1.23/           # 真实抓取并脱敏的 JSONL 协议样例
├── docs/
│   └── implementation-plan.md
├── .github/
│   └── workflows/
│       └── release.yml
├── go.mod
├── go.sum
└── README.md
```

依赖策略：

- HTTP、JSON、进程、定时器、信号、文件操作全部使用 Go 标准库。
- 只引入一个成熟、无 CGO 的 TOML 解析库，并在实现时固定版本；不得引入需要本地构建脚本的依赖。
- `go.mod` 使用 `go 1.26` 并在 `toolchain` 中固定 `go1.26.8`。发布构建环境也固定同一版本。
- 包依赖方向为：`cli -> service/config`，`source -> hcproto/model`，`engine -> model`，`summary -> model`，`delivery -> bark/model`。核心判定包不导入操作系统服务实现。

## 13. 分阶段施工里程碑

### M1：工程骨架、配置与基础模型

工作范围：

- 初始化 Go 模块、CLI 框架、日志和版本注入。
- 完成 Linux、macOS、Windows 配置路径解析、优先级、TOML 解析和严格校验。
- 定义终端、状态、角色、标签覆盖和通知决策数据结构。
- 实现配置原子写入和敏感字段脱敏。

验收标准：

- `go test ./...` 通过，核心包没有平台专属编译问题。
- 六个发布目标均能以 `CGO_ENABLED=0` 构建。
- 表驱动测试证明 Linux/macOS 只使用 `~/.config/herdr-notice/config.toml`；Windows 优先 `%APPDATA%`，主文件缺失时检测 `%USERPROFILE%\.config`。
- 测试覆盖 `--config`、环境变量、主路径、Windows 兼容路径的优先级，以及显式路径不存在时不得回退。
- 非法枚举、负数、重复 endpoint、未知字段和缺失 Key 均给出包含字段路径、但不泄露 Key 的错误。
- 配置覆盖写不会留下半截文件，Unix 权限为 `0600`。

### M2：`hc` 接入、状态机与多机防重

工作范围：

- 用 `hc 0.1.23` 抓取并脱敏快照及所有已知事件，建立 `testdata/hc-0.1.23`。
- 实现 `hc events --json` 子进程、快照解析、JSON-RPC 事件、15 秒心跳和 `missed` 重连。
- 实现角色判定、`last_status`/`working_since`、主/子 agent 规则、去重、冷却和卡住巡检。
- 实现 `local`/`all` 范围和 `machines.allow/deny`。

验收标准：

- 所有状态序列表均有自动测试；特别是“清空 status 后 finished”和 `reason=killed` 不得误报。
- 首帧及重连快照不产生通知，不调用摘要读取，不把快照缺失解释成 `lost`。
- 心跳不会重置工作周期或子 agent 活动时间；重复心跳和重复 status 不产生通知。
- 断线、EOF、协议错误和 `missed` 使用带抖动的指数退避，稳定后才重置退避；测试使用注入时钟验证延迟序列。
- `scope=local` 对 `box/t7` 不建计时器、不读屏幕、不入队；`scope=all` 中 deny 优先于 allow，设备名始终非空且远端取 `box`。
- 状态机判定函数为纯逻辑，不直接执行命令或网络请求，可在不启动真实 `hc` 的情况下测试。

### M3：摘要、Bark 与可靠发送

工作范围：

- 实现摘要优先级、`hc read <terminal> --lines 15` 的 2 秒超时、并发限制和文本净化。
- 实现 Watch 友好格式、多 endpoint、自建 Bark 地址和测试通知。
- 实现有界优先级队列、独立 endpoint 重试、错误分类和优雅退出。

验收标准：

- 用 `httptest.Server` 验证 POST JSON 包含 `title`、`subtitle`、`body`、`group`、`level`、`sound` 和 `device_key`，标题始终带设备名。
- `status.msg`、`status.title`、`hc read`、降级文本四种正文路径均有测试；`hc read` 超时不会阻塞判定或丢失通知。
- ANSI、OSC、控制字符、超长 UTF-8 和多空行均被安全净化，结果不超过 2 到 3 条有效行。
- 一个 endpoint 持续失败时，其他 endpoint 仍成功；408、429、5xx、网络错误按退避重试，永久 4xx 不重试，`Retry-After` 生效。
- 队列容量固定；队列满时不会阻塞事件源，`timeSensitive` 优先于 `active`，丢弃有可观察日志。
- 测试证明日志和错误中不出现完整 Key；非测试通知经过状态机和冷却，测试通知可显式绕过。

### M4：初始化向导与一行安装

工作范围：

- 完成 `init` 全流程、完整 Bark URL 解析、测试发送和服务安装调用。
- 编写并发布 `install.sh` 与 `install.ps1`。
- 接入版本化归档、校验和与三平台 PATH 处理。

验收标准：

- 向导按第 9.2 节顺序执行，默认值正确；已有配置未经确认不覆盖，写入前不显示完整 Key。
- URL 解析测试覆盖官方完整 URL、自建带路径 URL、末尾斜杠、查询串、无效协议和“只输入 Key”。
- Linux 通过 `curl ... | sh` 安装后能自动打开 `/dev/tty` 进入向导；无 TTY 时安装成功并给出明确手动命令。
- Windows 通过 `irm ... | iex` 安装到固定目录、幂等加入用户 PATH，并在当前交互宿主中进入向导。
- 校验和错误、下载中断、未知架构均不会留下半安装二进制；临时目录在成功和失败路径都被清理。
- 重复安装保持幂等，不重复添加 PATH，不覆盖已有用户配置。

### M5：三平台服务、端到端验收与发布

工作范围：

- 完成 Linux systemd user unit、macOS LaunchAgent 和 Windows Task Scheduler 的实现。
- 完成 `install|uninstall|start|stop|restart|status` 的跨平台一致性。
- 固化六目标发布流水线、校验和、安装 URL 和最终用户文档。

验收标准：

- Linux：安装后 unit 位于规定路径，登录/linger 后可启动；`stop` 不自动拉起，`restart` 和 `uninstall` 语义正确。
- macOS：plist 位于规定路径，包含 `RunAtLoad` 和 `KeepAlive`，launchd 环境下能找到配置中的 `hc`；停止后不重启，重新登录后恢复。
- Windows：登录后由任务计划程序自动启动，全程无控制台黑窗；模拟进程非零退出后任务自动重启；`stop` 后不残留守护进程。
- 三个平台的 `status` 都反映真实运行状态，卸载不会误删二进制或用户配置。
- 用真实 `hc 0.1.23` 完成端到端冒烟：普通 Shell 静默、主 agent 完成、主 agent 阻塞、子 agent 正常结束静默、子 agent 阻塞、卡住兜底、Bark 测试和 Apple Watch 镜像均符合规则。
- 六个目标全部从固定 Go `1.26.8` 以 `CGO_ENABLED=0` 构建，归档通过 SHA-256 校验，安装脚本能在干净用户环境完成安装和初始化。

## 14. 跨里程碑质量门槛

### 14.1 自动化测试层次

- **纯单元测试**：配置、URL 解析、角色、状态跃迁、去重、冷却、摘要净化和 Bark payload。
- **黄金协议测试**：逐行回放 `hc 0.1.23` 抓包，验证首帧、事件、心跳、清空后 finished、killed、lost 和 missed。
- **进程集成测试**：使用测试替身模拟 `hc` 的 stdout/stderr、退出码和超时，验证子进程回收与重连；不得依赖测试机器上已有终端状态。
- **HTTP 集成测试**：用本地测试服务器模拟成功、延迟、429、5xx 和永久失败，验证多 endpoint 与队列。
- **平台验收**：安装脚本、PATH 和自启动必须在真实或对应虚拟机中验证，不能只靠静态语法检查代替。

### 14.2 可观测性

- 使用结构化日志写标准错误；服务模式由平台日志系统收集。
- 关键字段包括组件、事件类型、完整终端地址、设备名、角色、判定结果、原因、队列深度、endpoint 名称、重试次数和丢弃数量。
- 默认不输出终端正文；调试摘要只输出净化后的长度或截断预览。任何级别都不得输出完整 Bark Key、Authorization 或带 Key 的 URL。
- 可维护内部计数：收到事件数、重连数、快照基线数、通知入队/成功/失败/丢弃数，以及当前卡住终端数，供状态日志和测试断言使用。

### 14.3 完成定义

一个里程碑只有在以下条件全部满足时才算完成：

1. 对应范围的单元、黄金样例和集成测试全部通过。
2. 新增平台分支在三个目标操作系统上可编译；涉及平台行为的变更完成对应平台验收。
3. 通知规则没有绕过角色、设备名、快照静默、去重和冷却不变量。
4. 日志与错误路径完成脱敏检查，临时文件和测试子进程均被清理。
5. 文档中的命令、配置键、路径和默认值与实现一致。

## 15. 建议实施顺序

1. 先建立模型、状态机纯函数和黄金协议测试，不先写平台安装代码。
2. 用模拟事件源打通“事件到 Bark”的最小闭环，确认清空 status、killed、子 agent 静默等高风险规则。
3. 接入真实 `hc events --json` 与重连，再补 `hc read` 异步摘要。
4. 完成 Bark 队列重试后实现 `init` 和 `notify --test`，使安装流程拥有可验证的终点。
5. 最后分别实现三平台服务与安装脚本，并在各自系统上做登录、重启、停止和卸载验收。

这套顺序可以尽早锁定协议和判定正确性，避免在状态机尚未稳定时把错误行为固化进安装与自启动流程。
