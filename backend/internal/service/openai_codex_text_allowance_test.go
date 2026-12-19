//go:build unit

package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// 一个 Plus 账号 5h 文字窗口用完时，/responses 请求收到的实际返回。原逻辑随后给整个账号
// 限流约 2.5 小时，这期间它一张图都没画，尽管生图窗口是空的。
const codexTextUsageLimitBody = `{"error":{"eligible_promo":null,"limit_window_minutes":300,"message":"The usage limit has been reached","plan_type":"plus","resets_in_seconds":9200,"type":"usage_limit_reached"}}`

func codexText5hLimitHeaders() http.Header {
	headers := make(http.Header)
	headers.Set("x-codex-plan-type", "plus")
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-window-minutes", "300")
	headers.Set("x-codex-primary-reset-after-seconds", "9200")
	headers.Set("x-codex-secondary-used-percent", "53")
	headers.Set("x-codex-secondary-window-minutes", "10080")
	headers.Set("x-codex-secondary-reset-after-seconds", "400000")
	return headers
}

func imagesRequestContext(model string) context.Context {
	return WithOpenAIImagesRoutingModel(WithOpenAIImagesEndpoint(WithOpenAIImageGenerationIntent(context.Background())), model)
}

func textQuotaFullAccount() *Account {
	return &Account{ID: 46, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive, Schedulable: true, Extra: map[string]any{
		"auto_pause_5h_threshold": 0.99,
		"codex_5h_used_percent":   100.0,
		"codex_5h_reset_at":       time.Now().Add(100 * time.Minute).Format(time.RFC3339),
		"codex_7d_used_percent":   53.0,
		"codex_7d_reset_at":       time.Now().Add(100 * time.Hour).Format(time.RFC3339),
		"codex_usage_updated_at":  time.Now().Format(time.RFC3339),
	}}
}

func TestShouldAutoPause_TextQuotaDoesNotPauseCodexImages(t *testing.T) {
	account := textQuotaFullAccount()

	paused, decision := shouldAutoPauseOpenAIAccountByQuota(context.Background(), account)
	require.True(t, paused, "文字请求照旧在 5h 阈值处暂停")
	require.Equal(t, "5h", decision.window)

	paused, _ = shouldAutoPauseOpenAIAccountByQuota(imagesRequestContext("gpt-image-2.6-sunburst"), account)
	require.False(t, paused, "codex/images 不消耗 5h 文字窗口")

	// 不走 codex/images 的图片模型经 /responses 由文字模型出图，会消耗文字窗口。
	paused, _ = shouldAutoPauseOpenAIAccountByQuota(imagesRequestContext("gpt-image-1"), account)
	require.True(t, paused)

	// 从文字端点（image_generation 工具）发起的图片模型请求同样不豁免。
	paused, _ = shouldAutoPauseOpenAIAccountByQuota(WithOpenAIImagesRoutingModel(context.Background(), "gpt-image-2.6-sunburst"), account)
	require.True(t, paused)
}

func TestShouldAutoPause_ImagesExemptionNeedsOAuth(t *testing.T) {
	account := textQuotaFullAccount()
	account.Type = AccountTypeAPIKey
	paused, _ := shouldAutoPauseOpenAIAccountByQuota(imagesRequestContext("gpt-image-2.6-sunburst"), account)
	require.True(t, paused)
}

func TestEligibility_TextQuotaFullAccountServesCodexImages(t *testing.T) {
	account := textQuotaFullAccount()
	reason := openAICompatibleAccountEligibilityFailureReasonBeforeProfit(context.Background(), account, PlatformOpenAI, "gpt-6-luna", false, "")
	require.Equal(t, "quota_auto_pause_5h", reason)
	reason = openAICompatibleAccountEligibilityFailureReasonBeforeProfit(imagesRequestContext("gpt-image-2.6-sunburst"), account, PlatformOpenAI, "gpt-image-2.6-sunburst", false, "")
	require.Empty(t, reason)
}

func TestCodexTextScope_OnlyTextRequestsCheckIt(t *testing.T) {
	account := accountWithModelLimits(46, map[string]time.Time{openAICodexTextRateLimitKey: time.Now().Add(time.Hour)})
	account.Schedulable = true

	require.False(t, account.IsSchedulableForModelWithContext(context.Background(), "gpt-6-luna"))
	require.False(t, account.IsSchedulableForModelWithContext(imagesRequestContext("gpt-image-1"), "gpt-image-1"))
	require.True(t, account.IsSchedulableForModelWithContext(imagesRequestContext("gpt-image-2.6-sunburst"), "gpt-image-2.6-sunburst"))

	// API Key 账号没有 Codex 窗口，不加这个范围。
	apiKey := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	require.NotContains(t, apiKey.modelRateLimitKeysForRequest(context.Background(), "gpt-6-luna"), openAICodexTextRateLimitKey)
}

func TestCodexImagesStillStopOnTheImageScope(t *testing.T) {
	account := accountWithModelLimits(32, map[string]time.Time{openAIImageGenerationRateLimitKey: time.Now().Add(time.Hour)})
	account.Schedulable = true
	require.False(t, account.IsSchedulableForModelWithContext(imagesRequestContext("gpt-image-2.6-sunburst"), "gpt-image-2.6-sunburst"))
	require.True(t, account.IsSchedulableForModelWithContext(context.Background(), "gpt-6-luna"))
}

func TestHandleOpenAIAccountUpstreamError_CodexTextQuota429OnlyLimitsText(t *testing.T) {
	repo := &imageQuotaAccountRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{ID: 46, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	before := time.Now()
	disabled := svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, codexText5hLimitHeaders(), []byte(codexTextUsageLimitBody), "gpt-6.2-sol")

	require.False(t, disabled)
	require.Zero(t, repo.rateLimitedCalls, "不能把整个账号限流")
	_, blocked := svc.openaiAccountRuntimeBlockUntil.Load(account.ID)
	require.False(t, blocked, "不能在内存里锁住整个账号")
	require.Len(t, repo.modelRateLimitCalls, 1)
	call := repo.modelRateLimitCalls[0]
	require.Equal(t, openAICodexTextRateLimitKey, call.scope)
	require.Equal(t, openAICodexTextRateLimitReason, call.reason)
	require.WithinDuration(t, before.Add(9200*time.Second), call.resetAt, 5*time.Second)
}

func TestHandleOpenAIAccountUpstreamError_BodyOnlyTextQuota429(t *testing.T) {
	repo := &imageQuotaAccountRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{ID: 46, Platform: PlatformOpenAI, Type: AccountTypeOAuth}

	svc.handleOpenAIAccountUpstreamError(context.Background(), account, http.StatusTooManyRequests, http.Header{}, []byte(codexTextUsageLimitBody), "gpt-6.2-sol")

	require.Zero(t, repo.rateLimitedCalls)
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, openAICodexTextRateLimitKey, repo.modelRateLimitCalls[0].scope)
}

func TestHandleOpenAIAccountUpstreamError_OtherOAuth429KeepsUpstreamHandling(t *testing.T) {
	repo := &imageQuotaAccountRepoStub{}
	svc := &OpenAIGatewayService{rateLimitService: &RateLimitService{accountRepo: repo}}
	account := &Account{ID: 46, Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	headers := make(http.Header)
	headers.Set("x-codex-primary-used-percent", "100")
	headers.Set("x-codex-primary-window-minutes", "300")
	headers.Set("x-codex-primary-reset-after-seconds", "600")
	headers.Set("x-codex-secondary-used-percent", "40")
	headers.Set("x-codex-secondary-window-minutes", "10080")

	// spark 影子账号保持原有处理。
	shadowParent := int64(9)
	shadow := &Account{ID: 47, Platform: PlatformOpenAI, Type: AccountTypeOAuth, ParentAccountID: &shadowParent}
	if shadow.IsShadow() {
		require.False(t, svc.rateLimitService.HandleOpenAICodexTextQuota429(context.Background(), shadow, headers, []byte(codexTextUsageLimitBody)))
	}

	// 不是额度用完的 429 照原逻辑处理。
	require.False(t, svc.rateLimitService.HandleOpenAICodexTextQuota429(context.Background(), account, http.Header{}, []byte(`{"error":{"type":"rate_limit_exceeded","message":"slow down"}}`)))
	// codex/images 之外收到的生图窗口 429 也照原逻辑处理。
	require.False(t, svc.rateLimitService.HandleOpenAICodexTextQuota429(context.Background(), account, codexImageUsageLimitHeaders(), []byte(codexImageUsageLimitBody)))
	// API Key 账号照原逻辑处理。
	apiKey := &Account{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey}
	require.False(t, svc.rateLimitService.HandleOpenAICodexTextQuota429(context.Background(), apiKey, codexText5hLimitHeaders(), []byte(codexTextUsageLimitBody)))
}

func TestAccountTest429_StaysOnItsAllowance(t *testing.T) {
	repo := &imageQuotaAccountRepoStub{}
	svc := &AccountTestService{accountRepo: repo}

	text := &Account{ID: 46, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive}
	svc.reconcileOpenAI429State(context.Background(), text, codexText5hLimitHeaders(), []byte(codexTextUsageLimitBody))
	require.Zero(t, repo.rateLimitedCalls)
	require.Nil(t, text.RateLimitResetAt)
	require.Len(t, repo.modelRateLimitCalls, 1)
	require.Equal(t, openAICodexTextRateLimitKey, repo.modelRateLimitCalls[0].scope)

	image := &Account{ID: 32, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive}
	svc.reconcileOpenAI429State(context.Background(), image, codexImageUsageLimitHeaders(), []byte(codexImageUsageLimitBody))
	require.Zero(t, repo.rateLimitedCalls)
	require.Len(t, repo.modelRateLimitCalls, 2)
	require.Equal(t, openAIImageGenerationRateLimitKey, repo.modelRateLimitCalls[1].scope)

	// 其他 429 照旧给整个账号限流。
	other := &Account{ID: 33, Platform: PlatformOpenAI, Type: AccountTypeOAuth, Status: StatusActive}
	headers := make(http.Header)
	headers.Set("retry-after", "30")
	svc.reconcileOpenAI429State(context.Background(), other, headers, []byte(`{"error":{"type":"rate_limit_exceeded","message":"slow down","resets_in_seconds":30}}`))
	require.Equal(t, 1, repo.rateLimitedCalls)
}

func TestRecoverAfterImageModelTest_KeepsActiveTextLimit(t *testing.T) {
	account := accountWithModelLimits(46, map[string]time.Time{openAICodexTextRateLimitKey: time.Now().Add(time.Hour)})
	repo := &imageScopeClearRepoStub{}
	repo.getByIDAccount = account
	svc := &RateLimitService{accountRepo: repo}

	_, err := svc.RecoverAccountAfterSuccessfulModelTest(context.Background(), 46, "gpt-image-2.6-sunburst")
	require.NoError(t, err)
	require.Zero(t, repo.clearModelRateLimitCalls, "没有别的需要清除，文字限流保持不动")
	require.Empty(t, repo.restoredScopes)
}

func TestRecoverAfterTextModelTest_ClearsTextLimit(t *testing.T) {
	account := accountWithModelLimits(46, map[string]time.Time{openAICodexTextRateLimitKey: time.Now().Add(time.Hour)})
	repo := &imageScopeClearRepoStub{}
	repo.getByIDAccount = account
	svc := &RateLimitService{accountRepo: repo}

	_, err := svc.RecoverAccountAfterSuccessfulModelTest(context.Background(), 46, "gpt-6-luna")
	require.NoError(t, err)
	require.Equal(t, 1, repo.clearModelRateLimitCalls)
	require.Empty(t, repo.restoredScopes)
}
