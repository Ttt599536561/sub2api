# 0.2.24-r7 Linux 镜像

2026-12-03（北京时间），GitHub Container Registry 已发布双架构镜像并通过匿名拉取验证。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.24-r7
```

| 清单 | SHA-256 |
| --- | --- |
| 镜像索引 | `sha256:b695b65bfa61be000bf1fc3e90d0ab3027298e312cad3857f2edaf81570e9177` |
| linux/amd64 | `sha256:d4e7f6b92ed294b61c0170e88c4fef7c73d08700f0e2a3d9d718cda26cfe3cd9` |
| linux/arm64 | `sha256:30c4848ffd38a83929b4a7023c77cf780f17efe3ad72410393cd9f7a1007eaf5` |

发行源码为 `878c117d7071d36df5bd8075b47a710c7b650f50`，发布工作流为 `c62a9df560b3b8c4ad6bcc04cf06b4683b04577a`。两个提交的完整 CI 和安全扫描均已通过。[源码 CI](https://github.com/Ttt599536561/sub2api/actions/runs/47107919455) · [源码安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/47107919086) · [工作流 CI](https://github.com/Ttt599536561/sub2api/actions/runs/47107957702) · [工作流安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/47107957152)

两种原生 Linux 运行器分别构建并启动容器，核对版本、前端、初始化接口、迁移与 QQ 退役书签。发布后匿名核对了两种架构的 OCI 配置、源码与版本标签，并按 SHA-256 校验全部 24 个不同运行层，共 92,645,909 字节。重读正式标签得到同一索引摘要。[镜像构建](https://github.com/Ttt599536561/sub2api/actions/runs/47110981924)

由 r2 升级会应用渠道监控迁移 266 和 267。QQ 生图、历史领取和资金收尾入口已退役；仍有冻结、退款、钱包缓存待办或保留期内图片的实例，应在切换前用旧版处理。本次发布未部署服务器。[QQ 退役与升级条件](../docs/changes/2026-12-03-qq-image-retirement.md)
