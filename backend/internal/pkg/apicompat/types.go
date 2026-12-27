// Package apicompat provides type definitions and conversion utilities for
// translating between Anthropic Messages and OpenAI Responses API formats.
// It enables multi-protocol support so that clients using different API
// formats can be served through a unified gateway.
package apicompat

import (
	"bytes"
	"encoding/json"
)

// ---------------------------------------------------------------------------
// Anthropic Messages API types
// ---------------------------------------------------------------------------

// AnthropicRequest is the request body for POST /v1/messages.
type AnthropicRequest struct {
	Model       string             `json:"model"`
	MaxTokens   int                `json:"max_tokens"`
	System      json.RawMessage    `json:"system,omitempty"` // string or []AnthropicContentBlock
	Messages    []AnthropicMessage `json:"messages"`
	Tools       []AnthropicTool    `json:"tools,omitempty"`
	Stream      bool               `json:"stream,omitempty"`
	Temperature *float64           `json:"temperature,omitempty"`
	TopP        *float64           `json:"top_p,omitempty"`
	StopSeqs    []string           `json:"stop_sequences,omitempty"`
	Thinking    *AnthropicThinking `json:"thinking,omitempty"`
	ToolChoice  json.RawMessage    `json:"tool_choice,omitempty"`
	// Metadata 会被原样透传给上游。OAuth/Claude-Code 路径依赖 metadata.user_id
	// 参与上游的"是否为官方 Claude Code 请求"判定；如果经由本结构体重新序列化
	// 时丢弃该字段，网关侧后续的 metadata 重写(ensureClaudeOAuthMetadataUserID/
	// RewriteUserIDWithMasking) 在 body 里拿不到起点，就无法重建一个合法的
	// user_id，进而导致请求被归类为第三方 app。
	Metadata     json.RawMessage        `json:"metadata,omitempty"`
	OutputConfig *AnthropicOutputConfig `json:"output_config,omitempty"`
	CacheControl *AnthropicCacheControl `json:"cache_control,omitempty"`
}

// AnthropicOutputConfig controls output generation parameters.
type AnthropicOutputConfig struct {
	Effort string `json:"effort,omitempty"` // "low" | "medium" | "high" | "max"
}

// AnthropicThinking configures extended thinking in the Anthropic API.
type AnthropicThinking struct {
	Type         string `json:"type"`                    // "enabled" | "adaptive" | "disabled" | "between_tools"
	BudgetTokens int    `json:"budget_tokens,omitempty"` // max thinking tokens
}

// AnthropicMessage is a single message in the Anthropic conversation.
type AnthropicMessage struct {
	Role    string          `json:"role"` // "user" | "assistant"
	Content json.RawMessage `json:"content"`
}

// AnthropicContentBlock is one block inside a message's content array.
type AnthropicContentBlock struct {
	Type string `json:"type"`

	CacheControl *AnthropicCacheControl `json:"cache_control,omitempty"`

	// type=text
	Text string `json:"text,omitempty"`

	// type=thinking
	Thinking string `json:"thinking,omitempty"`
	// Signature carries provider encrypted reasoning (e.g. xAI encrypted_content)
	// so multi-turn Claude clients can round-trip it back on subsequent turns.
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"` // redacted_thinking

	// type=image
	Source *AnthropicImageSource `json:"source,omitempty"`

	// type=tool_use
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name,omitempty"`
	Input json.RawMessage `json:"input,omitempty"`

	// type=tool_result
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"` // string or []AnthropicContentBlock
	IsError   bool            `json:"is_error,omitempty"`

	// type=tool_reference (inside a ToolSearch tool_result)
	ToolName string `json:"tool_name,omitempty"`
}

func (b AnthropicContentBlock) MarshalJSON() ([]byte, error) {
	type anthropicContentBlock AnthropicContentBlock
	base := struct {
		anthropicContentBlock
	}{anthropicContentBlock: anthropicContentBlock(b)}

	switch b.Type {
	case "text":
		return json.Marshal(struct {
			Text string `json:"text"`
			anthropicContentBlock
		}{Text: b.Text, anthropicContentBlock: anthropicContentBlock(b)})
	case "thinking":
		// Anthropic always sends `signature` on thinking blocks (empty on
		// content_block_start); strict clients such as Grok Build reject the
		// block with "missing field `signature`" when the key is absent.
		return json.Marshal(struct {
			Thinking  string `json:"thinking"`
			Signature string `json:"signature"`
			anthropicContentBlock
		}{Thinking: b.Thinking, Signature: b.Signature, anthropicContentBlock: anthropicContentBlock(b)})
	default:
		return json.Marshal(base)
	}
}

// AnthropicImageSource describes the source data for an image content block.
type AnthropicImageSource struct {
	Type      string `json:"type"` // "base64" or "url"
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

// AnthropicTool describes a tool available to the model.
type AnthropicTool struct {
	Type         string                 `json:"type,omitempty"` // e.g. "web_search_20250305" for server tools
	Name         string                 `json:"name"`
	Description  string                 `json:"description,omitempty"`
	InputSchema  json.RawMessage        `json:"input_schema,omitempty"` // JSON Schema object
	CacheControl *AnthropicCacheControl `json:"cache_control,omitempty"`
	// DeferLoading marks a tool Claude Code reveals through ToolSearch.
	DeferLoading bool `json:"defer_loading,omitempty"`
}

// AnthropicCacheControl 对应 Anthropic API 的 cache_control 字段。
// ttl 默认由调用方决定；本项目策略见 claude.DefaultCacheControlTTL。
type AnthropicCacheControl struct {
	Type string `json:"type"`          // "ephemeral"
	TTL  string `json:"ttl,omitempty"` // "5m" / "1h" / 省略=默认 5m（由 Anthropic 判定）
}

// AnthropicResponse is the non-streaming response from POST /v1/messages.
//
// StopReason is a pointer so streaming message_start can emit JSON null
// (official Anthropic wire format). A plain string zero-value would marshal as
// "" which strict clients treat as invalid mid-stream state.
type AnthropicResponse struct {
	ID           string                  `json:"id"`
	Type         string                  `json:"type"` // "message"
	Role         string                  `json:"role"` // "assistant"
	Content      []AnthropicContentBlock `json:"content"`
	Model        string                  `json:"model"`
	StopReason   *string                 `json:"stop_reason"`
	StopSequence *string                 `json:"stop_sequence,omitempty"`
	Usage        AnthropicUsage          `json:"usage"`
}

// AnthropicStopReasonPtr returns a non-nil pointer to s for final stop reasons.
func AnthropicStopReasonPtr(s string) *string {
	return &s
}

// AnthropicStopReasonString returns the stop reason value, or "" when unset/null.
func AnthropicStopReasonString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// AnthropicPromptTokensDetails holds OpenAI-compatible prompt token details
// occasionally included by Anthropic-compatible providers.
type AnthropicPromptTokensDetails struct {
	CachedTokens        int  `json:"cached_tokens,omitempty"`
	CachedTokensPresent bool `json:"-"`
}

func (details *AnthropicPromptTokensDetails) UnmarshalJSON(data []byte) error {
	var decoded struct {
		CachedTokens *int `json:"cached_tokens"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*details = AnthropicPromptTokensDetails{}
	if decoded.CachedTokens != nil {
		details.CachedTokens = *decoded.CachedTokens
		details.CachedTokensPresent = true
	}
	return nil
}

func (details AnthropicPromptTokensDetails) MarshalJSON() ([]byte, error) {
	var cachedTokens *int
	if details.CachedTokensPresent || details.CachedTokens != 0 {
		cachedTokens = &details.CachedTokens
	}
	return json.Marshal(struct {
		CachedTokens *int `json:"cached_tokens,omitempty"`
	}{CachedTokens: cachedTokens})
}

// AnthropicCacheCreation holds Anthropic's cache creation TTL breakdown.
// Pointers preserve the distinction between an omitted field and an explicit
// zero in streaming usage events.
type AnthropicCacheCreation struct {
	Ephemeral5mInputTokens *int `json:"ephemeral_5m_input_tokens,omitempty"`
	Ephemeral1hInputTokens *int `json:"ephemeral_1h_input_tokens,omitempty"`
}

// AnthropicOutputTokensDetails is Anthropic's usage.output_tokens_details.
type AnthropicOutputTokensDetails struct {
	ThinkingTokens int `json:"thinking_tokens"`
}

// AnthropicUsage holds token counts in Anthropic format.
type AnthropicUsage struct {
	InputTokens              int                     `json:"input_tokens"`
	OutputTokens             int                     `json:"output_tokens"`
	CacheCreationInputTokens int                     `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int                     `json:"cache_read_input_tokens"`
	CacheCreation            *AnthropicCacheCreation `json:"cache_creation,omitempty"`
	// OutputTokensDetails breaks output_tokens down. thinking_tokens is a
	// subset of output_tokens, which stays the billed total.
	OutputTokensDetails *AnthropicOutputTokensDetails `json:"output_tokens_details,omitempty"`
	// Anthropic-compatible providers can also expose their native OpenAI-style
	// total/cache fields. Preserve them so callers can normalize provider totals
	// into Anthropic's mutually-exclusive billing buckets.
	PromptTokens          int                           `json:"prompt_tokens,omitempty"`
	CachedTokens          int                           `json:"cached_tokens,omitempty"`
	PromptTokensDetails   *AnthropicPromptTokensDetails `json:"prompt_tokens_details,omitempty"`
	PromptCacheHitTokens  *int                          `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens *int                          `json:"prompt_cache_miss_tokens,omitempty"`
	// ServerToolUse carries DeepSeek's nested per-call billing counters
	// (tool_search / tool_fetch / tool_image_search), kept as raw bytes so
	// unknown provider shapes cannot break token decoding and the field is
	// never re-serialized to clients (display counters are not tracked).
	ServerToolUse json.RawMessage `json:"-"`

	// Presence distinguishes explicit zero from missing/null; TTL details remain raw.
	CacheCreationInputTokensPresent bool `json:"-"`
	CacheReadInputTokensPresent     bool `json:"-"`
	CachedTokensPresent             bool `json:"-"`
}

func (usage *AnthropicUsage) UnmarshalJSON(data []byte) error {
	type usageAlias AnthropicUsage
	var decoded struct {
		usageAlias
		CacheCreationInputTokens *int            `json:"cache_creation_input_tokens"`
		CacheReadInputTokens     *int            `json:"cache_read_input_tokens"`
		CachedTokens             *int            `json:"cached_tokens"`
		ServerToolUse            json.RawMessage `json:"server_tool_use"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*usage = AnthropicUsage(decoded.usageAlias)
	usage.ServerToolUse = decoded.ServerToolUse
	if decoded.CacheCreationInputTokens != nil {
		usage.CacheCreationInputTokens = *decoded.CacheCreationInputTokens
		usage.CacheCreationInputTokensPresent = true
	}
	if decoded.CacheReadInputTokens != nil {
		usage.CacheReadInputTokens = *decoded.CacheReadInputTokens
		usage.CacheReadInputTokensPresent = true
	}
	if decoded.CachedTokens != nil {
		usage.CachedTokens = *decoded.CachedTokens
		usage.CachedTokensPresent = true
	}
	return nil
}

func (usage AnthropicUsage) HasCacheCreationInputTokens() bool {
	return usage.CacheCreationInputTokensPresent || usage.CacheCreationInputTokens != 0
}

// MarshalJSON preserves aggregate presence and raw TTL details without deriving totals.
func (usage AnthropicUsage) MarshalJSON() ([]byte, error) {
	type usageAlias AnthropicUsage
	var aggregate *int
	if usage.HasCacheCreationInputTokens() {
		aggregate = &usage.CacheCreationInputTokens
	}
	var cacheReadTokens, cachedTokens *int
	if usage.CacheReadInputTokensPresent || usage.CacheReadInputTokens != 0 {
		cacheReadTokens = &usage.CacheReadInputTokens
	}
	if usage.CachedTokensPresent || usage.CachedTokens != 0 {
		cachedTokens = &usage.CachedTokens
	}
	return json.Marshal(struct {
		usageAlias
		CacheCreationInputTokens *int `json:"cache_creation_input_tokens,omitempty"`
		CacheReadInputTokens     *int `json:"cache_read_input_tokens,omitempty"`
		CachedTokens             *int `json:"cached_tokens,omitempty"`
	}{usageAlias: usageAlias(usage), CacheCreationInputTokens: aggregate, CacheReadInputTokens: cacheReadTokens, CachedTokens: cachedTokens})
}

// ---------------------------------------------------------------------------
// Anthropic SSE event types
// ---------------------------------------------------------------------------

// AnthropicStreamEvent is a single SSE event in the Anthropic streaming protocol.
type AnthropicStreamEvent struct {
	Type string `json:"type"`

	// message_start
	Message *AnthropicResponse `json:"message,omitempty"`

	// content_block_start
	Index        *int                   `json:"index,omitempty"`
	ContentBlock *AnthropicContentBlock `json:"content_block,omitempty"`

	// content_block_delta
	Delta *AnthropicDelta `json:"delta,omitempty"`

	// message_delta
	Usage *AnthropicUsage `json:"usage,omitempty"`
}

// AnthropicDelta carries incremental content in streaming events.
type AnthropicDelta struct {
	Type string `json:"type,omitempty"` // "text_delta" | "input_json_delta" | "thinking_delta" | "signature_delta"

	// text_delta
	Text string `json:"text,omitempty"`

	// input_json_delta
	PartialJSON string `json:"partial_json,omitempty"`

	// thinking_delta
	Thinking string `json:"thinking,omitempty"`

	// signature_delta
	Signature string `json:"signature,omitempty"`

	// message_delta fields
	StopReason   string  `json:"stop_reason,omitempty"`
	StopSequence *string `json:"stop_sequence,omitempty"`
}

// ---------------------------------------------------------------------------
// OpenAI Responses API types
// ---------------------------------------------------------------------------

// ResponsesRequest is the request body for POST /v1/responses.
type ResponsesRequest struct {
	chatInputAudio     map[int]map[int]string
	PromptCacheOptions json.RawMessage     `json:"prompt_cache_options,omitempty"`
	Model              string              `json:"model"`
	Instructions       string              `json:"instructions,omitempty"`
	Input              json.RawMessage     `json:"input"` // string or []ResponsesInputItem
	MaxOutputTokens    *int                `json:"max_output_tokens,omitempty"`
	Temperature        *float64            `json:"temperature,omitempty"`
	TopP               *float64            `json:"top_p,omitempty"`
	Stream             bool                `json:"stream,omitempty"`
	Tools              []ResponsesTool     `json:"tools,omitempty"`
	Include            []string            `json:"include,omitempty"`
	Store              *bool               `json:"store,omitempty"`
	ParallelToolCalls  *bool               `json:"parallel_tool_calls,omitempty"`
	Reasoning          *ResponsesReasoning `json:"reasoning,omitempty"`
	Text               *ResponsesText      `json:"text,omitempty"`
	ToolChoice         json.RawMessage     `json:"tool_choice,omitempty"`
	ServiceTier        string              `json:"service_tier,omitempty"`
	PromptCacheKey     string              `json:"prompt_cache_key,omitempty"`
	PreviousResponseID string              `json:"previous_response_id,omitempty"`
	// Stop 在 Chat Completions 里是原生字段，Responses 协议本身没有。这里保留原样
	// （string 或 []string），仅在降级到 Chat Completions 时透传，避免客户端设的
	// 停止序列在转换层被静默丢弃。
	Stop json.RawMessage `json:"stop,omitempty"`

	// DeepSeek extension fields, passed through verbatim.
	SafetyCheck *SafetyCheckParam `json:"safety_check,omitempty"`
	Title       *TitleParam       `json:"title,omitempty"`
}

// SafetyCheckParam is the DeepSeek extension field enabling content safety
// review: {"level":"low"} (default) | {"level":"high"}.
type SafetyCheckParam struct {
	Level string `json:"level"` // "low" | "high"
}

// TitleParam is the DeepSeek extension field requesting a conversation title:
// {"enabled":true}.
type TitleParam struct {
	Enabled bool `json:"enabled"`
}

// ResponsesReasoning configures reasoning effort in the Responses API.
type ResponsesReasoning struct {
	Effort  string `json:"effort"`            // "low" | "medium" | "high" | "xhigh"
	Summary string `json:"summary,omitempty"` // "auto" | "concise" | "detailed"
}

// ResponsesText configures text output options in the Responses API.
type ResponsesText struct {
	Format    json.RawMessage `json:"format,omitempty"`
	Verbosity string          `json:"verbosity,omitempty"` // "low" | "medium" | "high"
}

// ResponsesInputItem is one item in the Responses API input array.
// The Type field determines which other fields are populated.
type ResponsesInputItem struct {
	// Common
	Type string `json:"type,omitempty"` // "message" for role-based messages

	// Role-based messages (developer/system/user/assistant)
	Role    string          `json:"role,omitempty"`
	Content json.RawMessage `json:"content,omitempty"` // string or []ResponsesContentPart

	// type=reasoning (multi-turn replay of encrypted reasoning)
	EncryptedContent string `json:"encrypted_content,omitempty"`

	// type=function_call
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	ID        string `json:"id,omitempty"`

	// type=function_call_output
	Output    string `json:"output,omitempty"`
	outputRaw json.RawMessage
}

func (i *ResponsesInputItem) UnmarshalJSON(data []byte) error {
	type alias ResponsesInputItem
	var wire struct {
		*alias
		Arguments json.RawMessage `json:"arguments"`
		Output    json.RawMessage `json:"output"`
	}

	*i = ResponsesInputItem{}
	wire.alias = (*alias)(i)
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}

	if args := bytes.TrimSpace(wire.Arguments); len(args) > 0 && !bytes.Equal(args, []byte("null")) {
		if err := json.Unmarshal(args, &i.Arguments); err != nil {
			i.Arguments = string(args)
		}
	}

	output := bytes.TrimSpace(wire.Output)
	if len(output) == 0 || bytes.Equal(output, []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(output, &i.Output); err == nil {
		return nil
	}

	i.outputRaw = append(i.outputRaw[:0], output...)
	i.Output = string(output)
	return nil
}

// ResponsesAnnotation describes an inline annotation (such as a URL citation)
// attached to an output_text content part in the Responses API.
type ResponsesAnnotation struct {
	Type       string `json:"type"` // "url_citation"
	URL        string `json:"url,omitempty"`
	Title      string `json:"title,omitempty"`
	StartIndex int    `json:"start_index"`
	EndIndex   int    `json:"end_index"`
}

// ResponsesContentPart is a typed content part in a Responses message.
type ResponsesContentPart struct {
	PromptCacheBreakpoint json.RawMessage       `json:"prompt_cache_breakpoint,omitempty"`
	Type                  string                `json:"type"` // "input_text" | "output_text" | "refusal" | "input_image" | "input_file"
	Text                  string                `json:"text,omitempty"`
	Refusal               string                `json:"refusal,omitempty"`   // type=refusal
	ImageURL              string                `json:"image_url,omitempty"` // data URI for input_image
	Annotations           []ResponsesAnnotation `json:"annotations,omitempty"`

	// input_file fields.
	Filename string `json:"filename,omitempty"`
	FileData string `json:"file_data,omitempty"` // data URI
	FileID   string `json:"file_id,omitempty"`
}

// ResponsesTool describes a tool in the Responses API.
type ResponsesTool struct {
	Type        string          `json:"type"` // "function" | "custom" | "web_search" | "x_search" | "local_shell" etc.
	Name        string          `json:"name,omitempty"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
	// type=tool_search: "client" means the caller executes the search.
	Execution string `json:"execution,omitempty"`

	// type=namespace 的子工具列表（tools 与 children 二选一，语义相同）。
	Tools    []ResponsesTool `json:"tools,omitempty"`
	Children []ResponsesTool `json:"children,omitempty"`

	// type=x_search
	AllowedXHandles          []string `json:"allowed_x_handles,omitempty"`
	ExcludedXHandles         []string `json:"excluded_x_handles,omitempty"`
	FromDate                 string   `json:"from_date,omitempty"`
	ToDate                   string   `json:"to_date,omitempty"`
	EnableImageUnderstanding *bool    `json:"enable_image_understanding,omitempty"`
	EnableVideoUnderstanding *bool    `json:"enable_video_understanding,omitempty"`
}

// UnmarshalJSON 容忍字符串形式的工具声明：codex 会以 "name" 简写声明 custom 工具，
func (t *ResponsesTool) UnmarshalJSON(data []byte) error {
	var name string
	if err := json.Unmarshal(data, &name); err == nil {
		*t = ResponsesTool{Type: "custom", Name: name}
		return nil
	}
	type alias ResponsesTool
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*t = ResponsesTool(a)
	return nil
}

// ResponsesResponse is the non-streaming response from POST /v1/responses.
type ResponsesResponse struct {
	ID     string `json:"id"`
	Object string `json:"object"` // "response"
	// CreatedAt is the unix creation timestamp. Strict Responses clients declare
	// it non-optional and abort with `missing field 'created_at'` when it is
	// absent, so it is always emitted — no omitempty. Same rule as ID (see the
	// "clients treat it as required" fallback in ChatCompletionsResponseToAnthropic).
	CreatedAt   int64             `json:"created_at"`
	Model       string            `json:"model"`
	Status      string            `json:"status"` // "completed" | "incomplete" | "failed"
	Output      []ResponsesOutput `json:"output"`
	Usage       *ResponsesUsage   `json:"usage,omitempty"`
	ServiceTier string            `json:"service_tier,omitempty"` // upstream tier, echoed back verbatim

	// incomplete_details is present when status="incomplete"
	IncompleteDetails *ResponsesIncompleteDetails `json:"incomplete_details,omitempty"`

	// Error is present when status="failed"
	Error *ResponsesError `json:"error,omitempty"`

	// RenderCustomToolCalls is set on an output rebuilt from stream events, where
	// the accumulator has always handed custom_tool_call items to the converters
	// as tool calls. An output the upstream delivered keeps them unrendered.
	RenderCustomToolCalls bool `json:"-"`

	// XAIServerSideSearch is set with RenderCustomToolCalls when the upstream is
	// xAI. A custom_tool_call that IsServerSideSearchCall then stays in the
	// output but is not rendered as a tool call, because xAI runs it itself.
	XAIServerSideSearch bool `json:"-"`
}

// ResponsesError describes an error in a failed response.
type ResponsesError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ResponsesIncompleteDetails explains why a response is incomplete.
type ResponsesIncompleteDetails struct {
	Reason string `json:"reason"` // "max_output_tokens" | "content_filter"
}

// ResponsesOutput is one output item in a Responses API response.
type ResponsesOutput struct {
	Type string `json:"type"` // "message" | "reasoning" | "function_call" | "web_search_call"

	// type=message
	ID      string                 `json:"id,omitempty"`
	Role    string                 `json:"role,omitempty"`
	Content []ResponsesContentPart `json:"content,omitempty"`
	Status  string                 `json:"status,omitempty"`

	// type=reasoning
	EncryptedContent string             `json:"encrypted_content,omitempty"`
	Summary          []ResponsesSummary `json:"summary,omitempty"`

	// type=function_call
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`
	// 来源为 namespace 子工具时的归属命名空间（codex 按 namespace+name 路由该调用）。
	Namespace string `json:"namespace,omitempty"`
	// Preserve the upstream encryption marker, including explicit null/[];
	// omitting it can make sealed arguments appear to be plaintext.
	EncryptedFunctionArgs json.RawMessage `json:"encrypted_function_args,omitempty"`

	// type=custom_tool_call（custom/freeform 工具，input 为自由文本）
	Input string `json:"input,omitempty"`

	// type=web_search_call
	Action *WebSearchAction `json:"action,omitempty"`
}

// MarshalJSON keeps message and tool_search_call items consistent with their
// streamed representation. Other output types retain their default encoding.
func (o ResponsesOutput) MarshalJSON() ([]byte, error) {
	if o.Type == "message" || o.Type == "tool_search_call" {
		return json.Marshal(responsesItemWire(&o))
	}
	type responsesOutputAlias ResponsesOutput
	return json.Marshal(responsesOutputAlias(o))
}

// UnmarshalJSON accepts both the Responses function-call string form and the
// tool_search_call object form for arguments. The bridge stores arguments as a
// string internally, so object arguments are retained as their raw JSON.
func (o *ResponsesOutput) UnmarshalJSON(data []byte) error {
	type responsesOutputAlias ResponsesOutput

	var kind struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &kind); err != nil {
		return err
	}
	if kind.Type != "tool_search_call" {
		var decoded responsesOutputAlias
		if err := json.Unmarshal(data, &decoded); err != nil {
			return err
		}
		*o = ResponsesOutput(decoded)
		return nil
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	arguments, hasArguments := fields["arguments"]
	delete(fields, "arguments")
	normalized, err := json.Marshal(fields)
	if err != nil {
		return err
	}

	var decoded responsesOutputAlias
	if err := json.Unmarshal(normalized, &decoded); err != nil {
		return err
	}
	*o = ResponsesOutput(decoded)
	if !hasArguments || string(arguments) == "null" {
		return nil
	}

	var argumentString string
	if err := json.Unmarshal(arguments, &argumentString); err == nil {
		o.Arguments = argumentString
	} else {
		o.Arguments = string(arguments)
	}
	return nil
}

// WebSearchAction describes the search action in a web_search_call output item.
type WebSearchAction struct {
	Type    string   `json:"type,omitempty"`    // "search"
	Query   string   `json:"query,omitempty"`   // primary search query
	Queries []string `json:"queries,omitempty"` // all search queries executed
	// URL and Sources stay raw: a strictly typed value of an unexpected shape
	// would fail decoding the whole terminal event that carries this call.
	URL     json.RawMessage `json:"url,omitempty"` // open_page / find_in_page target
	Sources json.RawMessage `json:"sources,omitempty"`
}

// ResponsesSummary is a summary text block inside a reasoning output.
type ResponsesSummary struct {
	Type string `json:"type"` // "summary_text"
	Text string `json:"text"`
}

// ResponsesUsage holds token counts in Responses API format.
type ResponsesUsage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	TotalTokens              int `json:"total_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`

	// Optional detailed breakdown
	InputTokensDetails  *ResponsesInputTokensDetails  `json:"input_tokens_details,omitempty"`
	OutputTokensDetails *ResponsesOutputTokensDetails `json:"output_tokens_details,omitempty"`

	// ServerSideToolUsageDetails is xAI's per-class success count object,
	// kept raw so Grok search counting can read it from a decoded response.
	ServerSideToolUsageDetails json.RawMessage `json:"server_side_tool_usage_details,omitempty"`
}

func (u *ResponsesUsage) UnmarshalJSON(data []byte) error {
	type responsesUsageAlias ResponsesUsage
	type cacheTokenPresence struct {
		CacheCreationTokens *int `json:"cache_creation_tokens"`
		CacheWriteTokens    *int `json:"cache_write_tokens"`
	}
	var aux struct {
		responsesUsageAlias
		PromptTokens            int                           `json:"prompt_tokens"`
		CompletionTokens        int                           `json:"completion_tokens"`
		CacheCreationTokens     int                           `json:"cache_creation_tokens"`
		CacheWriteInputTokens   int                           `json:"cache_write_input_tokens"`
		CacheWriteTokens        int                           `json:"cache_write_tokens"`
		PromptTokensDetails     *ResponsesInputTokensDetails  `json:"prompt_tokens_details,omitempty"`
		CompletionTokensDetails *ResponsesOutputTokensDetails `json:"completion_tokens_details,omitempty"`
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	var nestedPresence struct {
		InputTokensDetails  *cacheTokenPresence `json:"input_tokens_details"`
		PromptTokensDetails *cacheTokenPresence `json:"prompt_tokens_details"`
	}
	if err := json.Unmarshal(data, &nestedPresence); err != nil {
		return err
	}
	*u = ResponsesUsage(aux.responsesUsageAlias)
	if u.InputTokens == 0 && aux.PromptTokens != 0 {
		u.InputTokens = aux.PromptTokens
	}
	if u.OutputTokens == 0 && aux.CompletionTokens != 0 {
		u.OutputTokens = aux.CompletionTokens
	}
	if u.CacheCreationInputTokens == 0 {
		switch {
		case aux.CacheWriteInputTokens > 0:
			u.CacheCreationInputTokens = aux.CacheWriteInputTokens
		case aux.CacheCreationTokens > 0:
			u.CacheCreationInputTokens = aux.CacheCreationTokens
		case aux.CacheWriteTokens > 0:
			u.CacheCreationInputTokens = aux.CacheWriteTokens
		}
	}
	if u.InputTokensDetails == nil && aux.PromptTokensDetails != nil {
		u.InputTokensDetails = aux.PromptTokensDetails
	}
	if u.OutputTokensDetails == nil && aux.CompletionTokensDetails != nil {
		u.OutputTokensDetails = aux.CompletionTokensDetails
	}
	var canonicalCacheCreationTokens *int
	switch {
	case nestedPresence.InputTokensDetails != nil && nestedPresence.InputTokensDetails.CacheWriteTokens != nil:
		canonicalCacheCreationTokens = nestedPresence.InputTokensDetails.CacheWriteTokens
	case nestedPresence.PromptTokensDetails != nil && nestedPresence.PromptTokensDetails.CacheWriteTokens != nil:
		canonicalCacheCreationTokens = nestedPresence.PromptTokensDetails.CacheWriteTokens
	case nestedPresence.InputTokensDetails != nil && nestedPresence.InputTokensDetails.CacheCreationTokens != nil:
		canonicalCacheCreationTokens = nestedPresence.InputTokensDetails.CacheCreationTokens
	case nestedPresence.PromptTokensDetails != nil && nestedPresence.PromptTokensDetails.CacheCreationTokens != nil:
		canonicalCacheCreationTokens = nestedPresence.PromptTokensDetails.CacheCreationTokens
	}
	if canonicalCacheCreationTokens != nil {
		u.CacheCreationInputTokens = max(*canonicalCacheCreationTokens, 0)
	}
	if u.TotalTokens == 0 && (u.InputTokens != 0 || u.OutputTokens != 0) {
		u.TotalTokens = u.InputTokens + u.OutputTokens
	}
	return nil
}

// ResponsesInputTokensDetails breaks down input token usage.
type ResponsesInputTokensDetails struct {
	CachedTokens        int `json:"cached_tokens,omitempty"`
	AudioTokens         int `json:"audio_tokens,omitempty"`
	CacheCreationTokens int `json:"cache_creation_tokens,omitempty"`
	CacheWriteTokens    int `json:"cache_write_tokens,omitempty"`
}

// ResponsesOutputTokensDetails breaks down output token usage.
type ResponsesOutputTokensDetails struct {
	ReasoningTokens          int `json:"reasoning_tokens,omitempty"`
	AudioTokens              int `json:"audio_tokens,omitempty"`
	AcceptedPredictionTokens int `json:"accepted_prediction_tokens,omitempty"`
	RejectedPredictionTokens int `json:"rejected_prediction_tokens,omitempty"`
}

// ---------------------------------------------------------------------------
// Responses SSE event types
// ---------------------------------------------------------------------------

// ResponsesStreamEvent is a single SSE event in the Responses streaming protocol.
// The Type field corresponds to the "type" in the JSON payload.
type ResponsesStreamEvent struct {
	Type string `json:"type"`

	// response.created / response.completed / response.done / response.failed / response.incomplete
	Response *ResponsesResponse `json:"response,omitempty"`
	// 部分 OpenAI 兼容上游会把 usage 放在终止事件顶层，而不是 response.usage。
	Usage *ResponsesUsage `json:"usage,omitempty"`

	// response.output_item.added / response.output_item.done
	Item *ResponsesOutput `json:"item,omitempty"`

	// response.output_text.delta / response.output_text.done
	OutputIndex  int    `json:"output_index,omitempty"`
	ContentIndex int    `json:"content_index,omitempty"`
	Delta        string `json:"delta,omitempty"`
	Text         string `json:"text,omitempty"`
	Refusal      string `json:"refusal,omitempty"`
	ItemID       string `json:"item_id,omitempty"`

	// response.function_call_arguments.delta / done
	CallID    string `json:"call_id,omitempty"`
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments,omitempty"`

	// response.custom_tool_call_input.done
	Input string `json:"input,omitempty"`

	// response.reasoning_summary_text.delta / done
	// Reuses Text/Delta fields above, SummaryIndex identifies which summary part
	SummaryIndex int `json:"summary_index,omitempty"`

	// response.content_part.added / done and
	// response.reasoning_summary_part.added / done
	Part *ResponsesContentPart `json:"part,omitempty"`

	// response.output_text.annotation.added
	AnnotationIndex int                  `json:"annotation_index,omitempty"`
	Annotation      *ResponsesAnnotation `json:"annotation,omitempty"`

	// error event fields
	Code  string `json:"code,omitempty"`
	Param string `json:"param,omitempty"`

	// SequenceNumber orders streamed events. Strict Responses clients (Grok Build,
	// Codex CLI) declare it required and abort with `missing field 'sequence_number'`
	// when it is absent, so it is always emitted — no omitempty. Same rule as
	// ResponsesResponse.CreatedAt. Zero is a valid first-event value.
	SequenceNumber int `json:"sequence_number"`
}

// ---------------------------------------------------------------------------
// OpenAI Chat Completions API types
// ---------------------------------------------------------------------------

// ChatCompletionsRequest is the request body for POST /v1/chat/completions.
type ChatCompletionsRequest struct {
	ambiguousInputAudio bool
	PromptCacheOptions  json.RawMessage    `json:"prompt_cache_options,omitempty"`
	Model               string             `json:"model"`
	Messages            []ChatMessage      `json:"messages"`
	Instructions        string             `json:"instructions,omitempty"` // OpenAI Responses API compat
	MaxTokens           *int               `json:"max_tokens,omitempty"`
	MaxCompletionTokens *int               `json:"max_completion_tokens,omitempty"`
	Temperature         *float64           `json:"temperature,omitempty"`
	TopP                *float64           `json:"top_p,omitempty"`
	Stream              bool               `json:"stream,omitempty"`
	StreamOptions       *ChatStreamOptions `json:"stream_options,omitempty"`
	Tools               []ChatTool         `json:"tools,omitempty"`
	ParallelToolCalls   *bool              `json:"parallel_tool_calls,omitempty"`
	ToolChoice          json.RawMessage    `json:"tool_choice,omitempty"`
	ReasoningEffort     string             `json:"reasoning_effort,omitempty"` // "low" | "medium" | "high" | "xhigh"
	ServiceTier         string             `json:"service_tier,omitempty"`
	Stop                json.RawMessage    `json:"stop,omitempty"` // string or []string
	ResponseFormat      json.RawMessage    `json:"response_format,omitempty"`
	WebSearchOptions    json.RawMessage    `json:"web_search_options,omitempty"`

	// Legacy function calling (deprecated but still supported)
	Functions    []ChatFunction  `json:"functions,omitempty"`
	FunctionCall json.RawMessage `json:"function_call,omitempty"`

	// DeepSeek extension fields, passed through verbatim.
	SafetyCheck *SafetyCheckParam `json:"safety_check,omitempty"`
	Title       *TitleParam       `json:"title,omitempty"`
}

// ChatStreamOptions configures streaming behavior.
type ChatStreamOptions struct {
	IncludeUsage bool `json:"include_usage,omitempty"`
}

// ChatAnnotation describes an inline citation annotation in Chat Completions responses.
type ChatAnnotation struct {
	Type        string           `json:"type"` // "url_citation"
	URLCitation *ChatURLCitation `json:"url_citation,omitempty"`
}

// ChatURLCitation holds the URL citation payload of a ChatAnnotation.
type ChatURLCitation struct {
	URL        string `json:"url"`
	Title      string `json:"title,omitempty"`
	StartIndex int    `json:"start_index"`
	EndIndex   int    `json:"end_index"`
}

// ChatMessage is a single message in the Chat Completions conversation.
type ChatMessage struct {
	Role             string           `json:"role"` // "system" | "user" | "assistant" | "tool" | "function"
	Content          json.RawMessage  `json:"content,omitempty"`
	Refusal          string           `json:"refusal,omitempty"`
	ReasoningContent string           `json:"reasoning_content,omitempty"`
	Reasoning        string           `json:"reasoning,omitempty"`
	ReasoningDetails json.RawMessage  `json:"reasoning_details,omitempty"`
	Name             string           `json:"name,omitempty"`
	ToolCalls        []ChatToolCall   `json:"tool_calls,omitempty"`
	ToolCallID       string           `json:"tool_call_id,omitempty"`
	Annotations      []ChatAnnotation `json:"annotations,omitempty"`

	// Legacy function calling
	FunctionCall *ChatFunctionCall `json:"function_call,omitempty"`
}

// ChatContentPart is a typed content part in a multi-modal message.
type ChatContentPart struct {
	PromptCacheBreakpoint json.RawMessage `json:"prompt_cache_breakpoint,omitempty"`
	Type                  string          `json:"type"` // "text" | "image_url" | "file"
	Text                  string          `json:"text,omitempty"`
	ImageURL              *ChatImageURL   `json:"image_url,omitempty"`
	File                  *ChatFile       `json:"file,omitempty"`
	InputAudio            json.RawMessage `json:"input_audio,omitempty"`
}

// ChatImageURL contains the URL for an image content part.
type ChatImageURL struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"` // "auto" | "low" | "high"
}

// ChatFile contains the payload of a "file" content part (e.g. PDF input).
type ChatFile struct {
	Filename string `json:"filename,omitempty"`
	FileData string `json:"file_data,omitempty"` // data URI
	FileID   string `json:"file_id,omitempty"`
}

// ChatTool describes a tool available to the model.
type ChatTool struct {
	Type     string        `json:"type"` // "function" | "web_search" | "code_execution" | "x_search" | "deepseek_web_search" | "deepseek_read_url"
	Function *ChatFunction `json:"function,omitempty"`
	// Name is the tool name for name-carrying server tools such as the DeepSeek
	// extensions ("deepseek_web_search" / "deepseek_read_url").
	Name string `json:"name,omitempty"`

	// type=x_search
	AllowedXHandles          []string `json:"allowed_x_handles,omitempty"`
	ExcludedXHandles         []string `json:"excluded_x_handles,omitempty"`
	FromDate                 string   `json:"from_date,omitempty"`
	ToDate                   string   `json:"to_date,omitempty"`
	EnableImageUnderstanding *bool    `json:"enable_image_understanding,omitempty"`
	EnableVideoUnderstanding *bool    `json:"enable_video_understanding,omitempty"`
}

// ChatFunction describes a function tool definition.
type ChatFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Strict      *bool           `json:"strict,omitempty"`
}

// ChatToolCall represents a tool call made by the assistant.
// Index is only populated in streaming chunks (omitted in non-streaming responses).
type ChatToolCall struct {
	Index    *int             `json:"index,omitempty"`
	ID       string           `json:"id,omitempty"`
	Type     string           `json:"type,omitempty"` // "function"
	Function ChatFunctionCall `json:"function"`
}

// ChatFunctionCall contains the function name and arguments.
type ChatFunctionCall struct {
	// Empty name is omitted so streamed arguments-only deltas never overwrite
	// the tool name a client accumulated from the first delta.
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

// ChatCompletionsResponse is the non-streaming response from POST /v1/chat/completions.
type ChatCompletionsResponse struct {
	ID                string       `json:"id"`
	Object            string       `json:"object"` // "chat.completion"
	Created           int64        `json:"created"`
	Model             string       `json:"model"`
	Choices           []ChatChoice `json:"choices"`
	Usage             *ChatUsage   `json:"usage,omitempty"`
	SystemFingerprint string       `json:"system_fingerprint,omitempty"`
	ServiceTier       string       `json:"service_tier,omitempty"`
}

// ChatChoice is a single completion choice.
type ChatChoice struct {
	Index        int         `json:"index"`
	Message      ChatMessage `json:"message"`
	FinishReason string      `json:"finish_reason"` // "stop" | "length" | "tool_calls" | "content_filter"
}

// ChatUsage holds token counts in Chat Completions format.
type ChatUsage struct {
	PromptTokens            int               `json:"prompt_tokens"`
	CompletionTokens        int               `json:"completion_tokens"`
	TotalTokens             int               `json:"total_tokens"`
	PromptTokensDetails     *ChatTokenDetails `json:"prompt_tokens_details,omitempty"`
	CompletionTokensDetails *ChatTokenDetails `json:"completion_tokens_details,omitempty"`
}

// ChatTokenDetails provides a breakdown of token usage. The same type is
// reused for both prompt_tokens_details and completion_tokens_details;
// unset fields are omitted so each side only emits the fields that apply.
//
// Field set mirrors OpenAI's official CompletionUsage schema:
//   - prompt_tokens_details: cached_tokens, audio_tokens
//   - completion_tokens_details: reasoning_tokens, audio_tokens,
//     accepted_prediction_tokens, rejected_prediction_tokens
type ChatTokenDetails struct {
	CachedTokens             int `json:"cached_tokens,omitempty"`
	AudioTokens              int `json:"audio_tokens,omitempty"`
	CacheCreationTokens      int `json:"cache_creation_tokens,omitempty"`
	CacheWriteTokens         int `json:"cache_write_tokens,omitempty"`
	ReasoningTokens          int `json:"reasoning_tokens,omitempty"`
	AcceptedPredictionTokens int `json:"accepted_prediction_tokens,omitempty"`
	RejectedPredictionTokens int `json:"rejected_prediction_tokens,omitempty"`
	cacheWriteTokensPresent  bool
}

func (details *ChatTokenDetails) UnmarshalJSON(data []byte) error {
	type detailsAlias ChatTokenDetails
	var decoded struct {
		detailsAlias
		CacheWriteTokens json.RawMessage `json:"cache_write_tokens"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*details = ChatTokenDetails(decoded.detailsAlias)
	if len(decoded.CacheWriteTokens) != 0 {
		if err := json.Unmarshal(decoded.CacheWriteTokens, &details.CacheWriteTokens); err != nil {
			return err
		}
		details.cacheWriteTokensPresent = true
	}
	return nil
}

func (details ChatTokenDetails) MarshalJSON() ([]byte, error) {
	type detailsAlias ChatTokenDetails
	var cacheWriteTokens *int
	if details.cacheWriteTokensPresent || details.CacheWriteTokens != 0 {
		cacheWriteTokens = &details.CacheWriteTokens
	}
	return json.Marshal(struct {
		detailsAlias
		CacheWriteTokens *int `json:"cache_write_tokens,omitempty"`
	}{detailsAlias: detailsAlias(details), CacheWriteTokens: cacheWriteTokens})
}

func (details *ChatTokenDetails) cacheCreationInputTokens() int {
	if details == nil {
		return 0
	}
	if details.cacheWriteTokensPresent || details.CacheWriteTokens > 0 {
		return max(details.CacheWriteTokens, 0)
	}
	return max(details.CacheCreationTokens, 0)
}

// ChatCompletionsChunk is a single streaming chunk from POST /v1/chat/completions.
type ChatCompletionsChunk struct {
	ID                string            `json:"id"`
	Object            string            `json:"object"` // "chat.completion.chunk"
	Created           int64             `json:"created"`
	Model             string            `json:"model"`
	Choices           []ChatChunkChoice `json:"choices"`
	Usage             *ChatUsage        `json:"usage,omitempty"`
	SystemFingerprint string            `json:"system_fingerprint,omitempty"`
	ServiceTier       string            `json:"service_tier,omitempty"`
}

// ChatChunkChoice is a single choice in a streaming chunk.
type ChatChunkChoice struct {
	Index        int       `json:"index"`
	Delta        ChatDelta `json:"delta"`
	FinishReason *string   `json:"finish_reason"` // pointer: null when not final
}

// ChatDelta carries incremental content in a streaming chunk.
type ChatDelta struct {
	Role             string           `json:"role,omitempty"`
	Content          *string          `json:"content,omitempty"` // pointer: omit when not present, null vs "" matters
	Refusal          *string          `json:"refusal,omitempty"`
	ReasoningContent *string          `json:"reasoning_content,omitempty"`
	Reasoning        *string          `json:"reasoning,omitempty"`
	ReasoningDetails json.RawMessage  `json:"reasoning_details,omitempty"`
	ToolCalls        []ChatToolCall   `json:"tool_calls,omitempty"`
	Annotations      []ChatAnnotation `json:"annotations,omitempty"`
}

// ChatReasoningDetail is one OpenRouter-style reasoning_details entry. Chat
// messages and deltas keep the field as raw JSON so a malformed value from a
// client or upstream is ignored; this type is for entries this package writes
// and for the lenient per-entry decode on replay.
type ChatReasoningDetail struct {
	Type   string `json:"type"`
	Data   string `json:"data,omitempty"`
	Format string `json:"format,omitempty"`
	Index  int    `json:"index"`
}

func (m ChatMessage) reasoningText() string {
	if m.ReasoningContent != "" {
		return m.ReasoningContent
	}
	return m.Reasoning
}

func (d ChatDelta) reasoningText() *string {
	if d.ReasoningContent != nil {
		return d.ReasoningContent
	}
	return d.Reasoning
}

// ---------------------------------------------------------------------------
// Shared constants
// ---------------------------------------------------------------------------

// DefaultMinMaxOutputTokens is the default floor for max_output_tokens in a
// Responses request. Very small values may cause upstream API errors, so we
// enforce a minimum.
const DefaultMinMaxOutputTokens = 128

const minMaxOutputTokens = DefaultMinMaxOutputTokens
