# 渠道监控 V2 低流量分组开发计划

**目标**　让所有登录用户看到管理员明确发布的分组摘要。样本不足时，缓存率和首 Token 使用管理员配置的区间备用值；可用率通过真实请求与分组探测结果计算；卡片与历史桶能反映故障和恢复。

**代码基线**　Sub2 `v0.2.24-r2`，主仓 `9fa1166b9`。计划起草于 2026-12-02，交接状态更新于 2026-12-03（北京时间）。产品约束见[需求文档](../../../tasks/prd-channel-monitor-v2-low-traffic.md)。实际实现工作树为 `E:/sub2二次开发项目/.worktrees/v2-low-traffic-20261202`，分支 `feature/v2-low-traffic-monitor`。

**状态**　r7 已完成实现、独立复审修复和本地验收，源码提交 `db8c75c35` 已合入本地 `main`。见[合入交接](../../HANDOFF.md#r7-本地合入交接)。

## 独立复审前的阶段验证（历史，2026-12-03）

- Go 服务包运行 `go test -p 1 -tags unit -count=1 ./internal/service`，全包通过，耗时 283.209 秒。网关与探测专项回归通过。
- `internal/repository`、`internal/handler`、`cmd/server` 全包单测通过。Windows 复测使用 Git 自带的 `sh`，运行时已将其加入 PATH。Wire 已重新生成和编译验证。
- 隔离 PostgreSQL 18 集成测试通过，覆盖跨实例日预算、退款、公平性、频率切换、停用和换组派发限制。摘要集成用例覆盖旧客户端保存、部分汇总桶、历史样本门槛和所选窗口内的最新抽值。
- 前端 Vitest 12 个文件、110 项通过。变更文件 ESLint、Vue 类型检查和 Vite 生产构建通过。
- Chromium 使用最终生产构建和本地模拟 API，验证管理员保存、普通用户查看已发布分组、显示精度、历史色块、窗口失败回退、撤下分组及倍率隔离。验证未连接生产或真实付费上游。
- 上一轮审查结果、已修复问题及新增独立复审的重点见[工作树审查报告](../../changes/2026-12-03-channel-monitor-v2-low-traffic-audit.md)。该轮复审及后续修复均已完成，最终验证见 r7 交接。

## 早期续作验证记录（历史，2026-12-03）

以下结果来自最终复测前的开发阶段，用于追溯实现和故障修复。r7 验证以工作树审查报告及合入交接为准。

- Docker Desktop 实际数据盘已核实位于 `E:\CodexData\DockerBackup\DockerDesktopWSL\disk\docker_data.vhdx`；数据库验证只使用临时 PostgreSQL 容器和本地模拟响应，不连真实上游。
- 仓储 PostgreSQL 集成测试覆盖 266/267 迁移后历史桶读取、轮次保存的 N、窗口内最新轮次总览回退；服务 PostgreSQL 集成测试覆盖双实例预算原子领取、100 次/北京时间自然日硬上限、双实例仅创建一份稳定展示轮次及旧配置版本不创建新轮次。
- 后端 `service/repository/handler/cmd/server` 定向测试通过；前端渠道监控与 i18n 共 8 个测试文件、88 项通过，`vue-tsc --noEmit` 和 Vite 生产构建通过。
- 本机全局 pnpm 为 12.9.1，拒绝读取仓库旧式 `pnpm.overrides` 字段；未运行安装或改写锁文件，改用工作树已有 `node_modules/.bin` 执行 Vitest、vue-tsc 与 Vite。
- 复审修复后再次验证：完整 `go test -count=1 ./internal/service` 通过（153.316s）；四个后端包的专项监控/依赖测试通过；两个隔离 PostgreSQL 集成用例通过，覆盖预算原子性/退款/30 秒预检节流/同轮再领，以及历史 N、`abandoned` 排除和最新展示轮次。
- 该阶段的生产构建产物记录在工作树 `frontend/.cache/channel-monitor-v2-verify`；构建已完成，清理命令被执行策略拒绝，未尝试绕过。该目录不属于源码或发布产物。
- 每轮探测次数明确为上限/目标，不保证达到：硬预算、公平轮转和并发保护优先；被跳过次数不记失败。探测路径走协议适配器，探测上下文禁用内部重试及正常账号错误状态写入。
- 独立复审发现两项并已修复：Antigravity Credits 监控探测不再注入/重试/修改账户额度封锁；派发前组/路由/账号预检失败保存为 `abandoned` 并退回每日预算和轮次未派发额度；相同轮次的派发前错误做 30 秒节流；仅在真实 HTTP 传输层标记已派发后才把错误计入可用率。隔离 PG 验证 `abandoned` 不进入分子分母、退款和同轮重领。

**架构**　Go、Gin、PostgreSQL、Wire 与 Vue 3。真实用量沿用 V2 聚合。展示轮次和探测记录写入监控专用表；服务端按组和时间窗口合成最小摘要；前端沿用既有 V2 卡片和色块。

## 一、续作开始前的未完成代码（历史快照）

接手续作时记录了以下初始状态。功能进展和当前缺口以最新交接为准。

- `backend/internal/repository/channel_monitor_v2_repo.go`：扩展配置 JSONB 读写，尝试兼容旧客户端省略新字段；加入可复用配置扫描和同一事务快照读取。
- `backend/migrations/266_channel_monitor_v2_low_traffic_display.sql`：给 V2 配置增加 `low_traffic_display`。
- `backend/migrations/267_channel_monitor_v2_display_rounds.sql`：新增按组/轮次的缓存和首 Token 展示快照、探测尝试及索引。
- `backend/internal/service/channel_monitor_v2_low_traffic_config.go`：已有缓存/TTFT 区间与探测模型校验；目前 `probes_per_round` 是全局字段，允许 1–60，需迁到每个发布组。
- `backend/internal/service/channel_monitor_v2_probe_worker.go` 与 `channel_monitor_v2_probe_store.go`：已有轮次抽值、随机排程、领取和终态保存雏形；探测 Worker 构造了多个网关依赖，但 `monitorProbeExecutor` 尚未定义，且 Worker 未注册到 Wire/服务关闭流程，不可运行或触发真实上游调用。
- `backend/internal/service/channel_monitor_v2_group_summary.go`、`backend/internal/repository/channel_monitor_v2_group_summary.go`、handler 与 `routes/user.go`：已有公开摘要 DTO、按已发布分组过滤、真实矩阵/展示轮次/探测聚合与登录态路由雏形。
- `frontend/src/api/channelMonitorV2.ts`、卡片模型、卡片组件和格式化：已有 API 类型、发布卡片构造和显示精度变更的部分实现。
- 设置面板 `MonitorSettingsPanel.vue` 与用户页 `ChannelStatusV2View.vue` 尚未接入新增表单/摘要分支；现有改动主要是新增测试，UI 测试需补齐实现。
- 服务端新增测试覆盖配置校验和摘要合成的部分场景，但未执行完整测试。当前摘要在低样本且有探测时只用探测比率，尚未按已确认规则合并低样本真实请求；需修正。

这份清单记录的是中断时的源码状态。上一轮完成的实现和修复见本页上方。

## 二、确认的产品决策

| 问题 | 已确认口径 | 实现约束 |
|---|---|---|
| Q1 样本窗口 | 卡片按选择的完整窗口；每个色块按自己的桶。探测是否触发按最近完成的汇总周期。 | 真实请求按组计数；长窗口合成指标不能用平均百分比替代合并分子/分母。 |
| Q2 探测数与低样本可用率 | 每个发布组配置每轮 1–60 次，新增组默认 1；全服务 100 次/北京时间自然日硬上限，跨实例共享。低样本可用率合并真实请求与已完成探测。 | 每日 100 次应在全天和低样本组间公平分散，不能因早期排程耗尽；额度按上游实际派发保守预留。自动重试为零；未发出或预算跳过不记失败。探测不计入 N。 |
| Q3 低样本缓存率及首 Token | 两个区间都可按组配置。低样本时各自从含端点区间抽取并持久化；达到 N 后真实缓存率/TTFT P50 覆盖备用值。 | 缓存率为 0.1 个百分点整数刻度；TTFT 为整数毫秒。备用值只用于监控，不改真实用量，也不由探测 TTFT 覆盖。 |
| Q4 旧配置 | 真实样本门槛 N 独立于原健康评分门槛。新策略默认关闭、公开名单为空；旧配置和原用户明细权限不变。 | 旧配置的空 `group_ids` 仍表示原监控范围，不解释为公开全部；新策略启用但名单为空时返回空公开列表。 |

## 三、续作时梳理的数据路径及源码接点（历史）

| 环节 | 续作起点 | 当时的实施任务 |
|---|---|---|
| 配置 | `ChannelMonitorV2Config` 和 repository 已开始持久化 `low_traffic_display`。 | 独立 N；逐组缓存/TTFT 区间、探测数和模型；版本冲突、旧客户端兼容；后台表单、中英文文案及服务端校验。 |
| 真实样本 | 复用 `channel_monitor_v2_aggregation.go`、`usage_log_repo.go` 和 V2 仓储矩阵/直方图。 | 按卡片窗口与单桶分别判断 N；复合组先合并原始分子、分母和直方图。 |
| 展示轮次 | 267 迁移和 `channel_monitor_v2_probe_store.go` 已有轮次/抽值雏形。 | 闭区间抽值、读操作不写、配置快照、切频率、重启/双实例稳定性与保留策略。 |
| 探测执行 | 已有 worker 调度与数据库领取雏形。 | 实现隔离的 `monitorProbeExecutor`；确认协议成功终态；不写用户余额、订阅、业务用量和真实错误；将 worker 加入 Wire 与 Stop 流程。 |
| 摘要 API | handler、repository、service DTO 与登录路由已部分存在。 | 校验匿名拒绝、发布过滤、最小字段白名单、旧/新模式区分、跨桶查询与同快照一致性。 |
| 用户页面 | API 类型、卡片转换/格式化和组件存在部分改动。 | 在 `ChannelStatusV2View.vue` 接入发布摘要，保持会话/range/Abort/隐藏标签逻辑；撤下组成功刷新后移除卡片。 |

## 四、配置和存储契约

管理员 `GET/PUT /api/v1/admin/channel-monitor-v2/config` 的新增对象：

```json
{
  "enabled": true,
  "minimum_real_requests": 20,
  "published_groups": [
    {
      "group_id": 12,
      "probes_per_round": 1,
      "cache_min_tenths": 805,
      "cache_max_tenths": 900,
      "ttft_min_ms": 200,
      "ttft_max_ms": 800,
      "probe_model": "probe-light"
    }
  ]
}
```

`cache_min_tenths=805` 表示 80.5%。N 为正整数；组 ID 唯一、活跃且在管理员监控范围；探测次数为 1–60；缓存上下限各在 0…1000 且顺序正确；TTFT 上下限为非负整数且顺序正确；模型必填并受长度/控制字符校验。每日上限 100 为服务端硬预算，不由分组数或多实例绕开。首次启用时默认关闭、公开组为空；新增组默认 1 次/轮。旧 WIP 顶层 `probes_per_round` 若被读取，应只用于填充没有逐组值的旧草稿，保存后归一化到各组。

DB 继续使用迁移 266 的可空 JSONB 配置和 267 的监控专用表。展示轮次至少保留 `(group_id, round_start)` 唯一键、起止、配置版本、N 快照、备用缓存十分位、备用 TTFT 毫秒及模型。探测尝试至少保留 `(group_id, round_start, ordinal)` 唯一键、计划/开始/完成时间和 `pending/running/success/failure/abandoned` 状态。预算预留必须在 DB 事务中对全服务实例原子生效；每日统计按 `Asia/Shanghai`，跨进程唯一。被预算/停用跳过的任务使用非失败终态或不创建，不得算入可用率。

时间序列用 UTC 左闭右开区间。卡片完整窗口、历史桶和实时探测判门槛不可混用边界；按 `started_at` 将已派发探测归属到唯一历史桶。真实汇总滞后的桶不能被误判为零流量或账户池故障。

## 五、指标、健康和预算契约

1. **N 与真实流量。** 每组 `real_count = success_requests + final_error_requests`；忽略错误仍按既有配置计算错误率，但不减少门槛样本数。探测和网关内部重试不计入 N。
2. **达到 N。** 只用真实请求：可用率为 `1 − (E − ignored)/(S+E)`；缓存率按真实 Token 分子/分母计算；首 Token 使用真实有效直方图 P50。复合组先合并事实再计算，不平均百分比或 P50。
3. **低于 N。** 缓存和 TTFT 用同轮持久化备用值。可用率合并真实请求与已完成探测：`1 − ((E−ignored)+probe_failure)/(S+E+probe_success+probe_failure)`。零真实请求时自然退化为 `probe_success/(probe_success+probe_failure)`；探测完成数为零但存在真实请求时使用低样本真实结果；总分母为零时返回 null。
4. **颜色。** 按每项有效指标和现有健康阈值计算。探测全部失败时总体为异常；无真实结果也无完成探测时总体灰色。备用缓存/TTFT 值不能掩盖可用率异常。后续结果只修正其实际归属桶，不回填更早空桶。
5. **预算。** 服务全局每日最多派发 100 次，按北京时间日界重置。跨实例通过同一数据库事务预留；实际发出的每个上游探测请求消耗预算，失败/超时也消耗。按全天时间槽分散并在低流量组之间公平轮转；到达配额后不再发请求、也不将未派发工作计作失败。无自动重试。全局并发不超过 4、单组并发不超过 1；单次超时沿用 25 秒上限。

### 关键断言

```text
N=20, S=16, E=4, ignored=1                 -> real_count=20, availability=0.85
N=20, real_count=19, cache_draw=853, ttft_draw=420 -> cache_rate=0.853, ttft=420ms
N=20, S=0, E=0, probes=4/5                 -> availability=0.80
N=20, S=2, E=1, ignored=0, probes=4/1      -> availability=0.75
N=20, S=0, E=0, probes=0/0                 -> availability=null, overall=no-data
100 probes across multiple app instances   -> dispatched total <= 100 per Shanghai day
```

## 六、探测任务与权限边界

- **触发**：仅 V2 总开关、低流量策略开关、组发布状态和实时低样本条件都允许时派发。探测只检查最近已完成汇总周期，不补发历史轮次。达到 N、组停用/撤下、应用关闭或达到每日额度后不再派发。
- **实际路由**：使用可信的服务端内部执行器，通过被选分组的正常路由、账号池、协议适配和容量限制发送最小请求。不能从公网回环、不能用其他组的账号池代答。复合组需保留请求组与实际目标组关系。
- **成本与副作用**：一条实际上游请求占一个日预算名额；禁止自动重试。上游成本由监控预算承担；探测绕开用户余额预占、订阅扣减、用户结算、用量排行及 V2 真实错误写入。只落监控专用尝试结果和压缩后的内部原因，不公开账户、用户、错误细节。
- **终态**：合法协议响应正常结束为成功；上游错误、流中断和已发请求超时为失败。未派发、预算跳过、关停后取消且未发出不算失败。已发出但进程结果不明不自动重发，按保守预算计一次并标为 unknown/abandoned。
- **执行器验证范围**：`monitorProbeExecutor` 已接入。协议覆盖和隔离验证使用本地模拟上游。

## 七、公开摘要 API 与前端

保留新增登录态 **`GET /api/v1/channel-monitor-v2/group-summaries?range=90m`**。服务端通过活跃、在监控范围、明确发布的组 ID 作 SQL 硬过滤。不可为公开摘要放宽现有矩阵/错误/排行/模型/用户接口的 scope。公开 JSON 白名单只含组 ID、名称、平台、当前指标、按桶的指标/健康状态、时间窗口和计算时间；不含区间、探测数、用户数、账号、错误明细、Token 总量或其他用户倍率。

旧策略未启用时响应明确的 `legacy` 模式并由页面走原加载路径；新策略启用但名单为空时响应 `published` 空列表；接口失败不得当作撤下组的成功响应。页面默认卡片、色块及悬停详情共用摘要；明细标签仍调用原有受限接口。保留会话切换、时间范围、取消过期请求及隐藏标签暂停刷新。低样本下单项 null 显示现有空态；缓存率专用格式化固定一位小数。

## 八、实施顺序与验收

| 阶段 | 工作 | 验收证据 |
|---|---|---|
| T0 接手现有改动 | 先跑格式/差异和聚焦测试，记录失败；修复或完善已有测试，不丢弃用户原有 WIP。 | 已有改动与本计划逐项对应；工作树路径/分支/dirty 状态记录；无真实上游请求。 |
| T1 配置和兼容 | 先写配置校验与序列化测试，再实现独立 N、逐组区间/探测数、默认值、旧客户端省略字段、乐观锁。 | 旧 JSON 读写；显式空名单；N 与健康阈值分离；闭区间/越界/重复组/无效模型；新字段可在后台编辑。 |
| T2 展示轮次 | 先写随机源、时钟、双实例稳定性测试，再完成 DB 持久轮次和迁移兼容。 | Cache 0/100% 与所有十分位端点；TTFT 整数端点；重启/刷新同值；新周期采用新配置；读请求无写副作用。 |
| T3 探测执行及预算 | 先写预算、并发、停用、超时和副作用失败测试；实现隔离 executor、共享 DB 预算和均匀调度，接入 Wire/Stop。 | PostgreSQL 双实例仅领取一个预算名额；第 100 次允许、第 101 次拒绝；展示轮次受事务/版本保护；探测失败、超时不改正常账号限流状态、不触发隐藏重试；派发前预检失败为 abandoned、不计可用率、退回预留预算并在 30 秒节流后允许同轮重新派发。 |
| T4 摘要合成 | 先写门槛与可用率矩阵测试，再完成按窗口/桶的批量读取。 | 达到 N 只用真实；低于 N 合并；零用户只用探测；无分母返回 null；复合组先合并分子/分母；历史桶用轮次 N，卡片选窗口内最新展示轮次；全部探测失败为异常；迟到结果不回填错桶。 |
| T5 后台与用户界面 | 先完善表单与页面失败测试，再接线 API、卡片、色块和空值呈现。 | 非调用授权用户能看发布摘要但不能调用；匿名拒绝；撤下后成功刷新移除；失败保留旧卡片并报错；设置不泄漏到用户 API；原布局和明细权限不变。 |
| T6 集成验证 | 使用隔离 PostgreSQL 和本地模拟响应；验证迁移、实例并发、配置冲突、跨桶查询及启停。 | 已通过 PostgreSQL 18 集成、服务及仓储/处理器/服务入口全包单测、Wire 生成与编译、前端 110 项、类型检查、生产构建和本地 Chromium 验收。结果见「当前验证与下轮复审」。 |

实施清单：

- [x] 接手时核对并记录上个对话遗留的未提交代码和当时缺口。
- [x] 更新需求与开发文档，记录已确认决策及预算边界。
- [x] 完成 T0–T6 的实现、测试和上一轮审查修复。
- [ ] 从当前工作树开始下一轮独立复审，复核 FR-01 至 FR-08 和关键回归。
- [x] 代码落地时同步更新工作树 CHANGELOG/HANDOFF；不部署、不推送，除非另行授权。

## 验证命令

所有命令先加载主项目环境脚本，再进入 E 盘功能工作树；测试只用本地模拟上游。

```powershell
. 'E:\sub2二次开发项目\tools\project-env.ps1'
Set-Location -LiteralPath 'E:\sub2二次开发项目\.worktrees\v2-low-traffic-20261202\backend'
# Windows 的全包测试需要 Git 自带的 sh。
$env:Path = 'C:\Program Files\Git\usr\bin;' + $env:Path
go test -p 1 -tags unit -count=1 ./internal/service
go test -p 1 -tags unit -count=1 ./internal/repository ./internal/handler ./cmd/server
```

```powershell
. 'E:\sub2二次开发项目\tools\project-env.ps1'
Set-Location -LiteralPath 'E:\sub2二次开发项目\.worktrees\v2-low-traffic-20261202\frontend'
& .\node_modules\.bin\vitest.cmd run src/features/channel-monitor-v2 src/api/__tests__/channelMonitorV2.spec.ts src/views/user/__tests__/ChannelStatusV2View.cards.spec.ts src/i18n/__tests__/localeKeyCompleteness.spec.ts
& .\node_modules\.bin\vue-tsc.cmd --noEmit
```

Wire 依赖变化后执行 `go generate ./cmd/server` 并检查生成差异；再编译服务入口。后端单测不替代 PostgreSQL 实库验证，须至少验证双实例预算原子性、配置冲突、跨桶查询与旧迁移。Chromium 已用本地模拟 API 核对原卡片、色块与权限边界。回滚时关闭新策略并停止派发，保留历史表，不破坏原真实聚合和用户数据。
