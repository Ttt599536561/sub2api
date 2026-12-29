# 0.2.33-r2 Linux 镜像

2026-12-29（北京时间）发布到 GHCR，支持 Linux amd64 和 arm64，允许匿名拉取。未部署到正式站或验收站。

```sh
docker pull ghcr.io/ttt599536561/sub2api-custom:0.2.33-r2
```

| 清单 | 摘要 |
| --- | --- |
| 镜像索引 | `sha256:d4e1c1162b20d0a2719598bd3823e5aba61a0becb4f1b3b59c108cb67b07a918` |
| linux/amd64 | `sha256:dbb470243cab8568372400a7114dfb8abc5eb822e0a1807a79bed11de8409e75` |
| linux/arm64 | `sha256:f8b3e8e94fc7e3aeef7802b7eeee0b43ecaa7bb0db3b888c6a49335be6cc1393` |

需要固定版本时，两个架构都可使用同一索引引用 `ghcr.io/ttt599536561/sub2api-custom@sha256:d4e1c1162b20d0a2719598bd3823e5aba61a0becb4f1b3b59c108cb67b07a918`。

## 构建与验证

- [发行源码 9b1d5aaa7](https://github.com/Ttt599536561/sub2api/commit/9b1d5aaa7ed95f2d99998c4eefd460f26ee8c1e7) 的 [CI](https://github.com/Ttt599536561/sub2api/actions/runs/52516438966) 和 [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/52516439102) 均通过。
- [发布配置 559c25f39](https://github.com/Ttt599536561/sub2api/commit/559c25f39fabe51384f634fe021a57ceb65fd640) 的 [CI](https://github.com/Ttt599536561/sub2api/actions/runs/52516784631) 和 [安全扫描](https://github.com/Ttt599536561/sub2api/actions/runs/52516784434) 均通过。
- [GitHub Actions 双架构构建](https://github.com/Ttt599536561/sub2api/actions/runs/52520177024)在两种架构的原生 Ubuntu 运行器分别校验了版本、Go 依赖、嵌入的迁移、运行资源和容器启动。两项构建及最终发布均成功。
- 匿名读取 GHCR，对照工作流产物核验索引、两种运行清单、配置及 OCI 源码和版本标签。逐层下载并校验 24 个运行层，共 95,609,985 字节。再次读取标签，摘要与发布产物一致。

## 从 0.2.29-r2 升级

- 备份 PostgreSQL，保留数据挂载、配置和密钥。新增 `253_group_image_price_8k.sql` 和 `254_allow_8k_image_usage.sql` 两份迁移。后者重建用量表图片尺寸约束，升级前安排变更窗口。[合并与迁移说明](../docs/changes/2026-12-29-upstream-v0233.md)
- 核对未结订单、多轮退款和批量图片冻结资金。旧版不识别带后缀的新退款过程日志，回退前先确认网关流水和退款状态。历史异常余额不会自动调整。[审查报告与只读核账查询](../docs/changes/2026-12-29-v0233-r2-review.md)
