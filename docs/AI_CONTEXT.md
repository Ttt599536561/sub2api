# Sub2API 项目上下文

## Identity

`sub2api` 主目录为 `E:/sub2二次开发项目`。Sub2 管理账号、渠道、API 代理、余额、订阅和福利，采用 Go/Gin/Ent、Vue/pnpm、PostgreSQL 与 Redis。每次 PowerShell 项目命令先执行 `. 'E:\sub2二次开发项目\tools\project-env.ps1'`。工作树及旧 C 盘联接见[机器索引](PROJECT_INDEX.json)，仓库和服务选择见[跨项目路由](AI_START_HERE.md)。

## Environments / publication

正式应用位于 `api.tangguo.xin`；`qq-test.tangguo.xin` 是有独立数据库、Redis 和配置的 Sub2 验收栈，远端目录为 `/srv/sub2-qq-test`。镜像仓库为 `ghcr.io/ttt599536561/sub2api-custom`。镜像版本、对应源码和部署证据从[当前交接](HANDOFF.md#当前代码和发布状态)进入，运行版本以目标实例核验结果为准。

## Task → source

| 任务 | 入口 |
| --- | --- |
| 用户端渠道监控 V2 | [卡片与探测规则](channel-monitor-v2-safe-defaults.md)、[管理员分组配置](../frontend/src/features/channel-monitor-v2/MonitorSettingsPanel.vue)、[自动探测](../backend/internal/service/channel_monitor_v2_probe_worker.go)、[分组摘要](../backend/internal/repository/channel_monitor_v2_group_summary.go)、[用户卡片](../frontend/src/features/channel-monitor-v2/cards/MonitorCard.vue) |
| 签到、抽奖与订阅 | [福利规则](WELFARE_CENTER.md)、[福利服务](../backend/internal/service/welfare_service.go)、[订阅补额历史](changes/2026-11-17-subscription-supplements.md) |
| 邮箱验证与换绑 | [账号邮箱绑定服务](../backend/internal/service/auth_email_binding.go) |
| Responses WebSocket 426、WS mode 和 HTTP 桥接 | [正式站维护与验收](changes/2026-12-12-responses-websocket.md)、[握手入口](../backend/internal/handler/openai_gateway_handler.go)、[账号调度](../backend/internal/service/openai_account_scheduler.go) |
| 侧栏自定义菜单、页面 URL 和 SVG 图标 | [图标恢复与主题检查](changes/2026-12-12-custom-menu-icons.md)、[设置表单](../frontend/src/views/admin/SettingsView.vue)、[侧栏渲染](../frontend/src/components/layout/AppSidebar.vue) |
| 发布和迁移 | [GitHub 工作流](../.github/workflows)、[发行记录](../deploy)、[数据库迁移](../backend/migrations) |

## Cross-project contract

Sub2 [管理并发布六类回复模板](../frontend/src/components/admin/QQReplyTemplatesPanel.vue)。检测仓 `E:/CodexData/sites/ai-check-20261011/cloudflare-qq` 的 `qq-menu-iq` 负责 QQ 连接、菜单与智商查询，凭专用同步令牌从 Sub2 验收站读取已发布版本。[模板同步约定](changes/2026-10-24-qq-reply-templates.md)

QQ 付费生图业务已退役。历史订单、图片、冻结余额及审计记录归原 Sub2 实例，旧版处理方式见[退役与升级说明](changes/2026-12-03-qq-image-retirement.md)。

## QQ 邀请发码退役及历史福利月卡

自动邀请发码和 NapCat 活动后台已退役。已发且有效的旧码、已兑换的福利月卡及历史对账仍由 Sub2 管理。[退役与权益兼容](changes/2026-11-18-paid-renewal-invite-retirement.md#qq-邀请发码退役) · [旧版 NapCat 运维归档](../deploy/NAPCAT_SETUP.md)

## Read next

接手先看[当前交接](HANDOFF.md#当前代码和发布状态)。版本沿革查[更新日志](../CHANGELOG.md)，提交与交接规则见[开发指南](../DEV_GUIDE.md#更新记录与交接规范)。
