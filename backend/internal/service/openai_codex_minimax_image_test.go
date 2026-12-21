package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

func TestCodexMiniMaxImageModalities(t *testing.T) {
	const alias = "vision-alias"
	apiKey := func(id int64, model, base string) Account {
		return Account{ID: id, Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"api_protocol": APIProtocolResponses, "base_url": base,
			"model_mapping": map[string]any{alias: model},
		}}
	}
	official := apiKey(1, "MiniMax-M4", "")
	compatible := apiKey(2, "MiniMax-M4", "https://relay.example/v1")
	declared := apiKey(3, "local-model", "https://relay.example/v1")
	declared.Extra = map[string]any{ImageInputModelsExtraKey: []any{"LOCAL-MODEL"}}
	synced := apiKey(4, "local-model", "https://relay.example/v1")
	synced.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
		"local-model": {ID: "local-model", InputModalities: []string{"text", "image"}},
	}})
	textOnly := apiKey(5, "MiniMax-M4", "")
	textOnly.SetUpstreamModelMetadataSnapshot(UpstreamModelMetadataSnapshot{Models: map[string]UpstreamModelMetadata{
		"MiniMax-M4": {ID: "MiniMax-M4", InputModalities: []string{"text"}},
	}})
	adaptive := apiKey(6, "MiniMax-M4", "")
	adaptive.Credentials["api_protocol"] = APIProtocolAdaptive
	adaptive.Credentials["api_base_urls"] = map[string]any{APIProtocolResponses: "https://relay.example/v1"}
	openAI := apiKey(7, "MiniMax-M4", "https://api.minimax.io/v1")
	openAI.Platform = PlatformOpenAI
	for _, tc := range []struct {
		name     string
		accounts []Account
		image    bool
	}{
		{"default mainland M4", []Account{official}, true},
		{"mainland M3", []Account{apiKey(1, "MiniMax-M3", "https://api.minimax.cn/v1/")}, true},
		{"international Flash", []Account{apiKey(1, "MiniMax-M3.1-Flash", "https://api.minimax.io/v1")}, true},
		{"US highspeed", []Account{apiKey(1, "MiniMax-M4-Highspeed", "https://api-us.minimax.io/v1")}, true},
		{"official URL via OpenAI-compatible group", []Account{openAI}, true},
		{"older text model", []Account{apiKey(1, "MiniMax-M2.7", "")}, false},
		{"unknown variant", []Account{apiKey(1, "MiniMax-M4-custom", "")}, false},
		{"custom endpoint", []Account{compatible}, false},
		{"unrelated lookalike host", []Account{apiKey(1, "MiniMax-M4", "https://api.minimax.io.example/v1")}, false},
		{"custom adaptive Responses endpoint", []Account{adaptive}, false},
		{"synced text only", []Account{textOnly}, false},
		{"synced image", []Account{synced}, true},
		{"explicit account override", []Account{declared}, true},
		{"mixed capabilities", []Account{official, compatible}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const gid int64 = 122
			svc := &GatewayService{accountRepo: codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{gid: tc.accounts}}}
			manifest, err := svc.BuildCodexModelsManifestForGroup(t.Context(), &Group{ID: gid, Platform: tc.accounts[0].Platform}, "", []string{alias})
			require.NoError(t, err)
			models := decodeCodexManifestModels(t, manifest)
			require.Len(t, models, 1)
			require.Equal(t, alias, models[0]["slug"])
			expected := []any{"text"}
			if tc.image {
				expected = append(expected, "image")
			}
			require.Equal(t, expected, models[0]["input_modalities"])
			manifest, err = svc.BuildCodexModelsManifestForGroup(t.Context(), &Group{ID: gid, Platform: PlatformComposite}, "", []string{alias})
			require.NoError(t, err)
			models = decodeCodexManifestModels(t, manifest)
			require.Len(t, models, 1)
			require.Equal(t, expected, models[0]["input_modalities"], "composite account mapping")
		})
	}
}

func TestCodexMiniMaxImageForwarding(t *testing.T) {
	const imageURL = "https://example.test/scan.png"
	const body = `{"model":"MiniMax-M4","input":[{"role":"user","content":[{"type":"input_text","text":"describe"},{"type":"input_image","image_url":"https://example.test/scan.png"}]}],"stream":true}`
	for _, protocol := range []string{APIProtocolResponses, APIProtocolAdaptive, APIProtocolChatCompletions, APIProtocolAnthropic} {
		t.Run(protocol, func(t *testing.T) {
			events := "data: " + `{"type":"response.completed","response":{"id":"result","model":"MiniMax-M4","status":"completed","output":[],"usage":{"input_tokens":10,"output_tokens":1}}}` + "\n\n"
			if protocol == APIProtocolChatCompletions {
				events = "data: " + `{"id":"chat","object":"chat.completion.chunk","model":"MiniMax-M4","choices":[{"index":0,"delta":{"content":"done"},"finish_reason":"stop"}]}` + "\n\ndata: [DONE]\n\n"
			}
			if protocol == APIProtocolAnthropic {
				events = miniAnthropicSSEStream()
			}
			upstream := &httpUpstreamRecorder{resp: &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(events))}}
			svc := newOpenAIRecordUsageServiceForTest(&openAIRecordUsageLogRepoStub{}, &openAIRecordUsageUserRepoStub{}, &openAIRecordUsageSubRepoStub{}, nil)
			svc.httpUpstream = upstream
			account := &Account{ID: 12, Platform: PlatformMiniMax, Type: AccountTypeAPIKey, Credentials: map[string]any{"api_key": "test-key", "api_protocol": protocol}}
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
			SetOpenAIClientTransport(c, OpenAIClientTransportHTTP)
			_, err := svc.Forward(context.Background(), c, account, []byte(body))
			require.NoError(t, err)
			if protocol == APIProtocolAnthropic {
				require.True(t, strings.HasSuffix(upstream.lastReq.URL.Path, "/v1/messages"))
				require.Equal(t, imageURL, gjson.GetBytes(upstream.lastBody, "messages.0.content.1.source.url").String())
			} else if protocol == APIProtocolChatCompletions {
				require.Equal(t, "/v1/chat/completions", upstream.lastReq.URL.Path)
				require.Equal(t, imageURL, gjson.GetBytes(upstream.lastBody, "messages.0.content.1.image_url.url").String())
			} else {
				require.Equal(t, "/v1/responses", upstream.lastReq.URL.Path)
				require.Equal(t, imageURL, gjson.GetBytes(upstream.lastBody, "input.0.content.1.image_url").String())
			}
		})
	}
}
