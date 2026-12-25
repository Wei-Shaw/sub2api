//go:build unit

package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Anthropic upstream turn: signed thinking (signature split across deltas),
// text, redacted_thinking and tool_use, interleaved so ordering is observable.
func thinkingToolTurnSSE() string {
	return strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"id":"msg_rd","type":"message","role":"assistant","content":[],"model":"claude-opus-5-5","usage":{"input_tokens":10}}}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan the lookup"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-part-A/"}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig-part-B+=="}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":0}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"checking"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":1}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":2,"content_block":{"type":"redacted_thinking","data":"redacted-blob=="}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":2}`,
		``,
		`event: content_block_start`,
		`data: {"type":"content_block_start","index":3,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup","input":{}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"x\"}"}}`,
		``,
		`event: content_block_stop`,
		`data: {"type":"content_block_stop","index":3}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")
}

var (
	upstreamThinkingBlock = apicompat.AnthropicContentBlock{Type: "thinking", Thinking: "plan the lookup", Signature: "sig-part-A/sig-part-B+=="}
	upstreamRedactedBlock = apicompat.AnthropicContentBlock{Type: "redacted_thinking", Data: "redacted-blob=="}
)

// thinkingEnvelope builds the opaque anthropic-thinking-v1 envelope the Responses layer carries.
func thinkingEnvelope(blockType, thinking, signature, data string) string {
	payload, _ := json.Marshal(struct {
		Type      string `json:"type"`
		Thinking  string `json:"thinking"`
		Signature string `json:"signature,omitempty"`
		Data      string `json:"data,omitempty"`
	}{blockType, thinking, signature, data})
	return "anthropic-thinking-v1:" + base64.RawStdEncoding.EncodeToString(payload)
}

var (
	thinkingDetailJSON = fmt.Sprintf(`{"type":"reasoning.encrypted","data":%q,"format":"anthropic-claude-v1","index":0}`,
		thinkingEnvelope("thinking", "plan the lookup", "sig-part-A/sig-part-B+==", ""))
	redactedDetailJSON = fmt.Sprintf(`{"type":"reasoning.encrypted","data":%q,"format":"anthropic-claude-v1","index":1}`,
		thinkingEnvelope("redacted_thinking", "", "", "redacted-blob=="))
)

func runThinkingToolTurnBuffered(t *testing.T) []byte {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(thinkingToolTurnSSE()))}
	_, err := (&GatewayService{}).handleCCBufferedFromAnthropic(resp, c, "claude-opus-5-5", "claude-opus-5-5", nil, time.Now())
	require.NoError(t, err)
	return rec.Body.Bytes()
}

func TestHandleCCBufferedFromAnthropic_ReasoningDetails(t *testing.T) {
	body := runThinkingToolTurnBuffered(t)

	msg := gjson.GetBytes(body, "choices.0.message")
	require.True(t, msg.Get("reasoning_details").IsArray(), "message.reasoning_details missing: %s", msg.Raw)
	require.JSONEq(t, "["+thinkingDetailJSON+","+redactedDetailJSON+"]", msg.Get("reasoning_details").Raw)
	require.Equal(t, "plan the lookup", msg.Get("reasoning_content").String(), "reasoning_content unchanged")
	require.Equal(t, "checking", msg.Get("content").String())
	require.Equal(t, "toolu_1", msg.Get("tool_calls.0.id").String())
}

func TestHandleCCStreamingFromAnthropic_ReasoningDetails(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(thinkingToolTurnSSE()))}
	_, err := (&GatewayService{}).handleCCStreamingFromAnthropic(resp, c, "claude-opus-5-5", "claude-opus-5-5", nil, time.Now())
	require.NoError(t, err)

	body := rec.Body.String()

	// Sequence of observable delta kinds, in wire order.
	var seq []string
	var details []string
	for _, line := range strings.Split(body, "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || payload == "[DONE]" {
			continue
		}
		delta := gjson.Get(payload, "choices.0.delta")
		if rd := delta.Get("reasoning_details"); rd.Exists() {
			require.Len(t, rd.Array(), 1, "one chunk per block")
			details = append(details, rd.Array()[0].Raw)
			seq = append(seq, "detail-"+rd.Array()[0].Get("index").String())
		}
		if delta.Get("content").Exists() {
			seq = append(seq, "content")
		}
		if delta.Get("tool_calls").Exists() {
			seq = append(seq, "tool_calls")
		}
	}
	require.Len(t, details, 2)
	require.JSONEq(t, thinkingDetailJSON, details[0])
	require.JSONEq(t, redactedDetailJSON, details[1])

	first := func(kind string) int {
		for i, k := range seq {
			if k == kind {
				return i
			}
		}
		return -1
	}
	require.Less(t, first("detail-0"), first("content"), "seq=%v", seq)
	require.Less(t, first("content"), first("detail-1"), "seq=%v", seq)
	require.Less(t, first("detail-1"), first("tool_calls"), "seq=%v", seq)
}

// Conversation history shared with an OpenAI-family model must not carry the
// Anthropic envelope as encrypted_content to that upstream.
func TestChatReasoningDetails_NonAnthropicPathKeepsLegacyConversion(t *testing.T) {
	body := []byte(`{"model":"gpt-5.1","messages":[
		{"role":"user","content":"look it up"},
		{"role":"assistant","content":"checking","reasoning_content":"summary",
		 "reasoning_details":[` + thinkingDetailJSON + `,` + redactedDetailJSON + `]}]}`)

	converted, err := convertLegacyResponsesMessages(nil, body, "")
	require.NoError(t, err)
	input, err := json.Marshal(converted.input)
	require.NoError(t, err)

	require.NotContains(t, string(input), "anthropic-thinking-v1:", "input: %s", input)
	require.Len(t, gjson.ParseBytes(input).Array(), 2, "input: %s", input)
	require.Equal(t, "<thinking>summary</thinking>\nchecking", gjson.GetBytes(input, "1.content.0.text").String())
}

func TestChatReasoningDetails_RoundTripRestoresUpstreamThinkingBlocks(t *testing.T) {
	assistant := gjson.GetBytes(runThinkingToolTurnBuffered(t), "choices.0.message").Raw
	callID := gjson.Get(assistant, "tool_calls.0.id").String()

	sent := forwardChatMessages(t, "claude-opus-5-5", map[string]any{"api_key": "sk-test"}, `[`+
		`{"role":"user","content":"look it up"},`+assistant+`,`+
		`{"role":"tool","tool_call_id":"`+callID+`","content":"found"}]`)

	require.Len(t, gjson.GetBytes(sent, "messages").Array(), 3)
	require.Equal(t, "assistant", gjson.GetBytes(sent, "messages.1.role").String())
	content := gjson.GetBytes(sent, "messages.1.content")
	blocks := content.Array()
	require.Len(t, blocks, 4, "assistant content: %s", content.Raw)

	wantThinking, _ := json.Marshal(upstreamThinkingBlock)
	wantRedacted, _ := json.Marshal(upstreamRedactedBlock)
	require.Equal(t, string(wantThinking), blocks[0].Raw)
	require.Equal(t, string(wantRedacted), blocks[1].Raw)
	require.Equal(t, "text", blocks[2].Get("type").String())
	require.Equal(t, "tool_use", blocks[3].Get("type").String())
	require.NotContains(t, content.Raw, "<thinking>")
}

// forwardChatMessages sends a Chat request through ForwardAsChatCompletions to an
// API key account and returns the body the upstream received.
func forwardChatMessages(t *testing.T, model string, credentials map[string]any, messages string) []byte {
	t.Helper()
	gin.SetMode(gin.TestMode)
	upstream := &httpUpstreamRecorder{resp: &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(thinkingToolTurnSSE())),
	}}
	body := []byte(`{"model":"` + model + `","messages":` + messages + `}`)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
	svc := &GatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
	account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: credentials}
	_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
	require.NoError(t, err)
	return upstream.lastBody
}

var toolRoundWithReasoningDetails = `[
		{"role":"user","content":"look it up"},
		{"role":"assistant","content":"checking","reasoning_content":"summary",
		 "tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"lookup","arguments":"{}"}}],
		 "reasoning_details":[` + thinkingDetailJSON + `,` + redactedDetailJSON + `]},
		{"role":"tool","tool_call_id":"toolu_1","content":"found"}]`

func forwardChatToolRoundWithReasoningDetails(t *testing.T, model string) []byte {
	t.Helper()
	return forwardChatMessages(t, model, map[string]any{"api_key": "sk-test"}, toolRoundWithReasoningDetails)
}

func TestForwardAsChatCompletions_ReplaysReasoningDetailsForSignedThinkingModel(t *testing.T) {
	sent := forwardChatToolRoundWithReasoningDetails(t, "claude-opus-5-5")

	content := gjson.GetBytes(sent, "messages.1.content")
	require.Equal(t, "thinking", content.Get("0.type").String(), "content: %s", content.Raw)
	require.Equal(t, "sig-part-A/sig-part-B+==", content.Get("0.signature").String())
	require.Equal(t, "redacted_thinking", content.Get("1.type").String())
	require.NotContains(t, content.Raw, "<thinking>")
}

// Claude refuses history that shows reasoning as visible text, so on a signed
// thinking model only the signed entries of an assistant turn go back.
func TestForwardAsChatCompletions_HistoryReasoningOnSignedThinkingModel(t *testing.T) {
	const (
		plainTurn = `{"role":"assistant","reasoning_content":"PLAIN","content":[{"type":"thinking","thinking":"PLAIN"},{"type":"text","text":"answer"}]}`
		plainSent = `[{"type":"text","text":"answer"}]`
	)
	signedTurn := `{"role":"assistant","reasoning_content":"PLAIN","content":[{"type":"thinking","thinking":"PLAIN"},{"type":"text","text":"answer"}],"reasoning_details":[` + thinkingDetailJSON + `,` + redactedDetailJSON + `]}`
	signedBlocks, err := json.Marshal([]apicompat.AnthropicContentBlock{upstreamThinkingBlock, upstreamRedactedBlock, {Type: "text", Text: "answer"}})
	require.NoError(t, err)
	signedSent := string(signedBlocks)

	tests := []struct {
		name  string
		turns []string
		want  []string
	}{
		{"signed entries next to plain text", []string{signedTurn}, []string{signedSent}},
		{"plain text only", []string{plainTurn}, []string{plainSent}},
		{"signed and plain turns", []string{plainTurn, signedTurn, plainTurn}, []string{plainSent, signedSent, plainSent}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			history := make([]string, 0, len(tt.turns))
			for _, turn := range tt.turns {
				history = append(history, `{"role":"user","content":"ask"},`+turn)
			}
			sent := forwardChatMessages(t, "claude-opus-5-5", map[string]any{"api_key": "sk-test"}, `[`+strings.Join(history, ",")+`,{"role":"user","content":"next"}]`)

			var got []string
			for _, msg := range gjson.GetBytes(sent, "messages").Array() {
				if msg.Get("role").String() == "assistant" {
					got = append(got, msg.Get("content").Raw)
				}
			}
			require.Len(t, got, len(tt.want), "sent: %s", sent)
			for i := range tt.want {
				require.JSONEq(t, tt.want[i], got[i])
			}
			require.NotContains(t, string(sent), "PLAIN")
		})
	}
}

func echoedModelThinkingToolTurnSSE(t *testing.T) string {
	t.Helper()
	sse := strings.Replace(thinkingToolTurnSSE(), `"model":"claude-opus-5-5"`, `"model":"echoed-model"`, 1)
	require.NotEqual(t, thinkingToolTurnSSE(), sse)
	return sse
}

// The signature gate follows the mapped upstream model, not the model name the
// upstream echoes in message_start.
func TestHandleCCStreamingFromAnthropic_ReasoningDetailsFollowMappedModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(echoedModelThinkingToolTurnSSE(t)))}
	_, err := (&GatewayService{}).handleCCStreamingFromAnthropic(resp, c, "public-alias", "claude-opus-5-5", nil, time.Now())
	require.NoError(t, err)

	require.Contains(t, rec.Body.String(), `"format":"anthropic-claude-v1"`)
}

func TestHandleCCBufferedFromAnthropic_ReasoningDetailsFollowMappedModel(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(echoedModelThinkingToolTurnSSE(t)))}
	_, err := (&GatewayService{}).handleCCBufferedFromAnthropic(resp, c, "public-alias", "claude-opus-5-5", nil, time.Now())
	require.NoError(t, err)

	details := gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.reasoning_details")
	require.JSONEq(t, "["+thinkingDetailJSON+","+redactedDetailJSON+"]", details.Raw)
}

// Entries are only emitted for model names the replay gate recognizes, the same
// ones /v1/messages treats as Claude.
func TestHandleCC_ReasoningDetailsNeedRecognizedModelName(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, mapped := range []string{"anthropic/claude-opus-5.5", "us.anthropic.claude-opus-5-5"} {
		t.Run("buffered "+mapped, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(thinkingToolTurnSSE()))}
			_, err := (&GatewayService{}).handleCCBufferedFromAnthropic(resp, c, "public-alias", mapped, nil, time.Now())
			require.NoError(t, err)

			require.False(t, gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.reasoning_details").Exists(), "body: %s", rec.Body.String())
		})

		t.Run("streaming "+mapped, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(thinkingToolTurnSSE()))}
			_, err := (&GatewayService{}).handleCCStreamingFromAnthropic(resp, c, "public-alias", mapped, nil, time.Now())
			require.NoError(t, err)

			require.NotContains(t, rec.Body.String(), "reasoning_details")
		})
	}
}

// A Claude model name the client sent does not open the replay gate when the
// upstream model is not one that signs thinking.
func TestHandleCC_ReasoningDetailsIgnoreRequestedModel(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("buffered", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(thinkingToolTurnSSE()))}
		_, err := (&GatewayService{}).handleCCBufferedFromAnthropic(resp, c, "claude-opus-5-5", "claude-sonnet-4-5", nil, time.Now())
		require.NoError(t, err)

		require.False(t, gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.reasoning_details").Exists(), "body: %s", rec.Body.String())
	})

	t.Run("streaming", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(thinkingToolTurnSSE()))}
		_, err := (&GatewayService{}).handleCCStreamingFromAnthropic(resp, c, "claude-opus-5-5", "claude-sonnet-4-5", nil, time.Now())
		require.NoError(t, err)

		require.NotContains(t, rec.Body.String(), "reasoning_details")
	})
}

// collectChatStreamReasoningDetails returns the reasoning_details entries of a Chat SSE body, in order.
func collectChatStreamReasoningDetails(body string) []string {
	var entries []string
	for _, line := range strings.Split(body, "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || payload == "[DONE]" {
			continue
		}
		for _, d := range gjson.Get(payload, "choices.0.delta.reasoning_details").Array() {
			entries = append(entries, d.Raw)
		}
	}
	return entries
}

func replayedAssistantBlocks(t *testing.T, assistantJSON string) []gjson.Result {
	t.Helper()
	reqJSON := `{"model":"claude-opus-5-5","messages":[` +
		`{"role":"user","content":"look it up"},` + assistantJSON + `,` +
		`{"role":"tool","tool_call_id":"toolu_1","content":"found"}]}`
	var ccReq apicompat.ChatCompletionsRequest
	require.NoError(t, json.Unmarshal([]byte(reqJSON), &ccReq))
	responsesReq, err := apicompat.ChatCompletionsToResponsesWithOptions(&ccReq, apicompat.ChatCompletionsToResponsesOptions{ReplayAnthropicThinking: true})
	require.NoError(t, err)
	anthropicReq, err := apicompat.ResponsesToAnthropicRequest(responsesReq)
	require.NoError(t, err)
	return gjson.ParseBytes(anthropicReq.Messages[1].Content).Array()
}

// Response bytes go through tool name reversal on the way out. The signed
// thinking text must reach the upstream again exactly as the upstream signed it.
func TestChatReasoningDetails_ReplayedThinkingSurvivesToolNameReversal(t *testing.T) {
	signedText := "call cc_ses_lookup next"
	sse := strings.ReplaceAll(thinkingToolTurnSSE(), "plan the lookup", signedText)
	gin.SetMode(gin.TestMode)

	t.Run("buffered", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sse))}
		_, err := (&GatewayService{}).handleCCBufferedFromAnthropic(resp, c, "claude-opus-5-5", "claude-opus-5-5", nil, time.Now())
		require.NoError(t, err)

		blocks := replayedAssistantBlocks(t, gjson.GetBytes(rec.Body.Bytes(), "choices.0.message").Raw)
		require.Equal(t, signedText, blocks[0].Get("thinking").String(), "blocks: %v", blocks)
		require.Equal(t, "sig-part-A/sig-part-B+==", blocks[0].Get("signature").String())
	})

	t.Run("streaming", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(sse))}
		_, err := (&GatewayService{}).handleCCStreamingFromAnthropic(resp, c, "claude-opus-5-5", "claude-opus-5-5", nil, time.Now())
		require.NoError(t, err)

		details := collectChatStreamReasoningDetails(rec.Body.String())
		require.Len(t, details, 2)
		assistant := `{"role":"assistant","content":"checking","reasoning_details":[` + strings.Join(details, ",") + `],` +
			`"tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"lookup","arguments":"{}"}}]}`
		blocks := replayedAssistantBlocks(t, assistant)
		require.Equal(t, signedText, blocks[0].Get("thinking").String(), "blocks: %v", blocks)
		require.Equal(t, "sig-part-A/sig-part-B+==", blocks[0].Get("signature").String())
	})
}

// Responses are converted without reasoning_details unless the request side
// replays them for the same model, so any other model's output stays as before.
func TestChatReasoningDetails_NotEmittedOutsideReplayGate(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("buffered", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(thinkingToolTurnSSE()))}
		_, err := (&GatewayService{}).handleCCBufferedFromAnthropic(resp, c, "claude-sonnet-4-5", "claude-sonnet-4-5", nil, time.Now())
		require.NoError(t, err)

		require.False(t, gjson.GetBytes(rec.Body.Bytes(), "choices.0.message.reasoning_details").Exists(), "body: %s", rec.Body.String())
	})

	t.Run("streaming", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		resp := &http.Response{Header: http.Header{}, Body: io.NopCloser(strings.NewReader(thinkingToolTurnSSE()))}
		_, err := (&GatewayService{}).handleCCStreamingFromAnthropic(resp, c, "claude-sonnet-4-5", "claude-sonnet-4-5", nil, time.Now())
		require.NoError(t, err)

		require.NotContains(t, rec.Body.String(), "reasoning_details")
	})
}

// Event and field layout of a real Anthropic stream with a signed thinking block and a tool call,
// with placeholder values. The thinking text carries a tool name as the model sees it after tool name rewriting.
func renamedToolTurnSSE(thinking, signature string) string {
	data := func(event, payload string) string { return "event: " + event + "\ndata: " + payload + "\n\n" }
	return data("message_start", `{"type":"message_start","message":{"id":"msg_stub","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`) +
		data("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`) +
		data("ping", `{"type":"ping"}`) +
		data("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":`+fmt.Sprintf("%q", thinking)+`}}`) +
		data("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":`+fmt.Sprintf("%q", signature)+`}}`) +
		data("content_block_stop", `{"type":"content_block_stop","index":0}`) +
		data("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`) +
		data("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"checking"}}`) +
		data("content_block_stop", `{"type":"content_block_stop","index":1}`) +
		data("content_block_start", `{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"toolu_stub_1","name":"cc_ses_lookup","input":{}}}`) +
		data("content_block_delta", `{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"query\":\"x\"}"}}`) +
		data("content_block_stop", `{"type":"content_block_stop","index":2}`) +
		data("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use","stop_sequence":null},"usage":{"input_tokens":10,"output_tokens":5}}`) +
		data("message_stop", `{"type":"message_stop"}`)
}

func assembleChatStreamMessage(t *testing.T, body string) string {
	t.Helper()
	var details []json.RawMessage
	var content, reasoning, toolID, toolName, toolArgs strings.Builder
	for _, line := range strings.Split(body, "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok || payload == "[DONE]" {
			continue
		}
		delta := gjson.Get(payload, "choices.0.delta")
		content.WriteString(delta.Get("content").String())
		reasoning.WriteString(delta.Get("reasoning_content").String())
		for _, d := range delta.Get("reasoning_details").Array() {
			details = append(details, json.RawMessage(d.Raw))
		}
		for _, call := range delta.Get("tool_calls").Array() {
			toolID.WriteString(call.Get("id").String())
			toolName.WriteString(call.Get("function.name").String())
			toolArgs.WriteString(call.Get("function.arguments").String())
		}
	}
	msg := map[string]any{
		"role": "assistant", "content": content.String(), "reasoning_content": reasoning.String(), "reasoning_details": details,
		"tool_calls": []any{map[string]any{"id": toolID.String(), "type": "function", "function": map[string]any{"name": toolName.String(), "arguments": toolArgs.String()}}},
	}
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	return string(raw)
}

// Two full rounds through ForwardAsChatCompletions on an OAuth account whose tool names are
// rewritten. The thinking text of round 1 contains the rewritten tool name, which the response
// side maps back for the client; round 2 must still send the text the upstream signed.
func TestForwardAsChatCompletions_TwoRoundsReplaySignedThinkingWithToolNameRewrite(t *testing.T) {
	const signedThinking = "I will call cc_ses_lookup next"
	const signature = "sig-stub-A/B+=="
	tools := `[{"type":"function","function":{"name":"session_lookup","description":"Look up a fact.","parameters":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}}}]`
	sseResponse := func(body string) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	finalTurn := "event: message_start\ndata: " + `{"type":"message_start","message":{"id":"msg_stub2","type":"message","role":"assistant","model":"claude-haiku-5-5","content":[],"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n" +
		"event: content_block_start\ndata: " + `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		"event: content_block_delta\ndata: " + `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}` + "\n\n" +
		"event: content_block_stop\ndata: " + `{"type":"content_block_stop","index":0}` + "\n\n" +
		"event: message_delta\ndata: " + `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":2}}` + "\n\n" +
		"event: message_stop\ndata: " + `{"type":"message_stop"}` + "\n\n"

	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			upstream := &httpUpstreamRecorder{responses: []*http.Response{sseResponse(renamedToolTurnSSE(signedThinking, signature)), sseResponse(finalTurn)}}
			svc := &GatewayService{cfg: rawChatCompletionsTestConfig(), httpUpstream: upstream}
			account := &Account{ID: 2, Platform: PlatformAnthropic, Type: AccountTypeOAuth, Concurrency: 1, Credentials: map[string]any{"access_token": "sk-test"}}
			forward := func(body string) *httptest.ResponseRecorder {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
				_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, []byte(body), nil)
				require.NoError(t, err)
				return rec
			}

			round1 := forward(fmt.Sprintf(`{"model":"claude-haiku-5-5","stream":%v,"tools":%s,"messages":[{"role":"user","content":"look it up"}]}`, stream, tools))
			var assistant string
			if stream {
				assistant = assembleChatStreamMessage(t, round1.Body.String())
			} else {
				assistant = gjson.GetBytes(round1.Body.Bytes(), "choices.0.message").Raw
			}
			require.Equal(t, "session_lookup", gjson.Get(assistant, "tool_calls.0.function.name").String(), "tool name is mapped back for the client")
			require.NotEmpty(t, gjson.Get(assistant, "reasoning_details").Array(), "assistant: %s", assistant)

			forward(fmt.Sprintf(`{"model":"claude-haiku-5-5","stream":%v,"tools":%s,"messages":[{"role":"user","content":"look it up"},%s,{"role":"tool","tool_call_id":"toolu_stub_1","content":"found"}]}`, stream, tools, assistant))

			require.Len(t, upstream.bodies, 2)
			sent := upstream.bodies[1]
			require.Equal(t, "cc_ses_lookup", gjson.GetBytes(sent, "tools.0.name").String(), "tool name rewriting is active on the request: %s", sent)
			thinking := gjson.GetBytes(sent, "messages.1.content.0")
			require.Equal(t, "thinking", thinking.Get("type").String(), "content: %s", gjson.GetBytes(sent, "messages.1.content").Raw)
			require.Equal(t, signedThinking, thinking.Get("thinking").String())
			require.Equal(t, signature, thinking.Get("signature").String())
		})
	}
}

// The replay gate reads the mapped upstream model: the alias the client sent
// decides nothing.
func TestForwardAsChatCompletions_ReplayGateFollowsMappedModel(t *testing.T) {
	tests := []struct {
		name         string
		requestModel string
		mapping      map[string]any
		replayed     bool
	}{
		{"alias mapped to a signed thinking model", "public-alias", map[string]any{"public-alias": "claude-opus-5-5"}, true},
		{"signed thinking model mapped away", "claude-opus-5-5", map[string]any{"claude-opus-5-5": "claude-sonnet-4-5"}, false},
		// /v1/messages only treats the bare model name as Claude.
		{"provider-prefixed model name", "public-alias", map[string]any{"public-alias": "anthropic/claude-opus-5.5"}, false},
		{"region-prefixed model name", "public-alias", map[string]any{"public-alias": "us.anthropic.claude-opus-5-5"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sent := forwardChatMessages(t, tt.requestModel, map[string]any{"api_key": "sk-test", "model_mapping": tt.mapping}, toolRoundWithReasoningDetails)

			content := gjson.GetBytes(sent, "messages.1.content")
			if tt.replayed {
				require.Equal(t, "thinking", content.Get("0.type").String(), "content: %s", content.Raw)
				require.Equal(t, "sig-part-A/sig-part-B+==", content.Get("0.signature").String())
			} else {
				require.Equal(t, "checking", content.Get("0.text").String(), "content: %s", content.Raw)
				require.NotContains(t, content.Raw, "signature")
				require.NotContains(t, content.Raw, "redacted_thinking")
			}
		})
	}
}

// An assistant turn that holds only reasoning_details replays as exactly the
// signed thinking block.
func TestForwardAsChatCompletions_ReplaysThinkingOnlyAssistantTurn(t *testing.T) {
	sent := forwardChatMessages(t, "claude-opus-5-5", map[string]any{"api_key": "sk-test"}, `[
		{"role":"user","content":"look it up"},
		{"role":"assistant","reasoning_details":[`+thinkingDetailJSON+`]}]`)

	want, err := json.Marshal([]apicompat.AnthropicContentBlock{upstreamThinkingBlock})
	require.NoError(t, err)
	require.JSONEq(t, string(want), gjson.GetBytes(sent, "messages.1.content").Raw)
}

const signatureErrorBody = `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.0: Invalid signature in thinking block"}}`

func chatUpstreamResponse(status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{contentType}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

// rectifierSettingService is a SettingService over the given rectifier setting;
// an empty value stores nothing, so the defaults apply.
func rectifierSettingService(rectifier string) *SettingService {
	values := map[string]string{}
	if rectifier != "" {
		values[SettingKeyRectifierSettings] = rectifier
	}
	return NewSettingService(&settingRepoStub{values: values}, nil)
}

// forwardChatWithResponses sends a Chat request for an API key account through
// ForwardAsChatCompletions against the given scripted upstream responses.
// extraFields is spliced into the request JSON after messages.
func forwardChatWithResponses(t *testing.T, settingService *SettingService, messages, extraFields string, responses ...*http.Response) (*httpUpstreamRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	return forwardChatBodyWithResponses(t, settingService, `{"model":"claude-opus-5-5","messages":`+messages+extraFields+`}`, responses...)
}

// forwardChatBodyWithResponses is forwardChatWithResponses for a whole request body.
func forwardChatBodyWithResponses(t *testing.T, settingService *SettingService, request string, responses ...*http.Response) (*httpUpstreamRecorder, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	upstream := &httpUpstreamRecorder{responses: responses}
	body := []byte(request)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
	svc := &GatewayService{
		cfg:            rawChatCompletionsTestConfig(),
		httpUpstream:   upstream,
		settingService: settingService,
	}
	account := &Account{ID: 1, Platform: PlatformAnthropic, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "sk-test"}}

	_, _ = svc.ForwardAsChatCompletions(context.Background(), c, account, body, nil)
	return upstream, rec
}

// requireRetriedWithoutThinking checks a signature 400 was followed by one retry that carries no thinking blocks.
func requireRetriedWithoutThinking(t *testing.T, upstream *httpUpstreamRecorder, rec *httptest.ResponseRecorder) {
	t.Helper()
	require.Len(t, upstream.bodies, 2)
	require.Contains(t, gjson.GetBytes(upstream.bodies[0], "messages.1.content").Raw, "sig-part-A/sig-part-B+==")
	gjson.GetBytes(upstream.bodies[1], "messages.1.content").ForEach(func(_, block gjson.Result) bool {
		require.NotContains(t, []string{"thinking", "redacted_thinking"}, block.Get("type").String(), "retried body: %s", upstream.bodies[1])
		return true
	})
	require.NotContains(t, gjson.GetBytes(upstream.bodies[1], "messages.1.content").Raw, "signature")
	require.NotContains(t, string(upstream.bodies[1]), "plan the lookup", "the thinking must not come back as visible text")
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	require.Equal(t, "tool_calls", gjson.GetBytes(rec.Body.Bytes(), "choices.0.finish_reason").String(), "body: %s", rec.Body.String())
}

func signatureErrorResponse() *http.Response {
	return chatUpstreamResponse(http.StatusBadRequest, "application/json", signatureErrorBody)
}

func thinkingToolTurnResponse() *http.Response {
	return chatUpstreamResponse(http.StatusOK, "text/event-stream", thinkingToolTurnSSE())
}

// A 400 that blames a replayed signature is retried once without the thinking
// blocks on default rectifier settings: main never sent these blocks on this
// path, so the rectifier switches (APIKeySignatureEnabled is off by default)
// must not decide the retry.
func TestForwardAsChatCompletions_RetriesWithoutThinkingOnSignatureError(t *testing.T) {
	upstream, rec := forwardChatWithResponses(t, rectifierSettingService(""), toolRoundWithReasoningDetails, "",
		signatureErrorResponse(), thinkingToolTurnResponse())

	requireRetriedWithoutThinking(t, upstream, rec)
}

func TestForwardAsChatCompletions_RetriesWithoutThinkingWhenRectifierDisabled(t *testing.T) {
	upstream, rec := forwardChatWithResponses(t, rectifierSettingService(`{"enabled":false}`), toolRoundWithReasoningDetails, "",
		signatureErrorResponse(), thinkingToolTurnResponse())

	requireRetriedWithoutThinking(t, upstream, rec)
}

// The retry needs no setting service: the built-in signature patterns apply.
func TestForwardAsChatCompletions_RetriesWithoutThinkingWithoutSettingService(t *testing.T) {
	upstream, rec := forwardChatWithResponses(t, nil, toolRoundWithReasoningDetails, "",
		signatureErrorResponse(), thinkingToolTurnResponse())

	requireRetriedWithoutThinking(t, upstream, rec)
}

// A 400 that is no signature error passes through without a setting service too.
func TestForwardAsChatCompletions_NonSignatureBadRequestWithoutSettingService(t *testing.T) {
	upstream, rec := forwardChatWithResponses(t, nil, toolRoundWithReasoningDetails, "",
		chatUpstreamResponse(http.StatusBadRequest, "application/json", `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 99999 > 64000, which is the maximum allowed number of output tokens"}}`),
		thinkingToolTurnResponse())

	require.Len(t, upstream.bodies, 1)
	require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
}

// A 400 that does not blame a signature reaches the client after one attempt.
func TestForwardAsChatCompletions_DoesNotRetryNonSignatureBadRequest(t *testing.T) {
	upstream, rec := forwardChatWithResponses(t, rectifierSettingService(""), toolRoundWithReasoningDetails, "",
		chatUpstreamResponse(http.StatusBadRequest, "application/json", `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 99999 > 64000, which is the maximum allowed number of output tokens"}}`),
		thinkingToolTurnResponse())

	require.Len(t, upstream.bodies, 1)
	require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
}

// Without replayed thinking blocks the signature 400 is final, even though
// reasoning_effort puts a top-level thinking setting in the body.
func TestForwardAsChatCompletions_DoesNotRetrySignatureErrorWithoutReplayedThinking(t *testing.T) {
	upstream, rec := forwardChatWithResponses(t, rectifierSettingService(""), `[{"role":"user","content":"look it up"}]`, `,"reasoning_effort":"high"`,
		signatureErrorResponse(), thinkingToolTurnResponse())

	require.Len(t, upstream.bodies, 1)
	require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
}

// The retry happens once: a second signature 400 reaches the client.
func TestForwardAsChatCompletions_RetriesWithoutThinkingOnlyOnce(t *testing.T) {
	upstream, rec := forwardChatWithResponses(t, rectifierSettingService(""), toolRoundWithReasoningDetails, "",
		signatureErrorResponse(), signatureErrorResponse(), thinkingToolTurnResponse())

	require.Len(t, upstream.bodies, 2)
	require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
}

// The retried request is the first one minus the thinking blocks and the messages they
// leave empty: every other byte is as first sent.
func TestForwardAsChatCompletions_SignatureRetryOnlyRemovesThinkingBlocks(t *testing.T) {
	marshal := func(block apicompat.AnthropicContentBlock) string {
		raw, err := json.Marshal(block)
		require.NoError(t, err)
		return string(raw)
	}
	thinking, redacted := marshal(upstreamThinkingBlock), marshal(upstreamRedactedBlock)
	thinkingOnlyTurn := `{"role":"assistant","reasoning_details":[` + thinkingDetailJSON + `]}`

	tests := []struct {
		name    string
		request string
		sent    []string // present in the first request
		removed []string // literal text the retry leaves out
	}{
		{
			name: "large integers and key order in tool input and tools",
			request: `{"model":"claude-opus-5-5","reasoning_effort":"high","messages":[{"role":"system","content":"be brief"},{"role":"user","content":"look it up"},
				{"role":"assistant","content":"checking","tool_calls":[{"id":"toolu_1","type":"function","function":{"name":"lookup","arguments":"{\"order_id\":1234567890123456789,\"b\":1,\"a\":2}"}}],
				 "reasoning_details":[` + thinkingDetailJSON + `,` + redactedDetailJSON + `]},
				{"role":"tool","tool_call_id":"toolu_1","content":"found"}],
				"tools":[{"type":"function","function":{"name":"lookup","description":"d","parameters":{"type":"object","properties":{"order_id":{"type":"integer","maximum":9223372036854775807}}}}}]}`,
			sent:    []string{`{"order_id":1234567890123456789,"b":1,"a":2}`, `9223372036854775807`, `"thinking":{"type":"adaptive"}`, `"output_config":{"effort":"high"}`},
			removed: []string{thinking + "," + redacted + ","},
		},
		{
			name:    "thinking disabled by reasoning_effort none",
			request: `{"model":"claude-haiku-5-5","reasoning_effort":"none","messages":` + toolRoundWithReasoningDetails + `}`,
			sent:    []string{`"thinking":{"type":"disabled"}`},
			removed: []string{thinking + "," + redacted + ","},
		},
		{
			name: "turns that hold only thinking",
			request: `{"model":"claude-opus-5-5","messages":[{"role":"user","content":"a"},` + thinkingOnlyTurn + `,{"role":"user","content":"b"},` +
				thinkingOnlyTurn + `]}`,
			removed: []string{`{"role":"assistant","content":[` + thinking + `]},`, `,{"role":"assistant","content":[` + thinking + `]}`},
		},
		{
			name: "thinking between and after the text of consecutive assistant turns",
			request: `{"model":"claude-opus-5-5","messages":[{"role":"user","content":"a"},
				{"role":"assistant","content":"one","reasoning_details":[` + thinkingDetailJSON + `]},
				{"role":"assistant","content":"two","reasoning_details":[` + thinkingDetailJSON + `,` + redactedDetailJSON + `]},` +
				thinkingOnlyTurn + `,{"role":"user","content":"b"}]}`,
			removed: []string{thinking + ",", thinking + "," + redacted + ",", "," + thinking},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			upstream, rec := forwardChatBodyWithResponses(t, rectifierSettingService(""), tt.request, signatureErrorResponse(), thinkingToolTurnResponse())

			require.Len(t, upstream.bodies, 2)
			want := string(upstream.bodies[0])
			for _, text := range tt.sent {
				require.Contains(t, want, text)
			}
			for _, text := range tt.removed {
				require.Contains(t, want, text)
				want = strings.Replace(want, text, "", 1)
			}
			require.Equal(t, want, string(upstream.bodies[1]))
			require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
		})
	}
}

// A 400 on a request without thinking blocks reads no rectifier setting.
func TestForwardAsChatCompletions_BadRequestWithoutThinkingReadsNoRectifierSetting(t *testing.T) {
	repo := &rectifierReadCounter{settingRepoStub: &settingRepoStub{}}
	upstream, rec := forwardChatWithResponses(t, NewSettingService(repo, nil), `[{"role":"user","content":"look it up"}]`, "",
		chatUpstreamResponse(http.StatusBadRequest, "application/json", `{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: 99999 > 64000"}}`))

	require.Len(t, upstream.bodies, 1)
	require.Equal(t, http.StatusBadRequest, rec.Code, "body: %s", rec.Body.String())
	require.Zero(t, repo.reads)
}

type rectifierReadCounter struct {
	*settingRepoStub
	reads int
}

func (r *rectifierReadCounter) GetValue(ctx context.Context, key string) (string, error) {
	if key == SettingKeyRectifierSettings {
		r.reads++
	}
	return r.settingRepoStub.GetValue(ctx, key)
}

func TestThinkingBlockDeletionsLargePayloadAllocation(t *testing.T) {
	const turnCount = 1500
	var b strings.Builder
	_, _ = b.WriteString(`{"messages":[`)
	for i := 0; i < turnCount; i++ {
		_, _ = b.WriteString(`{"role":"assistant","content":[{"type":"thinking","thinking":"","signature":"sig"},{"type":"text","text":"m"},{"type":"redacted_thinking","data":"blob"}]},`)
	}
	_, _ = b.WriteString(`{"role":"user","content":"` + strings.Repeat("p", 1<<20) + `"}]}`)
	body := []byte(b.String())

	var out []byte
	var ok bool
	allocated := measureTotalAllocBytes(func() {
		out, ok = applyJSONSpanEdits(body, thinkingBlockDeletions(body))
	})
	require.True(t, ok)
	require.True(t, gjson.ValidBytes(out))
	require.Equal(t, turnCount, strings.Count(string(out), `{"role":"assistant","content":[{"type":"text","text":"m"}]}`))
	require.Less(t, allocated, uint64(16*len(body)))
}
