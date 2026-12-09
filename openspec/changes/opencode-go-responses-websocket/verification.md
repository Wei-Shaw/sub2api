# 验收标准与证据

## 1. 验收不变量

1. **开关关闭 = 升级前行为**：`opencode_enabled=false` 时，opencode_go 账号在 WS ingress 的选号失败信息、HTTP 回落路径、OpenAI/Grok WS 行为与本变更前一致。
2. **HTTP 链路零回归**：`/v1/chat/completions`、`/v1/responses` 的模型映射、计费、错误语义不变。
3. **增量语义**：同一 WS 连接第二轮带 `previous_response_id` 且只发新增 input，客户端→网关的上传字节数不随历史增长；模型能引用第一轮内容。
4. **可回滚**：关闭开关或 `force_http=true` 后，新连接立即回到 HTTP 行为，无需数据迁移。
5. **计费一致**：每一轮 `response.completed` 产生一条 `usage_logs`（`request_type` = ws_v2），`account_id`、`platform`、`total_cost` 与同模型 HTTP 请求口径一致。

## 2. Requirement → Evidence 矩阵

### 2.1 opencode-responses-websocket

| ID | 验收项 | 证据 | 状态 |
|---|---|---|---|
| AC1 | 开关开启后，opencode_go Key 的 WS 升级返回 `101` 并完成首轮 | canary 实测：`upgrade=101`，T1 `response.completed`，文本 `好的` | 通过 |
| AC2 | 同一连接第二轮 `previous_response_id` 续链成功 | T1 写入暗号，T2 回答 `蓝鲸42` | 通过 |
| AC3 | 第二轮只上传增量 | 审计日志：`first_turn body_bytes=146030`，`subsequent_turn body_bytes=261`（历史 72.9KB 背景）；同轮 TTFT 7.56s → 1.58s | 通过 |
| AC4 | 握手头正确 | 单测断言 `X-OpenCode-Session`、`User-Agent: opencode/<semver>`、`OpenAI-Beta: responses_websockets=2026-02-06`；真实上游 101 | 通过 |
| AC5 | 旧基址账号可用 | 单测：`/zen/go/v1` → `/inference/go/openai/v1`；`/zen/v1` → `/inference/openai/v1`；新基址保持不变 | 通过 |
| AC6 | 续链账号粘性 | 单测覆盖 `strictPreviousResponseAffinity` 平台判断；实测续链命中同一 account_id=3 | 通过 |
| AC7 | 计费落库 | canary SQL：两轮 `request_type=3`、`account_id=3`、`total_cost>0`（0.000033 / 0.0000432） | 通过 |
| AC8 | 默认关闭无影响 | 关闭开关重启后 WS 选号失败 `no available OpenAI accounts ... excluded=3`，与升级前一致；全量单测通过 | 通过 |
| AC9 | HTTP 回归 | canary `/v1/chat/completions` 200、`/v1/responses` 200 且正确回答；`go test` service/handler/config 全绿 | 通过 |
| AC10 | 构建与静态检查 | `go build ./...` 通过；`go test ./internal/service/... ./internal/handler/... ./internal/config/...` 通过 | 通过 |

## 3. 验收脚本

临时脚本（不入库）流程：

1. 建立 `ws://<网关>/v1/responses`，头：`Authorization`、`X-OpenCode-Session`、`OpenAI-Beta`。
2. T1：`response.create` 写入暗号；记录 TTFT、`usage`。
3. T2：同一连接，`previous_response_id` + 仅新问题；断言回答正确。
4. 长上下文变体：T1 携带 72.9KB 背景，T2 只发一句；读取网关审计日志的 `body_bytes`。
5. HTTP 对照：`/v1/chat/completions` 与 `/v1/responses` 全量历史各一次。

## 4. 灰度与回滚

- 本次在隔离 canary（独立 PG/Redis/端口，生产库副本）验证，不触碰生产流量。
- 生产开启前确认：`GATEWAY_OPENAI_WS_OPENCODE_ENABLED=true`、账号基址为 `/inference/*`（或由网关归一化）、监控 WS 握手失败率。
- 回滚：设置开关为 `false` 或 `gateway.openai_ws.force_http=true`，新连接回 HTTP；无需数据迁移。
