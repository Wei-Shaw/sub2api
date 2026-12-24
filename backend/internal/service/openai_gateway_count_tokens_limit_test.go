package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type countTokensCountingReader struct {
	data      []byte
	offset    int
	bytesRead int
}

func (r *countTokensCountingReader) Read(p []byte) (int, error) {
	if r.offset >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.offset:])
	r.offset += n
	r.bytesRead += n
	return n, nil
}

func countTokensLimitConfig(limit int64) *config.Config {
	return &config.Config{
		Gateway: config.GatewayConfig{UpstreamResponseReadMaxBytes: limit},
		Security: config.SecurityConfig{URLAllowlist: config.URLAllowlistConfig{
			Enabled:           false,
			AllowInsecureHTTP: true,
		}},
	}
}

func TestForwardResponsesInputTokensBoundsUpstreamResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)

	base := `{"object":"response.input_tokens","input_tokens":42}`
	limit := int64(len(base) + 8)
	exact := base + strings.Repeat(" ", int(limit)-len(base))
	tooLarge := exact + strings.Repeat(" ", 4096)
	body := []byte(`{"model":"gpt-5.4","instructions":"Be concise.","input":"hello world"}`)
	account := &Account{
		ID:          171,
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "official-key",
			"base_url": "https://api.openai.com/v1",
		},
	}

	cases := []struct {
		name           string
		response       string
		readErr        error
		responseStatus int
		wantStatus     int
		wantMessage    string
		wantTokens     int64
	}{
		{name: "exact_limit", response: exact, wantStatus: http.StatusOK, wantTokens: 42},
		{
			name:        "over_limit",
			response:    tooLarge,
			wantStatus:  http.StatusBadGateway,
			wantMessage: "Upstream response too large",
		},
		{
			name:           "over_limit_error_status",
			response:       tooLarge,
			responseStatus: http.StatusInternalServerError,
			wantStatus:     http.StatusBadGateway,
			wantMessage:    "Upstream response too large",
		},
		{
			name:        "read_error",
			readErr:     errors.New("upstream stream reset"),
			wantStatus:  http.StatusBadGateway,
			wantMessage: "Failed to read response",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/input_tokens", bytes.NewReader(body))

			var reader io.Reader
			var counting *countTokensCountingReader
			if tc.readErr != nil {
				reader = iotest.ErrReader(tc.readErr)
			} else {
				counting = &countTokensCountingReader{data: []byte(tc.response)}
				reader = counting
			}
			responseStatus := tc.responseStatus
			if responseStatus == 0 {
				responseStatus = http.StatusOK
			}
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: responseStatus,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(reader),
			}}
			svc := &OpenAIGatewayService{cfg: countTokensLimitConfig(limit), httpUpstream: upstream}

			err := svc.ForwardResponsesInputTokens(context.Background(), c, account, body)
			require.NotNil(t, upstream.lastReq, "fixture must reach upstream rather than local estimation")
			if counting != nil {
				require.LessOrEqual(t, counting.bytesRead, int(limit)+1, "must stop reading after limit+1 bytes")
			}
			if tc.wantTokens > 0 {
				require.NoError(t, err)
				require.Equal(t, tc.wantStatus, rec.Code)
				require.JSONEq(t, `{"object":"response.input_tokens","input_tokens":42}`, strings.TrimSpace(rec.Body.String()))
				return
			}
			require.Error(t, err)
			require.Equal(t, tc.wantStatus, rec.Code)
			require.JSONEq(t, `{"error":{"type":"upstream_error","message":"`+tc.wantMessage+`"}}`, rec.Body.String())
		})
	}
}

func TestForwardCountTokensAsAnthropicBoundsUpstreamResponse(t *testing.T) {
	gin.SetMode(gin.TestMode)

	base := `{"object":"response.input_tokens","input_tokens":42}`
	limit := int64(len(base) + 8)
	exact := base + strings.Repeat(" ", int(limit)-len(base))
	tooLarge := exact + strings.Repeat(" ", 4096)
	body := []byte(`{"model":"claude-sonnet-4-5","system":"You are helpful.","messages":[{"role":"user","content":"hello"}],"tools":[{"name":"lookup","input_schema":{"type":"object"}}]}`)
	account := &Account{
		ID:          101,
		Name:        "openai-apikey",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeAPIKey,
		Concurrency: 1,
		Credentials: map[string]any{
			"api_key":  "sk-test",
			"base_url": "https://api.openai.com/v1",
		},
		Status:      StatusActive,
		Schedulable: true,
	}

	cases := []struct {
		name           string
		response       string
		readErr        error
		responseStatus int
		wantStatus     int
		wantMessage    string
		wantTokens     int64
	}{
		{name: "exact_limit", response: exact, wantStatus: http.StatusOK, wantTokens: 42},
		{
			name:        "over_limit",
			response:    tooLarge,
			wantStatus:  http.StatusBadGateway,
			wantMessage: "Upstream response too large",
		},
		{
			name:           "over_limit_error_status",
			response:       tooLarge,
			responseStatus: http.StatusInternalServerError,
			wantStatus:     http.StatusBadGateway,
			wantMessage:    "Upstream response too large",
		},
		{
			name:        "read_error",
			readErr:     errors.New("upstream stream reset"),
			wantStatus:  http.StatusBadGateway,
			wantMessage: "Failed to read response",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewReader(body))
			c.Request.Header.Set("Content-Type", "application/json")

			var reader io.Reader
			var counting *countTokensCountingReader
			if tc.readErr != nil {
				reader = iotest.ErrReader(tc.readErr)
			} else {
				counting = &countTokensCountingReader{data: []byte(tc.response)}
				reader = counting
			}
			responseStatus := tc.responseStatus
			if responseStatus == 0 {
				responseStatus = http.StatusOK
			}
			upstream := &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: responseStatus,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(reader),
			}}
			svc := &OpenAIGatewayService{cfg: countTokensLimitConfig(limit), httpUpstream: upstream}

			err := svc.ForwardCountTokensAsAnthropic(context.Background(), c, account, body, "gpt-5.3-codex")
			require.NotNil(t, upstream.lastReq, "fixture must reach upstream rather than local estimation")
			if counting != nil {
				require.LessOrEqual(t, counting.bytesRead, int(limit)+1, "must stop reading after limit+1 bytes")
			}
			if tc.wantTokens > 0 {
				require.NoError(t, err)
				require.Equal(t, tc.wantStatus, rec.Code)
				require.JSONEq(t, `{"input_tokens":42}`, rec.Body.String())
				return
			}
			require.Error(t, err)
			require.Equal(t, tc.wantStatus, rec.Code)
			require.JSONEq(t, `{"type":"error","error":{"type":"upstream_error","message":"`+tc.wantMessage+`"}}`, rec.Body.String())
		})
	}
}
