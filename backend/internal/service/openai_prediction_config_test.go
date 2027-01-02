package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCodexPredictionConfig(t *testing.T) {
	proxy := &Proxy{ID: 3, Protocol: "http", Host: "localhost", Port: 7890}
	account := Account{ID: 7, Type: AccountTypeOAuth, Platform: PlatformOpenAI, Status: StatusActive, Schedulable: true,
		ProxyID: &proxy.ID, Proxy: proxy, Credentials: map[string]any{"access_token": "test-token", "chatgpt_account_id": "test-account"}}
	repo := codexModelsVisibilityAccountRepo{byGroup: map[int64][]Account{1: {{ID: 8}, account}, 2: {account}}}
	var calls atomic.Int32
	const raw = "{ \"prompt\":\"official\",\"prompt_version\":\"5.3\",\"future\":[1] }\n"
	entered := make(chan struct{})
	release := make(chan struct{})
	svc := &OpenAIGatewayService{accountRepo: repo, httpUpstream: &codexModelsHTTPUpstreamStub{do: func(req *http.Request, proxyURL string, id int64, _ int) (*http.Response, error) {
		if req.Method != "GET" || req.URL.String() != predictionConfigURL || proxyURL != proxy.URL() || id != 7 ||
			req.Header.Get("Authorization") != "Bearer test-token" || req.Header.Get("ChatGPT-Account-Id") != "test-account" ||
			req.Header.Get("Originator") == "" || req.UserAgent() == "" || req.Header.Get("Accept") != "application/json" {
			t.Error("unexpected upstream request")
		}
		body, status := raw, 200
		switch calls.Add(1) {
		case 1:
			close(entered)
			<-release
		case 2:
			status = 503
			body = "private upstream error"
		case 3:
			body = `{"prompt":"updated","prompt_version":"5.4"}`
		case 4:
			body = `{"error":"private"}`
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	}}}
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			b, err := svc.CodexPredictionConfig(ctx, 1)
			if err != nil || string(b) != raw {
				t.Errorf("unexpected config: %v", err)
			}
		})
	}
	<-entered
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err := svc.CodexPredictionConfig(canceled, 1)
	require.ErrorIs(t, err, context.Canceled)
	close(release)
	wg.Wait()
	expire := func() {
		e := svc.predictions.read(1)
		e.retryAt = time.Now().Add(-time.Minute)
		svc.predictions.store(1, e)
	}
	require.EqualValues(t, 1, calls.Load())
	expire()
	for range 2 {
		b, err := svc.CodexPredictionConfig(ctx, 1)
		require.NoError(t, err)
		require.Equal(t, raw, string(b))
		require.Error(t, svc.predictionConfigForGroup(ctx, 1).err)
	}
	require.EqualValues(t, 2, calls.Load())
	expire()
	require.Equal(t, "updated", svc.predictionConfigForGroup(ctx, 1).config.Prompt)
	for range 2 {
		b, err := svc.CodexPredictionConfig(ctx, 2)
		require.ErrorIs(t, err, errPredictionConfig)
		require.Empty(t, b)
	}
	_, err = svc.CodexPredictionConfig(ctx, 3)
	require.ErrorIs(t, err, ErrPredictionAccountUnavailable)
	require.EqualValues(t, 4, calls.Load())
}

func TestInspectCodexPrediction(t *testing.T) {
	meta := map[string]string{"thread_source": "composer_predictions", "turn_trigger": "composer_predictions", "prediction_source_thread_id": "t", "prediction_source_turn_id": "u", "prediction_trigger": "live"}
	encode := func(v any) string { b, err := json.Marshal(v); require.NoError(t, err); return string(b) }
	inspect := func(header, frame string, content any) CodexPrediction {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest("POST", "/v1/responses", nil)
		if header != "" {
			c.Request.Header.Set(openAIWSTurnMetadataHeader, header)
		}
		body := map[string]any{"input": []any{gin.H{"role": "user", "content": "official"}, gin.H{"role": "user", "content": content}, gin.H{"role": "assistant", "content": "other"}}}
		if frame != "" {
			body["type"] = "response.create"
			body["client_metadata"] = gin.H{openAIWSTurnMetadataHeader: frame}
		}
		return InspectCodexPrediction(c, []byte(encode(body)))
	}
	cfg := predictionConfig{Prompt: "official"}
	full := encode(meta)
	for _, transport := range [][2]string{{full, ""}, {"", full}} {
		for _, content := range []any{" official ", []any{gin.H{"type": "input_text", "text": "official"}}} {
			p := inspect(transport[0], transport[1], content)
			require.True(t, p.marked)
			require.True(t, cfg.matches(p.candidate))
		}
		for _, content := range []any{"custom", "official plus instructions", []any{gin.H{"type": "input_text", "text": "official"}, gin.H{"type": "input_text", "text": "custom"}}, nil} {
			p := inspect(transport[0], transport[1], content)
			require.True(t, p.marked)
			require.False(t, cfg.matches(p.candidate))
		}
	}
	for k, v := range meta {
		delete(meta, k)
		require.Empty(t, inspect(encode(meta), "", "official").candidate, k)
		meta[k] = "  "
		require.Empty(t, inspect("", encode(meta), "official").candidate, k)
		meta[k] = v
	}
	require.Empty(t, inspect(`{"thread_source":"composer_predictions"}`, strings.Replace(full, `"thread_source"`, `"other"`, 1), "official").candidate)
	require.Empty(t, inspect(strings.Replace(full, "composer_predictions", "COMPOSER_PREDICTIONS", 1), "", "official").candidate)
	require.Empty(t, inspect(full[:len(full)-1]+`,"turn_trigger":"other"}`, "", "official").candidate)
	const suffix = "\n\nReturn only JSON matching this schema: " + `{"type":"object","properties":{"suggestion":{"anyOf":[{"type":"string"},{"type":"null"}]}},"required":["suggestion"],"additionalProperties":false}.`
	require.True(t, cfg.matches("official"+suffix))
	require.False(t, cfg.matches("official"+suffix+" more"))
	require.False(t, cfg.matches("official"+strings.Replace(suffix, `"type":"string"`, `"type":"string","description":"other"`, 1)))
	cfg.PromptWithSchema = " exact "
	require.True(t, cfg.matches("exact"))
	require.False(t, cfg.matches("official"))
	require.False(t, cfg.matches("exact extra"))
}
