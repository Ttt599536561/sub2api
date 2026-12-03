# 渠道监控 V2 开发文档：按分组立即探测与色块判定

2026-12-04 调度规则更新：本地已改为共同轮次内均匀错峰并发，取消 r7/r8 的全站预算、固定间隔与探测名额限制。下文有关旧预算的记录用于追溯历史。[最新调度与验收](../../changes/2026-12-04-channel-monitor-v2-probe-cadence.md)。

本地 `main` 的后续提交 `ccaf07dc4` 已将自动尝试改为可恢复的异步队列，并按实际参与组错峰出站。最近已核验的公开镜像为 `0.2.24-r8`；本计划的勾选仅表示本地开发与验收状态。[可靠派发与摘要验证](../../changes/2026-12-04-channel-monitor-v2-probe-reliability.md) · [发布与部署记录](../../HANDOFF.md#当前代码和发布状态)

**给接手开发的 AI**　~~逐项执行下方清单。~~ 可从已完成事项进入实现和复测。先读[本次 PRD](../../../tasks/prd-channel-monitor-v2-group-probe-status.md)，其中的验收结果是实现依据；真实请求门槛与备用指标沿用[低流量基线 PRD](../../../tasks/prd-channel-monitor-v2-low-traffic.md)。本文保留编码前的计划。r8 当时采用的预算、时间边界、迁移和验证结果见[实现交接](../../changes/2026-12-03-channel-monitor-v2-group-probe-status.md)。 勾选行保留原任务的删除线。**已替代**表示曾在旧版实现的做法，**未采用**表示设计备选，二者都不作为当前开发待办。

**目标**　管理员可以用已保存的模型验证指定分组。普通用户通过现有颜色判断最近一次验证结果和各时段的稳定性。

**技术栈与基线**　Go / Gin / Wire、PostgreSQL、Vue / TypeScript。r7 发行源码 `878c117d7`，写作时本地 `main` 为 `f7b5d78c7`。

## 1. 第一条验收用例

~~先用这个例子写失败测试，再动代码。~~ 复测时按下表比较三处输出。场景中没有真实用户请求，两次探测属于同一分组，均已完成。

| 开始时刻与结果 | 卡片当前颜色 | 20:00–20:05 | 20:05–20:10 | 整个窗口可用率 |
| --- | --- | --- | --- | --- |
| 20:01 自动失败 | 红 | 红 | 灰 | 0% |
| 在上例基础上，20:03 手动成功 | **绿** | **黄，仍是原格** | 灰 | **50%** |
| 换一种情况：20:01 失败，20:05 整才开始手动探测且成功 | **绿** | **红** | **绿** | **50%** |

当前状态看最近验证，历史格看该格内所有结果，窗口可用率看累计计数。不要把一个 `health` 结论同时用于三处。5 分钟是「近 90 分钟」视图的格宽，24 小时、7 天和 30 天视图沿用服务端现有分桶。

## 2. 接手入口

每次 PowerShell 调用先执行 `. 'E:\sub2二次开发项目\tools\project-env.ps1'`。从[项目入口](../../AI_START_HERE.md)定位 `sub2api`，核对分支与已有修改。在新工作树交接时，同时带上本计划和两份 PRD；本地未提交文件不会随新工作树自动出现。

| 要找的行为 | 现有文件和符号 | 本次工作 |
| --- | --- | --- |
| 管理员入口与运行模式 | [admin.go](../../../backend/internal/server/routes/admin.go) 的 `registerChannelMonitorV2Routes`、[V2 handler](../../../backend/internal/handler/channel_monitor_v2_handler.go) | ~~新增管理员写操作，使用现有管理员鉴权、审计及 V2 模式校验。配置可预先编辑，实际探测须在运行模式允许时执行。~~ 管理端由 [RunManualProbe](../../../backend/internal/handler/channel_monitor_v2_manual_probe.go) 处理。 |
| 调度、领取、执行、终结 | [probe_store.go](../../../backend/internal/service/channel_monitor_v2_probe_store.go) 的 `plan`、`claimMonitorProbes`；[probe_worker.go](../../../backend/internal/service/channel_monitor_v2_probe_worker.go) 的 `execute`、`authorizeDispatch`、`finishProbe`；[probe_executor.go](../../../backend/internal/service/channel_monitor_v2_probe_executor.go) | ~~手动请求领取目标组的任务；复用真实选路、模型、并发控制、出站前授权及终态判定。~~ [手动领取](../../../backend/internal/service/channel_monitor_v2_manual_probe.go)与自动队列共用出站前检查和结果判定。 |
| 轮次和尝试记录 | [迁移 267](../../../backend/migrations/267_channel_monitor_v2_display_rounds.sql) | ~~理解现有主键、轮次外键、完成记录索引及每日预算；如需扩表，新增向前兼容的迁移。~~ 迁移 268～272 已落地，涵盖双来源、共同轮次、持久队列、旧版退款及小时汇总。[数据库演进](../../changes/2026-12-04-channel-monitor-v2-probe-reliability.md#数据库与升级) |
| 公开统计 | [group_summary 仓储](../../../backend/internal/repository/channel_monitor_v2_group_summary.go) 的 `readSummaryProbes`、`populateGroupSummaries`；[group_summary 服务](../../../backend/internal/service/channel_monitor_v2_group_summary.go) 的 `ChannelMonitorV2SummaryValues` | ~~保留已有计数和指标，分别计算卡片当前色与历史格颜色。~~ 窗口累计、历史格和当前色有各自的读取路径，当前色由 `readLatestSummaryProbes` 提供最近的可见终态。 |
| 后台与用户卡片 | [后台设置面板](../../../frontend/src/features/channel-monitor-v2/MonitorSettingsPanel.vue)、[API 客户端](../../../frontend/src/api/channelMonitorV2.ts)、[卡片映射](../../../frontend/src/features/channel-monitor-v2/cards/monitorCards.ts) 的 `buildPublishedCards` | ~~后台在已保存分组上触发独立操作。现有前端已分别映射 `item.health` 和 `bucket.health`，优先保持用户端组件原样。~~ 后台已保存分组行可触发探测，用户页面沿用原组件。 |

## 3. 三项产品决策与实施顺序

~~以下问题来自 PRD 第 6 节，尚无定案。可以先完成任务 A 的分桶逻辑和测试、任务 B 的数据读取准备，以及后台接口的鉴权与归属测试。~~ 三项决定及对应实现如下。

| 原决策项 | 保留的约束与历史规则 | 原问题与实际决定 |
| --- | --- | --- |
| 手动名额 | 20:01 自动失败后，20:03 的手动操作应有机会立即发出。~~自动探测继续受上海自然日全站 100 次和均匀派发规则约束。~~ | ~~需决定手动是否计入这 100 次、是否影响自动轮内配额／下次允许时间，以及耗尽时如何回应管理员。原样套用自动 14 分 24 秒间隔无法满足验收示例。~~ **已替代**　r8 共用每日预算，手动可即时执行。当前自动、手动探测均取消专用预算和在途名额，保留实际账号容量检查。 |
| 当前状态有效期 | 历史格和窗口可用率始终基于真实结果。 | ~~决定最近终态查询的有效时间范围和当前颜色何时回灰。不要用页面刷新频率、5 分钟格宽或随手选的常数代替产品决策。~~ **已确定**　当前色采用最近 90 分钟内开始且在本次快照前已完成的探测，恰在 90 分钟边界仍有效，超过后回灰。 |
| 并发结果的顺序 | 每次结果都计数并按自身开始时刻归格。 | ~~比较「先开始后完成」与「后开始先完成」的两次探测；确定哪次控制顶栏，以及时间相同时的稳定次序。~~ **已确定**　按开始时刻从新到旧取一条有效终态。开始时刻相同，依次按轮次开始、序号和来源降序择一。 |

## 4. 分步实现

### 任务 A　固定历史格的颜色，保留原统计公式（FR-05～FR-08）

- [x] 五组输入均有表驱动断言，混合样本的两种可用率分别为 50% 和 80%。 ~~在 [group_summary 服务测试](../../../backend/internal/service/channel_monitor_v2_group_summary_test.go) 增加表驱动用例。零真实请求时，成功／失败数分别取 `0/0、1/0、0/1、1/1、4/1`，预期格色依次为 `no-data、healthy、critical、warning、warning`。最后两例的可用率分别为 0.5 和 0.8。先确认现有阈值算法不能满足所有混合用例。~~
- [x] 零真实请求的历史格按成功／失败组合判色。下表仍是复测依据。 ~~只在构建零真实样本的**历史格**时按下表取色。有真实请求时保留 r7 既有健康计算。备用缓存率、首 Token、`metric_health` 和可用率各走原路径；任何备用值都不能点亮一个空格。~~

```text
成功数 > 0 且失败数 > 0  → warning
仅有成功                 → healthy
仅有失败                 → critical
两者均为 0               → no-data
```

- [x] 终态按开始时刻归格。迁移 272 增量维护组小时计数，长窗口使用完整小时汇总，边界回查明细，保留相同的快照可见性。 ~~复用 `readSummaryProbes` 已实现的终态过滤与 `started_at` 分桶。区间为 `[start, end)`，只读取快照时间前已完成的 `success/failure`。20:04:58 开始、20:05:02 成功，完成后回写 20:00–20:05 的显示结果。避免按 `finished_at` 或 `round_start` 重新划分时间格。~~
- [x] 每笔有效样本在所属格和窗口总计中各计一次，真实请求门槛、忽略错误和零分母的空值均有对照测试。 ~~保留 `summaryGroups.forPeriod` 对总计和所属格各累加一次的行为。低于 N 时沿用真实请求与完成探测合并的可用率；达到 N 时沿用真实流量和忽略错误规则。纯探测窗口的分母为成功数加失败数；分母为零返回空值。~~

### 任务 B　单独计算卡片当前颜色（FR-04、FR-08）

- [x] `readLatestSummaryProbes` 在摘要的只读事务中按组一次读取，只考虑 90 分钟内开始、对本次快照可见的终态。 ~~在同一个只读、可重复读事务中获取每个已发布且有效分组的最近有效终态。用一次按组批量查询或索引查找，返回每组至多一条；不要把「最近一条」连接到历史事实后再次求和。记录须已派发、已完成，并且对本次 `asOf` 可见。有效期、排序及平局规则采用第 3 节最终决策。~~
- [x] 零真实请求时，顶栏取最近有效终态，时间格独立判色，窗口可用率保留累计值。公开 DTO 沿用原字段。 ~~摘要响应继续使用既有字段。纯探测样本时，最近成功给 `item.health=healthy`，最近失败给 `critical`；无有效状态给 `no-data`。`item.metrics.availability` 始终保留窗口累计值，`items[].buckets[].health` 单独取任务 A 的结果。有真实样本的既有统计和阈值路径应有对照测试，勿从最近一次探测推算真实请求的先后。~~
- [x] `TestChannelMonitorV2GroupSummaryLatestProbeAndMixedHistory` 校验同格黄、当前绿、50% 可用率，以及过期、迟到与可见性边界。 ~~在仓储集成测试中断言同一份响应同时含有 `item.health=healthy`、`bucket.health=warning`、`availability=0.5`。再测相反顺序、超过有效期、运行中结果以及查询后才完成的探测。公开 DTO 保持现有字段；账号、模型、来源、错误原因和内部计数仅在服务端或管理员诊断中使用。~~

### 任务 C　为指定分组领取一次手动探测（FR-01～FR-03、FR-07）

- [x] 分组定向与共用账号的隔离已通过 PostgreSQL 集成和环回上游验证。名单、运行模式、平台和组资格在服务端校验。 ~~以 [probe 集成测试](../../../backend/internal/service/channel_monitor_v2_probe_integration_test.go) 为起点，建立 A、B 两个共用账号的已保存分组。管理员请求 B 时，仅 B 获得尝试记录。对未发布、停用、越出监控范围或平台已停用的分组，验证没有上游派发。~~
- [x] `RunManualProbe` 以指定组、已保存配置版本和幂等键领取一次操作，使用该组保存的模型。按账号测试仍独立。**已替代**　r7/r8 自动调度每次只挑一个候选，当前自动调度按共同轮次分组错峰。 ~~在 service 层增加定向领取入口。建议请求携带分组 ID、所见配置版本及幂等键；服务端重新读取已保存配置并取该组的 `probe_model`。自动的 `claimMonitorProbes` 会从所有候选组挑一个，不能当成「立即测试 B」的实现。原来的按账号测试仍独立。~~
- [x] 轮次、手动序号与请求身份在同一事务内保存，提交后执行。**已替代**　预算预留属于 r8。 ~~在一个短事务中确认有效轮次、领取序号、记录来源／请求身份及预算预留。现有 attempts 主键是 `(group_id, round_start, ordinal)`，外键指向 display_rounds。迁移 268 将手动、自动尝试分表；各来源独立分配序号，联合身份为 `(source, group_id, round_start, ordinal)`。无当轮记录时走兼容现有 `plan` 的创建路径。事务提交后才执行上游请求。~~
- [x] 迁移 268 分表保存手动请求身份和配置版本，同一操作者、同键同内容在记录保留期内重放，同键异内容返回冲突。**已替代**　新版不再为新请求写预算预留。 ~~在独立的手动尝试表中保存可重放的请求身份、配置版本和预留信息，统一视图为两类记录标记来源。旧自动表保留原结构、主键和外键。针对相同操作者、请求键与请求内容重复提交，只返回同一次操作；同键不同内容拒绝，两个管理员或两个实例并发不能产生重复扣额或重复派发。~~
- [x] **已替代**　r8 的每日次数、14 分 24 秒间隔和固定在途名额已退出新版派发路径。迁移 271 处理混部时旧实例对真实预留的退款。已派发的超时／失败仍计入，页面刷新不重发。 ~~核对所有按 attempts 计数的读取点，包括自动公平排序、同轮目标次数、组内 running、全站并发、每日计数及 `next_allowed_at`。按第 3 节预算决策区分哪些计数共用。未派发只能退回该次**实际预留**的名额；跨午夜按领取时所属预算日处理。已派发且最终超时或上游失败记失败，不能因管理员刷新、HTTP 回应丢失而重发。~~
- [x] 手动与自动共用选路、出站授权和终态写回。最新实现另验证出站租约，已成功派发的原执行者可写回迟到结果，失去派发资格的执行者不会再访问上游。 ~~复用现有 worker 或从中提取共用的执行／终结方法。沿用出站前的配置版本、组平台、账号成员和可调度性检查；保持 `finishProbe` 从 running 到终态的一次性更新。覆盖配置保存后撤下分组、账号变更、进程退出和迟到的完成回调。现有对失联 running 的回收策略与自动探测保持兼容。~~

### 任务 D　接后台操作，保持公开卡片外观（FR-01～FR-04）

- [x] 管理员 POST 采用同步契约。首次合法请求执行后回读持久状态，同键请求在原操作进行中可得到 `running`；下方示例仍适用。 ~~**建议后台契约**：`POST /api/v1/admin/channel-monitor-v2/groups/{group_id}/probe`；使用管理员身份、`Idempotency-Key` 及配置版本。可采用同步返回该次持久化终态的方案，响应在管理员侧区分「成功」「已派发失败」「未派发」。~~ **未采用**　~~若采用异步方案，返回同一操作标识；提交成功与探测成功须有不同含义。~~ ~~用户端沿用原刷新请求。以下为建议的同步契约示例，返回体放入仓库现有响应封装的 `data` 中，`abandoned` 表示本次未形成可用性样本。~~ 最新的后台异步队列用于自动探测，手动 POST 不返回异步回执 ID。

```http
POST /api/v1/admin/channel-monitor-v2/groups/42/probe
Idempotency-Key: 4fd7cdb9-c3a2-48cb-abe6-f1a7e87b7e8a
Content-Type: application/json

{"config_version":12}
```

```json
{"group_id":42,"status":"success"}
```

- [x] 已挂接管理员鉴权、审计和 V2 模式守卫。受限密钥不能继承本操作。接口强制校验请求键，数据库约束负责持久幂等。**未采用**　通用幂等中间件备选。 ~~在 `registerChannelMonitorV2Routes` 中给写操作加 V2 运行模式守卫。沿用既有管理员权限边界；覆盖普通用户、受限管理员密钥和完整管理员。若借用幂等中间件，检查其观察模式、空键及未注入协调器时的行为，以持久化记录保证同一次点击只派发一次。~~
- [x] Wire 将现有单例 worker 注入 handler，生成装配和关闭流程均有校验。 ~~在 [handler Wire](../../../backend/internal/handler/wire.go) 中连接已有单例 worker 或窄接口。核查 [cmd/server/wire.go](../../../backend/cmd/server/wire.go) 的关闭顺序；按项目原方式重新生成 `wire_gen.go`，避免构造第二个自动探测循环。~~
- [x] 后台只对已保存且可探测的组提供操作。按钮与配置保存独立，在途禁止重复点击，请求结果丢失后复用原键。 ~~在后台已保存的分组行提供手动操作。调用独立的 POST；点击不隐式提交表单，遇到未保存模型／过期配置时使用现有后台交互提醒先保存或刷新。防止连续点击创建多个在途请求。新增操作文案仅限管理员。~~
- [x] 公开卡片保留原布局、标签、配色和悬停内容。浏览器验证覆盖 18 格、六种显示场景、悬停与重复刷新。 ~~用户卡片沿用 `buildPublishedCards`、[MonitorCard.vue](../../../frontend/src/features/channel-monitor-v2/cards/MonitorCard.vue) 和 [MonitorBars.vue](../../../frontend/src/features/channel-monitor-v2/cards/MonitorBars.vue) 的绑定。保留绿、黄、红、灰、现有文案与键盘／悬停交互。不得添加「已恢复」、时间戳、来源说明、次数、徽标、动画、图例或新样式。老详情链接、倍率可见性、公开名单和 legacy 模式继续按原逻辑处理。~~

## 5. 验证顺序与交付边界

编写本文时，r7 现有的 Go 分组摘要单测通过，下面的前端测试清单共 6 个文件、81 项通过。这是改动前基线；~~新功能仍需完成上述红绿测试和浏览器验收。~~ 已核验的 r8 与后续本地结果分别见[分组验收](../../changes/2026-12-03-channel-monitor-v2-group-probe-status.md)和[可靠派发验收](../../changes/2026-12-04-channel-monitor-v2-probe-reliability.md)。

~~以下是未来实现后的验证命令。~~ 以下命令可复用。分段运行时，每次都先加载主项目环境。Go 测试使用现有 E 盘缓存；PostgreSQL 专项使用隔离测试容器，执行前确认 Docker 数据盘在 E 盘。模拟上游并记录派发次数，避免对真实月卡账号发测试流量。

```powershell
. 'E:\sub2二次开发项目\tools\project-env.ps1'
Set-Location 'E:\sub2二次开发项目\backend'
go test -tags unit -count=1 -run 'TestChannelMonitorV2' ./internal/service ./internal/repository ./internal/handler ./internal/server/routes
go test -tags unit -count=1 -run '^(TestMonitorCadence|TestScopedAdminKeysCannotInheritCustomAdminRoutes)' ./internal/service ./internal/server/routes
go test -tags integration -count=1 -run 'TestChannelMonitorV2' ./internal/service ./internal/repository
go test -tags integration -count=1 -run '^TestProbeDurablePlanRegressions$' ./internal/service
go test -tags unit -count=1 ./cmd/server
```

```powershell
. 'E:\sub2二次开发项目\tools\project-env.ps1'
Set-Location 'E:\sub2二次开发项目\frontend'
& ./node_modules/.bin/vitest.cmd run src/api/__tests__/channelMonitorV2.spec.ts src/features/channel-monitor-v2/__tests__/MonitorSettingsPanel.spec.ts src/features/channel-monitor-v2/cards/__tests__ src/views/user/__tests__/ChannelStatusV2View.cards.spec.ts
& ./node_modules/.bin/vue-tsc.cmd --noEmit
```

- [x] 隔离数据库已验证并发重试、重复终结、配置变更和同账号跨组隔离。**已替代**　单一命名前缀不能覆盖所有后续用例，错峰续排和受限密钥还需单独匹配。 ~~新增 Go 用例名采用 `TestChannelMonitorV2…` 前缀，确认上述过滤器实际执行新增用例。集成测试把账号、分组和统计 fixture 放进隔离库或同一回滚事务。断言并发重试、重复 finish、配置变更前未派发及两个组共用账号均不会串组或重复计数。~~
- [x] 验收分层完成。固定时钟的 Go／PostgreSQL 用例覆盖分桶、过期和完成乱序；Chromium 连接模拟 API 检查卡片与后台按钮。编译后的应用另通过真实登录、隔离数据库和环回上游验证失败后复测成功、18 格及 50% 可用率。 ~~用模拟上游固定时钟执行第 1 节三组场景，再执行「全灰」「全部成功」「全部失败」「混合且最后失败」「跨格完成」以及第 3 节最终确定的过期／乱序场景。浏览器从后台真实入口触发，用户卡片按现有刷新节奏读取；检查当前颜色、历史颜色、窗口百分比和格数，不能只检查接口返回 200。~~
- [x] 变更记录与交接已归档。r8 的镜像发布单独有记录，`ccaf07dc4` 的完成依据为本地源码与验收。[最新实现和证据](../../changes/2026-12-04-channel-monitor-v2-probe-reliability.md) ~~实现完成时更新项目要求的变更与交接记录，记下测试命令、范围和实际结果。本开发文档只描述本地实现与验证；镜像构建和服务器部署另按当次任务范围执行。~~
