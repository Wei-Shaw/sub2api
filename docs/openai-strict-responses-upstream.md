# Strict raw Responses forwarding

Use this mode for an upstream that speaks the OpenAI Responses protocol directly and needs the original JSON or SSE bytes. For example, a provider may accept a custom tool definition that compatibility mode would translate, or require the literal value `reasoning.effort: "none"`.

| Mode | Behavior |
| --- | --- |
| Normal (default) | Applies model mapping and protocol compatibility transformations. |
| Passthrough | Uses the existing passthrough path, which can still adapt tools and normalize stream events. |
| Strict raw | Preserves request and response bodies, including upstream error bodies. Requires native HTTP Responses support. |

## Configure an account

1. Create or edit an **OpenAI → API Key** account. Set the upstream base URL and API key.
2. Under **Responses forwarding**, select **Strict raw Responses**. The API setting is `extra.openai_responses_forward_mode = "strict_raw"`.
3. Limit the account to models the upstream accepts by their requested names. Mapping source names can restrict selection. Mapping targets do not rename requests.
4. Send a non-streaming request and a streaming request to `/v1/responses`. Verify response IDs, usage, and a subsequent request with `previous_response_id`.

## Operating limits

- Covers HTTP `/v1/responses` and `/v1/responses/compact`, including JSON and SSE. WebSocket forwarding is disabled for this mode.
- The gateway authenticates callers and uses the account's upstream credential. Only selected request headers pass through. The normal response header filter applies.
- Scheduling, concurrency limits, permissions, and usage accounting still apply. Requests that require a channel model rewrite or a policy change to effort or service tier are rejected.
- A continuation needs its original strict account. If the binding is unavailable, start a new conversation. A session hint cannot authorize a different account.
- Use a trusted upstream. Its errors reach clients unchanged. The usage observer inspects up to 8 MiB per JSON response or SSE line. Larger payloads can be forwarded without complete usage or continuation metadata.

Select **Normal** or **Passthrough** to turn strict mode off. Existing accounts retain their current behavior.
