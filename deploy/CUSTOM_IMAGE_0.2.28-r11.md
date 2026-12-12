# 0.2.28-r11 Linux 镜像

**2026-12-12 已发布。** GitHub Actions 在两台原生 Linux 运行器上构建并验证镜像，GitHub Container Registry 已提供匿名拉取。服务器由用户自行升级。本次没有构建 macOS 产物或部署服务器。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.28-r11
```

| 清单 | SHA-256 |
| --- | --- |
| 镜像索引 | `sha256:98f62c845a1af2aa95c7f0e6e2ed473ca8ce94d1ed7a956d0a73749ab608532e` |
| linux/amd64 | `sha256:a32ec7ef787607adaa92c86b68f5d7797b942a59b11ecbb07ce45078826de281` |
| linux/arm64 | `sha256:c2685c613b985420d4c11d43bea07f74f746926004979bde964a09424876987b` |

## 构建与验证

| 对象 | 固定提交 | GitHub 检查 |
| --- | --- | --- |
| 发行源码 | [`a6192d11a881cd280ed10665d85b87a564894da2`](https://github.com/Ttt599536561/sub2api/commit/a6192d11a881cd280ed10665d85b87a564894da2) | [CI](https://github.com/Ttt599536561/sub2api/actions/runs/48886047503) · [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/48886047368) |
| 发布工作流与文档 | [`ec0d86a837860aaf4700be2af2ff87542eb3d3cd`](https://github.com/Ttt599536561/sub2api/commit/ec0d86a837860aaf4700be2af2ff87542eb3d3cd) | [CI](https://github.com/Ttt599536561/sub2api/actions/runs/48886181265) · [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/48886181344) |

[构建和发布](https://github.com/Ttt599536561/sub2api/actions/runs/48889177739)校验两份提交的 CI 与安全扫描、两种架构的二进制版本、源码标记、运行资源及启动响应。独立匿名拉取两个架构的配置和共 24 个不同运行层（94,006,873 字节），逐层校对大小和摘要，复读正式标签得到相同的索引摘要。

## 发行范围

- 基于[官方 v0.2.28 合并记录](../docs/changes/2026-12-11-upstream-v0228.md)，包含[渠道监控分组 TPS](../docs/channel-monitor-v2-safe-defaults.md#卡片指标)、[Responses 缓存键](../docs/changes/2026-12-12-group-responses-prompt-cache-key.md#出站规则)、[用户密钥付费 Fast](../docs/changes/2026-12-12-user-key-fast-and-cache-share.md#密钥付费-fast) 和[用户使用记录缓存率](../docs/changes/2026-12-12-user-key-fast-and-cache-share.md#缓存率)。
- [网关、计费和退款修复](../docs/changes/2026-12-12-v0228-r10-audit.md)涵盖推理等级预留、匿名 WebSocket 多轮记账、断连后结算、并发槽续租与上游延迟采样。采样默认关闭。
- 本地用户验收版本 `9be81ddba`。首次 GitHub 检查后，`c76255aa6` 升级 Go 1.27.5 和 x/net v0.64.0，`087a606b1` 处理检查返回值与测试辅助代码。`a6192d11a` 更新 Fast 显式编辑和升级回归用例。以上调整均保留用户端缓存率公式、展示及计费规则。
- [专用工作流](../.github/workflows/publish-custom-v0228-r11.yml)固定发行源码 `a6192d11a881cd280ed10665d85b87a564894da2`，仅构建 linux/amd64、linux/arm64。每种架构分别检查版本、OCI 标签、打包内容、首页和初始化接口，再合并公开清单。拒绝覆盖已存在的版本标签。

## 从 0.2.24-r11 升级

同为 r11 的两个版本属于不同上游基线。此次跨版本升级新增 **11 个 SQL 迁移**。仅从本地 0.2.28-r10 到本版时没有新增迁移。

1. 备份 PostgreSQL、Redis、配置与密钥。暂停退款及退款查单、风控配置编辑和用户平台配额写入，等待已接收的写请求和支付履约完成。排空旧网关长连接，防止旧副本重启时清理其他实例仍在使用的并发槽。
2. 由新版应用按完整文件名执行迁移，核对 [243 Ollama Cloud](../backend/migrations/243_ollama_cloud_channel_monitor_provider.sql) 以及 273–282。既有同号 Gemini 迁移保留。[274](../backend/migrations/274_channel_monitor_v2_tps_rollups.sql) 回填近 32 天，期间会锁定用量及监控相关源表的写入，需预留维护窗口。279 修正监控约束，280 保护风控账号排除名单。
3. 所有后端副本、清理和探测任务完成升级后再切换前端并刷新旧页面。先核对[风控与用户平台配额的滚动升级说明](README.md#用户平台配额的滚动升级)，确认新服务接管后恢复相应操作。检查历史缓存明细、长流和计费，再调整 TPS 区间或启用零天清理。
4. [281](../backend/migrations/281_group_responses_prompt_cache_key.sql) 的分组缓存键开关默认关闭，关闭时也会移除客户端传入的键。[282](../backend/migrations/282_user_key_fast.sql) 默认关闭用户自选付费 Fast。在新版网关全部接管后按组开放，旧 WebSocket 应重连。
5. 有待确认退款时，先按原支付渠道核账。若渠道回执丢失且没有可查询的退款编号，避免重复退款、提前返还余额或直接回滚到旧查单逻辑。回退时保留迁移和历史数据，暂停受影响的写入并按备份核对。
