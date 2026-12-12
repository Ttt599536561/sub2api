# Responses WebSocket 维护

[正式站版本](../HANDOFF.md#当前代码和发布状态) · [握手入口](../../backend/internal/handler/openai_gateway_handler.go) · [账号调度](../../backend/internal/service/openai_account_scheduler.go) · [桥接实现](../../backend/internal/service/openai_ws_http_bridge.go)

## 账号设置

「账号管理 → 添加账号 / 编辑 → WS mode」。批量设置时只勾选同类 OpenAI API Key 账号，进入「批量编辑账号」，勾选 `WS mode` 后更新。共享账号的修改会影响多个分组。

- **关闭**　新建默认值。保留普通 HTTP 请求，该账号不参与 Responses WebSocket 调度。
- **HTTP 桥接**　上游需支持 HTTP Responses 流。客户端使用 WebSocket，网关把上游 SSE 转回 WebSocket。仅支持 Chat Completions 的账号不适用。
- **上下文池或透传**　先确认上游支持原生 WebSocket。账号模式由站主维护，变更后无需重启。

## 升级时保留

- 正式站 Nginx 的 `/etc/nginx/sites-enabled/default` 对 `/v1/responses`、`/responses`、`/backend-api/codex/responses` 使用 HTTP/1.1 回源，显式转发 `Upgrade` 和 `Connection`，关闭响应缓冲，读取超时 900 秒。[代理示例](../../deploy/EDGE_SECURITY.md)
- 保留容器挂载的 `/app/data/config.yaml`。在 `gateway.openai_ws` 下设 `mode_router_v2_enabled: true` 和 `ingress_mode_default: "off"`。账号显式设置优先。只改 `http_bridge_enabled` 无法开启账号模式路由。[配置示例](../../deploy/config.example.yaml)

## 验收与回退

2026-12-12，正式站原先收到 HTTP/1.0 回源请求，缺少握手头。13:41 调整代理后，三个入口自检均返回 101。21:51 复核时容器仍保留配置，该时段没有新增 Responses 426，也没有 WS 用量样本。

| 现象 | 核对方法 |
| --- | --- |
| GET 426 | 对比客户端、各层代理和应用的握手头及 HTTP 版本。此时尚未选择上游。 |
| 101 后断开 | 查看首帧超时、关闭码和 `response.create`。若日志为 `model_not_supported`，检查同组可调度账号是否支持该模型及映射。 |
| 验证桥接成功 | 核对 `ingress_ws_http_bridge_start`、逐轮正常终态 `response.completed` 或 `response.done`、客户端收到的输出及逐笔计费。普通 POST 成功只能验证 HTTP 路径。 |

用量查询条件为 `request_type = 3 OR (request_type = 0 AND openai_ws_mode = true)`，包含原生与桥接，按轮记录。详见[断连与计费](2026-12-12-v0228-r10-audit.md)。

回退先核对服务器备份目录中的 `sub2api-ws-20261212-*` 与后续改动，只恢复必要的配置。Nginx 先执行 `nginx -t` 再平滑重载。调整全局模式前核对旧版账号开关，排空请求后重启应用。复查健康、普通 POST 和握手。
