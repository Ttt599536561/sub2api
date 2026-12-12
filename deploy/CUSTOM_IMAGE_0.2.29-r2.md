# 0.2.29-r2 Linux 镜像

2026-12-12 发布，支持 Linux amd64 和 arm64。当天 21:51（北京时间）核验正式站，容器与公开接口均为 `0.2.29-r2`，源码标记与下方发行提交一致，健康检查返回 200。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.29-r2
```

| 清单 | 摘要 |
| --- | --- |
| 镜像索引 | `sha256:08918998c6ab37c91b859dffc11a428bf9d9ee98491c645e3d416954817fbfe7` |
| linux/amd64 | `sha256:9c64cc90c7e63ff2223b3ca18814950d66718c6ee9da9a7c2fc42fd588cf7b5e` |
| linux/arm64 | `sha256:92ff6268c2b96220d81c6024070b2f76b2637bb1d4cd1113a011e9115881b425` |

## 构建与验证

- [发行源码 a0605feaa](https://github.com/Ttt599536561/sub2api/commit/a0605feaa7137342b0135af57a2cf3fbde7adf80) 的 [CI](https://github.com/Ttt599536561/sub2api/actions/runs/48978054294) 与 [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/48978054285) 均通过。
- [发布配置 8e81c670f](https://github.com/Ttt599536561/sub2api/commit/8e81c670f36b3d0c25b6b16532a75dccff8a84a6) 的 [CI](https://github.com/Ttt599536561/sub2api/actions/runs/48978170248) 与 [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/48978170278) 均通过。
- [GitHub Actions 双架构构建](https://github.com/Ttt599536561/sub2api/actions/runs/48979871450)在 Ubuntu 原生运行器验证二进制版本、运行资源及容器启动。GHCR 匿名校验覆盖索引、两种架构的配置、OCI 源码标记和 24 个不同运行层，共 94,086,433 字节。复读标签摘要与发布产物一致。

## 从 0.2.28-r16 升级

- [上游合并](../docs/changes/2026-12-12-upstream-v0229.md)引入 GPT-6.3 Astra、自定义中转档位控制及重置卡分窗口触发。默认保留现有分组计费规则。
- [r2 独立复审修正](../docs/changes/2026-12-12-v0229-r2-review.md)统一 Responses 转 Chat 与压缩回退后的强度记录，修正 Messages 模型后缀上限和压缩模型冷却。
- 从 r16 升级无需新增数据库迁移。替换完整镜像，保留数据挂载及 [WebSocket 代理和模式路由配置](../docs/changes/2026-12-12-responses-websocket.md)。若仍在 r14，请一并核对 [r16 的渠道探测与可用率变更](CUSTOM_IMAGE_0.2.28-r16.md)。
