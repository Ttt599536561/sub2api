# 0.2.28-r16 Linux 镜像

2026-12-12 已发布，支持 Linux amd64 和 arm64。未构建 macOS 产物，未部署服务器。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.28-r16
```

| 清单 | 摘要 |
| --- | --- |
| 镜像索引 | `sha256:703c24bc8a70260bb0257555b40dbcb6d9dfa771292593df6edd79fa7c14e586` |
| linux/amd64 | `sha256:b68977cb340991af7b227426f4f81549e040060422eb8eb6a421cc72c4743902` |
| linux/arm64 | `sha256:75ff66115c2bfd091713445124ef73af1abf3ed7710caabb4ec4bf042e87ae26` |

## 构建与验证

- [发行源码 8a62cac37](https://github.com/Ttt599536561/sub2api/commit/8a62cac374447631d32f81497ba43dfa5ff20636) 的 [CI](https://github.com/Ttt599536561/sub2api/actions/runs/48913419711) 和 [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/48913419666) 通过。
- [发布配置 87e9a82e2](https://github.com/Ttt599536561/sub2api/commit/87e9a82e20c68b772911eac123f178b912828b6e) 的 [CI](https://github.com/Ttt599536561/sub2api/actions/runs/48913525548) 和 [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/48913525615) 通过。
- [GitHub Actions](https://github.com/Ttt599536561/sub2api/actions/runs/48915333189) 在两个原生 Ubuntu 运行器上完成构建、二进制与资源校验、容器启动验证，再合并多架构清单。独立匿名拉取两种架构配置和 24 个不同运行层（94,011,711 字节），大小、摘要和 OCI 源码标记均匹配，复读标签得到相同索引摘要。

## 功能与升级

- [手动和自动探测支持同组换号](../tasks/prd-channel-monitor-v2-group-probe-status.md#r16-实现与验收)。一次探测内串行尝试，首次成功即结束，最终仅计一个分组结果。整次共用 25 秒预算，每次选号和模型请求限 12 秒。故障时上游调用量和费用可能增加。
- 包含 r15 的[最近时段可用率](../tasks/prd-channel-monitor-v2-low-traffic.md#卡片可用率取值)。面板跳过末尾无数据时段，保留有效的 0%。
- 从 [0.2.28-r14](CUSTOM_IMAGE_0.2.28-r14.md) 升级无需新增迁移或重填配置。更新全部应用副本及前端资源后刷新页面。旧副本仍可能按单账号结果判定探测。
