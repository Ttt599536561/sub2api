# 0.2.24-r8 分组立即探测

[发布记录](../../deploy/CUSTOM_IMAGE_0.2.24-r8.md) · [当前探测与状态规则](../channel-monitor-v2-safe-defaults.md#分组探测)

[迁移 268](../../backend/migrations/268_channel_monitor_v2_manual_probes.sql)单独保存手动尝试、分组归属、操作者、请求键摘要和配置版本。新版用统一视图读取自动和手动终态。混合部署期间，旧 r7 实例只能显示自动记录。回退保留数据库迁移。

隔离 PostgreSQL 18.1、Redis 与模拟上游验证了重复提交同一操作键只派发一次。两次独立复测先失败后成功，摘要返回当前绿、同格黄、可用率 50%，共用账号的另一组未产生手动样本。后续[错峰调度](2026-12-04-channel-monitor-v2-probe-cadence.md)和[同次探测换号](../../deploy/CUSTOM_IMAGE_0.2.28-r16.md)分别随新版交付。
