# Sub2API 更新日志

[正式站状态](docs/HANDOFF.md#当前代码和发布状态) · [镜像与升级](deploy/README.md) · [历史变更详情](docs/changes/)

## 2026-12-29

- **[0.2.33-r2](docs/changes/2026-12-29-v0233-r2-review.md)**　修复支付回调和对账竞态、退款重试重复回补、批量图片冻结冲突与余额缓存、Gemini 计数及断流误计、OpenAI 图片缓存拆分和 Fast 预留。已推送源码 `9b1d5aaa7`，准备通过 [Linux 双架构工作流](.github/workflows/publish-custom-v0233-r2.yml) 发布镜像。相对 r1 无新增迁移。升级和回退前核对历史异常及多轮退款意图。
- **[0.2.33-r1](docs/changes/2026-12-29-upstream-v0233.md)**　合入上游 `v0.2.33`，接入视频读取、Gemini 8K 图片计价、Claude 5.6 与进程平滑重载。保留二开的密钥 Fast、分组强制 Ultrafast、渠道探测、福利和订阅补额。新增两份数据库迁移。随 r2 提交到 main。

## 2026-12-12

- **[0.2.29-r2](deploy/CUSTOM_IMAGE_0.2.29-r2.md)**　已发布并在正式站核验。修复 Responses 转 Chat 的推理强度与账单偏差，补齐 Messages 模型后缀上限，按实际转发模型处理透传、压缩回退和冷却。[复现与验证](docs/changes/2026-12-12-v0229-r2-review.md)
- **0.2.29-r1**　合入上游 `v0.2.29`，增加 GPT-6.3 Astra、自定义中转档位计费和分窗口自动用卡。随 r2 发布。[兼容说明](docs/changes/2026-12-12-upstream-v0229.md)
- **正式站配置**　修复 [Responses WebSocket 握手 426](docs/changes/2026-12-12-responses-websocket.md)，[三个菜单图标](docs/changes/2026-12-12-custom-menu-icons.md)改为随主题变色。
- **[0.2.28-r16](deploy/CUSTOM_IMAGE_0.2.28-r16.md)**　手动和自动探测支持同组换号。包含 r15 的最近有效时间格可用率。[卡片规则](docs/channel-monitor-v2-safe-defaults.md)
- **[0.2.28-r14](deploy/CUSTOM_IMAGE_0.2.28-r14.md)**　平均 TPS 优先使用所选窗口的实测值，无样本时使用分组参考值。
- **[0.2.28-r13](deploy/CUSTOM_IMAGE_0.2.28-r13.md)**　管理员和用户使用记录统一显示缓存读取率。空闲组同轮显示单一 TPS 参考值。
- **[0.2.28-r11](deploy/CUSTOM_IMAGE_0.2.28-r11.md)**　合入上游 0.2.28，加入分组缓存键、密钥付费 Fast 与用户缓存率。跨版本升级需关注 TPS 回填、退款和长连接切换。

## 早期版本

| 版本 | 主要变化 |
| --- | --- |
| [0.2.24-r11](deploy/CUSTOM_IMAGE_0.2.24-r11.md) | 管理员账号近 24 小时缓存率、低流量卡片、分组复测、错峰调度和 [QQ 付费生图退役](docs/changes/2026-12-03-qq-image-retirement.md) |
| [0.2.21-r7](deploy/CUSTOM_IMAGE_0.2.21-r7.md) | [付费月卡续期与邀请发码退役](docs/changes/2026-11-18-paid-renewal-invite-retirement.md)、[订阅补额](docs/changes/2026-11-17-subscription-supplements.md) |
| [0.2.20-r3](deploy/CUSTOM_IMAGE_0.2.20-r3.md) | MCP 兼容与历史邀请活动 |
| [0.2.19-r2](deploy/CUSTOM_IMAGE_0.2.19-r2.md) | [强制 Ultrafast 与收费范围](docs/changes/2026-11-03-ultrafast-all-models.md) |
| [0.2.18-r2](deploy/CUSTOM_IMAGE_0.2.18-r2.md) 及更早 | [签到、抽奖和福利](docs/WELFARE_CENTER.md)、[月卡重置](docs/MONTHLY_SUBSCRIPTION_DAILY_RESET.md) |

更早的逐次提交与验收记录见 [2026-12-12 整理前的日志](https://github.com/Ttt599536561/sub2api/blob/202e5e294dd2115583fc7beada24dcbf56e1fdcf/CHANGELOG.md)。
