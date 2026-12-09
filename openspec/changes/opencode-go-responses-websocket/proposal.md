## Why

OpenCode Go 自 DeepSeek V4.1 Flash 1017 起支持 Responses WebSocket：同一会话的后续请求只上传新增内容，官方数据是首 token 中位数 3.04s → 1.83s、P90 6.75s → 2.89s、2s 内首 token 占比 20% → 64%。

当前 sub2api 的 Responses WebSocket 入口只接纳 OpenAI / Grok 平台账号（`isResponsesWebSocketCompositePlatform`、`isOpenAIAccountTransportCompatible`、`OpenAIWSProtocolResolver.Resolve` 均以 `account.IsOpenAI()` 为前提），OpenCode Go 账号一律回落 HTTP SSE。结果是：客户端每次把完整长上下文重新上传，单请求 2MB 量级，网关到上游虽有 gzip（约省 44%），但客户端到网关这一段无法压缩，长会话带宽与 TTFT 都受限。

本变更让 opencode_go API Key 账号可以走 WS ingress，并保留上游的 `previous_response_id` 增量语义，从而让"后续请求只传增量"在 sub2api 上成立。

## What Changes

- 新增 opt-in 配置 `gateway.openai_ws.opencode_enabled`（环境变量 `GATEWAY_OPENAI_WS_OPENCODE_ENABLED`，默认 `false`）。
- 协议决策器允许 `opencode_go` + `apikey` 账号在开启时返回 `responses_websockets_v2`，未开启/强制 HTTP/关闭 v2 时保持原有 HTTP 行为。
- WS ingress 对 opencode 账号固定走 passthrough 中继（客户端驱动的 `previous_response_id` 续链），不复用 Codex 专用的 ctx_pool/HTTP bridge 分支。
- 上游 WS 握手补齐 OpenCode 身份头：`X-OpenCode-Session`、`User-Agent: opencode/<version>`、`OpenAI-Beta: responses_websockets=2026-02-06`；会话标识按"客户端头 → prompt_cache_key → metadata.user_id → 连接级生成"解析，保证同一连接（及可重连场景）稳定。
- 上游 WS 地址兼容新旧基址：`/zen/go/v1` → `/inference/go/openai/v1`、`/zen/v1` → `/inference/openai/v1`（仅 WS 出站，HTTP 行为不变）。
- `previous_response_id` 会话对 opencode 也启用严格账号粘性，避免续链被调度到其他账号导致 `previous_response_not_found`。
- 补充单元测试（协议决策、调度准入、URL 归一化、握手头、passthrough 路由）、openspec 验收矩阵和运维文档。
- 不改动现有 OpenAI/Grok WS 行为、HTTP 链路、计费口径和数据库结构。

## Capabilities

### New Capabilities

- `opencode-responses-websocket`: 定义 OpenCode Go/Zen API Key 账号接入 Responses WebSocket 的准入、上游地址与身份头、passthrough 续链、账号粘性、usage/计费、失败语义与开关回滚。

### Modified Capabilities

无。

## Impact

- **网关**：`internal/service/openai_ws_protocol_resolver.go`、`openai_account_scheduler.go`、`openai_ws_forwarder_ingress.go`、`openai_ws_v2_passthrough_adapter.go`、`openai_ws_forwarder_payload.go`、`openai_opencode_session.go`。
- **配置**：`internal/config/config.go` 新增开关与默认值；`deploy/config.example.yaml` 增加示例。
- **入口**：`internal/handler/openai_gateway_handler.go` 的 `previous_response_id` 粘性平台判断。
- **数据库**：无迁移；`usage_logs.request_type` 复用 `ws_v2`。
- **计费**：复用现有 WS turn 计费与 usage 解析；不新增计价维度。
- **风险**：上游 WS 行为变更、Cloudflare 对 UA/会话头的拦截、续链跨账号失效；全部通过 opt-in 开关、账号粘性与快速回滚（关闭开关或 `force_http`）控制。
