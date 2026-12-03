# 0.2.24-r8 Linux 镜像

2026-12-04，GitHub Container Registry 发布双架构镜像，并通过匿名拉取验证。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.24-r8
```

| 清单 | SHA-256 |
| --- | --- |
| 镜像索引 | `sha256:f87089d763dd62c00beaf464e4133f835a588d9a644156f0d7f94a3fc27f2d01` |
| linux/amd64 | `sha256:e5c72b436578e8f2d9813dbfdd6013d9484459cb5cd686805f3bbfb995c67a86` |
| linux/arm64 | `sha256:d6300ca353e524f3622ff580c8b9cc310db3dffc8de8c5732b386dad6c808ece` |

应用源码 `0d9cce43d9d07a3ff1ba82510013882471fa4549` 和发布工作流 `b085b3dc28a7bfb0a2c060daf1dd2ce698449a2b` 均通过 CI 和安全扫描。[应用 CI](https://github.com/Ttt599536561/sub2api/actions/runs/47145813206) · [应用安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/47145813391) · [工作流 CI](https://github.com/Ttt599536561/sub2api/actions/runs/47145987375) · [工作流安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/47145987373)

两种 Linux 架构分别在原生运行器构建并启动。核验覆盖应用版本和源码、迁移 268、手动探测路由、静态资源、初始化接口及 QQ 退役书签。发布后匿名核对了索引、两种架构的清单、OCI 版本与源码标签，以及 24 个不同的运行层，共 92,659,421 字节。重读正式标签后索引摘要一致。[镜像构建](https://github.com/Ttt599536561/sub2api/actions/runs/47149533916)

从 r7 升级会应用迁移 268。新旧实例共存时，r7 实例返回的监控摘要只包含其支持的自动探测记录。本次发布未部署服务器。[分组探测与升级说明](../docs/changes/2026-12-03-channel-monitor-v2-group-probe-status.md)
