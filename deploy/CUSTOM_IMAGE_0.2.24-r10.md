# 0.2.24-r10 Linux 镜像

2026-12-04，GitHub Container Registry 已发布渠道卡片缓存率修订版，支持 linux/amd64 与 linux/arm64。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.24-r10
```

| 清单 | SHA-256 |
| --- | --- |
| 镜像索引 | `sha256:16f29ba8a871c30dd1ea9601531c769f3ded55666069c55d43bc9318e3d7156b` |
| linux/amd64 | `sha256:b63b135b3a0818bf065316e50ba64ce01abf07cde16f7eeb8149df083dbfcbd9` |
| linux/arm64 | `sha256:3fd72dabbb20d71fc88219615cb240981f7f42ecdaa77c7be144fd235006d690` |

应用提交 `767f4f00b4a78d8f67438c443a2f74ab8f2d98d3` 与发布工作流提交 `e70009372ac6e798ef304bf8135b7b7697c68c67` 均通过 CI 和安全扫描。GitHub Actions 检出应用提交，并向二进制注入 `0.2.24-r10`。[应用 CI](https://github.com/Ttt599536561/sub2api/actions/runs/47193884959) · [应用安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/47193885126) · [工作流 CI](https://github.com/Ttt599536561/sub2api/actions/runs/47194029012) · [工作流安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/47194028849)

两个架构均在原生 Linux 运行器上构建并启动。工作流核对了二进制版本、源码提交、OCI 标签和 `cache_rate_available`，并验证了初始化接口、前端首页和历史迁移资源。[镜像构建与发布](https://github.com/Ttt599536561/sub2api/actions/runs/47197454088)

匿名拉取并校验了两种架构合计 24 个不同运行层，共 92,720,488 字节。复读正式标签的索引摘要与 GitHub Actions 记录一致。

从 r9 升级无需新增数据库迁移。卡片顶部复用最近有记录时间格的缓存率，能区分未计量输入与实测零命中。旧版已漏计的零费用内容策略拒绝 Token 需从原始用量重算相应时间段。服务器部署由用户另行安排。[缓存率取值与缺值规则](../tasks/prd-channel-monitor-v2-low-traffic.md#卡片缓存率取值)
