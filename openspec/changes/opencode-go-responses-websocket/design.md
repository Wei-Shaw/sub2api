# 设计：OpenCode Go Responses WebSocket 接入

## 1. 上游协议事实（2026-12-09 实测）

用线上 `opencode_go` 账号的真实 API Key 直接探测，结论如下：

| 项 | 结果 |
|---|---|
| 新基址（Go） | `https://opencode.ai/inference/go/openai/v1`（旧基址 `/zen/go/v1` 对 WS 返回 404） |
| 新基址（Zen） | `https://opencode.ai/inference/openai/v1` |
| WS 端点 | `wss://<基址>/responses`，握手返回 `101 Switching Protocols` |
| 必需请求头 | `Authorization: Bearer oc_sk_...`、`X-OpenCode-Session: <session>`、`User-Agent: opencode/<version>` |
| beta 头 | `OpenAI-Beta: responses_websockets=2026-02-06`（与 sub2api 现有 v2 值一致） |
| 缺失会话头 | WS 直接 `400 {"type":"invalid_request_error","message":"The Responses WebSocket requires a session."}`；HTTP 为 `400 MissingSessionID` |
| 帧格式 | 客户端发 `{"type":"response.create", ...}`（去掉 `stream`/`stream_options`/`background`），服务端回标准 Responses 事件序列（`response.created` → `response.*.delta` → `response.completed`） |
| 续链 | 下一轮带 `previous_response_id` + 仅新增 `input`，上游能记起上一轮内容 |
| 增量证据 | 第一轮 `input_tokens=42`；第二轮只发一句新问题，`input_tokens=56`（未重传上一轮上下文与输出），且模型正确回答暗号 |
| usage | `response.completed.usage` 为标准 OpenAI 字段，附 `opencode.billing_source/list_cost/allowance` |

说明：Cloudflare 前置会按 UA 做 bot 拦截，sub2api 已有的 `opencode/<version>` UA 逻辑必须同样应用到 WS 握手。

## 2. 现状与缺口

现有 WS 入口链路：

```
客户端 WS → handler.ResponsesWebSocket（准入/计费/选号）
          → service.forwardOpenAIWSIngress（协议决策 + 模式路由）
          → passthrough / ctx_pool / http_bridge
```

阻断点：

1. `OpenAIWSProtocolResolver.Resolve` 首先 `if !account.IsOpenAI()` → 返回 HTTP，opencode_go 永远进不了 WS 分支。
2. `isOpenAIAccountTransportCompatible` 对 `responses_websockets_v2_ingress` 只放行 Grok 或 resolver 判定为 WSv2 的账号；opencode 被排除（线上日志 `excluded=3`）。
3. `buildOpenAIWSHeaders` 不会为 API Key 账号注入 `X-OpenCode-Session`（HTTP 出站有 `applyOpenCodeSessionHeader`，WS 出站没有）。
4. 账号若仍配置旧基址 `/zen/go/v1`，WS 会 404；需要按平台做 WS 专用基址归一化。
5. handler 的 `strictPreviousResponseAffinity` 只对 `PlatformOpenAI` 生效，opencode 续链在换号时会静默失败。

有利条件（已验证代码）：

- `buildOpenAIResponsesWSURL` 对 API Key 账号走 `GetOpenAIBaseURL()`（该账号已配置 `api_base_urls.responses = .../inference/go/openai/v1`），再加 `/responses` 后换 `wss://`，URL 生成可直接复用。
- passthrough 中继里 Codex/OpenAI 专属逻辑（namespace 摊平、Responses Lite 归一化、tool name 别名、agent identity）都有 `IsOpenAI()/IsOpenAIOAuthLike()` 守卫，opencode 账号天然跳过。
- WS turn 计费与 usage 解析复用 `openai_ws_v2_passthrough_adapter` 的 `usageMeta`，不新增计费维度。

## 3. 方案

### 3.1 准入（opt-in）

`GatewayOpenAIWSConfig` 新增：

```go
// OpenCodeEnabled: 是否允许 OpenCode Go/Zen API Key 账号使用 Responses WS（默认 false）
OpenCodeEnabled bool `mapstructure:"opencode_enabled"`
```

- 默认 `false`，`SetDefault` 注册，供 `AutomaticEnv` 以 `GATEWAY_OPENAI_WS_OPENCODE_ENABLED` 覆盖。
- 生效条件：`enabled && !force_http && responses_websockets_v2 && opencode_enabled && account.Type == apikey && account.Concurrency > 0`。
- 账号未配置 responses 协议（`protocol_rules` 无 responses 且 `api_base_urls.responses` 为空）时回退 HTTP，避免无意义建连。

### 3.2 协议决策

`Resolve` 在 `IsOpenAI()` 分支之外增加 opencode 分支，返回 `responses_websockets_v2`，reason `opencode_ws_v2_enabled`；关闭开关时返回 `http_sse`，reason `opencode_disabled`。不改变 OpenAI/Grok 的任何分支顺序。

### 3.3 调度准入

`isOpenAIAccountTransportCompatible` 在 `responses_websockets_v2_ingress` 分支最前面增加：

```go
if account.Platform == PlatformOpenCodeGo {
    return s.getOpenAIWSProtocolResolver().Resolve(account).Transport == OpenAIUpstreamTransportResponsesWebsocketV2
}
```

即使 `mode_router_v2_enabled=true`，opencode 也以 resolver 结果为准，避免落入 ctx_pool 的 Codex 假设。

### 3.4 ingress 路由

在 `forwardOpenAIWSIngress` 解析出 `wsDecision` 之后、mode 路由之前：

```go
if account.Platform == PlatformOpenCodeGo {
    if wsDecision.Transport != WSv2 { return error }
    return s.proxyResponsesWebSocketV2Passthrough(...)
}
```

理由：opencode 的增量语义由客户端 `previous_response_id` 驱动，passthrough 最忠实；ctx_pool 会重写上下文、http_bridge 会丢失增量收益。

### 3.5 握手头与会话标识

在 passthrough 的 `buildOpenAIWSHeaders` 之后调用新函数：

```go
applyOpenCodeWSHandshakeHeaders(c, account, wsURL, headers, firstClientMessage)
```

行为：

1. 仅对 `opencode_go` + API Key + opencode.ai 官方主机生效（复用 `shouldSendOpenCodeSessionHeader`）。
2. 会话 ID 解析顺序：入站 `X-OpenCode-Session` → `prompt_cache_key` → `metadata.user_id` → 连接级生成 UUID（生成值缓存在 gin context，同一连接所有 turn 复用；重连时若客户端带稳定标识则沿用）。
3. 清除大小写变体后统一写 `X-OpenCode-Session`。
4. 无账号级 UA 覆写时补 `opencode/<version>`（复用 `openCodeUpstreamUserAgent`，版本可用 `OPENCODE_USER_AGENT_VERSION` 覆盖）。
5. `OpenAI-Beta` 由现有 `buildOpenAIWSHeaders` 写入 v2 值，保持不动。

### 3.6 上游地址归一化

`buildOpenAIResponsesWSURL` 对 `PlatformOpenCodeGo` 增加 WS 专用映射（仅替换 path 前缀，host/query 不变）：

- `/zen/go/v1` → `/inference/go/openai/v1`
- `/zen/v1` → `/inference/openai/v1`

已经使用 `/inference/*` 的账号原样透传。HTTP 出站不改，避免影响现网已验证链路。

### 3.7 续链与账号粘性

handler 中：

```go
strictPreviousResponseAffinity := previousResponseID != "" &&
    (requestPlatform == PlatformOpenAI || requestPlatform == PlatformOpenCodeGo)
```

保证带 `previous_response_id` 的帧只在本账号重试，不跨账号调度；失败时按现有 `previous_response_not_found` 语义显式返回，交给客户端重发完整上下文。

### 3.8 失败处理

| 场景 | 行为 |
|---|---|
| 握手 401/403 | 现有凭证类错误映射；账号健康 strike 逻辑不变 |
| 握手 400（缺 session/参数） | 记录响应体，按上游错误透传；不应触发账号冷却 |
| 429 | 复用现有 rate-limit signal + 换号（若帧无 previous_response_id） |
| 上游中途断开 | 现有 passthrough 断流处理；带 `previous_response_id` 的轮次不做静默降级 |
| 客户端不支持增量 | 客户端每帧自带完整 input，passthrough 原样转发，语义仍正确（只是没有增量收益） |

### 3.9 观测

- 日志沿用 `relay_dial_start/ok/failed`，补充 `platform=opencode_go`、`ws_host/ws_path`。
- usage_logs：`request_type=3 (ws_v2)`、`platform=opencode_go`、`account_id`、`upstream_model` 正常落库。
- 可选指标：WS 建连数、每轮 input_tokens 与同会话 HTTP 基线对比（验收脚本输出）。

## 4. 非目标

- 不在本次实现 ctx_pool 托管上下文或服务端会话缓存。
- 不迁移账号默认基址常量（旧基址 HTTP 仍可用）。
- 不扩展 composite 分组的 WS 平台白名单（本次只覆盖单平台 opencode 分组）。
- 不改前端页面。

## 5. 风险与缓解

| 风险 | 缓解 |
|---|---|
| 上游 WS 协议/头变更 | 全部逻辑集中在 resolver + 一个 header helper；关闭开关即回滚 |
| Cloudflare 按 UA/指纹拦截 | 复用已验证的 `opencode/<version>` UA 与账号 header_overrides；测试覆盖 |
| 续链跨账号失败 | 严格 previous_response 粘性 + 显式错误 |
| 计费口径偏差 | 复用现有 WS usage 解析；验收用 SQL 核对 usage_logs 与 allowance 字段 |
| 长连接占并发 | 复用 ingress lease 与每 key 连接上限配置 |
