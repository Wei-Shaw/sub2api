package service

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
)

// Chat Completions → Gemini generateContent 一步直转。
//
// 旧链路是 chat → Responses → Claude → Gemini。中间借道的两个协议各有限制，会把信息改掉或丢掉：
//   - Claude 要求 user/assistant 交替，连续同角色消息被合成一条，到 Gemini 成了「一个越来越长的
//     user turn」，而 Gemini 隐式缓存只在 content 边界命中，这类会话几乎全部不命中；
//   - Claude 只有一个 system，对话中途的 system/developer 消息被抽到最前面，系统提示每轮都变；
//   - Responses 没有 stop，chat 的 stop 被丢；Claude 必须带 max_tokens，没传时被填成 8192。
//
// 直转按 chat 的结构一一对应：每条消息一个 content（唯一例外：带工具调用的 assistant 和紧挨在它前面的
// assistant 合成一个 model turn，否则带 functionCall 的 turn 跟在 model turn 后面会被 400）；只有开头连续的 system/developer 放进
// systemInstruction，中途的留在原位当 user 文本；stop、max_tokens 只照客户端写的传。
// 行为上刻意和旧链路保持一致的地方（避免灰度时出现别的差异）：工具 schema 清理和 web_search→googleSearch
// 复用 convertClaudeToolsToGeminiTools；tool_choice 不映射（hoyo 等上游拒收强制调用）；functionCall
// 带占位 thoughtSignature（chat 客户端带不回签名）；工具调用只保留有结果的、结果紧跟在调用后面；
// max_tokens 低于 128 抬到 128。
//
// response_format、思考强度、内置工具开关等仍由调用方在转换后按原始请求体补（和旧链路相同）。

const geminiDirectMinMaxOutputTokens = 128

// geminiDirectChatConversionEnabled 按号开关直转（credentials.gemini_direct_chat_conversion），默认关，
// 用来灰度：先开个别号，比对缓存命中率和错误率后再放开。
func geminiDirectChatConversionEnabled(account *Account) bool {
	if account == nil || account.Credentials == nil {
		return false
	}
	switch v := account.Credentials["gemini_direct_chat_conversion"].(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true")
	}
	return false
}

// convertChatCompletionsToGeminiGenerateContent 把（已经去掉思考回放的）Chat Completions 请求直接转成
// Gemini generateContent 请求体。
func convertChatCompletionsToGeminiGenerateContent(req *apicompat.ChatCompletionsRequest) ([]byte, error) {
	if req == nil {
		return nil, errors.New("empty chat completions request")
	}
	msgs := req.Messages

	// 开头连续的 system/developer（以及兼容字段 instructions）进 systemInstruction。
	var systemTexts []string
	if s := strings.TrimSpace(req.Instructions); s != "" {
		systemTexts = append(systemTexts, s)
	}
	start := 0
	for start < len(msgs) && isChatSystemRole(msgs[start].Role) {
		if s := strings.TrimSpace(chatContentText(msgs[start].Content)); s != "" {
			systemTexts = append(systemTexts, s)
		}
		start++
	}

	contents, err := chatMessagesToGeminiContents(msgs[start:])
	if err != nil {
		return nil, err
	}

	out := map[string]any{"contents": contents}
	if len(systemTexts) > 0 {
		out["systemInstruction"] = map[string]any{
			"parts": []any{map[string]any{"text": strings.Join(systemTexts, "\n\n")}},
		}
	}
	if tools := convertClaudeToolsToGeminiTools(chatToolsAsClaudeTools(req.Tools, req.Functions)); tools != nil {
		out["tools"] = tools
	}
	if gc := chatGenerationConfigForGemini(req); gc != nil {
		out["generationConfig"] = gc
	}
	return json.Marshal(out)
}

func isChatSystemRole(role string) bool {
	r := strings.ToLower(strings.TrimSpace(role))
	return r == "system" || r == "developer"
}

// chatToolCallRef 是一次工具调用：ID 用来配对结果，Name 填 functionResponse.name。
type chatToolCallRef struct {
	ID, Name, Args string
}

func chatMessagesToGeminiContents(msgs []apicompat.ChatMessage) ([]any, error) {
	// 先收集所有工具结果（按 tool_call_id，后者覆盖前者），结果在调用后面重新放。
	results := make(map[string]apicompat.ChatMessage)
	for _, m := range msgs {
		switch strings.ToLower(strings.TrimSpace(m.Role)) {
		case "tool":
			if id := strings.TrimSpace(m.ToolCallID); id != "" {
				results[id] = m
			}
		case "function": // 旧版函数调用：结果按函数名配对
			if name := strings.TrimSpace(m.Name); name != "" {
				results[name] = m
			}
		}
	}

	out := make([]any, 0, len(msgs))
	for _, m := range msgs {
		role := strings.ToLower(strings.TrimSpace(m.Role))
		switch role {
		case "tool", "function":
			// 已在对应的调用后面输出；没有对应调用的孤立结果丢掉（和旧链路一致）。
			continue
		case "assistant":
			parts := []any{}
			if text := chatContentText(m.Content); text != "" {
				parts = append(parts, map[string]any{"text": text})
			}
			calls := chatAssistantToolCalls(m)
			var answered []chatToolCallRef
			for _, call := range calls {
				if _, ok := results[call.ID]; ok {
					answered = append(answered, call)
				}
			}
			for _, call := range answered {
				parts = append(parts, map[string]any{
					"thoughtSignature": geminiDummyThoughtSignature,
					"functionCall": map[string]any{
						"name": call.Name,
						"args": chatToolArgs(call.Args),
					},
				})
			}
			if len(parts) == 0 {
				continue
			}
			// Gemini 要求带 functionCall 的 turn 紧跟在 user 或 functionResponse 后面，跟在 model turn 后面会被 400
			// （hoyo 实测「function call turn must immediately follow a user turn or function response turn」）。
			// 有的客户端把一次回复拆成几条 assistant（先正文、再 tool_calls），所以只在这条带调用时，把紧挨在
			// 前面的 model turn 并进来（它们一定没有调用：有调用的 turn 后面已经跟了 functionResponse）。
			// 不带调用的连续 assistant 照原样分开，Gemini 接受。
			if len(answered) > 0 {
				var prevParts []any
				out, prevParts = popTrailingGeminiModelContents(out)
				parts = append(prevParts, parts...)
			}
			out = append(out, map[string]any{"role": "model", "parts": parts})
			if len(answered) > 0 {
				out = append(out, map[string]any{"role": "user", "parts": chatToolResultsToGeminiParts(answered, results)})
			}
		default: // user，以及中途出现的 system/developer：原位当 user 内容
			parts, err := chatUserContentToGeminiParts(m.Content)
			if err != nil {
				return nil, err
			}
			if len(parts) == 0 {
				continue
			}
			out = append(out, map[string]any{"role": "user", "parts": parts})
		}
	}
	return out, nil
}

// popTrailingGeminiModelContents 去掉 out 末尾连续的 model turn，按原顺序返回它们的 parts。
func popTrailingGeminiModelContents(out []any) ([]any, []any) {
	start := len(out)
	for start > 0 {
		c, ok := out[start-1].(map[string]any)
		if !ok || c["role"] != "model" {
			break
		}
		if _, ok := c["parts"].([]any); !ok {
			break
		}
		start--
	}
	var parts []any
	for _, item := range out[start:] {
		c, _ := item.(map[string]any)
		p, _ := c["parts"].([]any)
		parts = append(parts, p...)
	}
	return out[:start], parts
}

func chatAssistantToolCalls(m apicompat.ChatMessage) []chatToolCallRef {
	var calls []chatToolCallRef
	for _, tc := range m.ToolCalls {
		calls = append(calls, chatToolCallRef{ID: tc.ID, Name: tc.Function.Name, Args: tc.Function.Arguments})
	}
	if len(calls) == 0 && m.FunctionCall != nil && m.FunctionCall.Name != "" {
		calls = append(calls, chatToolCallRef{ID: m.FunctionCall.Name, Name: m.FunctionCall.Name, Args: m.FunctionCall.Arguments})
	}
	return calls
}

// chatToolArgs 解析 arguments 字符串；不是合法 JSON 对象时给空对象（和旧链路一致）。
func chatToolArgs(raw string) any {
	var v map[string]any
	if strings.TrimSpace(raw) != "" && json.Unmarshal([]byte(raw), &v) == nil && v != nil {
		return v
	}
	return map[string]any{}
}

// chatToolResultsToGeminiParts 按调用顺序输出 functionResponse，结果里的图片放在后面（旧链路会丢）。
func chatToolResultsToGeminiParts(calls []chatToolCallRef, results map[string]apicompat.ChatMessage) []any {
	parts := make([]any, 0, len(calls))
	var media []any
	for _, call := range calls {
		res := results[call.ID]
		text := chatContentText(res.Content)
		images := chatContentMediaParts(res.Content)
		if text == "" {
			if len(images) > 0 {
				text = "[image attached below]"
			} else {
				text = "(empty)"
			}
		}
		name := call.Name
		if name == "" {
			name = "tool"
		}
		parts = append(parts, map[string]any{
			"functionResponse": map[string]any{
				"name":     name,
				"response": map[string]any{"content": text},
			},
		})
		media = append(media, images...)
	}
	return append(parts, media...)
}

// chatContentText 取 content 的文本：字符串原样；数组拼接 text 片段（和旧链路的 flatten 一致）。
func chatContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []apicompat.ChatContentPart
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		if (p.Type == "text" || p.Type == "output_text") && p.Text != "" {
			_, _ = b.WriteString(p.Text)
		}
	}
	return b.String()
}

// chatContentMediaParts 取 content 数组里的图片、文件，转成 Gemini part。
func chatContentMediaParts(raw json.RawMessage) []any {
	var parts []apicompat.ChatContentPart
	if len(raw) == 0 || json.Unmarshal(raw, &parts) != nil {
		return nil
	}
	var out []any
	for _, p := range parts {
		if part := chatMediaPartToGemini(p); part != nil {
			out = append(out, part)
		}
	}
	return out
}

// chatUserContentToGeminiParts 转 user（及中途 system）内容：字符串原样保留（含空白）；数组按顺序转，
// 多个片段时去掉纯空白文本（和旧链路一致）。
func chatUserContentToGeminiParts(raw json.RawMessage) ([]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		if s == "" {
			return nil, nil
		}
		return []any{map[string]any{"text": s}}, nil
	}
	var parts []apicompat.ChatContentPart
	if err := json.Unmarshal(raw, &parts); err != nil {
		return nil, errors.New("parse message content as string or parts array")
	}
	single := len(parts) == 1
	out := make([]any, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case "text", "input_text":
			if p.Text != "" && (single || strings.TrimSpace(p.Text) != "") {
				out = append(out, map[string]any{"text": p.Text})
			}
		default:
			if part := chatMediaPartToGemini(p); part != nil {
				out = append(out, part)
			}
		}
	}
	return out, nil
}

// chatMediaPartToGemini：data URI 图片/文件 → inlineData；http(s) 图片 → fileData（上游拉不到时由调用方
// 下载成 base64 重试，和旧链路相同）。其它形式（file_id、gs:// 等）旧链路也到不了上游，这里同样跳过。
func chatMediaPartToGemini(p apicompat.ChatContentPart) map[string]any {
	switch p.Type {
	case "image_url":
		if p.ImageURL == nil {
			return nil
		}
		u := strings.TrimSpace(p.ImageURL.URL)
		if mime, data, ok := parseBase64DataURI(u); ok {
			return map[string]any{"inlineData": map[string]any{"mimeType": mime, "data": data}}
		}
		lower := strings.ToLower(u)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			return map[string]any{"fileData": map[string]any{"mimeType": guessImageMIMEFromURL(u), "fileUri": u}}
		}
	case "file":
		if p.File == nil {
			return nil
		}
		if mime, data, ok := parseBase64DataURI(strings.TrimSpace(p.File.FileData)); ok && geminiInlineFileMIMEAllowed(mime) {
			return map[string]any{"inlineData": map[string]any{"mimeType": mime, "data": data}}
		}
	}
	return nil
}

// geminiInlineFileMIMEAllowed：Gemini inlineData 支持的文件类型（PDF、文本、图片、音视频）。
// 其它类型（office 文档、压缩包等）旧链路到不了上游，这里同样跳过，不让整个请求 400。
func geminiInlineFileMIMEAllowed(mime string) bool {
	m := strings.ToLower(strings.TrimSpace(mime))
	if m == "application/pdf" {
		return true
	}
	for _, prefix := range []string{"text/", "image/", "audio/", "video/"} {
		if strings.HasPrefix(m, prefix) {
			return true
		}
	}
	return false
}

// parseBase64DataURI 解析 data:<mime>;base64,<data>。
func parseBase64DataURI(s string) (mime, data string, ok bool) {
	if !strings.HasPrefix(s, "data:") {
		return "", "", false
	}
	rest := strings.TrimPrefix(s, "data:")
	semi := strings.Index(rest, ";")
	if semi < 0 {
		return "", "", false
	}
	mime = rest[:semi]
	rest = rest[semi+1:]
	if !strings.HasPrefix(rest, "base64,") {
		return "", "", false
	}
	data = strings.TrimPrefix(rest, "base64,")
	if mime == "" || data == "" {
		return "", "", false
	}
	return mime, data, true
}

// chatToolsAsClaudeTools 把 chat 的工具定义写成 convertClaudeToolsToGeminiTools 接受的形状，
// 复用它的 schema 清理和 web_search→googleSearch。和旧链路一样：function（含旧版 functions）
// 进 functionDeclarations，type=web_search 变 googleSearch，其它类型丢掉。
func chatToolsAsClaudeTools(tools []apicompat.ChatTool, functions []apicompat.ChatFunction) any {
	var out []any
	add := func(f *apicompat.ChatFunction) {
		if f == nil || strings.TrimSpace(f.Name) == "" {
			return
		}
		out = append(out, map[string]any{
			"name":         f.Name,
			"description":  f.Description,
			"input_schema": normalizeChatToolSchema(f.Parameters),
		})
	}
	for i := range tools {
		t := tools[i]
		switch strings.ToLower(strings.TrimSpace(t.Type)) {
		case "function":
			add(t.Function)
		case "web_search":
			out = append(out, map[string]any{"type": "web_search_20250305", "name": "web_search"})
		}
	}
	for i := range functions {
		add(&functions[i])
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// normalizeChatToolSchema 和旧链路 normalizeAnthropicInputSchema 相同：空/非 object 的 schema
// 换成空 object，缺 properties 补上。
func normalizeChatToolSchema(raw json.RawMessage) any {
	empty := map[string]any{"type": "object", "properties": map[string]any{}}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return empty
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return empty
	}
	switch t := m["type"].(type) {
	case nil:
		m["type"] = "object"
	case string:
		if t == "" {
			m["type"] = "object"
		} else if t != "object" {
			return empty
		}
	default:
		return empty
	}
	if _, ok := m["properties"]; !ok {
		m["properties"] = map[string]any{}
	}
	return m
}

// chatGenerationConfigForGemini 只写客户端给了的采样/输出参数；不给 max_tokens 就不设 maxOutputTokens。
func chatGenerationConfigForGemini(req *apicompat.ChatCompletionsRequest) map[string]any {
	gc := map[string]any{}
	maxTokens := 0
	if req.MaxTokens != nil {
		maxTokens = *req.MaxTokens
	}
	if req.MaxCompletionTokens != nil {
		maxTokens = *req.MaxCompletionTokens
	}
	if maxTokens > 0 {
		gc["maxOutputTokens"] = max(maxTokens, geminiDirectMinMaxOutputTokens)
	}
	if req.Temperature != nil {
		gc["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		gc["topP"] = *req.TopP
	}
	if stops := chatStopSequences(req.Stop); len(stops) > 0 {
		gc["stopSequences"] = stops
	}
	if len(gc) == 0 {
		return nil
	}
	return gc
}

// chatStopSequences 解析 stop（字符串或字符串数组），去掉空串。
func chatStopSequences(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if one == "" {
			return nil
		}
		return []string{one}
	}
	var many []string
	if json.Unmarshal(raw, &many) != nil {
		return nil
	}
	out := many[:0]
	for _, s := range many {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}
