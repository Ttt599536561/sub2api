# 正式站 Responses WebSocket 维护

2026-12-12，北京时间。正式站 `api.tangguo.xin` 运行 [0.2.28-r14](../../deploy/CUSTOM_IMAGE_0.2.28-r14.md)（`b712c3295`）。本次修改生产 Nginx 与 Sub2 持久化配置，沿用原镜像和数据库。账号模式由站主在后台管理。后续升级先核实运行镜像和挂载，再按下表验收。

## 按症状定位

| 现象 | 在哪里查 | 下一步 |
| --- | --- | --- |
| GET 返回 426，正文为 `WebSocket upgrade required (Upgrade: websocket)` | 对照 Nginx 与 Sub2 的时间、路径、方法和 HTTP 版本 | 检查客户端握手、各层代理的升级头和回源协议。此处尚未选择上游，无需因 426 升级镜像。 |
| GET 返回 101，随后出现 `websocket_read_first_message_failed` | 看首帧超时、关闭码和客户端日志 | 检查客户端是否在时限内发送了首条 `response.create`。只握手就关闭的自检也会留下此记录。 |
| `websocket_account_select_failed` | 看调度日志的候选数和过滤原因 | `model_not_supported` 先查请求模型、组内账号支持范围和模型映射，再核对账号的 WS 模式和可调度状态。 |
| 已出现 `ingress_ws_http_bridge_start` | 按轮次看 `ingress_ws_http_bridge_turn_completed` 的 `last_event` 和 `client_disconnected` | 正常终态为 `response.completed` 或 `response.done`，还要核对客户端收到输出及对应使用记录。单看日志名称会把失败终态算进去。 |

[握手检查](../../backend/internal/handler/openai_gateway_handler.go)要求 `Upgrade: websocket` 和含 `upgrade` 的 `Connection`。错误记录的 `client_request` 分类不能单独确定是哪一跳丢头。普通 POST 使用 HTTP/SSE，成功记录只能验证这条路径。

## 新增账号与批量维护

1. 在「账号管理 → 添加账号 / 编辑 → WS mode」选择模式。批量处理时只勾选同类 OpenAI API Key 账号，打开「批量编辑账号」，勾选 `WS mode`，选择模式后点「批量更新」。共享账号的改动会影响它所属的多个分组。
2. 已验证能通过 HTTP `POST /v1/responses` 返回 SSE 的中转账号可选「HTTP 桥接（http_bridge）」。客户端使用 WebSocket，网关向上游发 HTTP 请求并把 SSE 转回 WebSocket。仅支持 Chat Completions 或纯生图的账号不能凭这项设置获得 Responses 能力。
3. 「关闭（off）」保留普通 HTTP 处理，该 OpenAI 账号不参与 Responses WebSocket 调度。只在确认上游支持原生 WS 后考虑上下文池或透传。r14 新建表单显式写入 `off`，全局默认值仅在账号缺少有效配置时生效。新增或导入后复核，避免覆盖手动关闭的账号。

[新建表单](../../frontend/src/components/account/CreateAccountModal.vue) · [批量编辑](../../frontend/src/components/account/BulkEditAccountModal.vue) · [账号模式优先级](../../backend/internal/service/account.go) · [调度过滤](../../backend/internal/service/openai_account_scheduler.go) · [桥接实现](../../backend/internal/service/openai_ws_http_bridge.go)

## 更新服务时保留的配置

- Nginx 正式站当前使用 `/etc/nginx/sites-enabled/default`。三个入口为 `/v1/responses`、`/responses` 和 `/backend-api/codex/responses`。下面仅列关键指令。合并到已有配置并保留回源地址、Host、转发头和请求体限制，避免重复定义 `map` 或 `location`。
- 在 `http` 上下文定义以下映射。

```nginx
map $http_upgrade $sub2_responses_connection {
    default upgrade;
    ''      close;
}
```

- 在匹配这三个路径的代理块内保留以下设置。正式站使用的匹配表达式为 `^/(?:v1/|backend-api/codex/)?responses$`。

```nginx
proxy_http_version 1.1;
proxy_set_header Upgrade $http_upgrade;
proxy_set_header Connection $sub2_responses_connection;
proxy_buffering off;
proxy_read_timeout 900s;
```

- Sub2 容器内的 `/app/data/config.yaml` 由数据目录挂载。合并以下键并检查环境变量覆盖。仅设 `http_bridge_enabled` 无法启用按账号选择的桥接模式。

```yaml
gateway:
  openai_ws:
    mode_router_v2_enabled: true
    ingress_mode_default: "off"
```

修改前备份配置和原账号模式。Nginx 先执行 `nginx -t`，通过后平滑重载。更改 Sub2 启动配置时先排空请求再重启应用。只在后台改账号模式无需重启。参考[代理配置示例](../../deploy/EDGE_SECURITY.md)、[应用配置示例](../../deploy/config.example.yaml)及[首帧和连接限制](../../README.md#openai-responses-websocket-ingress-limits)。

## 本次验证与后续验收

- 调整前，Nginx 记录 GET HTTP/1.1，Sub2 记录 HTTP/1.0，代理未显式转发升级头。r14 启动前已有同类 426。12 月 12 日 13:40:53 等到连接为空后重启应用，13:40:56 健康检查恢复 200，13:41:23 完成 Nginx 重载。源站 HTTPS 三个路径均校验了 101 和 `Sec-WebSocket-Accept`，自检立即正常关闭，未发模型请求。
- 13:41:23 至 17:51:00，三个路径在 `ops_error_logs` 中新增 426 为 0。Nginx 记录 3 次自检和 142 次其他 101。非自检连接中，94 次等待首帧超时，48 次因两个候选账号均不支持请求模型而选取失败（`model_not_supported=2`）。这段时间没有观测到桥接开始或 WS 用量。**握手已恢复，生产桥接生成与计费仍待验证。**
- 17:51 只读复核，16 个未删除的 OpenAI API Key 账号中，10 个已配置 HTTP 桥接，其中 8 个为启用且可调度状态。账号数量随运营变化，仍需按目标分组检查模型支持范围。
- 后续用分组明确支持的模型观察一次正常对话，核对桥接开始、正常终态、客户端输出与逐轮计费。用量筛选为 `request_type = 3 OR (request_type = 0 AND openai_ws_mode = true)`，包括原生 WS 与桥接，按轮记录，不能当成握手数。不要用握手请求 ID 强行关联每轮账单。参见[多轮用量和断连处理](2026-12-12-v0228-r10-audit.md)。另检查普通 POST 仍能流式返回。
- 本机在与 r14 相关实现相同的 r16 工作区运行 Go 服务包桥接专项，含模拟 HTTP 流转发，测试通过。未用生产密钥主动发起计费生成。

## 回退

先比对备份与现状，保留之后的站点和账号改动。本次服务端备份位于管理员备份目录的 `sub2api-ws-20261212-*` 子目录，包含 `nginx.before`、`config.before`、`accounts.before` 和校验清单。配置可能含密钥，只在服务器本机核对。

只回退单个账号时在后台恢复原模式。若要关闭全局模式路由，先复核账号的旧版 WS 布尔开关，避免桥接账号被旧逻辑改走原生 WS。按需要恢复对应配置段，按上文重载或重启，复查健康、普通 POST 和预期握手行为。撤回代理升级头会重新阻断 WebSocket。
