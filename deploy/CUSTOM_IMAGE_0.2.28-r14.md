# 0.2.28-r14 Linux 镜像

2026-12-12 已发布，支持 Linux amd64 和 arm64。未构建 macOS 产物，未部署服务器。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.28-r14
```

| 清单 | 摘要 |
| --- | --- |
| 镜像索引 | `sha256:b4c8e035b7bed96c51dcb49b432919823925058fc1f492fe078463e3d8d28358` |
| linux/amd64 | `sha256:9ff2f603f28b026354d8b170b3052db751a83c6031ce5c0c106513331353aae5` |
| linux/arm64 | `sha256:f0afccca6effc47bc03bf0860553ff6789ddebd35f66dd2429611a7643131dfe` |

## 构建与验证

- [发行源码 b712c3295](https://github.com/Ttt599536561/sub2api/commit/b712c32951e66e0206fe8714235c726bbbd27e8e) 的 [CI](https://github.com/Ttt599536561/sub2api/actions/runs/48905792521) 与 [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/48905792524) 通过。
- [发布配置 f0202c1f3](https://github.com/Ttt599536561/sub2api/commit/f0202c1f3ba0951e37411dfc6d27749e308d3b90) 的 [CI](https://github.com/Ttt599536561/sub2api/actions/runs/48905880161) 与 [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/48905880193) 通过。
- [GitHub Actions](https://github.com/Ttt599536561/sub2api/actions/runs/48908125552) 在原生 Ubuntu 运行器上完成双架构构建、二进制和资源检查、容器启动验证及多架构清单发布。匿名拉取并核对两种架构的配置和 24 个不同运行层（94,000,023 字节），大小、摘要及 OCI 源码标记均匹配。复读标签得到相同索引摘要。

## 升级

从 [0.2.28-r13](CUSTOM_IMAGE_0.2.28-r13.md) 升级无需新增数据库迁移或重填 TPS 区间。更新全部后端副本后，普通分组和已发布分组按所选窗口显示实测均速。没有有效实测时使用已配置区间的参考值，未配置时显示「—」。[分组 TPS 规则与验收](../tasks/prd-channel-monitor-v2-average-tps.md#r14-按窗口选择实测或参考值)
