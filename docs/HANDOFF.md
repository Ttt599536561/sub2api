# Sub2API 维护交接

## 当前代码和发布状态

**本地审查版 `0.2.33-r2`**　2026-12-29 在原合并分支 `merge/v0.2.33-r1` 修复订单、退款、批量图片资金和 Token 计费问题。未推送、发布、部署或修改线上账单。[审查报告、只读核账 SQL 和回退注意事项](changes/2026-12-29-v0233-r2-review.md)。

**本地合并版 `0.2.33-r1`**　2026-12-29 在分支 `merge/v0.2.33-r1` 合入官方 `v0.2.33`。尚未推送、构建发布镜像或部署。升级前请看[合并验证与两份新增迁移](changes/2026-12-29-upstream-v0233.md)。

**上次正式站核验版本为 `0.2.29-r2`。** 2026-12-12 21:51（北京时间）只读核对 `api.tangguo.xin`，容器健康，公开接口版本一致，`/health` 返回 200。

- [Linux 镜像与摘要](../deploy/CUSTOM_IMAGE_0.2.29-r2.md) · 应用源码 `a0605feaa` · 发布配置 `8e81c670f` · 支持 amd64 和 arm64。
- [本版变更](../CHANGELOG.md) · [上游合并](changes/2026-12-12-upstream-v0229.md) · [计费及模型映射复审](changes/2026-12-12-v0229-r2-review.md)。从 0.2.28-r16 升级无新增迁移。
- **待验证**　WebSocket 握手已通过。自 13:41 重载至 21:51 未再记录 Responses 426，尚无 WS 用量样本。下次有真实会话时按[桥接验收步骤](changes/2026-12-12-responses-websocket.md#验收与回退)核对输出和逐轮账单。

## 常用入口

[渠道状态与探测](channel-monitor-v2-safe-defaults.md) · [Fast 与缓存率](changes/2026-12-12-user-key-fast-and-cache-share.md) · [Responses 缓存键](changes/2026-12-12-group-responses-prompt-cache-key.md) · [菜单图标](changes/2026-12-12-custom-menu-icons.md)

[仓库与服务边界](AI_CONTEXT.md) · [升级与历史版本](../deploy/README.md) · [交接规范](../DEV_GUIDE.md#更新记录与交接规范)
