# 渠道监控 V2 · 分组平均 TPS 与自定义自动探测提示词

状态：本地主目录已实现 ｜ 2026-12-04 ｜ 发布基线：Sub2API 0.2.24-r11

## 用户卡片

在「渠道状态」（`/monitor`）的每张分组卡片右下角增加 **平均 TPS**，与首字耗时并排，四个指标按两行两列排列，例如 **25.8 tok/s**。跟随当前的 90 分钟、24 小时、7 天或 30 天窗口及刷新节奏。普通卡片和已发布分组卡片使用同一口径。

1. 单笔速度 = 上游计量的输出 Token 数 ÷ 请求总耗时（秒），含首字等待。同一组、同一窗口内对每笔有效样本的速度取算术平均，最后保留一位小数。真实文本请求沿用[运维面板的有效样本过滤](../backend/internal/repository/ops_repo_dashboard.go)，包括输出量和耗时均为正。
2. 先取真实请求；只要有一笔有效真实样本，就只用真实样本。没有有效真实样本时，取本组同一窗口内已完成的有效**自动探测**。两类均为空时显示 **—**。共用上游账号的分组分别计算。
3. 有效探测须成功、上游报告的实际输出 Token 数大于零、从实际发出请求到响应完成的耗时大于零。排队耗时剔除。**输出 1 个 Token 也计入**；回复长度由管理员通过提示词引导。失败、超时或缺少实测字段的记录跳过；旧探测数据保留空值。用户端只接收分组指标。已保存的提示词仅在管理员配置中回显，探测响应正文不进入公开摘要。

## 管理员配置与自动调度

在管理员「渠道监控 V2」（`/admin/channels/monitor`）已选分组的探测模型旁提供 **TPS 测试提示词自定义** 开关，新组和旧配置均默认关闭。开启后可填写多行文本；开启时若文本为空或全是空白，保存应提示填写，继续使用旧配置。按组保存，刷新页面或重启服务后可回读。草稿只影响编辑界面。

| 已保存的配置与组状态 | 该组每次自动探测实际发送的内容 |
| --- | --- |
| 开关关闭，包括从未填写提示词 | OpenAI 兼容聊天、Anthropic Messages、Gemini 请求均发送 `Reply with OK.`，输出上限为 1 Token。TypeSafe System One 使用专用问题 `Is this a connection test?`。 |
| 开关开启，组内真实请求数为零 | 每一次按原计划发出的自动探测都使用该组保存的文本。支持输出上限的文本协议须放宽默认的 1 Token 限制，使模型可以按提示生成较长回复。上限具体数值是实现参数，TPS 仍按实际输出计算。TypeSafe 在原生问题的 `instructions` 中传入自定义文本，沿用 `noul` 分值校验。此协议返回分值；测速只认上游实际报告的输出用量。 |
| 开关开启，有真实请求，但数量仍低于既有探测门槛 | 既有可用性探测使用默认短提示词。达到门槛时沿用原调度规则。 |

「无真实请求」按调度器的**上一完整汇总周期**（1 或 5 分钟）判断；「无有效 TPS 样本」按用户所选的**卡片窗口**判断。保存后新发出的任务应用新配置，已发出的请求按原配置完成。手动「立即探测」、每轮探测次数及错峰规则沿用[已交付的分组监控规则](prd-channel-monitor-v2-low-traffic.md#分组展示与统计)。关闭开关后恢复协议默认值，保留已填写文本，便于再次开启。

## 验收

- **配置与真实出站**：在模拟上游查看请求体。A 组启用提示词甲，每轮 3 次且无真实请求时，发出的 3 次均携带甲，同轮未启用的 B 组使用其协议默认值。覆盖首次打开、拒绝空白、保存乙、重启回读、关闭恢复默认；确认自定义文本能实际得到长于 1 Token 的输出。
- **真实请求优先**：近 90 分钟只有两笔合格探测，速度为 22 和 30 tok/s，卡片显示 **26.0 tok/s**。随后同一窗口有一笔真实请求测得 40 tok/s，下次刷新显示 **40.0 tok/s**。单笔无输出的 502 不提供真实 TPS 样本。
- **短回复及缺值**：唯一有效探测输出 1 Token、耗时 0.5 秒，显示 **2.0 tok/s**。失败、缺用量、缺耗时及窗外样本均不能填充指标。浏览器核对普通与发布卡片的布局、单位、分组隔离及窗口切换。

## 本机验收记录

2026-12-04，在 Sub2 主目录用 PostgreSQL 18.1、隔离服务进程、本地模拟 HTTP 上游和 Chrome 验收。

- 配置接口接受多行文本。提交全空白返回 HTTP 400，配置版本和原文均保持原值。保存乙后停止并重启应用进程，重新登录可读回乙。关闭后仍可回读该文本。
- 同轮三组各领取 3 次自动探测。零流量且开启的组每次发送甲，模拟上游返回 5 个输出 Token；关闭的组和上一完整周期仅有 1 笔失败请求的组每次发送默认文本，实测输出 1 个 Token。可设置输出上限的文本协议默认 1 Token，自定义时 256 Token。Codex OAuth 专用接口沿用适配器支持的字段，不能在原生请求中指定输出上限。TypeSafe 沿用原生分值校验。
- 在 PostgreSQL 中写入样本，调用普通矩阵与发布摘要 HTTP 接口核对。22 和 30 tok/s 得到 26.0，同组新增一笔 40 tok/s 真实请求后两者均切换为 40.0。共用账号的另一组单独得到 2.0；无输出的 502、缺字段、失败和窗外样本均不能填充值。复合组跨供应商计算同组平均值。
- 前端 137 项相关测试通过。Chrome 使用本地接口样例，在普通和发布两种模式下逐一切换四档窗口并刷新。1440px 和 360px 宽度均保持两行两列，右下角显示一位小数及单位，缺值显示「—」。
- 升级时应用[迁移 273](../backend/migrations/273_channel_monitor_v2_average_tps.sql)，为自动探测增加可空实测字段和有效样本索引，旧记录无需回填。新配置字段随既有分组 JSON 保存。

本轮 Go 专项按顶层测试计数：handler、service 与 repository 单测共 107 项，PostgreSQL 仓储集成 41 项，调度与服务集成 67 项，均通过。前端通过 TypeScript 类型检查、改动文件 ESLint 和 Vite 生产构建。

## 开发入口

沿现有链路增补字段和用例。分组配置从[后台编辑面板](../frontend/src/features/channel-monitor-v2/MonitorSettingsPanel.vue)到[配置校验](../backend/internal/service/channel_monitor_v2_low_traffic_config.go)；探测走[轮次计划与领取](../backend/internal/service/channel_monitor_v2_probe_store.go)、[协议执行器](../backend/internal/service/channel_monitor_v2_probe_executor.go)及[终态写回](../backend/internal/service/channel_monitor_v2_probe_worker.go)。用户端的[分组摘要](../backend/internal/repository/channel_monitor_v2_group_summary.go)和[普通矩阵](../backend/internal/repository/channel_monitor_v2_repo.go)汇入[现有卡片](../frontend/src/features/channel-monitor-v2/cards/MonitorCard.vue)。TPM/60 表示窗口吞吐量，平均输出 TPS 使用上文的逐请求口径。回归可扩展现有的 `TestOpsOutputTPSDistribution`、`TestChannelMonitorV2ProbeScheduling` 和 `TestChannelMonitorV2ProbeTypeSafeSystemOne`。
