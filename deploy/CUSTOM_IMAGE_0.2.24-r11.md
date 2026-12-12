# 0.2.24-r11 Linux 镜像

2026-12-04，GitHub Container Registry 已发布管理员账号近 24 小时缓存率功能及 DOMPurify 3.5.0 安全更新。支持 linux/amd64 与 linux/arm64。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.24-r11
```

| 清单 | SHA-256 |
| --- | --- |
| 镜像索引 | `sha256:87e066632143f95e675a6cd09df0eb7b1f1ef528998e33569854305815e04d97` |
| linux/amd64 | `sha256:c2ad5a3a301f23c7be90f233418890add4fefc3acfc37fe381a2164c52cb9eba` |
| linux/arm64 | `sha256:2cf18e5c56bc3e98c03f30dbc2347336cf1f8f9411fcaffd1a22060395835af7` |

业务提交 `b5cfd7f54` 的发布安全扫描发现 DOMPurify 旧版本依赖告警。依赖修复后的发行源码 `7308545ee77f7c02e484988045109537e14c6032` 与发布工作流提交 `8384f5b77a35f0a2bb415acd6c96be986af430e3` 均通过 CI 和安全扫描。[应用 CI](https://github.com/Ttt599536561/sub2api/actions/runs/47306101727) · [应用安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/47306101789) · [工作流 CI](https://github.com/Ttt599536561/sub2api/actions/runs/47306208387) · [工作流安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/47306208448)

两个架构均在原生 Linux 运行器完成构建与启动验证。GitHub Actions 核对了账号缓存率批量查询路由、二进制版本、源码提交、OCI 标签、初始化接口及前端首页。[镜像构建与发布](https://github.com/Ttt599536561/sub2api/actions/runs/47309084163)

匿名拉取并校验了两个架构合计 24 个不同运行层，共 92,721,275 字节。复读正式标签得到的索引摘要与 Actions 记录一致。

从 r10 升级无需新增数据库迁移。账号列表按已保存的用量记录统计近 24 小时的缓存率；历史写入只有 5 分钟和 1 小时明细时，查询会合计明细。服务器部署由用户另行安排。[缓存率统计口径](../docs/changes/2026-12-12-user-key-fast-and-cache-share.md#缓存率)
