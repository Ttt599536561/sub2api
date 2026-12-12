# 0.2.28-r13 Linux 镜像

2026-12-12 已发布，支持 Linux amd64 和 arm64。未构建 macOS 产物，未部署服务器。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.28-r13
```

| 清单 | 摘要 |
| --- | --- |
| 镜像索引 | `sha256:fa6e0a2212c52d3815454a52c53a9afe71010cbab2a9030a4194d945625c4c76` |
| linux/amd64 | `sha256:7c8a4215290c93f9396aa4ec6696cb5aed96dac0143b963902132ae75e8ebdca` |
| linux/arm64 | `sha256:34ea2d6c29b5e3b995a50357513f4443cfa88c26c01d4450f71e61670356a5b4` |

## 构建与验证

- [发行源码 55ea4289d](https://github.com/Ttt599536561/sub2api/commit/55ea4289d455fd364a83f8a107002276a701c587) 的 [CI](https://github.com/Ttt599536561/sub2api/actions/runs/48897172692) 与 [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/48897172593) 通过。
- [发布配置 2ab330cfa](https://github.com/Ttt599536561/sub2api/commit/2ab330cfa26025bc1c65334ce278502e6a170a4f) 的 [CI](https://github.com/Ttt599536561/sub2api/actions/runs/48897393229) 与 [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/48897392982) 通过。
- [GitHub Actions](https://github.com/Ttt599536561/sub2api/actions/runs/48900073027) 分别在 Ubuntu 两种原生架构上构建、校验版本及运行资源、启动容器并检查响应，随后合并多架构清单。独立匿名拉取两个架构的配置和 24 个不同运行层（94,006,454 字节），大小、摘要和 OCI 源码标记均匹配，复读标签的摘要一致。

## 升级

从 0.2.28-r11 或 r12 升级无需新增数据库迁移。使用本镜像一起更新前后端并刷新页面。包含 [r12 分组平均 TPS 单值](../docs/channel-monitor-v2-safe-defaults.md#卡片指标)和 [r13 管理员使用记录缓存率](../docs/changes/2026-12-12-user-key-fast-and-cache-share.md#缓存率)。从 0.2.24-r11 跨版本升级仍需遵循[上版迁移顺序](CUSTOM_IMAGE_0.2.28-r11.md#从-0224-r11-升级)。
