# 实现证据

> 环境：隔离 canary（server 上独立 postgres/redis/端口 18733，数据为生产库副本），未切换生产流量。日期 2026-12-09。

## 1. 上游协议探测（真实 OpenCode Go 账号）

```text
GET/POST https://opencode.ai/inference/go/openai/v1/responses
  WS 握手（无 session） -> 101? 否：400 {"type":"invalid_request_error","message":"The Responses WebSocket requires a session."}
  WS 握手（带 X-OpenCode-Session + OpenAI-Beta + opencode UA） -> 101 Switching Protocols
  HTTP POST（带 X-OpenCode-Session） -> 200，返回标准 Responses 对象
```

两轮直连上游（不经过 sub2api）：

```text
T1 input_tokens=42  text='好的'
T2 input_tokens=56  text='蓝鲸42'  (previous_response_id + 仅新增 input)
```

## 2. canary 端到端（经过 sub2api WS ingress）

```text
T1: total=4.90s ttft=3.947s input=42 output=17 text='好的'
T2: total=3.14s ttft=3.131s input=56 output=22 text='蓝鲸42'
T2 remembered: True
```

增量（长上下文）：

```text
filler_bytes=72900
T1-long: total=8.71s ttft=7.562s input=14438 output=64 text='收到。'
T2-delta: total=1.59s ttft=1.583s input=14449 output=4 text='收到2'

审计日志 body_bytes:
  first_turn      = 146030
  subsequent_turn = 261
```

## 3. 计费落库（canary DB）

```text
 id    | model               | account_id | input | output | total_cost  | request_type
 18736 | deepseek-v4.1-flash | 3          | 56    | 22     | 0.0000432   | 3  (ws_v2)
 18735 | deepseek-v4.1-flash | 3          | 42    | 17     | 0.0000330   | 3  (ws_v2)
```

## 4. 网关日志

```text
[OpenAI WS v2 passthrough] ws_mode=passthrough ws_router=v2 relay_turn_completed account_id=3 turn=2
  turn_requested_model=deepseek-v4.1-flash turn_upstream_model=deepseek-v4.1-flash duration_ms=3118
  first_token_ms=3116 input_tokens=56 output_tokens=22
[OpenAI WS v2 passthrough] relay_completed account_id=3 ... turns=2 c2u_frames=2 u2c_frames=45
http request completed path=/v1/responses status_code=101 account_id=3 platform=opencode_go
```

## 5. HTTP 回归（canary）

```text
POST /v1/chat/completions -> 200（usage.prompt_tokens=34, completion_tokens=32）
POST /v1/responses（全量两轮历史） -> 200，回答 '蓝鲸42'，usage.input_tokens=56
```

## 6. 默认关闭回归

```text
GATEWAY_OPENAI_WS_OPENCODE_ENABLED=false 重启后：
  WS upgrade=101 -> 首帧后被关闭
  log: openai.websocket_account_select_failed
       error="no available OpenAI accounts supporting model: deepseek-v4.1-flash (pool=3, filtered: excluded=3)"
```

与变更前行为一致。

## 7. 自动化测试

```text
go build ./...                                             -> pass
go test ./internal/service/... ./internal/handler/... ./internal/config/...
  ok internal/service          163.604s
  ok internal/service/openai_ws_v2  3.414s
  ok internal/handler           44.162s
  ok internal/handler/admin      1.338s
  ok internal/config             1.299s
```

新增定向用例：

- `TestOpenAIWSProtocolResolver_Resolve_OpenCodeGo`（7 个子场景）
- `TestDefaultOpenAIAccountScheduler_IsAccountTransportCompatible_Branches` 新增 opencode 分支
- `TestNormalizeOpenCodeWSResponsesPath`
- `TestBuildOpenAIResponsesWSURL_OpenCodeBaseMapping`
- `TestApplyOpenCodeWSHandshakeHeaders_*`（4 个场景）
