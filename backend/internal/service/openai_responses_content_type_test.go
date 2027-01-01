package service

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// Reproduce #963 at the transport boundary for both forwarding modes.
type strictResponsesJSONUpstream struct {
	httpUpstreamRecorder
}

func (u *strictResponsesJSONUpstream) Do(req *http.Request, proxyURL string, accountID int64, concurrency int) (*http.Response, error) {
	if values := req.Header.Values("Content-Type"); len(values) != 1 || values[0] != "application/json" {
		u.resp = newOpenAIUpstreamErrorResponse(http.StatusBadRequest, `{"error":{"message":"Expected application/json"}}`)
	} else {
		u.resp = &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(openAINonStreamRegressionSSE)),
		}
	}
	return u.httpUpstreamRecorder.Do(req, proxyURL, accountID, concurrency)
}

func TestOpenAIResponsesContentTypeOAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, passthrough := range []bool{false, true} {
		for _, tc := range []struct {
			name   string
			values []string
		}{
			{"charset", []string{"application/json; charset=utf-8"}},
			{"case_and_spaces", []string{` Application/JSON ; Charset = "UTF-8" `}},
			{"duplicate", []string{"application/json", "application/json; charset=UTF-8"}},
			{"bare", []string{"application/json"}},
			{"empty", []string{""}},
			{"missing", nil},
		} {
			t.Run(fmt.Sprintf("passthrough=%t/%s", passthrough, tc.name), func(t *testing.T) {
				body := []byte(`{"model":"gpt-5.4","instructions":"Reply with OK.","input":[{"role":"user","content":"你好"}],"stream":false}`)
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(body))
				for _, value := range tc.values {
					c.Request.Header.Add("Content-Type", value)
				}
				account := newTestOAuthAccount(963, map[string]any{"openai_passthrough": passthrough})
				account.Credentials = map[string]any{"access_token": "test", "chatgpt_account_id": "test-account"}
				upstream := &strictResponsesJSONUpstream{}
				svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}

				result, err := svc.Forward(c.Request.Context(), c, account, body)
				require.Len(t, upstream.requests, 1)
				require.Equal(t, chatgptCodexURL, upstream.lastReq.URL.String())
				require.NoError(t, err)
				require.Equal(t, []string{"application/json"}, upstream.lastReq.Header.Values("Content-Type"))
				require.Equal(t, tc.values, c.Request.Header.Values("Content-Type"))
				require.Equal(t, "你好", gjson.GetBytes(upstream.lastBody, "input.0.content").String())
				require.True(t, gjson.GetBytes(upstream.lastBody, "stream").Bool())
				require.False(t, result.Stream)
				require.Equal(t, http.StatusOK, rec.Code)
				requireSingleJSONResponsesObject(t, rec)
			})
		}
	}
}

func TestOpenAIResponsesContentTypePreservesOtherRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	svc := &OpenAIGatewayService{cfg: &config.Config{}}
	for _, passthrough := range []bool{false, true} {
		for _, tc := range []struct {
			name, accountType, path string
			values                  []string
		}{
			{"api_key", AccountTypeAPIKey, "/v1/responses", []string{"application/json; charset=utf-8"}},
			{"compact", AccountTypeOAuth, "/v1/responses/compact", []string{"application/json; charset=utf-8"}},
			{"multipart", AccountTypeOAuth, "/v1/responses", []string{"multipart/form-data; boundary=keep"}},
			{"json_seq", AccountTypeOAuth, "/v1/responses", []string{"application/json-seq"}},
			{"invalid", AccountTypeOAuth, "/v1/responses", []string{"application/json; charset"}},
			{"conflicting", AccountTypeOAuth, "/v1/responses", []string{"application/json", "text/plain"}},
		} {
			t.Run(fmt.Sprintf("passthrough=%t/%s", passthrough, tc.name), func(t *testing.T) {
				c, _ := gin.CreateTestContext(httptest.NewRecorder())
				c.Request = httptest.NewRequest(http.MethodPost, tc.path, nil)
				for _, value := range tc.values {
					c.Request.Header.Add("Content-Type", value)
				}
				account := &Account{Platform: PlatformOpenAI, Type: tc.accountType}
				if tc.accountType == AccountTypeAPIKey {
					// Even at the same URL, an API key must keep its own header policy.
					account.Credentials = map[string]any{
						"base_url":                chatgptCodexURL,
						"header_override_enabled": true,
						"header_overrides":        map[string]any{"X-Custom": "configured"},
					}
				}
				body := []byte(`{"model":"gpt-5.4","input":"hi"}`)
				var req *http.Request
				var err error
				if passthrough {
					req, err = svc.buildUpstreamRequestOpenAIPassthrough(c.Request.Context(), c, account, body, "test")
				} else {
					req, err = svc.buildUpstreamRequest(c.Request.Context(), c, account, body, "test", false, "", false)
				}
				require.NoError(t, err)
				defer req.Body.Close()
				require.Equal(t, tc.values, req.Header.Values("Content-Type"))
				if tc.accountType == AccountTypeAPIKey {
					require.Equal(t, chatgptCodexURL, req.URL.String())
					require.Equal(t, []string{"configured"}, req.Header["x-custom"])
				}
			})
		}
	}
}
