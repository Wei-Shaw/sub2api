# Gateway sessions and model usage

[中文说明](#会话记录和模型用量)

Open **Admin → Session history** (`/admin/sessions`) with an administrator login. The default **All traffic** tab and **Session history** use the recorder. **Model usage** works without recording conversations.

## Before enabling recording

Recording is **off by default**. Enable it only for traffic you are authorized to inspect, after informing users and obtaining consent. Prompts, source code, tool arguments and results, attachments and model output may be confidential. Review database and backup access, retention and any access logs that include search terms.

1. Verify that all replicas share the same persistent `totp.encryption_key` (`TOTP_ENCRYPTION_KEY`, 32 bytes encoded as 64 hexadecimal characters). Preserve the existing key. Changing it can also make existing two-factor authentication secrets unreadable.
2. Add the following section under the existing `gateway` key in [config.yaml](../deploy/config.example.yaml). Replace `12` and `34` with the groups approved for capture. Restart the service.
3. Send a test request from an approved group. Check both the session list and the received and returned packets. For a restricted group list, use another group to check the exclusion.

```yaml
gateway:
  session_recording:
    enabled: true
    group_ids: [12, 34]
    retention_days: 7
    max_storage_mb: 1024
```

The corresponding environment variables are `GATEWAY_SESSION_RECORDING_ENABLED`, `GATEWAY_SESSION_RECORDING_GROUP_IDS` (comma-separated), `GATEWAY_SESSION_RECORDING_RETENTION_DAYS` and `GATEWAY_SESSION_RECORDING_MAX_STORAGE_MB`. An empty list (`group_ids: []`) includes **all current and future groups**. Recording continues when the page is closed or live refresh is paused. Group selection uses the authenticated key's group before routing. Set `enabled` to `false` and restart to stop new recordings.

## Inspecting a request

- **All traffic** starts with the last 24 hours across users, clients, models and recorded groups. It includes auxiliary calls and failures. The latest page receives new, in-flight and completed requests over WebSocket. Older pages stay in place. There are 100 completed requests per page, with live requests pinned above them on the first page.
- Select a row to open its packet details. Filter by time, user, client, active requests or text in the summary. Search matches requested and upstream models. The list shows the recording scope and retention period. Pausing refresh or hiding auxiliary calls changes only the display.
- In **Session history**, select a session, a question and a request. Use ↑ and ↓ to navigate requests, or switch to Conversation and select a message or tool. Older requests load in pages of 500.
- Received shows the inbound request. Sent compares headers and normalized JSON for each upstream attempt. Returned shows the upstream response, including streamed events and any reasoning summary the provider returned. Tools matches call IDs against the next non-auxiliary request in the same session and agent. An absent result can mean it has not arrived or was omitted.
- Double-click a body to enlarge it. Copy Raw and Copy curl use captured, decoded, redacted data. Review anything copied before sharing or replaying it. A curl example cannot reproduce a stateful WebSocket conversation.
- Live mode opens `/api/v1/admin/sessions/ws` and loads a snapshot after the connection is ready. Metadata updates change rows in place. The conversation view, active text searches and selected live details fetch data over HTTP when events arrive. Neither list polls while idle.
- Pausing, viewing older traffic or hiding the tab disconnects the feed. Reopening the latest page or reconnecting loads a fresh snapshot. Retries use backoff. After eight failed retries, choose **Retry**. Recording continues independently.
- Reverse proxies must pass WebSocket upgrades, the original host, Origin and the admin subprotocol. Do not log `Sec-WebSocket-Protocol`, which carries a login token. Use TLS outside a trusted network. Live events are local to the serving process. Completed records are shared through PostgreSQL.
- Sessions are scoped to user, API key, group and client. Without a recognized session identifier, requests for that key and client are grouped by the server's calendar day. Client, agent, question and auxiliary classifications are heuristic.

## Storage and access

The recorder observes authenticated inference requests passing through this gateway, including HTTP streaming and individual Responses WebSocket turns. Failures before model resolution can appear with only a route and status. Multipart requests, binary media uploads and live audio sessions retain metadata only. Model discovery and file management are excluded. Unread response bytes, unmapped transports and internal work by asynchronous jobs may be absent. Recording does not recover past requests.

- Credentials in known headers and query parameters are masked. The scrubber also checks common secret fields, token patterns and known credential echoes. It cannot reliably find every secret embedded in free text.
- The **searchable summary is plaintext** in PostgreSQL. It includes user and key names, model, client/session identifiers, prompt and reply previews and tool summaries. Packet details are compressed with zstd and encrypted with the application secret encryptor. Identical inbound and sent bodies share one copy.
- Default retention is seven days. Zero means no expiry. Expiry is set on insertion. Disabling recording or changing retention does not rewrite old rows. Expired rows are excluded immediately and cleaned up about every five minutes, including when capture is disabled.
- `max_storage_mb` is a soft limit on stored encrypted packet bytes across the table. It excludes summaries, indexes and database overhead. Zero removes the limit. Usage is reconciled periodically, so concurrent writers and replicas can temporarily exceed the limit. Above it, new rows keep only the summary. Monitor actual database and backup disk space separately.
- Inbound bodies larger than 4 MiB are omitted. Individual upstream bodies are capped at 8 MiB. Capture buffers are bounded to 20 MiB per request and 64 MiB in aggregate per process, with at most 16 upstream attempts. Overload can omit bodies or drop recordings. Database writes use a bounded background queue.
- The `/api/v1/admin/sessions` endpoints require an administrator JWT and use the existing admin checks. Admin API keys and MCP OAuth grants do not grant access. Detail reads are audited once per administrator and session per hour. Price edits are audited separately.

## Model usage

The report aggregates successful usage from `usage_logs` and final errors from `ops_error_logs`. Disabled or expired source logs can leave gaps. Daily aggregates contain identifiers, model, platform, counts, tokens and timing. They are stored independently of packet retention. Opening the report backfills missing days, newest first. The current and previous day are refreshed on demand at five-minute intervals.

Select up to 92 days. Comparisons use the preceding interval of the same length. Projects correspond to groups. Personal and program sources are inferred from key names and group membership. Rows without a key ID appear separately. User-agent hints distinguish interactive coding from programmatic traffic. These estimates do not affect routing or billing.

The matrix shows the eleven largest models plus Other. Expand rows for details, group variants, or export the filtered period as CSV. Costs use CNY per million fresh input, cached input and output tokens. The longest matching model prefix wins. Defaults use the application's pricing catalog at a fixed 7.2 CNY per USD. Models without an available price contribute zero. Changing an estimate recalculates displayed history without changing account balances or invoices.

# 会话记录和模型用量

用管理员账号登录，在侧栏打开「会话记录」（`/admin/sessions`）。默认打开「全部流量」，可切换到「会话记录」查看对话。「模型用量」独立读取现有用量和错误日志，即使关闭会话记录也可使用。

## 启用前

会话记录**默认关闭**。仅对获准检查的流量启用，先告知用户并征得同意。对话、代码、附件、工具参数和结果都可能包含敏感信息。请限制数据库、备份和可能记录搜索词的访问日志的读取范围。

1. 确认各实例使用同一个持久化的 `TOTP_ENCRYPTION_KEY`（`totp.encryption_key`，32 字节，64 个十六进制字符）。请保留现有密钥，更换它也可能导致历史双因素认证密钥无法读取。
2. 参考上面的 YAML 示例，在现有 `gateway` 节点下增加 `session_recording`，将 `group_ids` 改成已获授权的分组 ID，重启服务。`group_ids: []` 表示**现有和以后新增的所有分组**。关闭页面或暂停刷新后仍会持续录制。按路由前通过认证的 API Key 所属分组判断。
3. 使用授权分组发一条测试请求，在列表和详情中确认收发内容，若只允许部分分组录制，再验证其他分组的请求不会被记录。停用时将 `enabled` 设为 `false` 并重启。

也可以设置 `GATEWAY_SESSION_RECORDING_ENABLED`、`GATEWAY_SESSION_RECORDING_GROUP_IDS`（英文逗号分隔）、`GATEWAY_SESSION_RECORDING_RETENTION_DAYS`、`GATEWAY_SESSION_RECORDING_MAX_STORAGE_MB`。

## 排查请求

- 「全部流量」默认显示近 24 小时内录制的所有用户、客户端、模型和分组的请求，包含失败和辅助请求。每页显示 100 条已完成的请求。首页通过 WebSocket 接收新请求、进度和完成事件，进行中的请求置顶。翻到历史页后列表保持不动。
- 点击任意一条请求查看收发详情。可按时间、用户、客户端和进行状态筛选，搜索请求模型、实际模型、请求 ID 和摘要等。列表上方会显示录制范围和保留期限。暂停刷新和隐藏辅助请求只影响当前显示。
- 在「会话记录」的「分级」视图依次选择会话、提问、请求，使用 ↑ ↓ 切换请求。「对话」可以直接选择提问、回复或工具。每次加载 500 条历史请求。
- 「收到」显示客户端请求。「发出」按每次上游尝试比较请求头和格式统一后的 JSON。「返回」展示上游响应、流式事件和提供方返回的思考摘要。「工具」按调用 ID 在同一会话、同一代理的下一个非辅助请求中查找执行结果。结果可能尚未返回或未被记录。
- 双击正文可以放大。「复制 Raw」与「复制 curl」使用已解码、脱敏的记录。分享或重放前请先检查内容。单条 curl 命令无法重放有状态的 WebSocket 会话。
- 开启实时模式后，页面连接 `/api/v1/admin/sessions/ws` 并加载当前列表。新请求和状态变化直接更新对应行。会话视图、正文搜索和选中的流式请求详情在收到相关事件后按需通过 HTTP 读取，空闲时列表不轮询。
- 暂停、查看流量历史页或隐藏标签页会断开推送连接。回到最新页或重新连接后自动补齐列表。重试间隔逐渐延长，连续 8 次重试失败后可点「重试」。后台录制不受影响。
- 反向代理需支持 WebSocket 升级，保留原始 Host、Origin 和管理端子协议。`Sec-WebSocket-Protocol` 携带登录凭证，请勿将其写入日志。跨不可信网络访问时请使用 TLS。推送只覆盖当前实例，已完成的记录通过 PostgreSQL 共享。
- 按用户、密钥、分组和客户端隔离会话。未识别到会话标识时，同一密钥和客户端按服务器自然日归组。客户端、提问、辅助请求和子代理的分类均为推断。

## 存储和权限

- 记录经过本机网关认证的推理请求，支持 HTTP 流式响应和逐轮 Responses WebSocket。解析模型前就失败的请求可能只显示路由和状态。multipart、二进制媒体上传和实时音频仅记录元数据。模型列表及文件管理不在录制范围内。仅记录网关实际读写的数据，可能缺少未接入的传输路径、未读完的响应及异步任务内部请求。无法补录启用前的历史请求。
- 已知凭据头、敏感查询参数、常见密钥格式和部分敏感字段会被遮盖。自由文本里的敏感信息仍可能保留。**可搜索的摘要以明文存入 PostgreSQL**，包括用户与密钥名称、客户端和会话标识、模型、提问和回复预览、工具摘要。收发详情经 zstd 压缩后使用应用的密钥加密，收发正文相同时只存一份。
- 默认保留 7 天，0 表示永不过期。写入时确定到期时间。关闭记录或修改保留期不会重写旧数据。过期记录即时排除，后台每 5 分钟清理一次，停用后仍会清理。
- `max_storage_mb` 是全表加密正文的软上限，默认 1024 MiB，0 表示不限。达到上限后只存摘要。实例定期校准已用空间，并发写入时可能暂时超出。摘要、索引、数据库开销和备份不计入，请另行监控磁盘。
- 收到的请求体超过 4 MiB 时省略，单个上游正文最多保留 8 MiB。原始数据缓冲区每条请求最多 20 MiB，每个进程合计 64 MiB，最多记录 16 次上游尝试。后台队列或资源达到上限时可能省略正文或跳过记录。
- `/api/v1/admin/sessions` 下的接口要求管理员 JWT 并沿用后台权限检查，不接受管理 API Key 或 MCP OAuth。打开详情时，同一管理员查看同一会话每小时记一次审计。修改折算单价单独记审计。

## 模型用量

按服务器时区汇总 `usage_logs` 的成功记录和 `ops_error_logs` 的最终失败记录。源日志停用或已过期可能导致统计不完整。每日汇总只存标识、模型、平台、计数、Token 和时间数据，独立于会话保留期。首次查看时从近到远补算，每 5 分钟按需重算今天和昨天。

日期范围最多 92 天，环比使用紧邻的等长上一时段。「项目」对应分组。个人和程序来源由密钥名称及分组推断，没有密钥 ID 的记录单列。写代码和业务接口根据客户端标识判断。分类只用于报表。

矩阵展示用量最高的 11 个模型，剩余模型并入「其他」。支持展开明细、合并同系列和按当前筛选导出 CSV。折算单价以元每百万 Token 计价，区分新输入、缓存和输出。自定义前缀最长匹配优先。默认参考应用价格表，按 1 美元折合 7.2 元估算，无可用价格时按 0 计。改价后所有日期的显示随之更新，不影响扣费和账单。
