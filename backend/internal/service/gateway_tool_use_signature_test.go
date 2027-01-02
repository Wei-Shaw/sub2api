//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// toolUseSignatureUpstream rejects a signature on a tool_use block the way Anthropic does.
type toolUseSignatureUpstream struct {
	acceptSignature bool
	bodies          [][]byte
}

func (u *toolUseSignatureUpstream) Do(req *http.Request, _ string, _ int64, _ int) (*http.Response, error) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	u.bodies = append(u.bodies, body)
	status, reply := http.StatusOK, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":1},"input_tokens":5}`
	if !u.acceptSignature && gjson.GetBytes(body, `messages.#.content.#(type=="tool_use")#.signature|@flatten|#`).Int() > 0 {
		status, reply = http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"messages.1.content.1.tool_use.signature: Extra inputs are not permitted"}}`
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader([]byte(reply)))}, nil
}

func (u *toolUseSignatureUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func TestStripToolUseSignatures_EscapedKeyOnly(t *testing.T) {
	body := `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","\u0073ignature":"CiQBtoolsig","input":{}}]}]}`
	want := `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","input":{}}]}]}`
	require.Equal(t, want, string(stripToolUseSignatures([]byte(body))))
}

func TestToolUseSignatureIsNotSentToAnthropic(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const clean = `{"model":"claude-sonnet-4-6","max_tokens":64,"messages":[{"role":"user","content":"list < the > files"},` +
		`{"role":"assistant","content":[{"type":"text","text":"looking"},{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"n":12345678901234567890, "signature":"input"}},{"type":"tool_use","id":"toolu_2","name":"Bash","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":"a.md"},{"type":"tool_result","tool_use_id":"toolu_2","content":"b.md"}]},` +
		`{"role":"assistant","content":[{"type":"tool_use","id":"toolu_3","name":"Bash","input":{}},{"type":"tool_use","id":"toolu_4","name":"Bash","input":{}}]},` +
		`{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_3","content":"c.md"},{"type":"tool_result","tool_use_id":"toolu_4","content":"d.md"}]}]}`
	signed := strings.NewReplacer(
		`"signature":"input"}}`, `"signature":"input"},"signature":"CiQBtoolsig"}`,
		`"type":"tool_use","id":"toolu_2"`, `"signature":"","type":"tool_use","id":"toolu_2"`,
		`"id":"toolu_3"`, `"id":"toolu_3","signature":null`,
		`"id":"toolu_4"`, `"id":"toolu_4","\u0073ignature":"CiQBtoolsig"`,
	).Replace(clean)

	apiKey := func(passthrough bool) *Account {
		account := newAnthropicAPIKeyAccountForTest()
		account.Extra["anthropic_passthrough"] = passthrough
		return account
	}
	shortModelName := apiKey(false)
	shortModelName.Credentials["model_mapping"] = map[string]any{"claude-sonnet-4-6": "sonnet-4-6"}
	vertex := newVertexServiceAccount(503)
	vertex.Credentials["service_account_json"] = `{"client_email":"svc@vertex-proj.iam.gserviceaccount.com","private_key":"key","project_id":"vertex-proj"}`
	bedrock := func(modelMapping map[string]any) *Account {
		return &Account{ID: 502, Platform: PlatformAnthropic, Type: AccountTypeBedrock, Credentials: map[string]any{
			"auth_mode": "apikey", "api_key": "bedrock-key", "aws_region": "us-east-1", "model_mapping": modelMapping,
		}}
	}
	accounts := map[string]*Account{
		"oauth":                    newAnthropicOAuthAccountForPartialUsageTest(),
		"api_key":                  apiKey(false),
		"api_key_short_model_name": shortModelName,
		"api_key_passthrough":      apiKey(true),
		"vertex":                   vertex,
		"bedrock":                  bedrock(nil),
		"bedrock_inference_profile": bedrock(map[string]any{
			"claude-sonnet-4-6": "arn:aws:bedrock:us-east-1:123456789012:application-inference-profile/abc123",
		}),
		"antigravity_api_key": {ID: 504, Platform: PlatformAntigravity, Type: AccountTypeAPIKey, Credentials: map[string]any{
			"api_key": "relay-key", "base_url": "https://relay.example.com",
		}},
	}
	for name, account := range accounts {
		for _, path := range []string{"/v1/messages", "/v1/messages/count_tokens"} {
			sendsCountTokens := account.Platform == PlatformAnthropic && (account.Type == AccountTypeOAuth || account.Type == AccountTypeAPIKey)
			if path != "/v1/messages" && !sendsCountTokens {
				continue
			}
			t.Run(name+path, func(t *testing.T) {
				upstream := &toolUseSignatureUpstream{acceptSignature: account.Platform == PlatformAntigravity}
				cfg := &config.Config{Gateway: config.GatewayConfig{MaxLineSize: defaultMaxLineSize}}
				svc := &GatewayService{
					cfg:                  cfg,
					responseHeaderFilter: compileResponseHeaderFilter(cfg),
					httpUpstream:         upstream,
					rateLimitService:     &RateLimitService{},
					deferredService:      &DeferredService{},
					settingService:       rectifierSettingService(""),
					claudeTokenProvider:  NewClaudeTokenProvider(nil, &vertexModelsTokenCacheStub{token: "token"}, nil),
				}
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, path, nil)
				parsed, err := ParseGatewayRequest(NewRequestBodyRef([]byte(signed)), PlatformAnthropic)
				require.NoError(t, err)

				ctx := SetClaudeCodeClient(context.Background(), true)
				if path == "/v1/messages" {
					_, err = svc.Forward(ctx, c, account, parsed)
				} else {
					err = svc.ForwardCountTokens(ctx, c, account, parsed)
				}

				require.NoError(t, err)
				require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
				require.Len(t, upstream.bodies, 1)
				want := gjson.Get(clean, "messages").Raw
				if account.Platform == PlatformAntigravity {
					want = gjson.Get(signed, "messages").Raw
				}
				sent := gjson.GetBytes(upstream.bodies[0], "messages").Raw
				if name == "vertex" { // the Vertex builder re-encodes the body
					require.JSONEq(t, want, sent)
				} else {
					require.Equal(t, want, sent)
				}
			})
		}
	}
}
