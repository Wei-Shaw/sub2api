package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

var errOpenAIAccessTokenNotReplaced = errors.New("rejected OpenAI access token was not replaced")

// oauth401SameProxy reports whether both sides name the same proxy; nil and set differ.
func oauth401SameProxy(left, right *int64) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

// retryOpenAIOAuth401 replaces a rejected OpenAI OAuth access token and resends the
// request once. It returns resp untouched whenever a refresh cannot help, so the
// existing 401 handling stays in charge.
func (s *OpenAIGatewayService) retryOpenAIOAuth401(req *http.Request, proxyURL string, account *Account, resp *http.Response) (*http.Response, error) {
	if s.openAITokenProvider == nil || s.accountRepo == nil || account == nil || !account.IsOpenAIOAuth() {
		return resp, nil
	}
	scheme, rejected, found := strings.Cut(strings.TrimSpace(req.Header.Get("Authorization")), " ")
	rejected = strings.TrimSpace(rejected)
	if !found || !strings.EqualFold(scheme, "Bearer") || rejected == "" {
		return resp, nil
	}
	if req.Body != nil && req.Body != http.NoBody && req.GetBody == nil {
		return resp, nil
	}
	ctx := req.Context()
	body, _, _ := s.readOpenAIUpstreamErrorWithCompleteness(resp)
	// token_invalidated, token_revoked and detail Unauthorized are permanent in
	// ratelimit_service.go, account and workspace deactivation codes are handled by
	// handleOpenAIAccountUpstreamError, and a refresh keeps the grant's scopes, so these
	// bodies keep the existing handling.
	code := extractUpstreamErrorCode(body)
	if code == "token_invalidated" || code == "token_revoked" || isOpenAIMissingScopeError(body) ||
		gjson.GetBytes(body, "detail").String() == "Unauthorized" ||
		isOpenAIHTTPUpstreamAccessStateError(resp.StatusCode, "", body) {
		return resp, nil
	}

	// resolveCredentialAccount already requires the credential owner to be OpenAI OAuth;
	// a shadow account itself is never a PAT or agent identity, its parent can be.
	credAccount, err := resolveCredentialAccount(ctx, s.accountRepo, account)
	if err != nil || credAccount == nil ||
		credAccount.IsOpenAIPersonalAccessToken() || credAccount.IsOpenAIAgentIdentity() ||
		strings.TrimSpace(credAccount.GetOpenAIRefreshToken()) == "" {
		return resp, nil
	}
	var otherLastUsed *time.Time
	if account.ID != credAccount.ID {
		if own, readErr := s.accountRepo.GetByID(ctx, account.ID); readErr == nil && own != nil {
			otherLastUsed = own.LastUsedAt
		}
	}

	token, err := s.openAITokenProvider.replaceRejectedAccessToken(ctx, credAccount, account.ProxyID, rejected, otherLastUsed)
	if err != nil {
		// The shared attempt already classified, logged and reported the failure, or the
		// client went away, or the token was not replaced: the existing 401 handling stays
		// in charge.
		return resp, nil
	}

	resend := req.Clone(ctx)
	if req.GetBody != nil {
		replay, replayErr := req.GetBody()
		if replayErr != nil {
			slog.Warn("openai_oauth_401_resend_body_failed", "account_id", credAccount.ID, "error", logredact.RedactText(replayErr.Error()))
			return resp, nil
		}
		resend.Body = replay
	}
	resend.Header.Set("Authorization", "Bearer "+token)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	slog.Info("openai_oauth_401_token_replaced", "account_id", credAccount.ID)
	resent, err := s.roundTripOpenAIUpstream(resend, proxyURL, account)
	if resent != nil && resent.Request == nil {
		resent.Request = resend
	}
	return resent, err
}

// openAIBridgeReplacement is the token a WebSocket HTTP bridge session resends with after a
// 401, and the token its ingress keeps handing every turn.
type openAIBridgeReplacement struct{ given, used string }

func openAIBridgeReplacementKey(account *Account) string {
	return fmt.Sprintf("openai_ws_bridge_replaced_token:%d", account.ID)
}

// openAIBridgeSessionToken returns the replacement of token a turn of this session already
// found, so later turns do not meet the same 401 again.
func openAIBridgeSessionToken(c *gin.Context, account *Account, token string) string {
	if c != nil {
		if v, ok := c.Get(openAIBridgeReplacementKey(account)); ok {
			if r, ok := v.(openAIBridgeReplacement); ok && r.given == token {
				return r.used
			}
		}
	}
	return token
}

// rememberOpenAIBridgeToken keeps the token resp was resent with when it is not the one given.
func rememberOpenAIBridgeToken(c *gin.Context, account *Account, given string, resp *http.Response) {
	if c == nil || resp == nil || resp.Request == nil || !account.IsOpenAIOAuth() {
		return
	}
	if used, found := strings.CutPrefix(resp.Request.Header.Get("Authorization"), "Bearer "); found && used != "" && used != given {
		c.Set(openAIBridgeReplacementKey(account), openAIBridgeReplacement{given: given, used: used})
	}
}

// openAI401RefreshExecutor narrows OAuthRefreshAPI's decision to the rejected token.
// RefreshIfNeeded re-reads the account under its locks before NeedsRefresh runs.
type openAI401RefreshExecutor struct {
	OAuthRefreshExecutor
	rejected      string
	proxyID       *int64
	otherLastUsed *time.Time
	minted        bool // this provider minted the rejected token on an earlier 401
}

// NeedsRefresh reports whether the rejected token is still stored through the same proxy
// and can be stale.
func (e *openAI401RefreshExecutor) NeedsRefresh(account *Account, _ time.Duration) bool {
	if strings.TrimSpace(account.GetOpenAIAccessToken()) != e.rejected ||
		!oauth401SameProxy(account.ProxyID, e.proxyID) {
		return false
	}
	mintedAt := account.GetCredentialAsInt64("_token_version")
	if mintedAt == 0 {
		return true
	}
	minted := time.UnixMilli(mintedAt)
	lastSuccess := account.LastUsedAt
	if e.otherLastUsed != nil && (lastSuccess == nil || e.otherLastUsed.After(*lastSuccess)) {
		lastSuccess = e.otherLastUsed
	}
	if lastSuccess != nil && !lastSuccess.Before(minted) {
		return true
	}
	// No request has succeeded with this token. If this provider minted it on a 401, or the
	// account was cooled down after it was minted and that cooldown is still running, the token
	// itself was rejected: another refresh would only rotate the refresh_token again. A cooldown
	// that has ended only proves one attempt was made, so one more is allowed.
	until := account.TempUnschedulableUntil
	cooledDown := until != nil && until.After(minted) && until.After(time.Now())
	return !e.minted && !cooledDown
}

// replaceRejectedAccessToken returns a replacement for the rejected token. Concurrent
// requests that hold the same token for the same account and proxy share one attempt, and
// a caller that goes away stops waiting without cutting it.
func (p *OpenAITokenProvider) replaceRejectedAccessToken(ctx context.Context, account *Account, proxyID *int64, rejected string, otherLastUsed *time.Time) (string, error) {
	if p == nil || p.refreshAPI == nil || p.executor == nil || p.accountRepo == nil ||
		account == nil || !p.executor.CanRefresh(account) {
		return "", errOpenAIAccessTokenNotReplaced
	}
	proxyKey := "none"
	if proxyID != nil {
		proxyKey = fmt.Sprint(*proxyID)
	}
	attempt := p.refreshFlights.DoChan(fmt.Sprintf("%d|%s|%s", account.ID, proxyKey, rejected), func() (result any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("openai_oauth_401_refresh_panicked", "account_id", account.ID, "panic", fmt.Sprint(recovered))
				result, err = nil, fmt.Errorf("openai oauth 401 refresh panicked: %v", recovered)
			}
		}()
		// WithoutCancel: the refresh rotates the refresh_token at the provider, so it must
		// complete and be persisted even if the client goes away.
		return p.refreshRejectedAccessToken(withOAuthRefreshLockRequired(withOAuthRefreshRequestPath(context.WithoutCancel(ctx))), account, proxyID, rejected, otherLastUsed)
	})
	// Forwarding paths hand over a detached context that never ends, so the original client
	// context is watched as well.
	clientCtx := pkghttputil.UpstreamClientContext(ctx)
	select {
	case result := <-attempt:
		if result.Err != nil {
			return "", result.Err
		}
		token, _ := result.Val.(string)
		return token, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-clientCtx.Done():
		return "", clientCtx.Err()
	}
}

// storedReplacement returns the token another worker persisted for the account when it is
// usable here: the account is still active, it goes through the same proxy, and it is not
// the rejected token. The cached token may still be the rejected one, so it is dropped.
func (p *OpenAITokenProvider) storedReplacement(ctx context.Context, accountID int64, proxyID *int64, rejected string) string {
	stored, err := p.accountRepo.GetByID(ctx, accountID)
	if err != nil || stored == nil || !stored.IsActive() || !oauth401SameProxy(stored.ProxyID, proxyID) {
		return ""
	}
	if token := strings.TrimSpace(stored.GetOpenAIAccessToken()); token != "" && token != rejected {
		p.dropCachedToken(ctx, stored)
		return token
	}
	return ""
}

// dropCachedToken forgets the cached access token so the next request reads the stored one.
func (p *OpenAITokenProvider) dropCachedToken(ctx context.Context, account *Account) {
	if p.tokenCache == nil {
		return
	}
	if err := p.tokenCache.DeleteAccessToken(context.WithoutCancel(ctx), OpenAITokenCacheKey(account)); err != nil {
		slog.Warn("openai_oauth_401_cache_delete_failed", "account_id", account.ID, "error", err)
	}
}

type openAI401ErrorRepository interface {
	SetOpenAIOAuthRefreshErrorIfUnchanged(ctx context.Context, expected *Account, message string) (bool, error)
}

// refreshFailed classifies the shared attempt once. Only an upstream failure comes
// with the credential snapshot taken under the refresh lock.
func (p *OpenAITokenProvider) refreshFailed(ctx context.Context, accountID int64, result *OAuthRefreshResult, proxyID *int64, rejected string, err error) (string, error) {
	var token string
	var setErr error
	if result != nil && result.Account != nil && isNonRetryableRefreshError(err) && !isSharedProviderRefreshError(err) {
		message := nonRetryableRefreshErrorPrefix + logredact.RedactText(err.Error())
		token, setErr = p.recordRejectedGrant(ctx, result.Account, proxyID, rejected, message)
	}
	if token == "" || setErr != nil {
		fields := []any{"account_id", accountID, "error", logredact.RedactText(err.Error())}
		if setErr != nil {
			fields = append(fields, "set_error_failed", setErr)
		}
		slog.Warn("openai_oauth_401_refresh_failed", fields...)
	}
	if token != "" {
		return token, nil
	}
	return "", err
}

func (p *OpenAITokenProvider) recordRejectedGrant(ctx context.Context, attempted *Account, proxyID *int64, rejected, message string) (string, error) {
	repo, ok := p.accountRepo.(openAI401ErrorRepository)
	if !ok {
		return "", errors.New("OpenAI OAuth conditional error repository is not configured")
	}
	if !attempted.IsActive() || attempted.ErrorMessage != "" {
		return "", nil
	}
	p.dropCachedToken(ctx, attempted)
	disabled, setErr := repo.SetOpenAIOAuthRefreshErrorIfUnchanged(ctx, attempted, message)
	latest, readErr := p.accountRepo.GetByID(ctx, attempted.ID)
	if disabled && setErr == nil && (readErr != nil || latest == nil || (latest.Status == StatusError && latest.ErrorMessage == message)) {
		if p.runtimeBlocker != nil {
			p.runtimeBlocker.BlockAccountScheduling(attempted, time.Time{}, "token_refresh_non_retryable")
		}
	}
	if readErr != nil || latest == nil || latest.ID != attempted.ID {
		return "", errors.Join(setErr, readErr)
	}
	token := strings.TrimSpace(latest.GetOpenAIAccessToken())
	if token == "" || token == rejected {
		return "", setErr
	}
	p.dropCachedToken(ctx, latest)
	if !oauth401CanResend(attempted, latest, proxyID) || ((disabled || setErr != nil) && !latest.IsSchedulable()) {
		return "", setErr
	}
	return token, setErr
}

func oauth401CanResend(previous, current *Account, proxyID *int64) bool {
	return current != nil && current.ID == previous.ID && current.IsActive() &&
		(!previous.Schedulable || current.Schedulable) && oauth401SameProxy(current.ProxyID, proxyID) &&
		current.IsOpenAIOAuth() && !current.IsCredentialShadow() &&
		!current.IsOpenAIPersonalAccessToken() && !current.IsOpenAIAgentIdentity()
}

// refreshRejectedAccessToken refreshes the rejected token and returns the token to resend
// with, or takes the token the worker holding the refresh lock persists instead.
func (p *OpenAITokenProvider) refreshRejectedAccessToken(ctx context.Context, account *Account, proxyID *int64, rejected string, otherLastUsed *time.Time) (string, error) {
	executor := &openAI401RefreshExecutor{
		OAuthRefreshExecutor: p.executor,
		rejected:             rejected,
		proxyID:              proxyID,
		otherLastUsed:        otherLastUsed,
	}
	if minted, ok := p.mintedAccessTokens.Load(account.ID); ok && minted == rejected {
		executor.minted = true
	}
	result, err := p.refreshAPI.RefreshIfNeeded(ctx, account, executor, 0)
	if err != nil {
		return p.refreshFailed(ctx, account.ID, result, proxyID, rejected, err)
	}
	if result != nil && result.Account != nil {
		if token := strings.TrimSpace(result.Account.GetOpenAIAccessToken()); token != "" && token != rejected {
			if !result.Refreshed {
				p.dropCachedToken(ctx, account)
			}
			if !oauth401CanResend(account, result.Account, proxyID) {
				return "", errOpenAIAccessTokenNotReplaced
			}
			if result.Refreshed {
				p.mintedAccessTokens.Store(account.ID, token)
			}
			return token, nil
		}
	}
	if result == nil || !result.LockHeld {
		return "", errOpenAIAccessTokenNotReplaced
	}
	// Another worker holds the refresh lock: read the token it persists at most
	// openAILockMaxAttempts times, backing off from openAILockInitialWait to
	// openAILockMaxWait like waitForTokenAfterLockRace, instead of refreshing here.
	wait := openAILockInitialWait
	for i := 0; i < openAILockMaxAttempts; i++ {
		if token := p.storedReplacement(ctx, account.ID, proxyID, rejected); token != "" {
			return token, nil
		}
		if i < openAILockMaxAttempts-1 {
			time.Sleep(jitterLockWait(wait))
			wait = min(wait*2, openAILockMaxWait)
		}
	}
	return "", errOpenAIAccessTokenNotReplaced
}
