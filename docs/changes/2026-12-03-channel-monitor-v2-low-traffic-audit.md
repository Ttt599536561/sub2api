# 2026-12-03 渠道监控 V2 低流量功能审查

工作树为 `feature/v2-low-traffic-monitor`，基线是 Sub2 `9fa1166b9`（`v0.2.24-r2`）。对照[需求文档](../../tasks/prd-channel-monitor-v2-low-traffic.md)的 FR-01 至 FR-08，覆盖管理员配置、登录用户摘要、统计仓储、探测调度与共享网关。

## r7 修复与验证

| 已修复问题 | 验证结果 |
|---|---|
| Gemini 非流式终态双计 | 隔离 PostgreSQL 18 验证相同 API Key、分组和服务端请求 ID 的 HTTP 用量与非流式 502 仅计一次失败，保留 3 个输入 Token 和 117 毫秒耗时。恢复的 2xx、计数请求、独立 WebSocket / Live 和不同身份记录保持各自口径。历史桶在正常重算时生效。 |
| TypeSafe 选错协议 | 以 `jev-latest` 发出原生 `/v1/systemone` 问题，验证实际答案及概率范围。分组选路、模型映射、账号并发和派发授权沿用现有逻辑。忙账号、缺少凭据及授权撤回在派发前跳过。 |
| Anthropic 拒绝被 Chat 转换成成功 | 缓冲适配器在转换为 Chat Completions 前检查原生终态，探测中拒绝与不完整响应均失败；正常终态仍成功。 |
| Agent Identity 探测注册共享任务 | 有现成 `task_id` 时正常签名，缺少任务时按未派发处理。探测不会注册任务、写共享凭据或清理 WS 连接。 |
| Claude OAuth 指纹和会话干扰用户 | 探测只读已有指纹，冷缓存使用临时指纹；跳过正常用户的掩码会话写入和续期。通过冷、热缓存和后续普通请求测试。 |

验证使用本机模拟上游和隔离数据库。本机 r7 的 service、repository、handler、server、routes、middleware、cmd/server 相关完整包测试，以及 embed Web 测试和 V2 的 PostgreSQL 18 专项均通过。前端关键套件 44 个文件、824 项通过，类型检查和生产构建通过。Chromium 实际登录后打开了监控卡片；匿名访问四个退役书签均收到 404 且没有加载子资源。独立子代理复核八项修复，未发现新增阻塞回归。

以下为修复前的审查记录。

## r6 独立复审发现

以下六项 P2 属于此前的渠道监控 V2 改动。QQ 生图退役没有变更这些路径。

| 条件 | 对用户的影响 | 代码位置 |
|---|---|---|
| 零倍率 Gemini 非流式请求返回带用量的空候选，Ops 另记终态 502 | 用量被计为一次成功，错误再计一次失败。若没有忽略该错误，单个失败请求可显示 50% 可用率并提前达到样本门槛。 | [V2 统计](../../backend/internal/repository/channel_monitor_v2_aggregation.go) |
| 给 TypeSafe 分组设置 `jev-latest` 探测 | 平台需要 `/v1/systemone`，探测发往 `/v1/messages`，结果解析也缺少 TypeSafe 分支，无法得到正确的探测成功结果。 | [探测执行器](../../backend/internal/service/channel_monitor_v2_probe_executor.go) |
| 同一个原生 Anthropic 应答以 `stop_reason=refusal` 结束 | 原生探测记失败，经过 Chat Completions 适配器后映射为 `stop`，探测记成功。同一上游的可用率会因所选协议而异。 | [响应转换](../../backend/internal/service/openai_gateway_chat_completions_anthropic_native.go) |
| OpenAI Agent Identity 账号缺少 `task_id` | 准备探测请求会注册任务、持久化共享凭证、触发关联 WebSocket 连接失效，即使模型请求尚未派发。 | [任务注册](../../backend/internal/service/openai_agent_identity.go) |
| Claude OAuth 账号尚未缓存客户端指纹，探测先于真实请求到达 | 探测用默认 SDK 和操作系统信息建立共享指纹。随后同版本真实客户端可能继续沿用该指纹。 | [指纹缓存](../../backend/internal/service/identity_service.go) |
| Anthropic OAuth 启用会话 ID 伪装，账号有 UUID 且关闭 metadata 透传 | 探测刷新普通用户共享会话的 15 分钟有效期，可延续本应到期的会话。 | [会话续期](../../backend/internal/service/identity_service.go) |

在独立 PostgreSQL 中写入一笔非流式 502 及其零费用、3 个输入 Token 的匹配用量，实际汇总得到 1 成功、1 失败。Agent Identity 注册、协议拒绝转换、冷缓存指纹三项已用本地模拟调用复现。TypeSafe 及会话续期依据实现调用链确认。复审未访问真实模型渠道。

## 本机验收前的再次复审

- **中断流统计**。对于能够通过服务端生成的请求标识、API Key 和分组可靠关联的 HTTP 流，部分输出仍贡献实际 Token 和延迟，终态错误只计一次请求。使用不同服务端请求标识的 HTTP 请求分别计数。WebSocket 的请求标识可能由整条连接共用，每条已记录的终态失败分别计数。缺少可靠关联标识的历史用量保留原归属。
- **汇总频率切换**。从 1 分钟切到 5 分钟可能产生一个不足 5 分钟的展示轮次。探测门槛使用上一个完整的 UTC 五分钟周期；当前过渡轮次的起点仅用于安排候选任务。
- **探测超时**。若账号已派发、25 秒截止时间已过，而协议适配器仍返回完整的 200 响应，执行器将其记为超时失败并保留已用名额。

### 本机验收结果

Windows amd64 验收程序版本为 `0.2.24-r3`，使用 Go 1.27.4 构建并嵌入 Vite 生产页面。可执行文件的 SHA-256 为 `1443b6f483aee0800234a6bcffbad3343f5a3ba147f0fd39ac9daee8b8da5126`。本地位置、访问方式及账号文件见[工作树交接](../HANDOFF.md#2026-12-03-渠道监控-v2-复审入口)。

- 本轮 Go 五个相关包的完整单元测试通过，最终仓储实现另通过完整包复测。服务和仓储 V2 专项使用隔离 PostgreSQL 18 通过，另通过嵌入式 Web 包测试。
- 前端 12 个文件共 116 项测试、Vue 类型检查和 Vite 生产构建通过。对运行实例下载的入口 JavaScript 与构建文件的 SHA-256 一致。
- 实例已应用迁移 266、267。管理员与普通用户均能登录，普通用户访问管理接口返回 403。管理员首次访问配置时，应用按设计要求本人完成运营确认。
- Chromium 通过登录表单以普通账号进入渠道状态页。90 分钟窗口显示 A、B、C 三组，可用率分别为 100%、75% 和空值，发布目录未包含 D。四个支持的时间窗口均通过真实 API 核对。数据库使用本机演示数据，未配置真实上游账号。
- 已有历史桶按正常重算范围更新。本轮没有对已有业务数据执行全量回填。

## 上轮独立复审及修复

- **真实样本**。V2 将免费或倍率为 0 的成功请求纳入门槛和统计，分别计入不同 API Key 使用相同请求 ID 的成功请求，继续排除仅有耗时的失败占位与零价内容策略拒绝。有实测结果的低样本桶按实际可用率着色，真实请求和探测均无结果时保持灰色。
- **预约与派发**。未派发预约退回名额并保留审计编号。迁移 267 将编号的约束和每轮 1–60 次的配置上限分开。派发前复核持久化账号状态、调度开关、冷却、过载和自动停调到期状态。
- **协议与账号隔离**。用户 OAuth 探测读取已有访问凭据，避免在探测路径触发刷新、凭据补写或账号禁用。HTTP 探测禁用请求体重放，拒绝重定向。插件响应拒绝无效成功状态，需读完整响应的数据在缺少结束帧时返回截断错误。OpenAI Responses 的取消和异常未完成按失败处理。Anthropic 直通探测只发一次请求，上游异常不会改写普通账号状态。Antigravity 探测成功时保留普通流量已有的冷却和连续失败计数。
- **后台与卡片**。保存普通设置时保留已有发布策略，撤销监控范围编辑时恢复勾选和区间。服务端切回旧模式或关闭监控时清除公开卡片，普通刷新错误沿用最近一次成功结果。时间范围切换失败时回到与已显示数据一致的时间范围。

已汇总的历史桶按实际重算范围采用新口径，本轮没有批量回填。当时发现部分用量和终态错误可能双计，本页上方记录了后续修复及其历史数据边界。Vertex Service Account 沿用现有 JWT 认证，探测预算按实际模型派发计。

### 本轮验证

| 范围 | 结果 |
|---|---|
| Go 单元测试 | 最终源码以 `-tags unit -count=1` 运行 `internal/service`、`internal/repository`、`internal/handler`、`internal/server/routes`、`cmd/server` 五个完整包，全部通过。 |
| PostgreSQL 18 | 服务及仓储两个包的 `^TestChannelMonitorV2` 集成测试通过，覆盖跨实例预算、退款后的序号、派发前停调、过载、限流及到期检查，以及公开摘要的真实样本计算。 |
| 前端 | 渠道监控和国际化专项 12 个文件共 116 项通过。Vue 类型检查、变更文件 ESLint 和 Vite 生产构建通过。 |
| 验证环境 | 使用本地模拟上游、前端测试和隔离数据库。下文 Chromium 记录属于上一轮模拟验收。 |

## 凌晨新增代码

| 模块 | 主要改动 |
|---|---|
| 管理和存储 | V2 配置增加低流量策略、独立真实样本门槛、逐组区间及探测设置。迁移 266 持久化配置，267 持久化展示轮次、探测结果和跨实例日预算。 |
| 用户摘要 | 登录态新增分组摘要接口，按发布、监控范围和活跃状态筛选。卡片按完整窗口合计，色块按各自时间桶合计。低样本缓存率和首 Token 使用持久化抽值，低样本可用率将真实请求与已完成探测合计。 |
| 探测调度 | Worker 按 V2 汇总频率建立展示轮次，向发布组的账号池发出内部探测，管理数据库预算、退款和结果终态。Wire 负责装配和关闭。 |
| 共享网关 | Anthropic、Gemini、Antigravity 和 OpenAI 兼容路由复用现有协议适配器，探测上下文隔离用户结算、普通账号状态和重试。 |
| 前端 | 后台增加设置表单。用户页面接入发布摘要，复用现有卡片、历史色块和悬停组件，显示一位小数缓存率。 |

## 审查修复

- 旧客户端保存监控范围时保留低流量策略。持久化读取容忍已写入策略与新范围的交集变化，有效发布继续按分组和平台过滤。用户提交的新发布名单继续严格校验。
- 补齐聚合覆盖边界上的分钟事实、首 Token 分布和错误计数，完整区域继续读取已有固定汇总。低样本桶内探测全部失败时显示异常，同时保留按真实请求和探测合成的可用率。
- 探测按当前配置、已启用平台和真实分组账号池约束选路，接入共享账号并发。实际候选时间在轮次内分散，抢占按北京时间日预算及各组历史获配情况控制。已获配但未派发的任务退回预算，已派发且结果不明的任务保留预算。
- HTTP 和 OAuth 插件通道在派发处限制同一探测的重复请求。Grok 和 OpenAI 的兼容回退维持普通转发行为。探测截止时间沿用 25 秒，任务跨轮前仍须通过派发检查。探测遵守账号调度阈值，并与 Gemini、Grok、Anthropic 和 OpenAI 的错误状态、额度窗口、快照和自动用卡信号隔离。派发前重新校验配置版本、平台、分组和账号归属。
- 后台安全处理空发布列表、平台停用、无效草稿停用及模型字段校验。用户卡片切换时间范围失败时保留与所选时间匹配的展示，及时处理错误与会话取消。只有探测结果的时间桶使用现有色块和提示位置。

## 产品口径

需求文档 Q4 确认真实请求门槛和原健康评分最小样本数分别保存。新建低流量策略时使用原最小样本数预填。每组每轮的探测次数受全服务北京时间每天 100 次上限约束。本轮验证使用本地模拟 HTTP、浏览器和隔离 PostgreSQL。


## 独立复审范围

以当前工作树为准，逐条对照 FR-01 至 FR-08。旧计划中的中断状态及早期测试结果只用于追溯。

```powershell
. 'E:\sub2二次开发项目\tools\project-env.ps1'
Set-Location -LiteralPath 'E:\sub2二次开发项目\.worktrees\v2-low-traffic-20261202'
git status --short --branch --untracked-files=all
git diff --stat HEAD
git ls-files --others --exclude-standard
```

| 审查路径 | 优先核查内容 |
|---|---|
| [配置与摘要](../../backend/internal/repository/channel_monitor_v2_group_summary.go) · [摘要 API](../../backend/internal/handler/channel_monitor_v2_group_summary.go) | 旧客户端保存、发布组与私有明细权限、时间边界、真实样本阈值、备用值稳定性和色块。 |
| [探测调度](../../backend/internal/service/channel_monitor_v2_probe_store.go) · [执行 Worker](../../backend/internal/service/channel_monitor_v2_probe_worker.go) | 并发预算、日界与频率切换、退款与不确定终态、配置停用或账号换组时的派发门槛。 |
| [协议执行器](../../backend/internal/service/channel_monitor_v2_probe_executor.go) · [HTTP 传输](../../backend/internal/repository/http_upstream.go) · [OAuth 插件传输](../../backend/internal/service/plugin_runtime.go) | 单次派发、超时和协议终态判定，以及普通流量调度、自动用卡、并发配额和计费隔离。 |
| [后台配置](../../frontend/src/features/channel-monitor-v2/MonitorSettingsPanel.vue) · [用户页面](../../frontend/src/views/user/ChannelStatusV2View.vue) | 空列表和配置保存、撤下分组、会话和切换时间竞态、指标展示和现有布局。 |

## 上一轮模拟验收记录

| 范围 | 结果 |
|---|---|
| Go 服务包 | 当时工作树 `go test -p 1 -tags unit -count=1 ./internal/service` 通过，283.209 秒。 |
| Go 网关与探测专项 | 公开摘要、网关防重发、超时、分组和账号授权、普通账号状态隔离相关回归通过。 |
| Go 其他后端包 | `internal/repository`、`internal/handler`、`cmd/server` 全包单测通过。Wire 重新生成并编译验证。 |
| PostgreSQL 18 | 跨实例额度、退款、停用和换组闭锁、到期检查、轮次切换和公平性通过。三个摘要集成用例验证旧客户端、部分汇总桶、历史门槛和窗口内最新抽值。 |
| 前端 | Vitest 12 个文件、110 项通过。变更文件 ESLint、Vue 类型检查和 Vite 生产构建通过。 |
| Chromium | 以最终生产构建和模拟 API 验证管理员配置、普通用户能看发布摘要、缓存率精度、首 Token、空态和色块、时间窗口回退、撤下分组及不暴露倍率。 |
| Git | 采用独立工作树。此次改动尚未提交、合入、推送或部署。 |

本机原始 Go 和数据库日志位于 [E 盘审查缓存](../../../../.cache/channel-monitor-v2-audit-20261203)。复测 Go 全包时，Windows 会话的 PATH 包含已有的 Git `sh`，前端复用工作树现有依赖。

历史边界使用实际保留的分钟数据。超过七天且分钟事实已过期的旧覆盖边缘，只统计可确认完整落在覆盖范围内的固定汇总桶。OAuth 插件通道按既有协议的 `request_sent` 判断是否派发，第三方插件的内部传输未接入验证。浏览器与生产构建的临时目录仍在项目 E 盘缓存，自动审批拒绝了对此目录的清理。
