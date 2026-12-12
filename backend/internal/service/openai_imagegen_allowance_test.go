//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 生图额度用完时 codex/images 端点的实际返回：正文不带图片模型名，x-codex-*
// 响应头描述的是每日生图窗口；同一账号的文字模型仍然可用。
const codexImageUsageLimitBody = `{"error":{"type":"usage_limit_reached","message":"The usage limit has been reached","plan_type":"prolite","limit_window_minutes":1440,"resets_in_seconds":21237}}`

func codexImageUsageLimitHeaders() http.Header {
	headers := make(http.Header)
	headers.Set("x-codex-active-limit", "imagegen_premium")
	headers.Set("x-codex-plan-type", "prolite")
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-window-minutes", "1440")
	headers.Set("x-codex-primary-reset-after-seconds", "21237")
	headers.Set("x-codex-secondary-used-percent", "0")
	headers.Set("x-codex-secondary-window-minutes", "0")
	return headers
}

func codexImagegenHeaders(usedPercent string, resetAt int64) http.Header {
	headers := codexImageUsageLimitHeaders()
	headers.Set("x-codex-primary-used-percent", usedPercent)
	headers.Set("x-codex-primary-reset-at", strconv.FormatInt(resetAt, 10))
	return headers
}

type imageQuotaAccountRepoStub struct {
	modelNotFoundAccountRepoStub
	rateLimitedCalls int
	extraUpdates     []map[string]any
}

func (r *imageQuotaAccountRepoStub) UpdateExtra(ctx context.Context, id int64, updates map[string]any) error {
	r.extraUpdates = append(r.extraUpdates, updates)
	return nil
}

func (r *imageQuotaAccountRepoStub) SetRateLimited(ctx context.Context, id int64, resetAt time.Time) error {
	r.rateLimitedCalls++
	return nil
}

func TestHandleOpenAIAccountUpstreamError_CodexImageQuota429OnlyLimitsImages(t *testing.T) {
	repo := &imageQuotaAccountRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{ID: 32, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	ctx := withOpenAIImagesCodexDirectRequest(context.Background())

	before := time.Now()
	disabled := svc.handleOpenAIAccountUpstreamError(ctx, account, http.StatusTooManyRequests, codexImageUsageLimitHeaders(), []byte(codexImageUsageLimitBody), "gpt-image-2.6-sunburst")

	require.False(t, disabled)
	require.Zero(t, repo.rateLimitedCalls, "不能把整个账号限流")
	_, wholeAccountBlocked := svc.openaiAccountRuntimeBlockUntil.Load(account.ID)
	require.False(t, wholeAccountBlocked, "不能在内存里锁住整个账号")
	require.Len(t, repo.modelRateLimitCalls, 1)
	call := repo.modelRateLimitCalls[0]
	require.Equal(t, openAIImageGenerationRateLimitKey, call.scope)
	require.Equal(t, openAIImageRateLimitReason, call.reason)
	require.WithinDuration(t, before.Add(21237*time.Second), call.resetAt, 5*time.Second)

	// 生图额度记在单独的字段里，不当作 Codex 5h/7d 用量。
	require.Len(t, repo.extraUpdates, 1)
	require.Equal(t, 100.0, repo.extraUpdates[0]["codex_imagegen_used_percent"])
	require.Equal(t, 1440, repo.extraUpdates[0]["codex_imagegen_window_minutes"])
	for key := range repo.extraUpdates[0] {
		require.True(t, strings.HasPrefix(key, "codex_imagegen_"), key)
	}
}

func TestParseCodexRateLimitHeaders_IgnoresImageAllowance(t *testing.T) {
	require.Nil(t, ParseCodexRateLimitHeaders(codexImagegenHeaders("97", time.Now().Add(20*time.Hour).Unix())))

	text := make(http.Header)
	text.Set("x-codex-primary-used-percent", "58")
	text.Set("x-codex-primary-window-minutes", "10080")
	text.Set("x-codex-primary-reset-after-seconds", "175174")
	require.NotNil(t, ParseCodexRateLimitHeaders(text))
}

func TestBuildCodexImagegenExtraUpdates(t *testing.T) {
	now := time.Date(2026, 12, 8, 14, 58, 52, 0, time.FixedZone("CST", 8*3600))
	resetAt := time.Date(2026, 12, 9, 11, 41, 7, 0, now.Location())

	updates := buildCodexImagegenExtraUpdates(codexImagegenHeaders("98", resetAt.Unix()), now)

	require.Equal(t, "imagegen_premium", updates["codex_imagegen_limit"])
	require.Equal(t, 98.0, updates["codex_imagegen_used_percent"])
	require.Equal(t, 1440, updates["codex_imagegen_window_minutes"])
	require.Equal(t, "2026-12-09T11:41:07+08:00", updates["codex_imagegen_reset_at"])
	require.Equal(t, "2026-12-08T14:58:52+08:00", updates["codex_imagegen_updated_at"])

	text := make(http.Header)
	text.Set("x-codex-primary-used-percent", "58")
	require.Nil(t, buildCodexImagegenExtraUpdates(text, now))
}

func TestShouldAutoPause_ImageAllowanceDoesNotPauseAccount(t *testing.T) {
	// 生图响应头不再覆盖 7d 字段后，7d 字段保存的就是真实的文字周用量。
	account := &Account{ID: 33, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Extra: map[string]any{
		"auto_pause_7d_threshold":     0.9,
		"codex_7d_used_percent":       58.0,
		"codex_7d_reset_at":           time.Now().Add(48 * time.Hour).Format(time.RFC3339),
		"codex_usage_updated_at":      time.Now().Format(time.RFC3339),
		"codex_imagegen_used_percent": 98.0,
	}}
	paused, _ := shouldAutoPauseOpenAIAccountByQuota(context.Background(), account)
	require.False(t, paused)
}

func TestHandleOpenAIAccountUpstreamError_UsageLimitOutsideCodexImagesStillLimitsAccount(t *testing.T) {
	repo := &imageQuotaAccountRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{ID: 33, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, codexImageUsageLimitHeaders(), []byte(codexImageUsageLimitBody), "gpt-6-luna")

	require.Empty(t, repo.modelRateLimitCalls)
	require.Equal(t, 1, repo.rateLimitedCalls)
}

func TestForwardImages_CodexImageQuota429FailsOverWithoutBlockingAccount(t *testing.T) {
	gin.SetMode(gin.TestMode)
	repo := &imageQuotaAccountRepoStub{}
	body := []byte(`{"model":"gpt-image-2.6-sunburst","prompt":"draw a cat"}`)

	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = req

	upstream := &httpUpstreamRecorder{
		resp: &http.Response{
			StatusCode: http.StatusTooManyRequests,
			Header:     codexImageUsageLimitHeaders(),
			Body:       io.NopCloser(strings.NewReader(codexImageUsageLimitBody)),
		},
	}
	svc := &OpenAIGatewayService{
		rateLimitService: &RateLimitService{accountRepo: repo},
		httpUpstream:     upstream,
	}
	parsed, err := svc.ParseOpenAIImagesRequest(c, body)
	require.NoError(t, err)
	account := &Account{
		ID:          32,
		Name:        "openai-oauth",
		Platform:    PlatformOpenAI,
		Type:        AccountTypeOAuth,
		Credentials: map[string]any{"access_token": "token-123"},
	}

	result, err := svc.ForwardImages(context.Background(), c, account, body, parsed, "")

	require.Nil(t, result)
	var failoverErr *UpstreamFailoverError
	require.ErrorAs(t, err, &failoverErr)
	require.Equal(t, http.StatusTooManyRequests, failoverErr.StatusCode)
	require.NotNil(t, upstream.lastReq)
	require.Contains(t, upstream.lastReq.URL.Path, "/backend-api/codex/images/")
	require.Zero(t, repo.rateLimitedCalls)
	_, wholeAccountBlocked := svc.openaiAccountRuntimeBlockUntil.Load(account.ID)
	require.False(t, wholeAccountBlocked)
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, openAIImageGenerationRateLimitKey, repo.modelRateLimitCalls[0].scope)
}

type imageScopeClearRepoStub struct {
	rateLimitClearRepoStub
	restoredScopes []string
}

func (r *imageScopeClearRepoStub) SetModelRateLimit(ctx context.Context, id int64, scope string, resetAt time.Time, reason ...string) error {
	r.restoredScopes = append(r.restoredScopes, scope)
	return nil
}

func accountWithModelLimits(id int64, limits map[string]time.Time) *Account {
	raw := make(map[string]any, len(limits))
	for scope, resetAt := range limits {
		raw[scope] = map[string]any{"rate_limit_reset_at": resetAt.Format(time.RFC3339)}
	}
	return &Account{ID: id, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Extra: map[string]any{"model_rate_limits": raw}}
}

func TestRecoverAfterTextModelTest_KeepsActiveImageLimit(t *testing.T) {
	later := time.Now().Add(6 * time.Hour)
	repo := &imageScopeClearRepoStub{}
	repo.getByIDAccount = accountWithModelLimits(32, map[string]time.Time{openAIImageGenerationRateLimitKey: later})
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)

	result, err := svc.RecoverAccountAfterSuccessfulModelTest(context.Background(), 32, "gpt-6-luna")

	require.NoError(t, err)
	require.False(t, result.ClearedRateLimit, "只有生图限流，没有别的需要清除")
	require.Zero(t, repo.clearRateLimitCalls)
	require.Zero(t, repo.clearModelRateLimitCalls)
	require.Empty(t, repo.restoredScopes)
}

func TestRecoverAfterTextModelTest_ClearsOtherScopesButNotImage(t *testing.T) {
	now := time.Now()
	repo := &imageScopeClearRepoStub{}
	account := accountWithModelLimits(32, map[string]time.Time{
		openAIImageGenerationRateLimitKey: now.Add(6 * time.Hour),
		"gpt-6-luna":                      now.Add(time.Minute),
	})
	account.RateLimitedAt = &now
	repo.getByIDAccount = account
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)

	result, err := svc.RecoverAccountAfterSuccessfulModelTest(context.Background(), 32, "gpt-6-luna")

	require.NoError(t, err)
	require.True(t, result.ClearedRateLimit)
	require.Equal(t, 1, repo.clearRateLimitCalls, "账号级限流被清除")
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Equal(t, []string{openAIImageGenerationRateLimitKey}, repo.restoredScopes, "只放回生图限流")
}

func TestRecoverAfterTextModelTest_ClearsExpiredImageLimit(t *testing.T) {
	repo := &imageScopeClearRepoStub{}
	repo.getByIDAccount = accountWithModelLimits(32, map[string]time.Time{openAIImageGenerationRateLimitKey: time.Now().Add(-time.Minute)})
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)

	result, err := svc.RecoverAccountAfterSuccessfulModelTest(context.Background(), 32, "gpt-6-luna")

	require.NoError(t, err)
	require.True(t, result.ClearedRateLimit)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Empty(t, repo.restoredScopes)
}

func TestRecoverAfterImageModelTest_ClearsImageLimit(t *testing.T) {
	repo := &imageScopeClearRepoStub{}
	repo.getByIDAccount = accountWithModelLimits(32, map[string]time.Time{openAIImageGenerationRateLimitKey: time.Now().Add(6 * time.Hour)})
	svc := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)

	result, err := svc.RecoverAccountAfterSuccessfulModelTest(context.Background(), 32, "gpt-image-2.6-sunburst")

	require.NoError(t, err)
	require.True(t, result.ClearedRateLimit)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Empty(t, repo.restoredScopes)
}
