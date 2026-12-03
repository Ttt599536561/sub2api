# 0.2.24-r9 Linux 镜像

2026-12-04，GitHub Container Registry 已发布渠道监控异步探测队列修订版，支持 linux/amd64 与 linux/arm64。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.24-r9
```

| 清单 | SHA-256 |
| --- | --- |
| 镜像索引 | `sha256:3e06f93886d90ad7db6d5a428f45df63b06977975422233d580da21ec18bd61b` |
| linux/amd64 | `sha256:8d20e2336466e80d61d2d6303395568108b5c8288b613aec9fbf9ead6ac3677c` |
| linux/arm64 | `sha256:9a8c3abe9519a57e6c41a37c8928f52120334431fe177ddaa2327fe271e60516` |

应用提交 `304355a44a8fb50793f9f55f3789f6cc5253f7b9` 和发布工作流提交 `ca9df4db99e10d80158f08e1f2b71a04f567131b` 均通过 CI 和安全扫描。工作流检出指定应用提交，通过 Docker 构建参数注入版本 `0.2.24-r9`。[应用 CI](https://github.com/Ttt599536561/sub2api/actions/runs/47181217047) · [应用安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/47181216543) · [工作流 CI](https://github.com/Ttt599536561/sub2api/actions/runs/47181510821) · [工作流安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/47181510646)

两个架构均在 GitHub 的原生 Linux 运行器上构建并启动。工作流核对了二进制版本、源码提交、迁移 269–272 和 OCI 标签，并验证了初始化接口、前端首页及已退役的 QQ 路由。[镜像构建与发布](https://github.com/Ttt599536561/sub2api/actions/runs/47184397795)

发布后匿名拉取并校验了两个架构合计 24 个不同运行层，合计 92,717,602 字节。复读正式标签得到的索引摘要与 GitHub Actions 记录一致。

从 r8 升级会应用迁移 269–272。迁移 272 在回填历史终态时锁定自动和手动探测尝试表的写入，大量历史数据宜安排在低流量时段升级。多副本实例完成全部升级后再核对新版派发节奏。服务器部署由用户另行安排。[轮次调度](../docs/changes/2026-12-04-channel-monitor-v2-probe-cadence.md) · [升级与回退说明](../docs/changes/2026-12-04-channel-monitor-v2-probe-reliability.md#数据库与升级)
