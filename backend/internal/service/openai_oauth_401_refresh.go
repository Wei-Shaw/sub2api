package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pkghttputil "github.com/Wei-Shaw/sub2api/internal/pkg/httputil"
	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

var errOpenAIReplayUnavailable = errors.New("OpenAI OAuth replay no longer available")
var errOpenAIAccessTokenNotReplaced = errors.New("rejected OpenAI access token was not replaced")

// oauth401SameProxy reports whether both sides name the same proxy; nil and set differ.
func oauth401SameProxy(left, right *int64) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}

func oauth401Bearer(req *http.Request) string {
	scheme, token, found := strings.Cut(strings.TrimSpace(req.Header.Get("Authorization")), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

// retryOpenAIOAuth401 replays once or leaves the upstream rejection to the caller.
func (s *OpenAIGatewayService) retryOpenAIOAuth401(req *http.Request, proxyURL string, account *Account, resp *http.Response, identity oauth401Identity, replay *openAI401Replay) (*http.Response, error) {
	paused := time.Now()
	if replay.guard != nil && replay.guard.stopHeaderWait() {
		return resp, nil
	}
	p := s.openAITokenProvider
	if p == nil || p.refreshAPI == nil || p.executor == nil || p.accountRepo == nil || s.accountRepo == nil || !oauth401CanRefresh(account) || !p.executor.CanRefresh(account) {
		return resp, nil
	}
	rejected := oauth401Bearer(req)
	if rejected == "" || (req.Body != nil && req.Body != http.NoBody && req.GetBody == nil) {
		return resp, nil
	}
	ctx := req.Context()
	body, message, _ := s.readOpenAIUpstreamErrorWithCompleteness(resp)
	if !s.shouldFailoverOpenAIUpstreamResponse(account, resp.StatusCode, message, body) || isOpenAIRequestScopedCapacityShed(message, body) {
		return resp, nil
	}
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

	flight := s.joinOAuth401Refresh(ctx, account, rejected, resp.Header.Clone(), body)
	defer flight.waiters.Done()
	select {
	case <-flight.done:
	case <-ctx.Done():
	case <-pkghttputil.UpstreamClientContext(ctx).Done():
	}
	if canceled := errors.Join(ctx.Err(), pkghttputil.UpstreamClientContext(ctx).Err()); canceled != nil {
		_ = resp.Body.Close()
		return nil, canceled
	}
	flight.claimed.Store(true)
	replacement, err := flight.account, flight.err
	expected := identity
	if flight.issued != nil {
		expected.email = flight.issued.GetCredential("email")
		expected.organization = flight.issued.GetCredential("organization_id")
	}
	unknown := flight.issued == nil && (strings.TrimSpace(identity.user) == "" || strings.TrimSpace(identity.workspace) == "")
	if errors.Is(err, errOAuthRefreshAccountRereadFailed) || errors.Is(err, errOAuthRefreshAccountStateChanged) ||
		(err == nil && (unknown || !oauth401CanResend(req, expected, replacement))) {
		_ = resp.Body.Close()
		*replay = openAI401Replay{}
		return nil, errOpenAIReplayUnavailable
	}
	if err != nil {
		return resp, nil
	}

	token := strings.TrimSpace(replacement.GetOpenAIAccessToken())
	resend := req.Clone(ctx)
	if req.GetBody != nil {
		replay, replayErr := req.GetBody()
		if replayErr != nil {
			slog.Warn("openai_oauth_401_resend_body_failed", "account_id", account.ID, "error", logredact.RedactText(replayErr.Error()))
			return resp, nil
		}
		resend.Body = replay
	}
	resend.Header.Set("Authorization", "Bearer "+token)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	slog.Info("openai_oauth_401_token_replaced", "account_id", account.ID)
	if replay.used == "" {
		replay.given = rejected
		replay.identity = identity
	}
	replay.used, replay.expected = token, expected
	replay.resumeHeaderWait(paused)
	resent, err := s.doOpenAIUpstream(resend, proxyURL, account)
	if resent != nil && resent.Request == nil {
		resent.Request = resend
	}
	return resent, err
}

type oauth401Identity struct {
	accountID                  int64
	proxyID                    int64
	hasProxy                   bool
	workspace, user, namespace string
	email, organization        string
	fedRAMP                    bool
}

func oauth401RequestIdentity(account *Account) oauth401Identity {
	if account == nil || !account.IsOpenAIOAuth() || account.IsShadow() || account.IsOpenAIPersonalAccessToken() || account.IsOpenAIAgentIdentity() {
		return oauth401Identity{}
	}
	identity := oauth401Identity{
		accountID: account.ID,
		email:     account.GetCredential("email"), organization: account.GetCredential("organization_id"),
		workspace: account.GetChatGPTAccountID(), user: account.GetCredential("chatgpt_user_id"),
		namespace: codexAccountIdentityNamespace(account), fedRAMP: account.IsChatGPTAccountFedRAMP(),
	}
	if account.ProxyID != nil {
		identity.proxyID, identity.hasProxy = *account.ProxyID, true
	}
	return identity
}

type openAI401Replay struct {
	given, used        string
	guard              *openAIFirstOutputHeaderGuard
	deadline           time.Time
	refreshWait        time.Duration
	identity, expected oauth401Identity
}

func (r *openAI401Replay) resumeHeaderWait(paused time.Time) {
	if g := r.guard; g != nil && g.stopped {
		elapsed := time.Since(paused)
		r.refreshWait += elapsed
		r.deadline = r.deadline.Add(elapsed)
		g.stopped = false
		g.timer.Reset(time.Until(r.deadline))
	}
}

func openAIBridgeReplacementKey(account *Account) string {
	return fmt.Sprintf("openai_ws_bridge_replaced_token:%d", account.ID)
}

func openAIBridgeReplay(c *gin.Context, account *Account, token string) openAI401Replay {
	if c != nil {
		v, _ := c.Get(openAIBridgeReplacementKey(account))
		if r, ok := v.(openAI401Replay); ok && r.given == strings.TrimSpace(token) {
			return r
		}
	}
	return openAI401Replay{}
}

// openAI401RefreshExecutor narrows OAuthRefreshAPI's decision to the rejected token.
// RefreshIfNeeded re-reads the account under its locks before NeedsRefresh runs.
type openAI401RefreshExecutor struct {
	OAuthRefreshExecutor
	rejected string
	proxyID  *int64
	minted   bool // this provider minted the rejected token on an earlier 401
}

func (e *openAI401RefreshExecutor) Refresh(ctx context.Context, account *Account) (map[string]any, error) {
	credentials, err := e.OAuthRefreshExecutor.Refresh(ctx, account)
	if err != nil {
		return nil, err
	}
	token, _ := credentials["access_token"].(string)
	if strings.TrimSpace(token) == "" {
		return nil, errOpenAIAccessTokenNotReplaced
	}
	return credentials, nil
}

func oauth401CanRefresh(a *Account) bool {
	return a != nil && a.IsOpenAIOAuth() && !a.IsCredentialShadow() &&
		!a.IsOpenAIPersonalAccessToken() && !a.IsOpenAIAgentIdentity() &&
		strings.TrimSpace(a.GetOpenAIRefreshToken()) != ""
}

// NeedsRefresh reports whether the rejected token is still stored through the same proxy
// and can be stale.
func (e *openAI401RefreshExecutor) NeedsRefresh(account *Account, _ time.Duration) bool {
	if !oauth401CanRefresh(account) || strings.TrimSpace(account.GetOpenAIAccessToken()) != e.rejected ||
		!oauth401SameProxy(account.ProxyID, e.proxyID) {
		return false
	}
	mintedAt := account.GetCredentialAsInt64("_token_version")
	if mintedAt == 0 {
		return true
	}
	minted := time.UnixMilli(mintedAt)
	lastSuccess := account.LastUsedAt
	if lastSuccess != nil && !lastSuccess.Before(minted) {
		return true
	}
	// Without a recorded success, avoid rotating again during cooldown or for our own 401 replacement.
	until := account.TempUnschedulableUntil
	cooledDown := until != nil && until.After(minted) && until.After(time.Now())
	return !e.minted && !cooledDown
}

type oauth401Flight struct {
	done    chan struct{}
	waiters sync.WaitGroup
	claimed atomic.Bool
	account *Account
	issued  *Account
	err     error
}

func (s *OpenAIGatewayService) joinOAuth401Refresh(ctx context.Context, account *Account, rejected string, headers http.Header, body []byte) *oauth401Flight {
	p := s.openAITokenProvider
	id := oauth401RequestIdentity(account)
	key := fmt.Sprintf("%d|%t|%d|%s", account.ID, id.hasProxy, id.proxyID, rejected)
	p.refreshMu.Lock()
	defer p.refreshMu.Unlock()
	if p.refreshFlights == nil {
		p.refreshFlights = make(map[string]*oauth401Flight)
	}
	if flight := p.refreshFlights[key]; flight != nil {
		flight.waiters.Add(1)
		return flight
	}
	flight := &oauth401Flight{done: make(chan struct{})}
	flight.waiters.Add(1)
	p.refreshFlights[key] = flight
	detached := withOAuthRefreshLockRequired(withOAuthRefreshRequestPath(context.WithoutCancel(ctx)))
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				flight.err = fmt.Errorf("openai oauth 401 refresh panicked: %v", recovered)
			}
			p.refreshMu.Lock()
			delete(p.refreshFlights, key)
			close(flight.done)
			p.refreshMu.Unlock()
			if flight.err != nil {
				flight.waiters.Wait()
				if flight.claimed.Load() {
					return
				}
				stateCtx, cancel := openAIAccountStateContext(detached)
				defer cancel()
				current, err := p.accountRepo.GetByID(stateCtx, account.ID)
				if err == nil && oauth401CanRefresh(current) && current.IsActive() && current.ID == account.ID &&
					strings.TrimSpace(current.GetOpenAIAccessToken()) == rejected {
					s.handleOpenAIAccountUpstreamError(stateCtx, current, http.StatusUnauthorized, headers, body)
				}
			}
		}()
		flight.account, flight.err = p.refreshRejectedAccessToken(detached, account, rejected, flight)
	}()
	return flight
}

func oauth401CanResend(req *http.Request, identity oauth401Identity, current *Account) bool {
	if current == nil || !current.IsSchedulable() || identity == (oauth401Identity{}) || identity != oauth401RequestIdentity(current) {
		return false
	}
	workspace, fedRAMP := req.Header.Get("chatgpt-account-id"), req.Header.Get("x-openai-fedramp")
	return (workspace == "" && fedRAMP == "") || (workspace == identity.workspace && (fedRAMP == "true") == identity.fedRAMP)
}

// refreshRejectedAccessToken refreshes the rejected token and returns the token to resend
// with, or takes the token the worker holding the refresh lock persists instead.
func (p *OpenAITokenProvider) refreshRejectedAccessToken(ctx context.Context, account *Account, rejected string, flight *oauth401Flight) (*Account, error) {
	executor := &openAI401RefreshExecutor{
		OAuthRefreshExecutor: p.executor,
		rejected:             rejected,
		proxyID:              account.ProxyID,
	}
	if minted, ok := p.mintedAccessTokens.Load(account.ID); ok && minted == rejected {
		executor.minted = true
	}
	result, err := p.refreshAPI.RefreshIfNeeded(ctx, account, executor, 0)
	if err != nil {
		return nil, err
	}
	if result != nil && result.Account != nil {
		if token := strings.TrimSpace(result.Account.GetOpenAIAccessToken()); token != "" && token != rejected {
			issued, _ := result.NewCredentials["access_token"].(string)
			if result.Refreshed && strings.TrimSpace(issued) == token {
				flight.issued = &Account{Credentials: result.NewCredentials}
				p.mintedAccessTokens.Store(account.ID, token)
			} else {
				p.evictAccessToken(ctx, account)
			}
			return result.Account, nil
		}
	}
	if result == nil || !result.LockHeld {
		return nil, errOpenAIAccessTokenNotReplaced
	}
	// Another worker holds the refresh lock: read the token it persists at most
	// openAILockMaxAttempts times, backing off from openAILockInitialWait to
	// openAILockMaxWait like waitForTokenAfterLockRace, instead of refreshing here.
	wait := openAILockInitialWait
	for i := 0; i < openAILockMaxAttempts; i++ {
		stored, readErr := p.accountRepo.GetByID(ctx, account.ID)
		if readErr == nil && stored != nil {
			if token := strings.TrimSpace(stored.GetOpenAIAccessToken()); token != "" && token != rejected {
				p.evictAccessToken(ctx, account)
				return stored, nil
			}
		}
		if i == openAILockMaxAttempts-1 && (readErr != nil || stored == nil) {
			return nil, errOAuthRefreshAccountRereadFailed
		}
		if i < openAILockMaxAttempts-1 {
			time.Sleep(jitterLockWait(wait))
			wait = min(wait*2, openAILockMaxWait)
		}
	}
	return nil, errOpenAIAccessTokenNotReplaced
}
