# 任务清单

## 1. 配置与协议决策

- [x] 1.1 `internal/config/config.go`：`GatewayOpenAIWSConfig` 新增 `OpenCodeEnabled`，`SetDefault("gateway.openai_ws.opencode_enabled", false)`，注释说明自动环境变量 `GATEWAY_OPENAI_WS_OPENCODE_ENABLED`
- [x] 1.2 `openai_ws_protocol_resolver.go`：新增 opencode_go 分支（enabled + v2 + apikey + concurrency>0 + 有 responses 基址），返回 WSv2；否则返回 HTTP 并给出 reason
- [x] 1.3 单元测试：开关关闭 / 全局 force_http / v2 关闭 / 非 apikey / 无 responses 基址 / 正常开启 六种组合

## 2. 调度与入口

- [x] 2.1 `openai_account_scheduler.go`：`isOpenAIAccountTransportCompatible` 的 Ingress 分支对 opencode_go 以 resolver 结果为准（不受 mode_router_v2 影响）
- [x] 2.2 `openai_ws_forwarder_ingress.go`：opencode 账号固定走 `proxyResponsesWebSocketV2Passthrough`，跳过 ctx_pool/http_bridge
- [x] 2.3 `openai_gateway_handler.go`：`strictPreviousResponseAffinity` 扩展到 `PlatformOpenCodeGo`
- [x] 2.4 单元测试：调度准入放行/拒绝、ingress 路由选择 passthrough、带 previous_response_id 的账号粘性

## 3. 上游地址与握手头

- [x] 3.1 `openai_ws_forwarder_payload.go`：opencode WS 基址归一化（`/zen/go/v1` → `/inference/go/openai/v1`，`/zen/v1` → `/inference/openai/v1`）
- [x] 3.2 `openai_opencode_session.go`：新增 `applyOpenCodeWSHandshakeHeaders`，复用会话解析与 UA 逻辑，连接级会话 ID 缓存
- [x] 3.3 `openai_ws_v2_passthrough_adapter.go`：headers 构建后调用 3.2
- [x] 3.4 单元测试：URL 归一化、会话头解析优先级、UA 补全、beta 头值

## 4. 计费与观测

- [x] 4.1 验证 passthrough usage 解析对 opencode usage 字段（含 `opencode.list_cost/allowance`）落库正确
- [x] 4.2 日志补充 platform/ws_host/ws_path，错误按既有语义映射
- [x] 4.3 集成测试：fake 上游返回 response.completed 后产生 ws_v2 usage 记录

## 5. 验收与交付

- [x] 5.1 `go build ./...`、`go test`（touched packages）、`golangci-lint run`（v2.13）
- [x] 5.2 真实环境两轮增量验证：T2 上下文正确 + upload 字节数不随历史增长 + usage 落库
- [x] 5.3 HTTP 回归：同一 Key 的 `/v1/responses` 与 `/v1/chat/completions` 行为不变
- [x] 5.4 默认关闭回归：开关关闭时 opencode WS 仍不可用，OpenAI/Grok WS 用例全通过
- [x] 5.5 `deploy/config.example.yaml` 与 README/运维说明
- [ ] 5.6 提交 fork 并向 Wei-Shaw/sub2api 创建 PR（含验收证据）
