package routes

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/handler"
	"github.com/Wei-Shaw/sub2api/internal/pkg/tlsfingerprint"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const routeVideoFrameBase64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"

func routeTestMP4Bytes() []byte {
	box := func(typ string, parts ...[]byte) []byte {
		joined := bytes.Join(parts, nil)
		out := make([]byte, 8, 8+len(joined))
		out = append(out, joined...)
		binary.BigEndian.PutUint32(out[:4], uint32(len(out)))
		copy(out[4:8], typ)
		return out
	}
	ftyp := box("ftyp", []byte("isom\x00\x00\x02\x00isommp42"))
	hdlr := box("hdlr", make([]byte, 8), []byte("vide"), make([]byte, 13))
	moov := box("moov", box("trak", box("mdia", hdlr)))
	mdat := box("mdat", bytes.Repeat([]byte{0x7E}, 256))
	return bytes.Join([][]byte{ftyp, moov, mdat}, nil)
}

type videoRouteAPIKeyRepo struct {
	service.APIKeyRepository
	mu   sync.Mutex
	keys map[string]*service.APIKey
}

func (r *videoRouteAPIKeyRepo) GetByKeyForAuth(_ context.Context, key string) (*service.APIKey, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.keys[key]
	if !ok || item == nil {
		return nil, service.ErrAPIKeyNotFound
	}
	clone := *item
	if item.User != nil {
		userCopy := *item.User
		clone.User = &userCopy
	}
	if item.Group != nil {
		groupCopy := *item.Group
		clone.Group = &groupCopy
	}
	return &clone, nil
}

func (r *videoRouteAPIKeyRepo) UpdateLastUsed(context.Context, int64, time.Time) error {
	return nil
}

func (r *videoRouteAPIKeyRepo) setBalance(key string, balance float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if item, ok := r.keys[key]; ok && item != nil && item.User != nil {
		item.User.Balance = balance
	}
}

type videoRouteGroupRepo struct {
	service.GroupRepository
	groups map[int64]*service.Group
}

func (r *videoRouteGroupRepo) GetByID(_ context.Context, id int64) (*service.Group, error) {
	if g, ok := r.groups[id]; ok {
		return g, nil
	}
	return nil, service.ErrGroupNotFound
}

func (r *videoRouteGroupRepo) GetByIDLite(ctx context.Context, id int64) (*service.Group, error) {
	return r.GetByID(ctx, id)
}

type videoRouteRateRepo struct {
	service.UserGroupRateRepository
}

func (r *videoRouteRateRepo) GetByUserAndGroup(context.Context, int64, int64) (*float64, error) {
	return nil, nil
}

func (r *videoRouteRateRepo) GetRPMOverrideByUserAndGroup(context.Context, int64, int64) (*int, error) {
	return nil, nil
}

type videoRouteAccountRepo struct {
	service.AccountRepository
	mu                  sync.Mutex
	accounts            []service.Account
	listCandidatesCalls int
}

func (r *videoRouteAccountRepo) cloneAccounts(in []service.Account) []service.Account {
	out := make([]service.Account, 0, len(in))
	for _, acc := range in {
		cp := acc
		if acc.Credentials != nil {
			creds := make(map[string]any, len(acc.Credentials))
			for k, v := range acc.Credentials {
				creds[k] = v
			}
			cp.Credentials = creds
		}
		out = append(out, cp)
	}
	return out
}

func (r *videoRouteAccountRepo) schedulable() []service.Account {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []service.Account
	for _, acc := range r.accounts {
		if acc.IsSchedulable() {
			out = append(out, acc)
		}
	}
	return out
}

func (r *videoRouteAccountRepo) GetByID(_ context.Context, id int64) (*service.Account, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, acc := range r.accounts {
		if acc.ID == id {
			cp := acc
			return &cp, nil
		}
	}
	return nil, nil
}

func (r *videoRouteAccountRepo) GetByIDs(_ context.Context, ids []int64) ([]*service.Account, error) {
	out := make([]*service.Account, 0, len(ids))
	for _, id := range ids {
		if acc, _ := r.GetByID(context.Background(), id); acc != nil {
			out = append(out, acc)
		}
	}
	return out, nil
}

func (r *videoRouteAccountRepo) ListSchedulable(context.Context) ([]service.Account, error) {
	return r.cloneAccounts(r.schedulable()), nil
}

func (r *videoRouteAccountRepo) ListSchedulableByGroupID(_ context.Context, groupID int64) ([]service.Account, error) {
	var out []service.Account
	for _, acc := range r.schedulable() {
		for _, gid := range acc.GroupIDs {
			if gid == groupID {
				out = append(out, acc)
				break
			}
		}
	}
	return r.cloneAccounts(out), nil
}

func (r *videoRouteAccountRepo) ListSchedulableByPlatform(_ context.Context, platform string) ([]service.Account, error) {
	var out []service.Account
	for _, acc := range r.schedulable() {
		if acc.Platform == platform {
			out = append(out, acc)
		}
	}
	return r.cloneAccounts(out), nil
}

func (r *videoRouteAccountRepo) ListSchedulableByGroupIDAndPlatform(_ context.Context, groupID int64, platform string) ([]service.Account, error) {
	var out []service.Account
	for _, acc := range r.schedulable() {
		if acc.Platform != platform {
			continue
		}
		for _, gid := range acc.GroupIDs {
			if gid == groupID {
				out = append(out, acc)
				break
			}
		}
	}
	return r.cloneAccounts(out), nil
}

func (r *videoRouteAccountRepo) ListSchedulableUngroupedByPlatform(ctx context.Context, platform string) ([]service.Account, error) {
	return r.ListSchedulableByPlatform(ctx, platform)
}

func (r *videoRouteAccountRepo) ListSchedulableByPlatforms(_ context.Context, platforms []string) ([]service.Account, error) {
	var out []service.Account
	for _, acc := range r.schedulable() {
		for _, p := range platforms {
			if acc.Platform == p {
				out = append(out, acc)
				break
			}
		}
	}
	return r.cloneAccounts(out), nil
}

func (r *videoRouteAccountRepo) ListSchedulableByGroupIDAndPlatforms(_ context.Context, groupID int64, platforms []string) ([]service.Account, error) {
	var out []service.Account
	for _, acc := range r.schedulable() {
		matched := false
		for _, p := range platforms {
			if acc.Platform == p {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		for _, gid := range acc.GroupIDs {
			if gid == groupID {
				out = append(out, acc)
				break
			}
		}
	}
	return r.cloneAccounts(out), nil
}

func (r *videoRouteAccountRepo) ListSchedulableUngroupedByPlatforms(ctx context.Context, platforms []string) ([]service.Account, error) {
	return r.ListSchedulableByPlatforms(ctx, platforms)
}

func (r *videoRouteAccountRepo) ListModelAvailabilityCandidates(_ context.Context, groupID *int64, platforms []string, includeGrouped bool) ([]service.Account, error) {
	r.mu.Lock()
	r.listCandidatesCalls++
	snapshot := r.cloneAccounts(r.accounts)
	r.mu.Unlock()
	var out []service.Account
	for _, acc := range snapshot {
		if acc.Status != service.StatusActive || !acc.Schedulable {
			continue
		}
		if len(platforms) > 0 {
			matched := false
			for _, p := range platforms {
				if acc.Platform == p {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if groupID == nil && !includeGrouped && len(acc.GroupIDs) > 0 {
			continue
		}
		if groupID != nil {
			inGroup := false
			for _, gid := range acc.GroupIDs {
				if gid == *groupID {
					inGroup = true
					break
				}
			}
			if !inGroup {
				continue
			}
		}
		out = append(out, acc)
	}
	return r.cloneAccounts(out), nil
}

func (r *videoRouteAccountRepo) SetError(context.Context, int64, string) error { return nil }
func (r *videoRouteAccountRepo) SetRateLimited(context.Context, int64, time.Time) error {
	return nil
}
func (r *videoRouteAccountRepo) SetOverloaded(context.Context, int64, time.Time) error {
	return nil
}
func (r *videoRouteAccountRepo) SetTempUnschedulable(context.Context, int64, time.Time, string) error {
	return nil
}

type videoRouteConcurrencyCache struct {
	service.ConcurrencyCache
	mu         sync.Mutex
	userSlots  map[int64]map[string]struct{}
	onUserWait func(userID int64)
}

func (c *videoRouteConcurrencyCache) AcquireUserSlot(_ context.Context, userID int64, maxConcurrency int, requestID string) (bool, error) {
	if maxConcurrency <= 0 {
		return true, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.userSlots == nil {
		c.userSlots = make(map[int64]map[string]struct{})
	}
	slots := c.userSlots[userID]
	if len(slots) >= maxConcurrency {
		return false, nil
	}
	if slots == nil {
		slots = make(map[string]struct{})
		c.userSlots[userID] = slots
	}
	slots[requestID] = struct{}{}
	return true, nil
}
func (c *videoRouteConcurrencyCache) ReleaseUserSlot(_ context.Context, userID int64, requestID string) error {
	c.mu.Lock()
	if slots := c.userSlots[userID]; slots != nil {
		delete(slots, requestID)
	}
	c.mu.Unlock()
	return nil
}
func (c *videoRouteConcurrencyCache) IncrementWaitCount(_ context.Context, userID int64, _ int) (bool, error) {
	c.mu.Lock()
	fn := c.onUserWait
	c.mu.Unlock()
	if fn != nil {
		fn(userID)
	}
	return true, nil
}
func (c *videoRouteConcurrencyCache) DecrementWaitCount(context.Context, int64) error {
	return nil
}
func (c *videoRouteConcurrencyCache) AcquireAccountSlot(context.Context, int64, int, string) (bool, error) {
	return true, nil
}
func (c *videoRouteConcurrencyCache) ReleaseAccountSlot(context.Context, int64, string) error {
	return nil
}
func (c *videoRouteConcurrencyCache) GetAccountConcurrency(context.Context, int64) (int, error) {
	return 0, nil
}
func (c *videoRouteConcurrencyCache) GetAccountConcurrencyBatch(_ context.Context, ids []int64) (map[int64]int, error) {
	out := make(map[int64]int, len(ids))
	for _, id := range ids {
		out[id] = 0
	}
	return out, nil
}
func (c *videoRouteConcurrencyCache) IncrementAccountWaitCount(context.Context, int64, int) (bool, error) {
	return true, nil
}
func (c *videoRouteConcurrencyCache) DecrementAccountWaitCount(context.Context, int64) error {
	return nil
}
func (c *videoRouteConcurrencyCache) GetAccountWaitingCount(context.Context, int64) (int, error) {
	return 0, nil
}

type videoRouteBillingCache struct {
	service.BillingCache
	mu           sync.Mutex
	balance      float64
	hasBalance   bool
	inflight     map[int64]map[string]float64
	lastReserved float64
}

func (c *videoRouteBillingCache) GetUserBalance(context.Context, int64) (float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hasBalance {
		return c.balance, nil
	}
	return 50.0, nil
}

func (c *videoRouteBillingCache) ReserveInflightBalance(_ context.Context, userID int64, requestID string, amount, balance float64, _ time.Duration) (bool, float64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.inflight == nil {
		c.inflight = make(map[int64]map[string]float64)
	}
	userMap := c.inflight[userID]
	var sum float64
	for _, v := range userMap {
		sum += v
	}
	if sum > 0 && balance-sum < amount {
		return false, sum, nil
	}
	if userMap == nil {
		userMap = make(map[string]float64)
		c.inflight[userID] = userMap
	}
	userMap[requestID] = amount
	c.lastReserved = amount
	return true, sum, nil
}

func (c *videoRouteBillingCache) ReleaseInflightBalance(_ context.Context, userID int64, requestID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if userMap := c.inflight[userID]; userMap != nil {
		delete(userMap, requestID)
	}
	return nil
}
func (c *videoRouteBillingCache) InvalidateUserBalance(context.Context, int64) error {
	return nil
}
func (c *videoRouteBillingCache) GetUserPlatformQuotaCache(context.Context, int64, string) (*service.UserPlatformQuotaCacheEntry, bool, error) {
	return nil, false, nil
}
func (c *videoRouteBillingCache) SetUserPlatformQuotaCache(context.Context, int64, string, *service.UserPlatformQuotaCacheEntry, time.Duration) error {
	return nil
}
func (c *videoRouteBillingCache) IncrUserPlatformQuotaUsageCache(context.Context, int64, string, float64, time.Duration, bool) error {
	return nil
}

type videoRouteQuotaRepo struct {
	service.UserPlatformQuotaRepository
}

func (r *videoRouteQuotaRepo) GetByUserPlatform(context.Context, int64, string) (*service.UserPlatformQuotaRecord, error) {
	return nil, nil
}

type videoRouteUserRepo struct {
	service.UserRepository
}

func (r *videoRouteUserRepo) DeductBalance(context.Context, int64, float64) error { return nil }

type videoRouteStickyCache struct {
	service.GatewayCache
}

func (c *videoRouteStickyCache) GetSessionAccountID(context.Context, int64, string) (int64, error) {
	return 0, service.ErrStickySessionNotFound
}
func (c *videoRouteStickyCache) SetSessionAccountID(context.Context, int64, string, int64, time.Duration) error {
	return nil
}
func (c *videoRouteStickyCache) RefreshSessionTTL(context.Context, int64, string, time.Duration) error {
	return nil
}
func (c *videoRouteStickyCache) DeleteSessionAccountID(context.Context, int64, string) error {
	return nil
}
func (c *videoRouteStickyCache) SetGrokVideoPendingBilling(context.Context, string, []byte, time.Duration) error {
	return nil
}
func (c *videoRouteStickyCache) GetGrokVideoPendingBilling(context.Context, string) ([]byte, error) {
	return nil, nil
}
func (c *videoRouteStickyCache) ClaimGrokVideoBilled(context.Context, string, time.Duration) (bool, error) {
	return true, nil
}
func (c *videoRouteStickyCache) ReleaseGrokVideoBilled(context.Context, string) error {
	return nil
}
func (c *videoRouteStickyCache) SetReasoningContent(context.Context, string, string, time.Duration) error {
	return nil
}
func (c *videoRouteStickyCache) GetReasoningContent(context.Context, string) (string, error) {
	return "", nil
}

type videoRouteCapturedCall struct {
	accountID int64
	method    string
	url       string
	body      []byte
}

type videoRouteUpstream struct {
	mu          sync.Mutex
	calls       []videoRouteCapturedCall
	codexTurns  map[int64]int
	customReply func(accountID int64, req *http.Request, body []byte) *http.Response
}

func (u *videoRouteUpstream) Do(req *http.Request, _ string, accountID int64, _ int) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	u.mu.Lock()
	if u.codexTurns == nil {
		u.codexTurns = make(map[int64]int)
	}
	u.calls = append(u.calls, videoRouteCapturedCall{
		accountID: accountID,
		method:    req.Method,
		url:       req.URL.String(),
		body:      body,
	})
	custom := u.customReply
	u.mu.Unlock()

	if custom != nil {
		if resp := custom(accountID, req, body); resp != nil {
			return resp, nil
		}
	}
	return u.defaultVideoOrResponsesReply(accountID, req, body), nil
}

func (u *videoRouteUpstream) DoWithTLS(req *http.Request, proxyURL string, accountID int64, accountConcurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return u.Do(req, proxyURL, accountID, accountConcurrency)
}

func (u *videoRouteUpstream) snapshot() []videoRouteCapturedCall {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := make([]videoRouteCapturedCall, len(u.calls))
	copy(out, u.calls)
	return out
}

func (u *videoRouteUpstream) defaultVideoOrResponsesReply(accountID int64, req *http.Request, body []byte) *http.Response {
	remoteFileID := fmt.Sprintf("file_remote_%d", accountID)
	switch {
	case req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files":
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(strings.NewReader(
				`{"status":"success","file_id":"` + remoteFileID + `","upload_url":"https://upload.blob.core.windows.net/videos/clip.mp4?sig=ok"}`,
			)),
		}
	case req.Method == http.MethodPut && req.URL.Host == "upload.blob.core.windows.net":
		return &http.Response{
			StatusCode: http.StatusCreated,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("")),
		}
	case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/uploaded"):
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"status":"success","download_url":"https://files.oaiusercontent.com/clip.mp4"}`)),
		}
	case req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp":
		if req.Method == http.MethodDelete {
			return &http.Response{
				StatusCode: http.StatusNoContent,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("")),
			}
		}
		switch gjson.GetBytes(body, "method").String() {
		case "initialize":
			return &http.Response{
				StatusCode: http.StatusOK,
				Header: http.Header{
					"Content-Type":   []string{"application/json"},
					"Mcp-Session-Id": []string{"sess-route"},
				},
				Body: io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-06-18"}}`)),
			}
		case "notifications/initialized":
			return &http.Response{
				StatusCode: http.StatusAccepted,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("")),
			}
		default:
			raw, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      1,
				"result": map[string]any{
					"isError": false,
					"content": []map[string]any{
						{"type": "text", "text": "Frame at 0.00s:"},
						{"type": "image", "mimeType": "image/png", "data": routeVideoFrameBase64},
					},
				},
			})
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(raw)),
			}
		}
	case req.Method == http.MethodPost && strings.Contains(req.URL.Path, "/codex/responses"):
		// Check whether this is a video_read turn (contains function tool named video_read and input_file or function_call_output).
		hasVideoTool := false
		for _, tool := range gjson.GetBytes(body, "tools").Array() {
			if tool.Get("name").String() == "video_read" {
				hasVideoTool = true
				break
			}
		}
		isHostedVideo := hasVideoTool && strings.Contains(string(body), "Verify frames.")
		if isHostedVideo {
			u.mu.Lock()
			u.codexTurns[accountID]++
			u.mu.Unlock()
			if !bytes.Contains(body, []byte("function_call_output")) {
				sse := "event: response.completed\n" +
					`data: {"type":"response.completed","response":{"id":"resp_1","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}],"usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}}` + "\n\n"
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader(sse)),
				}
			}
			sse := "event: response.completed\n" +
				`data: {"type":"response.completed","response":{"id":"resp_2","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Video verified on account ` + fmt.Sprintf("%d", accountID) + `"}]}],"usage":{"input_tokens":80,"output_tokens":15,"total_tokens":95}}}` + "\n\n"
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(sse)),
			}
		}
		// Ordinary non-video Codex Responses call.
		sse := "event: response.completed\n" +
			`data: {"type":"response.completed","response":{"id":"resp_plain","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"msg_plain","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"plain response"}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}` + "\n\n"
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader(sse)),
		}
	default:
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"id":"resp_api","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"msg_api","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"apikey response"}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`)),
		}
	}
}

type videoRouteHarness struct {
	router         *gin.Engine
	upstream       *videoRouteUpstream
	apiKeyRepo     *videoRouteAPIKeyRepo
	accountRepo    *videoRouteAccountRepo
	billingRaw     *videoRouteBillingCache
	concurrencyRaw *videoRouteConcurrencyCache
	openAIGateway  *service.OpenAIGatewayService
	cfg            *config.Config
}

type videoRouteOptions struct {
	moderationSvc *service.ContentModerationService
	channelSvc    *service.ChannelService
}

func newVideoRouteHarness(t *testing.T, bridgeEnabled bool, groupPlatform string, accounts []service.Account, opts ...videoRouteOptions) *videoRouteHarness {
	t.Helper()
	gin.SetMode(gin.TestMode)

	const groupID = int64(7100)
	group := &service.Group{
		ID:               groupID,
		Name:             "video-test-group",
		Platform:         groupPlatform,
		Status:           service.StatusActive,
		Hydrated:         true,
		SubscriptionType: service.SubscriptionTypeStandard,
		RateMultiplier:   1,
	}

	gid := group.ID
	aliceKey := &service.APIKey{
		ID:      801,
		UserID:  901,
		Key:     "sk-video-alice",
		Status:  service.StatusActive,
		GroupID: &gid,
		Group:   group,
		User:    &service.User{ID: 901, Role: service.RoleUser, Status: service.StatusActive, Balance: 50, Concurrency: 4},
	}
	bobKey := &service.APIKey{
		ID:      802,
		UserID:  902,
		Key:     "sk-video-bob",
		Status:  service.StatusActive,
		GroupID: &gid,
		Group:   group,
		User:    &service.User{ID: 902, Role: service.RoleUser, Status: service.StatusActive, Balance: 50, Concurrency: 4},
	}

	apiKeyRepo := &videoRouteAPIKeyRepo{
		keys: map[string]*service.APIKey{
			aliceKey.Key: aliceKey,
			bobKey.Key:   bobKey,
		},
	}
	groupRepo := &videoRouteGroupRepo{
		groups: map[int64]*service.Group{groupID: group},
	}
	rateRepo := &videoRouteRateRepo{}
	accountRepo := &videoRouteAccountRepo{accounts: accounts}
	upstream := &videoRouteUpstream{}

	cfg := &config.Config{RunMode: config.RunModeStandard}
	cfg.Default.RateMultiplier = 1
	cfg.Gateway.MaxBodySize = 40 * 1024 * 1024
	cfg.Gateway.TextMaxBodySize = 10 * 1024 * 1024
	cfg.Gateway.MaxAccountSwitches = 3
	cfg.Gateway.CodexVideoReadBridgeEnabled = bridgeEnabled
	cfg.Security.URLAllowlist.AllowInsecureHTTP = true

	apiKeyService := service.NewAPIKeyService(apiKeyRepo, nil, groupRepo, nil, rateRepo, nil, cfg)
	billingService := service.NewBillingService(cfg, nil)
	var opt videoRouteOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	pricingResolver := service.NewModelPricingResolver(opt.channelSvc, billingService)
	billingRaw := &videoRouteBillingCache{}
	billingCache := service.NewBillingCacheService(billingRaw, nil, nil, nil, nil, nil, cfg, &videoRouteQuotaRepo{})
	concurrencyRaw := &videoRouteConcurrencyCache{}
	concurrencyService := service.NewConcurrencyService(concurrencyRaw)
	deferred := &service.DeferredService{}
	compositeResolver := service.NewCompositeRouteResolver(nil)

	genericGateway := service.NewGatewayService(
		accountRepo, groupRepo, nil, nil, nil, nil, rateRepo, nil, cfg, nil,
		concurrencyService, billingService, nil, billingCache, nil,
		upstream, deferred, nil, nil, nil, nil, nil, nil, opt.channelSvc, pricingResolver,
		compositeResolver, nil, nil,
	)
	openAIGateway := service.NewOpenAIGatewayService(
		accountRepo, nil, nil, &videoRouteUserRepo{}, nil, rateRepo, &videoRouteStickyCache{},
		cfg, nil, concurrencyService, billingService, nil, billingCache, upstream, deferred,
		nil, nil, pricingResolver, opt.channelSvc, nil, nil, &videoRouteQuotaRepo{},
	)
	t.Cleanup(openAIGateway.CloseOpenAIWSPool)

	handlers := &handler.Handlers{
		Gateway: handler.NewGatewayHandler(
			genericGateway, openAIGateway, nil, nil, nil,
			concurrencyService, billingCache, nil, apiKeyService, nil, nil, opt.moderationSvc, nil,
			cfg, nil,
		),
		OpenAIGateway: handler.NewOpenAIGatewayHandler(
			openAIGateway, concurrencyService, billingCache, apiKeyService,
			nil, nil, opt.moderationSvc, nil, cfg,
		),
		AsyncImage: handler.NewAsyncImageHandler(nil, nil),
	}

	router := gin.New()
	router.Use(handler.OpsErrorLoggerMiddleware(nil))
	RegisterGatewayRoutes(
		router,
		handlers,
		servermiddleware.NewAPIKeyAuthMiddleware(apiKeyService, nil, cfg),
		apiKeyService,
		nil,
		nil,
		nil,
		compositeResolver,
		cfg,
	)

	return &videoRouteHarness{
		router:         router,
		upstream:       upstream,
		apiKeyRepo:     apiKeyRepo,
		accountRepo:    accountRepo,
		billingRaw:     billingRaw,
		concurrencyRaw: concurrencyRaw,
		openAIGateway:  openAIGateway,
		cfg:            cfg,
	}
}

func newOAuthVideoTestAccount(id int64, priority int, modelMapping map[string]any) service.Account {
	creds := map[string]any{
		"access_token":       fmt.Sprintf("oauth-tok-%d", id),
		"chatgpt_account_id": fmt.Sprintf("acct_%d", id),
	}
	if modelMapping != nil {
		creds["model_mapping"] = modelMapping
	}
	return service.Account{
		ID:          id,
		Name:        fmt.Sprintf("oauth-%d", id),
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeOAuth,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 4,
		Priority:    priority,
		Credentials: creds,
		GroupIDs:    []int64{7100},
		AccountGroups: []service.AccountGroup{
			{AccountID: id, GroupID: 7100, Priority: priority},
		},
	}
}

func buildMultipartMP4Request(t *testing.T, path, bearerKey string, data []byte) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	require.NoError(t, writer.WriteField("purpose", "user_data"))
	part, err := writer.CreateFormFile("file", "demo.mp4")
	require.NoError(t, err)
	_, err = part.Write(data)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	req := httptest.NewRequest(http.MethodPost, path, &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if bearerKey != "" {
		req.Header.Set("Authorization", "Bearer "+bearerKey)
	}
	return req
}

func TestGatewayVideoReadDisabledByDefaultAndNoRegression(t *testing.T) {
	accounts := []service.Account{newOAuthVideoTestAccount(101, 1, nil)}
	h := newVideoRouteHarness(t, false, service.PlatformOpenAI, accounts)

	// Unauthenticated POST /v1/files returns 401.
	wUnauth := httptest.NewRecorder()
	h.router.ServeHTTP(wUnauth, buildMultipartMP4Request(t, "/v1/files", "", routeTestMP4Bytes()))
	require.Equal(t, http.StatusUnauthorized, wUnauth.Code)
	require.Equal(t, "API_KEY_REQUIRED", gjson.GetBytes(wUnauth.Body.Bytes(), "code").String())

	// Authenticated POST /v1/files returns 404 when disabled.
	wUpload := httptest.NewRecorder()
	h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
	require.Equal(t, http.StatusNotFound, wUpload.Code)

	// Authenticated DELETE /v1/files/:file_id returns 404 when disabled.
	wDel := httptest.NewRecorder()
	delReq := httptest.NewRequest(http.MethodDelete, "/v1/files/file-00112233445566778899aabb", nil)
	delReq.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wDel, delReq)
	require.Equal(t, http.StatusNotFound, wDel.Code)

	// Ordinary non-video /v1/responses traffic (even mentioning video_read in text) continues to work unaffected.
	wResp := httptest.NewRecorder()
	respReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model": "gpt-5.4",
		"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello video_read and input_video_reference in plain text"}]}]
	}`))
	respReq.Header.Set("Content-Type", "application/json")
	respReq.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wResp, respReq)
	require.Equal(t, http.StatusOK, wResp.Code, "%s", wResp.Body.String())
	require.Equal(t, "plain response", gjson.GetBytes(wResp.Body.Bytes(), "output.0.content.0.text").String())
}

func TestGatewayVideoReadEndToEndLifecycleOwnershipAndMixedPool(t *testing.T) {
	// Account 100 has higher priority (1) than OAuth account 101 (priority 2),
	// verifying that video_read skips AccountTypeAPIKey and selects OAuth.
	apiKeyAccount := service.Account{
		ID:          100,
		Name:        "apikey-primary",
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 4,
		Priority:    1,
		Credentials: map[string]any{"api_key": "sk-upstream"},
		GroupIDs:    []int64{7100},
		AccountGroups: []service.AccountGroup{
			{AccountID: 100, GroupID: 7100, Priority: 1},
		},
	}
	oauthAccount := newOAuthVideoTestAccount(101, 2, nil)
	h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{apiKeyAccount, oauthAccount})

	// 1. Alice uploads an MP4 via POST /v1/files.
	wUpload := httptest.NewRecorder()
	h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
	require.Equal(t, http.StatusOK, wUpload.Code)
	fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()
	require.True(t, strings.HasPrefix(fileID, "file-"))
	require.Equal(t, "user_data", gjson.GetBytes(wUpload.Body.Bytes(), "purpose").String())

	videoReqPayload := `{
		"model": "gpt-5.4",
		"instructions": "Inspect the uploaded video.",
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{
			"type": "message",
			"role": "user",
			"content": [
				{"type": "input_text", "text": "Verify frames."},
				{"type": "input_video_reference", "execution": "server", "file_id": "` + fileID + `"}
			]
		}]
	}`

	// 2. Bob cannot reference Alice's staged file on /v1/responses or DELETE it.
	wBobResp := httptest.NewRecorder()
	bobRespReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(videoReqPayload))
	bobRespReq.Header.Set("Content-Type", "application/json")
	bobRespReq.Header.Set("Authorization", "Bearer sk-video-bob")
	h.router.ServeHTTP(wBobResp, bobRespReq)
	require.Equal(t, http.StatusNotFound, wBobResp.Code)
	require.Empty(t, h.upstream.snapshot())

	wBobDel := httptest.NewRecorder()
	bobDelReq := httptest.NewRequest(http.MethodDelete, "/v1/files/"+fileID, nil)
	bobDelReq.Header.Set("Authorization", "Bearer sk-video-bob")
	h.router.ServeHTTP(wBobDel, bobDelReq)
	require.Equal(t, http.StatusNotFound, wBobDel.Code)

	// 3. Client-defined function tool named video_read is NOT hijacked by the hosted bridge.
	wClientFn := httptest.NewRecorder()
	clientFnReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model": "gpt-5.4",
		"tools": [{"type": "function", "name": "video_read", "parameters": {"type": "object"}}],
		"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hello"}]}]
	}`))
	clientFnReq.Header.Set("Content-Type", "application/json")
	clientFnReq.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wClientFn, clientFnReq)
	require.Equal(t, http.StatusOK, wClientFn.Code)
	// Selected higher-priority APIKey account 100 for ordinary request.
	require.Equal(t, int64(100), h.upstream.snapshot()[0].accountID)

	// 3b. Compaction subpath /v1/responses/compact rejects hosted video_read with 400 before touching upstream.
	callsBeforeCompact := len(h.upstream.snapshot())
	wCompact := httptest.NewRecorder()
	compactReq := httptest.NewRequest(http.MethodPost, "/v1/responses/compact", strings.NewReader(videoReqPayload))
	compactReq.Header.Set("Content-Type", "application/json")
	compactReq.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wCompact, compactReq)
	require.Equal(t, http.StatusBadRequest, wCompact.Code)
	require.Len(t, h.upstream.snapshot(), callsBeforeCompact)

	// 4. Alice runs hosted video_read: APIKey account 100 is skipped and OAuth account 101 executes all steps.
	wAliceResp := httptest.NewRecorder()
	aliceRespReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(videoReqPayload))
	aliceRespReq.Header.Set("Content-Type", "application/json")
	aliceRespReq.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wAliceResp, aliceRespReq)
	require.Equal(t, http.StatusOK, wAliceResp.Code)
	require.Equal(t, "application/json", wAliceResp.Header().Get("Content-Type"))
	require.Equal(t, "video_read_call", gjson.GetBytes(wAliceResp.Body.Bytes(), "output.0.type").String())
	require.Equal(t, "Video verified on account 101", gjson.GetBytes(wAliceResp.Body.Bytes(), "output.1.content.0.text").String())

	for _, call := range h.upstream.snapshot()[1:] {
		require.Equal(t, int64(101), call.accountID)
	}

	// 5. Even if Alice's balance drops to 0, DELETE /v1/files/:file_id succeeds so cleanup never strands quota.
	h.apiKeyRepo.setBalance("sk-video-alice", 0)
	wNoBalResp := httptest.NewRecorder()
	noBalReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(videoReqPayload))
	noBalReq.Header.Set("Content-Type", "application/json")
	noBalReq.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wNoBalResp, noBalReq)
	require.Equal(t, http.StatusForbidden, wNoBalResp.Code)

	wAliceDel := httptest.NewRecorder()
	aliceDelReq := httptest.NewRequest(http.MethodDelete, "/v1/files/"+fileID, nil)
	aliceDelReq.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wAliceDel, aliceDelReq)
	require.Equal(t, http.StatusOK, wAliceDel.Code)
	require.True(t, gjson.GetBytes(wAliceDel.Body.Bytes(), "deleted").Bool())

	// Restore balance and confirm deleted file now returns 404.
	h.apiKeyRepo.setBalance("sk-video-alice", 50)
	wAfterDel := httptest.NewRecorder()
	afterDelReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(videoReqPayload))
	afterDelReq.Header.Set("Content-Type", "application/json")
	afterDelReq.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wAfterDel, afterDelReq)
	require.Equal(t, http.StatusNotFound, wAfterDel.Code)
}

func TestGatewayVideoReadCompositePoolNarrowsToOpenAIOAuth(t *testing.T) {
	anthropicAccount := service.Account{
		ID:          201,
		Name:        "claude-member",
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 4,
		Priority:    1,
		Credentials: map[string]any{
			"api_key":  "sk-ant",
			"base_url": "https://anthropic-fake.test",
			"model_mapping": map[string]any{
				"shared-multimodal": "claude-sonnet-4-5",
			},
		},
		GroupIDs: []int64{7100},
		AccountGroups: []service.AccountGroup{
			{AccountID: 201, GroupID: 7100, Priority: 1},
		},
	}
	openAIOAuthAccount := newOAuthVideoTestAccount(202, 2, map[string]any{
		"shared-multimodal": "gpt-5.4",
	})

	h := newVideoRouteHarness(t, true, service.PlatformComposite, []service.Account{anthropicAccount, openAIOAuthAccount})

	wUpload := httptest.NewRecorder()
	h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/files", "sk-video-alice", routeTestMP4Bytes()))
	require.Equal(t, http.StatusOK, wUpload.Code)
	fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

	wResp := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model": "shared-multimodal",
		"instructions": "Inspect the uploaded video.",
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{
			"type": "message",
			"role": "user",
			"content": [
				{"type": "input_text", "text": "Verify frames."},
				{"type": "input_video_reference", "execution": "server", "file_id": "`+fileID+`"}
			]
		}]
	}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wResp, req)

	require.Equal(t, http.StatusOK, wResp.Code, "%s", wResp.Body.String())
	require.Equal(t, "shared-multimodal", gjson.GetBytes(wResp.Body.Bytes(), "model").String())
	require.Equal(t, "Video verified on account 202", gjson.GetBytes(wResp.Body.Bytes(), "output.1.content.0.text").String())
	for _, call := range h.upstream.snapshot() {
		require.Equal(t, int64(202), call.accountID)
	}

	// When the video_read bridge is disabled, composite pool routing does NOT
	// reject a non-OpenAI pool at composite admission for video_read narrowing.
	deepseekAccount := service.Account{
		ID:          211,
		Name:        "deepseek-member",
		Platform:    service.PlatformDeepseek,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 4,
		Priority:    1,
		Credentials: map[string]any{
			"api_key":  "sk-ds",
			"base_url": "https://deepseek-fake.test/v1",
			"model_mapping": map[string]any{
				"shared-non-openai": "deepseek-chat",
			},
		},
		GroupIDs: []int64{7100},
		AccountGroups: []service.AccountGroup{
			{AccountID: 211, GroupID: 7100, Priority: 1},
		},
	}
	openCodeAccount := service.Account{
		ID:          212,
		Name:        "opencode-member",
		Platform:    service.PlatformOpenCodeGo,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 4,
		Priority:    2,
		Credentials: map[string]any{
			"api_key":  "sk-oc",
			"base_url": "https://opencode-fake.test/v1",
			"model_mapping": map[string]any{
				"shared-non-openai": "glm-5",
			},
		},
		GroupIDs: []int64{7100},
		AccountGroups: []service.AccountGroup{
			{AccountID: 212, GroupID: 7100, Priority: 2},
		},
	}
	disabledComposite := newVideoRouteHarness(t, false, service.PlatformComposite, []service.Account{deepseekAccount, openCodeAccount})
	wDisabled := httptest.NewRecorder()
	disabledReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model": "shared-non-openai",
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}, {"type": "input_video_reference", "execution": "server", "file_id": "file-00112233445566778899aabb"}]}]
	}`))
	disabledReq.Header.Set("Content-Type", "application/json")
	disabledReq.Header.Set("Authorization", "Bearer sk-video-alice")
	disabledComposite.router.ServeHTTP(wDisabled, disabledReq)
	require.NotContains(t, wDisabled.Body.String(), "has no OpenAI account in this composite group to support video_read")
}

func TestGatewayVideoReadFailoverBoundaryPreVsPostUpload(t *testing.T) {
	t.Run("pre-upload 429 on file create fails over to second oauth account", func(t *testing.T) {
		acc1 := newOAuthVideoTestAccount(301, 1, nil)
		acc2 := newOAuthVideoTestAccount(302, 2, nil)
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{acc1, acc2})

		h.upstream.customReply = func(accountID int64, req *http.Request, _ []byte) *http.Response {
			if accountID == 301 && req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files" {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited before upload"}}`)),
				}
			}
			return nil
		}

		wUpload := httptest.NewRecorder()
		h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpload.Code)
		fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

		wResp := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
			"model": "gpt-5.4",
			"instructions": "Inspect the uploaded video.",
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Verify frames."}, {"type": "input_video_reference", "execution": "server", "file_id": "`+fileID+`"}]}]
		}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-video-alice")
		h.router.ServeHTTP(wResp, req)

		require.Equal(t, http.StatusOK, wResp.Code, "%s", wResp.Body.String())
		require.Equal(t, "Video verified on account 302", gjson.GetBytes(wResp.Body.Bytes(), "output.1.content.0.text").String())
		calls := h.upstream.snapshot()
		require.Greater(t, len(calls), 2)
		require.Equal(t, int64(301), calls[0].accountID)
		require.Equal(t, int64(302), calls[1].accountID)
	})

	for _, tc := range []struct {
		name           string
		failStage      string
		upstreamStatus int
		wantClientCode int
	}{
		{
			name:           "post-upload 429 on finalize stops without cross-account replay",
			failStage:      "finalize",
			upstreamStatus: http.StatusTooManyRequests,
			wantClientCode: http.StatusTooManyRequests,
		},
		{
			name:           "post-upload 401 on codex turn stops without cross-account replay",
			failStage:      "codex",
			upstreamStatus: http.StatusUnauthorized,
			wantClientCode: http.StatusBadGateway,
		},
		{
			name:           "post-upload 502 on mcp view stops without cross-account replay",
			failStage:      "mcp",
			upstreamStatus: http.StatusBadGateway,
			wantClientCode: http.StatusBadGateway,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			acc1 := newOAuthVideoTestAccount(401, 1, nil)
			acc2 := newOAuthVideoTestAccount(402, 2, nil)
			h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{acc1, acc2})

			h.upstream.customReply = func(_ int64, req *http.Request, body []byte) *http.Response {
				hit := (tc.failStage == "finalize" && strings.HasSuffix(req.URL.Path, "/uploaded")) ||
					(tc.failStage == "codex" && strings.Contains(req.URL.Path, "/codex/responses")) ||
					(tc.failStage == "mcp" && req.URL.Path == "/backend-api/ps/mcp" && gjson.GetBytes(body, "method").String() == "tools/call")
				if hit {
					return &http.Response{
						StatusCode: tc.upstreamStatus,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"post upload failure"}}`)),
					}
				}
				return nil
			}

			wUpload := httptest.NewRecorder()
			h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
			require.Equal(t, http.StatusOK, wUpload.Code)
			fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

			wResp := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
				"model": "gpt-5.4",
				"instructions": "Inspect the uploaded video.",
				"tools": [{"type": "video_read", "execution": "server"}],
				"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Verify frames."}, {"type": "input_video_reference", "execution": "server", "file_id": "`+fileID+`"}]}]
			}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer sk-video-alice")
			h.router.ServeHTTP(wResp, req)

			require.Equal(t, tc.wantClientCode, wResp.Code)
			for _, call := range h.upstream.snapshot() {
				require.Equal(t, int64(401), call.accountID, "must never replay uploaded media onto second account")
			}
		})
	}
}

type videoRouteSettingRepo struct {
	service.SettingRepository
	values map[string]string
}

func (r *videoRouteSettingRepo) GetValue(_ context.Context, key string) (string, error) {
	if v, ok := r.values[key]; ok {
		return v, nil
	}
	return "", service.ErrSettingNotFound
}

func (r *videoRouteSettingRepo) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		if v, ok := r.values[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}

type videoRouteModerationRepo struct {
	service.ContentModerationRepository
}

func (r *videoRouteModerationRepo) CreateLog(context.Context, *service.ContentModerationLog) error {
	return nil
}

func (r *videoRouteModerationRepo) CountFlaggedByUserSince(context.Context, int64, time.Time, bool) (int, error) {
	return 0, nil
}

func (r *videoRouteModerationRepo) CleanupExpiredLogs(context.Context, time.Time, time.Time) (*service.ContentModerationCleanupResult, error) {
	return &service.ContentModerationCleanupResult{}, nil
}

func (r *videoRouteModerationRepo) UpdateLogEmailSent(context.Context, int64, bool) error {
	return nil
}

func (r *videoRouteModerationRepo) ListModerationAccountsByIDs(context.Context, []int64) ([]service.ContentModerationExcludedAccount, error) {
	return nil, nil
}

type videoRouteChannelRepo struct {
	service.ChannelRepository
	channels  []service.Channel
	platforms map[int64]string
}

func (r *videoRouteChannelRepo) ListAll(context.Context) ([]service.Channel, error) {
	return r.channels, nil
}

func (r *videoRouteChannelRepo) GetGroupPlatforms(context.Context, []int64) (map[int64]string, error) {
	return r.platforms, nil
}

func TestGatewayVideoReadSparkSchedulingAndChannelAliasRestoration(t *testing.T) {
	// High-priority account 501 maps gpt-5.4 -> gpt-5.3-codex-spark (unsupported for video_read);
	// lower-priority account 502 maps gpt-5.4 -> gpt-5.4.
	accSpark := newOAuthVideoTestAccount(501, 1, map[string]any{"gpt-5.4": "gpt-5.3-codex-spark", "gpt-5.3-codex-spark": "gpt-5.3-codex-spark"})
	accVideo := newOAuthVideoTestAccount(502, 2, map[string]any{"gpt-5.4": "gpt-5.4"})

	chRepo := &videoRouteChannelRepo{
		channels: []service.Channel{{
			ID:       1,
			Name:     "video-ch",
			Status:   service.StatusActive,
			GroupIDs: []int64{7100},
			ModelMapping: map[string]map[string]string{
				service.PlatformOpenAI: {"video-public-alias": "gpt-5.4"},
			},
		}},
		platforms: map[int64]string{7100: service.PlatformOpenAI},
	}
	chSvc := service.NewChannelService(chRepo, nil, nil, nil, nil)
	h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{accSpark, accVideo}, videoRouteOptions{channelSvc: chSvc})

	wUpload := httptest.NewRecorder()
	h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
	require.Equal(t, http.StatusOK, wUpload.Code)
	fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

	// Request via public channel alias "video-public-alias": must skip Spark-mapped 501,
	// execute on 502, and restore "video-public-alias" in the client response body.
	wResp := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model": "video-public-alias",
		"instructions": "Inspect the uploaded video.",
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Verify frames."}, {"type": "input_video_reference", "execution": "server", "file_id": "`+fileID+`"}]}]
	}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wResp, req)

	require.Equal(t, http.StatusOK, wResp.Code, "%s", wResp.Body.String())
	require.Equal(t, "Video verified on account 502", gjson.GetBytes(wResp.Body.Bytes(), "output.1.content.0.text").String())
	require.Equal(t, "video-public-alias", gjson.GetBytes(wResp.Body.Bytes(), "model").String())
	for _, call := range h.upstream.snapshot() {
		require.Equal(t, int64(502), call.accountID, "Spark-mapped account 501 must be excluded before upload")
	}

	// Direct request for gpt-5.3-codex-spark (only supported by Spark account) must return 400.
	callsBeforeSpark := len(h.upstream.snapshot())
	wSpark := httptest.NewRecorder()
	sparkReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model": "gpt-5.3-codex-spark",
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Verify frames."}, {"type": "input_video_reference", "execution": "server", "file_id": "`+fileID+`"}]}]
	}`))
	sparkReq.Header.Set("Content-Type", "application/json")
	sparkReq.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wSpark, sparkReq)
	require.Equal(t, http.StatusBadRequest, wSpark.Code, "%s", wSpark.Body.String())
	require.Contains(t, wSpark.Body.String(), "does not support video_read")
	require.Len(t, h.upstream.snapshot(), callsBeforeSpark)
}

func TestGatewayVideoReadAccountOptInCompositeGuardAndStagedDeleteCleanup(t *testing.T) {
	// Global bridgeEnabled is FALSE; opt-in comes solely from OpenAI OAuth account Extra.
	accOAuth := newOAuthVideoTestAccount(601, 1, map[string]any{"gpt-5.4": "gpt-5.4"})
	accOAuth.Extra = map[string]any{"codex_video_read_bridge": true}
	accClaude := service.Account{
		ID:          602,
		Name:        "claude-acc",
		Platform:    service.PlatformAnthropic,
		Type:        service.AccountTypeAPIKey,
		Status:      service.StatusActive,
		Schedulable: true,
		Concurrency: 4,
		GroupIDs:    []int64{7100},
		Credentials: map[string]any{
			"api_key":       "sk-ant",
			"model_mapping": map[string]any{"claude-sonnet-4-5": "claude-sonnet-4-5"},
		},
	}

	h := newVideoRouteHarness(t, false, service.PlatformComposite, []service.Account{accOAuth, accClaude})

	// 1. Upload succeeds because account 601 opted in.
	wUpload := httptest.NewRecorder()
	h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
	require.Equal(t, http.StatusOK, wUpload.Code, "%s", wUpload.Body.String())
	fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

	// 2. Model routed to non-OpenAI platform in an account-opted-in composite group must be rejected locally with 400.
	wClaude := httptest.NewRecorder()
	claudeReq := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model": "claude-sonnet-4-5",
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}, {"type": "input_video_reference", "execution": "server", "file_id": "`+fileID+`"}]}]
	}`))
	claudeReq.Header.Set("Content-Type", "application/json")
	claudeReq.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wClaude, claudeReq)
	require.Equal(t, http.StatusBadRequest, wClaude.Code, "%s", wClaude.Body.String())
	require.Contains(t, wClaude.Body.String(), "video_read requires an OpenAI OAuth")
	require.Empty(t, h.upstream.snapshot())

	// 3. Even if account opt-in is later removed (feature gate now false), owner can still DELETE already-staged file
	// via O(1) in-memory HasFile check without querying the database.
	h.accountRepo.mu.Lock()
	h.accountRepo.accounts[0].Extra = nil
	callsBeforeStagedDelete := h.accountRepo.listCandidatesCalls
	h.accountRepo.mu.Unlock()
	h.openAIGateway.InvalidateVideoOptInCache()

	wDel := httptest.NewRecorder()
	reqDel := httptest.NewRequest(http.MethodDelete, "/v1/files/"+fileID, nil)
	reqDel.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wDel, reqDel)
	require.Equal(t, http.StatusOK, wDel.Code, "%s", wDel.Body.String())
	require.True(t, gjson.GetBytes(wDel.Body.Bytes(), "deleted").Bool())

	h.accountRepo.mu.Lock()
	callsAfterStagedDelete := h.accountRepo.listCandidatesCalls
	h.accountRepo.mu.Unlock()
	require.Equal(t, callsBeforeStagedDelete, callsAfterStagedDelete, "HasFile must short-circuit before DB opt-in lookup")

	wUnknownDel := httptest.NewRecorder()
	reqUnknown := httptest.NewRequest(http.MethodDelete, "/v1/files/file-001122334455667788990000", nil)
	reqUnknown.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wUnknownDel, reqUnknown)
	require.Equal(t, http.StatusNotFound, wUnknownDel.Code)
	require.Contains(t, wUnknownDel.Body.String(), "Files API is not enabled")
}

func TestGatewayVideoReadModerationBlocksExtractedFramesBeforeSecondTurn(t *testing.T) {
	var modImagesSeen int
	var mu sync.Mutex
	moderationServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte("data:image/")) {
			mu.Lock()
			modImagesSeen++
			mu.Unlock()
			_, _ = w.Write([]byte(`{"results":[{"category_scores":{"sexual":0.95}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"category_scores":{"sexual":0.0}}]}`))
	}))
	defer moderationServer.Close()

	modCfg := &service.ContentModerationConfig{
		Enabled:      true,
		Mode:         service.ContentModerationModePreBlock,
		BaseURL:      moderationServer.URL,
		Model:        "omni-moderation-latest",
		APIKeys:      []string{"sk-mod-test"},
		SampleRate:   100,
		AllGroups:    true,
		BlockMessage: "提取视频帧命中图像审核阻断",
	}
	rawModCfg, err := json.Marshal(modCfg)
	require.NoError(t, err)
	modSvc := service.NewContentModerationService(
		&videoRouteSettingRepo{values: map[string]string{
			service.SettingKeyRiskControlEnabled:      "true",
			service.SettingKeyContentModerationConfig: string(rawModCfg),
		}},
		&videoRouteModerationRepo{},
		nil, nil, nil, nil, nil, nil,
	)
	t.Cleanup(modSvc.Stop)

	acc := newOAuthVideoTestAccount(701, 1, nil)
	h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{acc}, videoRouteOptions{moderationSvc: modSvc})

	wUpload := httptest.NewRecorder()
	h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
	require.Equal(t, http.StatusOK, wUpload.Code)
	fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

	wResp := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{
		"model": "gpt-5.4",
		"instructions": "Inspect the uploaded video.",
		"tools": [{"type": "video_read", "execution": "server"}],
		"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "Verify frames."}, {"type": "input_video_reference", "execution": "server", "file_id": "`+fileID+`"}]}]
	}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-video-alice")
	h.router.ServeHTTP(wResp, req)

	require.Equal(t, http.StatusForbidden, wResp.Code, "%s", wResp.Body.String())
	require.Contains(t, wResp.Body.String(), "提取视频帧命中图像审核阻断")

	mu.Lock()
	seen := modImagesSeen
	mu.Unlock()
	require.GreaterOrEqual(t, seen, 1, "extracted video frame must be sent to image moderation")

	// Verify Codex /responses was called only once (Turn 1), never reaching Turn 2 inference with the blocked frame.
	codexCalls := 0
	for _, call := range h.upstream.snapshot() {
		if strings.Contains(call.url, "/codex/responses") {
			codexCalls++
		}
	}
	require.Equal(t, 1, codexCalls, "Turn 2 Codex inference must not execute after frame moderation block")
}

func TestGatewayVideoReadFullMiddlewareChainStalledUploadTimeout(t *testing.T) {
	acc := newOAuthVideoTestAccount(801, 1, nil)
	h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{acc})
	// RequestBodyReadTimeoutSeconds is disabled (0); total upload deadline must still fire through OpsErrorLoggerMiddleware's opsCaptureWriter.
	h.cfg.Gateway.RequestBodyReadTimeoutSeconds = 0
	h.openAIGateway.VideoStore().SetUploadTimeout(100 * time.Millisecond)

	srv := httptest.NewServer(h.router)
	defer srv.Close()

	pr, pw := io.Pipe()
	boundary := "stalledmiddlewareboundary"
	stopPipe := make(chan struct{})
	defer close(stopPipe)
	go func() {
		defer func() { _ = pw.Close() }()
		header := "--" + boundary + "\r\n" +
			"Content-Disposition: form-data; name=\"purpose\"\r\n\r\nuser_data\r\n" +
			"--" + boundary + "\r\n" +
			"Content-Disposition: form-data; name=\"file\"; filename=\"stalled.mp4\"\r\n" +
			"Content-Type: video/mp4\r\n\r\n"
		_, _ = pw.Write([]byte(header))
		<-stopPipe
	}()

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/v1/files", pr)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer sk-video-alice")
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)

	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{}}
	start := time.Now()
	resp, err := client.Do(req)
	if err == nil {
		bodyBytes, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		require.Equal(t, http.StatusRequestTimeout, resp.StatusCode, "%s", string(bodyBytes))
		require.Equal(t, "upload_timeout", gjson.GetBytes(bodyBytes, "error.code").String())
	}
	require.Less(t, time.Since(start), 2*time.Second, "stalled upload must terminate via forwarded SetReadDeadline")

	// Restore normal upload timeout and verify quota was refunded so a subsequent upload succeeds.
	h.openAIGateway.VideoStore().SetUploadTimeout(2 * time.Minute)
	wNext := httptest.NewRecorder()
	h.router.ServeHTTP(wNext, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
	require.Equal(t, http.StatusOK, wNext.Code, "%s", wNext.Body.String())
}

func TestGatewayVideoReadCompositeDeleteBypassDoesNotBreakCustomVoicesAndInflightReservation(t *testing.T) {
	t.Run("composite DELETE /v1/custom-voices/:voice_id still resolves model platform while DELETE /v1/files/:file_id bypasses", func(t *testing.T) {
		gid := int64(7100)
		apiKey := &service.APIKey{
			ID:      801,
			UserID:  901,
			Key:     "sk-video-alice",
			Status:  service.StatusActive,
			GroupID: &gid,
			Group:   &service.Group{ID: gid, Platform: service.PlatformComposite, Status: service.StatusActive},
		}
		injectKey := func(c *gin.Context) {
			c.Set(string(servermiddleware.ContextKeyAPIKey), apiKey)
			c.Next()
		}
		mw := compositeTargetPlatformMiddleware(service.NewCompositeRouteResolver(nil))

		var resolvedVoicePlatform string
		var resolvedVoiceOK bool
		var voiceBodyAfter []byte
		r := gin.New()
		r.Use(injectKey, mw)
		r.DELETE("/v1/custom-voices/:voice_id", func(c *gin.Context) {
			resolvedVoicePlatform, resolvedVoiceOK = service.ResolvedTargetPlatformFromContext(c.Request.Context())
			voiceBodyAfter, _ = io.ReadAll(c.Request.Body)
			c.Status(http.StatusNoContent)
		})
		r.DELETE("/v1/files/:file_id", func(c *gin.Context) {
			_, resolved := service.ResolvedTargetPlatformFromContext(c.Request.Context())
			require.False(t, resolved, "staged file DELETE must bypass composite model resolution")
			c.Status(http.StatusOK)
		})

		wVoice := httptest.NewRecorder()
		reqVoice := httptest.NewRequest(http.MethodDelete, "/v1/custom-voices/voice-123", strings.NewReader(`{"model":"grok-3"}`))
		reqVoice.Header.Set("Content-Type", "application/json")
		r.ServeHTTP(wVoice, reqVoice)
		require.Equal(t, http.StatusNoContent, wVoice.Code)
		require.True(t, resolvedVoiceOK)
		require.Equal(t, service.PlatformGrok, resolvedVoicePlatform)
		require.JSONEq(t, `{"model":"grok-3"}`, string(voiceBodyAfter))

		// Staged file upload + DELETE still work in a full composite router without JSON body.
		oauthAccount := newOAuthVideoTestAccount(902, 1, nil)
		h := newVideoRouteHarness(t, true, service.PlatformComposite, []service.Account{oauthAccount})
		wUp := httptest.NewRecorder()
		h.router.ServeHTTP(wUp, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUp.Code, "%s", wUp.Body.String())
		fileID := gjson.GetBytes(wUp.Body.Bytes(), "id").String()

		wDel := httptest.NewRecorder()
		reqDel := httptest.NewRequest(http.MethodDelete, "/v1/files/"+fileID, nil)
		reqDel.Header.Set("Authorization", "Bearer sk-video-alice")
		h.router.ServeHTTP(wDel, reqDel)
		require.Equal(t, http.StatusOK, wDel.Code, "%s", wDel.Body.String())
	})

	t.Run("concurrent video_read requests reserve full multi-turn and frame budget in flight", func(t *testing.T) {
		acc := newOAuthVideoTestAccount(910, 1, nil)
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{acc})
		h.cfg.Billing.InflightReservation.Enabled = true
		h.cfg.Billing.InflightReservation.DefaultMaxTokens = 8192
		h.cfg.Billing.InflightReservation.MaxInputTokens = 200000
		h.cfg.Billing.InflightReservation.MaxOutputTokens = 128000

		// Set user balance to $1.50: large enough for two ordinary single-turn text requests,
		// but smaller than two concurrent 5-turn + frame-budget video_read reservations (~$2.61 each on gpt-5.4).
		h.billingRaw.mu.Lock()
		h.billingRaw.hasBalance = true
		h.billingRaw.balance = 1.50
		h.billingRaw.mu.Unlock()
		h.apiKeyRepo.keys["sk-video-alice"].User.Balance = 1.50

		wUp := httptest.NewRecorder()
		h.router.ServeHTTP(wUp, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUp.Code)
		fileID := gjson.GetBytes(wUp.Body.Bytes(), "id").String()

		turn1Started := make(chan struct{})
		releaseTurn1 := make(chan struct{})
		var startedOnce sync.Once
		h.upstream.customReply = func(accountID int64, req *http.Request, _ []byte) *http.Response {
			if req.Method == http.MethodPost && strings.Contains(req.URL.String(), "/codex/responses") {
				startedOnce.Do(func() {
					close(turn1Started)
					<-releaseTurn1
				})
			}
			return nil
		}

		videoBody := fmt.Sprintf(`{
			"model": "gpt-5.4",
			"max_output_tokens": 1,
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{"type": "message", "role": "user", "content": [
				{"type": "input_video_reference", "execution": "server", "file_id": %q},
				{"type": "input_text", "text": "Verify frames."}
			]}]
		}`, fileID)

		done1 := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w1 := httptest.NewRecorder()
			req1 := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(videoBody))
			req1.Header.Set("Authorization", "Bearer sk-video-alice")
			req1.Header.Set("Content-Type", "application/json")
			h.router.ServeHTTP(w1, req1)
			done1 <- w1
		}()

		<-turn1Started
		h.billingRaw.mu.Lock()
		reserved := h.billingRaw.lastReserved
		h.billingRaw.mu.Unlock()
		require.Greater(t, reserved, 1.0, "video_read in-flight reservation must reserve multi-turn + frame budget, got %.4f", reserved)

		// Second concurrent video_read request must be rejected by the in-flight balance gate!
		w2 := httptest.NewRecorder()
		req2 := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(videoBody))
		req2.Header.Set("Authorization", "Bearer sk-video-alice")
		req2.Header.Set("Content-Type", "application/json")
		h.router.ServeHTTP(w2, req2)
		require.Equal(t, http.StatusForbidden, w2.Code, "second concurrent video_read should be rejected by multi-turn reservation: %s", w2.Body.String())
		require.Contains(t, w2.Body.String(), "insufficient balance")

		close(releaseTurn1)
		w1 := <-done1
		require.Equal(t, http.StatusOK, w1.Code, "%s", w1.Body.String())
	})

	t.Run("queued callers waiting on user concurrency do not exhaust shared video execution slots for other users", func(t *testing.T) {
		acc1 := newOAuthVideoTestAccount(920, 1, nil)
		acc2 := newOAuthVideoTestAccount(921, 2, nil)
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{acc1, acc2})

		// Alice has Concurrency = 1; Bob has Concurrency = 4.
		h.apiKeyRepo.mu.Lock()
		h.apiKeyRepo.keys["sk-video-alice"].User.Concurrency = 1
		h.apiKeyRepo.mu.Unlock()

		wUpAlice := httptest.NewRecorder()
		h.router.ServeHTTP(wUpAlice, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpAlice.Code)
		aliceFileID := gjson.GetBytes(wUpAlice.Body.Bytes(), "id").String()

		wUpBob := httptest.NewRecorder()
		h.router.ServeHTTP(wUpBob, buildMultipartMP4Request(t, "/v1/files", "sk-video-bob", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpBob.Code)
		bobFileID := gjson.GetBytes(wUpBob.Body.Bytes(), "id").String()

		aliceStarted := make(chan struct{})
		releaseAlice := make(chan struct{})
		var aliceOnce sync.Once
		h.upstream.customReply = func(accountID int64, req *http.Request, body []byte) *http.Response {
			if req.Method == http.MethodPost && strings.Contains(req.URL.String(), "/codex/responses") {
				if strings.Contains(string(body), "Alice active.") {
					aliceOnce.Do(func() {
						close(aliceStarted)
						<-releaseAlice
					})
				}
				if !bytes.Contains(body, []byte("function_call_output")) {
					sse := "event: response.completed\n" +
						`data: {"type":"response.completed","response":{"id":"resp_q1","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"fc_1","type":"function_call","call_id":"call_1","name":"video_read","arguments":"{\"start\":0,\"end\":1,\"fps\":1}"}],"usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}}` + "\n\n"
					return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}
				}
				sse := "event: response.completed\n" +
					`data: {"type":"response.completed","response":{"id":"resp_q2","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"verified"}]}],"usage":{"input_tokens":80,"output_tokens":15,"total_tokens":95}}}` + "\n\n"
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}
			}
			return nil
		}

		makeBody := func(fileID, prompt string) string {
			return fmt.Sprintf(`{
				"model": "gpt-5.4",
				"tools": [{"type": "video_read", "execution": "server"}],
				"input": [{"type": "message", "role": "user", "content": [
					{"type": "input_video_reference", "execution": "server", "file_id": %q},
					{"type": "input_text", "text": %q}
				]}]
			}`, fileID, prompt)
		}

		aliceActiveDone := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(makeBody(aliceFileID, "Verify frames. Alice active.")))
			req.Header.Set("Authorization", "Bearer sk-video-alice")
			req.Header.Set("Content-Type", "application/json")
			h.router.ServeHTTP(w, req)
			aliceActiveDone <- w
		}()
		<-aliceStarted
		require.Equal(t, 1, h.openAIGateway.VideoStore().ActiveReads())

		// Queue 8 more requests from Alice behind Alice's Concurrency=1 limit, and cancel them once Bob succeeds.
		const queuedCount = 8
		waitCh := make(chan struct{}, queuedCount)
		h.concurrencyRaw.mu.Lock()
		h.concurrencyRaw.onUserWait = func(userID int64) {
			if userID == 901 {
				select {
				case waitCh <- struct{}{}:
				default:
				}
			}
		}
		h.concurrencyRaw.mu.Unlock()

		cancelQueued, cancelFn := context.WithCancel(context.Background())
		var queuedWG sync.WaitGroup
		for range queuedCount {
			queuedWG.Add(1)
			go func() {
				defer queuedWG.Done()
				w := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(makeBody(aliceFileID, "Verify frames. Alice queued."))).WithContext(cancelQueued)
				req.Header.Set("Authorization", "Bearer sk-video-alice")
				req.Header.Set("Content-Type", "application/json")
				h.router.ServeHTTP(w, req)
			}()
		}
		for range queuedCount {
			<-waitCh
		}

		// None of Alice's 8 queued requests may hold a shared video execution slot.
		require.Equal(t, 1, h.openAIGateway.VideoStore().ActiveReads())

		// Unrelated user Bob must succeed (HTTP 200) instead of receiving 503.
		wBob := httptest.NewRecorder()
		reqBob := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(makeBody(bobFileID, "Verify frames. Bob independent.")))
		reqBob.Header.Set("Authorization", "Bearer sk-video-bob")
		reqBob.Header.Set("Content-Type", "application/json")
		h.router.ServeHTTP(wBob, reqBob)
		require.Equal(t, http.StatusOK, wBob.Code, "Bob must not receive 503 while Alice's requests wait on user concurrency: %s", wBob.Body.String())

		cancelFn()
		queuedWG.Wait()
		close(releaseAlice)
		wAlice := <-aliceActiveDone
		require.Equal(t, http.StatusOK, wAlice.Code, "%s", wAlice.Body.String())
		require.Zero(t, h.openAIGateway.VideoStore().ActiveReads())
	})

	t.Run("model protocol failure returns 502 upstream_error instead of 422 invalid_request_error", func(t *testing.T) {
		acc := newOAuthVideoTestAccount(930, 1, nil)
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{acc})

		wUp := httptest.NewRecorder()
		h.router.ServeHTTP(wUp, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUp.Code)
		fileID := gjson.GetBytes(wUp.Body.Bytes(), "id").String()

		// Upstream model skips calling video_read on Round 1 and emits a text message directly.
		h.upstream.customReply = func(accountID int64, req *http.Request, _ []byte) *http.Response {
			if req.Method == http.MethodPost && strings.Contains(req.URL.String(), "/codex/responses") {
				sse := "event: response.completed\n" +
					`data: {"type":"response.completed","response":{"id":"resp_skip","object":"response","status":"completed","model":"gpt-5.4","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"guessed without reading"}]}],"usage":{"input_tokens":50,"output_tokens":10,"total_tokens":60}}}` + "\n\n"
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse))}
			}
			return nil
		}

		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{
			"model": "gpt-5.4",
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{"type": "message", "role": "user", "content": [
				{"type": "input_video_reference", "execution": "server", "file_id": %q},
				{"type": "input_text", "text": "Verify frames."}
			]}]
		}`, fileID)))
		req.Header.Set("Authorization", "Bearer sk-video-alice")
		req.Header.Set("Content-Type", "application/json")
		h.router.ServeHTTP(w, req)
		require.Equal(t, http.StatusBadGateway, w.Code, "%s", w.Body.String())
		require.Equal(t, "upstream_error", gjson.GetBytes(w.Body.Bytes(), "error.type").String())
		require.Equal(t, "Video upstream request failed", gjson.GetBytes(w.Body.Bytes(), "error.message").String())
	})
}

func TestGatewayVideoReadAPIKeyCascadingAndFailover(t *testing.T) {
	t.Run("2-hop Sub2API APIKey relay cascades to upstream Sub2API OAuth and cleans up remote staging", func(t *testing.T) {
		upstreamOAuth := newOAuthVideoTestAccount(8801, 1, nil)
		upstreamHarness := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{upstreamOAuth})

		// Higher-priority unopted API key (priority 1) must be skipped; opted-in API key (priority 2)
		// enables staging for the group even when global default is off.
		unoptedAPIKey := service.Account{
			ID:          8700,
			Name:        "apikey-unopted",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 4,
			Priority:    1,
			GroupIDs:    []int64{7100},
			Credentials: map[string]any{
				"api_key":  "sk-unopted",
				"base_url": "https://never-called.example.com",
			},
		}
		relayAPIKey := service.Account{
			ID:          8701,
			Name:        "apikey-sub2api-relay",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 4,
			Priority:    2,
			GroupIDs:    []int64{7100},
			Credentials: map[string]any{
				"api_key":  "sk-video-alice",
				"base_url": "https://upstream-sub2api.internal/v1",
			},
			Extra: map[string]any{
				service.CodexVideoReadBridgeExtraKey: true,
			},
		}

		downstreamHarness := newVideoRouteHarness(t, false, service.PlatformOpenAI, []service.Account{unoptedAPIKey, relayAPIKey})
		downstreamHarness.upstream.customReply = func(accountID int64, req *http.Request, body []byte) *http.Response {
			require.Equal(t, int64(8701), accountID, "unopted API key must never be called for video_read")
			require.Equal(t, "upstream-sub2api.internal", req.URL.Host)

			forwardedReq := httptest.NewRequest(req.Method, req.URL.RequestURI(), bytes.NewReader(body))
			forwardedReq.Header = req.Header.Clone()
			forwardedReq.ContentLength = int64(len(body))
			w := httptest.NewRecorder()
			upstreamHarness.router.ServeHTTP(w, forwardedReq)
			return w.Result()
		}

		// 1. Upload MP4 to downstream Sub2API (/v1/files enabled by API key account opt-in).
		wUpload := httptest.NewRecorder()
		downstreamHarness.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpload.Code, "%s", wUpload.Body.String())
		localFileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()
		require.True(t, strings.HasPrefix(localFileID, "file-"))

		// 2. Call downstream /v1/responses -> cascades through upstream /v1/files + /v1/responses -> upstream OAuth account 8801.
		wResp := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{
			"model": "gpt-5.4",
			"instructions": "Cascade inspect.",
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{"type": "message", "role": "user", "content": [
				{"type": "input_text", "text": "Verify frames."},
				{"type": "input_video_reference", "execution": "server", "file_id": %q}
			]}]
		}`, localFileID)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-video-alice")
		downstreamHarness.router.ServeHTTP(wResp, req)

		require.Equal(t, http.StatusOK, wResp.Code, "%s", wResp.Body.String())
		require.Equal(t, "Video verified on account 8801", gjson.GetBytes(wResp.Body.Bytes(), "output.1.content.0.text").String())
		require.Equal(t, "video_read_call", gjson.GetBytes(wResp.Body.Bytes(), "output.0.type").String())
		require.Equal(t, int64(130), gjson.GetBytes(wResp.Body.Bytes(), "usage.input_tokens").Int())
		require.Equal(t, int64(25), gjson.GetBytes(wResp.Body.Bytes(), "usage.output_tokens").Int())

		// 3. Downstream must have issued upload -> responses -> delete against upstream Sub2API,
		// and upstream's in-memory VideoStore must already be empty.
		downstreamCalls := downstreamHarness.upstream.snapshot()
		require.Len(t, downstreamCalls, 3)
		require.Equal(t, http.MethodPost, downstreamCalls[0].method)
		require.Equal(t, "https://upstream-sub2api.internal/v1/files", downstreamCalls[0].url)
		require.Equal(t, http.MethodPost, downstreamCalls[1].method)
		require.Equal(t, "https://upstream-sub2api.internal/v1/responses", downstreamCalls[1].url)
		require.Equal(t, "Cascade inspect.", gjson.GetBytes(downstreamCalls[1].body, "instructions").String())
		require.Equal(t, http.MethodDelete, downstreamCalls[2].method)
		require.True(t, strings.HasPrefix(downstreamCalls[2].url, "https://upstream-sub2api.internal/v1/files/file-"))

		// Upstream staged file was already deleted, so retrying DELETE directly on upstream returns 404.
		remoteFileID := strings.TrimPrefix(downstreamCalls[2].url, "https://upstream-sub2api.internal/v1/files/")
		wUpstreamCheck := httptest.NewRecorder()
		reqUpstreamDel := httptest.NewRequest(http.MethodDelete, "/v1/files/"+remoteFileID, nil)
		reqUpstreamDel.Header.Set("Authorization", "Bearer sk-video-alice")
		upstreamHarness.router.ServeHTTP(wUpstreamCheck, reqUpstreamDel)
		require.Equal(t, http.StatusNotFound, wUpstreamCheck.Code)

		// 4. Caller can still clean up its local staged file on downstream.
		wDel := httptest.NewRecorder()
		reqDel := httptest.NewRequest(http.MethodDelete, "/v1/files/"+localFileID, nil)
		reqDel.Header.Set("Authorization", "Bearer sk-video-alice")
		downstreamHarness.router.ServeHTTP(wDel, reqDel)
		require.Equal(t, http.StatusOK, wDel.Code, "%s", wDel.Body.String())
		require.True(t, gjson.GetBytes(wDel.Body.Bytes(), "deleted").Bool())
	})

	t.Run("APIKey /v1/files 404 fails over cleanly to fallback OAuth account", func(t *testing.T) {
		badRelayAPIKey := service.Account{
			ID:          8710,
			Name:        "apikey-no-files",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 4,
			Priority:    1,
			GroupIDs:    []int64{7100},
			Credentials: map[string]any{
				"api_key":  "sk-no-files",
				"base_url": "https://no-files-relay.example.com",
			},
			Extra: map[string]any{
				service.CodexVideoReadBridgeExtraKey: true,
			},
		}
		fallbackOAuth := newOAuthVideoTestAccount(8711, 2, nil)
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{badRelayAPIKey, fallbackOAuth})
		h.upstream.customReply = func(accountID int64, req *http.Request, _ []byte) *http.Response {
			if accountID == 8710 && req.Method == http.MethodPost && req.URL.String() == "https://no-files-relay.example.com/v1/files" {
				return &http.Response{
					StatusCode: http.StatusNotFound,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"type":"not_found_error","message":"Files API is not enabled"}}`)),
				}
			}
			return nil
		}

		wUpload := httptest.NewRecorder()
		h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpload.Code)
		fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

		wResp := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{
			"model": "gpt-5.4",
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{"type": "message", "role": "user", "content": [
				{"type": "input_text", "text": "Verify frames."},
				{"type": "input_video_reference", "execution": "server", "file_id": %q}
			]}]
		}`, fileID)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-video-alice")
		h.router.ServeHTTP(wResp, req)

		require.Equal(t, http.StatusOK, wResp.Code, "%s", wResp.Body.String())
		require.Equal(t, "Video verified on account 8711", gjson.GetBytes(wResp.Body.Bytes(), "output.1.content.0.text").String())
		calls := h.upstream.snapshot()
		require.Greater(t, len(calls), 2)
		require.Equal(t, int64(8710), calls[0].accountID)
		require.Equal(t, int64(8711), calls[1].accountID)
	})

	t.Run("composite group with opted-in OpenAI API key narrows video_read to OpenAI and rejects Anthropic", func(t *testing.T) {
		upstreamOAuth := newOAuthVideoTestAccount(8821, 1, nil)
		upstreamHarness := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{upstreamOAuth})

		accAnthropic := service.Account{
			ID:          8720,
			Name:        "claude-member",
			Platform:    service.PlatformAnthropic,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 4,
			Priority:    1,
			GroupIDs:    []int64{7100},
			Credentials: map[string]any{
				"api_key":       "sk-ant",
				"model_mapping": map[string]any{"claude-sonnet-4-5": "claude-sonnet-4-5"},
			},
		}
		accOpenAIRelay := service.Account{
			ID:          8721,
			Name:        "openai-apikey-member",
			Platform:    service.PlatformOpenAI,
			Type:        service.AccountTypeAPIKey,
			Status:      service.StatusActive,
			Schedulable: true,
			Concurrency: 4,
			Priority:    2,
			GroupIDs:    []int64{7100},
			Credentials: map[string]any{
				"api_key":       "sk-video-alice",
				"base_url":      "https://composite-upstream.internal",
				"model_mapping": map[string]any{"gpt-5.4": "gpt-5.4"},
			},
			Extra: map[string]any{
				service.CodexVideoReadBridgeExtraKey: true,
			},
		}
		h := newVideoRouteHarness(t, false, service.PlatformComposite, []service.Account{accAnthropic, accOpenAIRelay})
		h.upstream.customReply = func(accountID int64, req *http.Request, body []byte) *http.Response {
			require.Equal(t, int64(8721), accountID)
			forwardedReq := httptest.NewRequest(req.Method, req.URL.RequestURI(), bytes.NewReader(body))
			forwardedReq.Header = req.Header.Clone()
			forwardedReq.ContentLength = int64(len(body))
			w := httptest.NewRecorder()
			upstreamHarness.router.ServeHTTP(w, forwardedReq)
			return w.Result()
		}

		wUpload := httptest.NewRecorder()
		h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpload.Code, "%s", wUpload.Body.String())
		fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

		wOpenAI := httptest.NewRecorder()
		reqOpenAI := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{
			"model": "gpt-5.4",
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{"type": "message", "role": "user", "content": [
				{"type": "input_text", "text": "Verify frames."},
				{"type": "input_video_reference", "execution": "server", "file_id": %q}
			]}]
		}`, fileID)))
		reqOpenAI.Header.Set("Content-Type", "application/json")
		reqOpenAI.Header.Set("Authorization", "Bearer sk-video-alice")
		h.router.ServeHTTP(wOpenAI, reqOpenAI)
		require.Equal(t, http.StatusOK, wOpenAI.Code, "%s", wOpenAI.Body.String())
		require.Equal(t, "Video verified on account 8821", gjson.GetBytes(wOpenAI.Body.Bytes(), "output.1.content.0.text").String())

		wClaude := httptest.NewRecorder()
		reqClaude := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{
			"model": "claude-sonnet-4-5",
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{"type": "message", "role": "user", "content": [
				{"type": "input_text", "text": "Verify frames."},
				{"type": "input_video_reference", "execution": "server", "file_id": %q}
			]}]
		}`, fileID)))
		reqClaude.Header.Set("Content-Type", "application/json")
		reqClaude.Header.Set("Authorization", "Bearer sk-video-alice")
		h.router.ServeHTTP(wClaude, reqClaude)
		require.Equal(t, http.StatusBadRequest, wClaude.Code, "%s", wClaude.Body.String())
		require.Contains(t, wClaude.Body.String(), "video_read requires an OpenAI OAuth")
	})
}

func TestGatewayVideoReadDynamicPlanProbeFailoverAndFutureSupport(t *testing.T) {
	newPlanAccount := func(id int64, priority int, planType string) service.Account {
		acc := newOAuthVideoTestAccount(id, priority, map[string]any{"gpt-5.4": "gpt-5.4"})
		acc.Credentials["plan_type"] = planType
		acc.Extra = map[string]any{service.CodexVideoReadBridgeExtraKey: true}
		return acc
	}

	postVideoRead := func(h *videoRouteHarness, fileID string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(fmt.Sprintf(`{
			"model": "gpt-5.4",
			"tools": [{"type": "video_read", "execution": "server"}],
			"input": [{"type": "message", "role": "user", "content": [
				{"type": "input_text", "text": "Verify frames."},
				{"type": "input_video_reference", "execution": "server", "file_id": %q}
			]}]
		}`, fileID)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer sk-video-alice")
		h.router.ServeHTTP(w, req)
		return w
	}

	t.Run("mixed Team + Plus pool probes Team before upload, fails over cleanly to Plus, skips Team on next video_read, and keeps Team healthy for text", func(t *testing.T) {
		accTeam := newPlanAccount(9101, 1, "self_serve_business_prolite")
		accPlus := newPlanAccount(9102, 2, "plus")
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{accTeam, accPlus})

		h.upstream.customReply = func(accountID int64, req *http.Request, body []byte) *http.Response {
			if accountID == 9101 && req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp" && gjson.GetBytes(body, "method").String() == "tools/list" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":100,"result":{"tools":[{"name":"automations.peek"}]}}`)),
				}
			}
			return nil
		}

		wUpload := httptest.NewRecorder()
		h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpload.Code)
		fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

		// Request 1: probes Team (1 tools/list call, 0 uploads, 0 Codex turns), fails over to Plus.
		w1 := postVideoRead(h, fileID)
		require.Equal(t, http.StatusOK, w1.Code, "%s", w1.Body.String())
		require.Equal(t, "Video verified on account 9102", gjson.GetBytes(w1.Body.Bytes(), "output.1.content.0.text").String())

		callsAfterFirst := h.upstream.snapshot()
		var teamCallsFirst int
		for _, c := range callsAfterFirst {
			if c.accountID == 9101 {
				teamCallsFirst++
				require.Equal(t, "https://chatgpt.com/backend-api/ps/mcp", c.url, "Team account must never receive video upload or inference")
				require.Equal(t, "tools/list", gjson.GetBytes(c.body, "method").String())
			}
		}
		require.Equal(t, 1, teamCallsFirst)

		// Request 2: negative cache warm -> scheduler vetoes Team directly (0 additional calls to 9101).
		w2 := postVideoRead(h, fileID)
		require.Equal(t, http.StatusOK, w2.Code, "%s", w2.Body.String())
		require.Equal(t, "Video verified on account 9102", gjson.GetBytes(w2.Body.Bytes(), "output.1.content.0.text").String())
		var teamCallsSecond int
		for _, c := range h.upstream.snapshot() {
			if c.accountID == 9101 {
				teamCallsSecond++
			}
		}
		require.Equal(t, 1, teamCallsSecond, "cached unsupported Team account must be skipped at selection time")

		// Ordinary non-video Responses request must still route to higher-priority Team account 9101.
		wPlain := httptest.NewRecorder()
		reqPlain := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"gpt-5.4","stream":false,"input":"hello"}`))
		reqPlain.Header.Set("Content-Type", "application/json")
		reqPlain.Header.Set("Authorization", "Bearer sk-video-alice")
		h.router.ServeHTTP(wPlain, reqPlain)
		require.Equal(t, http.StatusOK, wPlain.Code, "%s", wPlain.Body.String())
		lastCall := h.upstream.snapshot()[len(h.upstream.snapshot())-1]
		require.Equal(t, int64(9101), lastCall.accountID, "Team account general scheduler health must remain unaffected")
	})

	t.Run("Team account works automatically if upstream enables video_understanding in the future and caches positive result", func(t *testing.T) {
		accTeamFuture := newPlanAccount(9201, 1, "self_serve_business_prolite")
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{accTeamFuture})

		var toolsListCount int
		h.upstream.customReply = func(accountID int64, req *http.Request, body []byte) *http.Response {
			if accountID == 9201 && req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp" && gjson.GetBytes(body, "method").String() == "tools/list" {
				toolsListCount++
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":100,"result":{"tools":[{"name":"video_understanding.video_view"}]}}`)),
				}
			}
			return nil
		}

		wUpload := httptest.NewRecorder()
		h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpload.Code)
		fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

		w1 := postVideoRead(h, fileID)
		require.Equal(t, http.StatusOK, w1.Code, "%s", w1.Body.String())
		require.Equal(t, "Video verified on account 9201", gjson.GetBytes(w1.Body.Bytes(), "output.1.content.0.text").String())
		require.Equal(t, 1, toolsListCount)

		// Second request reuses positive cache without repeating tools/list preflight.
		w2 := postVideoRead(h, fileID)
		require.Equal(t, http.StatusOK, w2.Code, "%s", w2.Body.String())
		require.Equal(t, 1, toolsListCount)
	})

	t.Run("Team-only pool returns clear 422 on both cold probe and warm cache, and recovers after invalidation + rollout", func(t *testing.T) {
		accTeamOnly := newPlanAccount(9301, 1, "team")
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{accTeamOnly})

		var rolledOut bool
		h.upstream.customReply = func(_ int64, req *http.Request, body []byte) *http.Response {
			if req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp" && gjson.GetBytes(body, "method").String() == "tools/list" {
				if rolledOut {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":100,"result":{"tools":[{"name":"video_understanding.video_view"}]}}`)),
					}
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":100,"result":{"tools":[]}}`)),
				}
			}
			return nil
		}

		wUpload := httptest.NewRecorder()
		h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpload.Code)
		fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

		// Cold probe -> 422 with clear plan explanation, 0 video bytes uploaded.
		wCold := postVideoRead(h, fileID)
		require.Equal(t, http.StatusUnprocessableEntity, wCold.Code, "%s", wCold.Body.String())
		require.Equal(t, service.OpenAIVideoReadToolUnsupportedMessage, gjson.GetBytes(wCold.Body.Bytes(), "error.message").String())
		require.Len(t, h.upstream.snapshot(), 1)

		// Warm negative cache -> immediate 422 with same message (0 new upstream calls).
		wWarm := postVideoRead(h, fileID)
		require.Equal(t, http.StatusUnprocessableEntity, wWarm.Code, "%s", wWarm.Body.String())
		require.Equal(t, service.OpenAIVideoReadToolUnsupportedMessage, gjson.GetBytes(wWarm.Body.Bytes(), "error.message").String())
		require.Len(t, h.upstream.snapshot(), 1)

		// Simulate admin cache invalidation + upstream enabling video_understanding.
		rolledOut = true
		h.openAIGateway.InvalidateVideoOptInCache()
		wRecovered := postVideoRead(h, fileID)
		require.Equal(t, http.StatusOK, wRecovered.Code, "%s", wRecovered.Body.String())
		require.Equal(t, "Video verified on account 9301", gjson.GetBytes(wRecovered.Body.Bytes(), "output.1.content.0.text").String())
	})

	t.Run("Plus 429 followed by unsupported Team preserves 429 rate-limit response", func(t *testing.T) {
		accPlus := newPlanAccount(9401, 1, "plus")
		accTeam := newPlanAccount(9402, 2, "team")
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{accPlus, accTeam})

		h.upstream.customReply = func(accountID int64, req *http.Request, body []byte) *http.Response {
			if accountID == 9401 && req.Method == http.MethodPost && req.URL.String() == "https://chatgpt.com/backend-api/files" {
				return &http.Response{
					StatusCode: http.StatusTooManyRequests,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rate limited"}}`)),
				}
			}
			if accountID == 9402 && req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp" && gjson.GetBytes(body, "method").String() == "tools/list" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":100,"result":{"tools":[]}}`)),
				}
			}
			return nil
		}

		wUpload := httptest.NewRecorder()
		h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpload.Code)
		fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

		w := postVideoRead(h, fileID)
		require.Equal(t, http.StatusTooManyRequests, w.Code, "%s", w.Body.String())
	})

	t.Run("unprobed Plus account hitting -32001 at View time returns 422 without post-upload replay and caches exclusion for next call", func(t *testing.T) {
		accDowngraded := newPlanAccount(9501, 1, "plus")
		accHealthyPlus := newPlanAccount(9502, 2, "plus")
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, []service.Account{accDowngraded, accHealthyPlus})

		h.upstream.customReply = func(accountID int64, req *http.Request, body []byte) *http.Response {
			if accountID == 9501 && req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp" && gjson.GetBytes(body, "method").String() == "tools/call" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":1,"error":{"code":-32001,"message":"Unknown tool","data":{"name":"video_understanding.video_view"}}}`)),
				}
			}
			return nil
		}

		wUpload := httptest.NewRecorder()
		h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpload.Code)
		fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

		// First call discovers -32001 post-upload on 9501 -> returns 422 without replaying uploaded media to 9502.
		w1 := postVideoRead(h, fileID)
		require.Equal(t, http.StatusUnprocessableEntity, w1.Code, "%s", w1.Body.String())
		require.Equal(t, service.OpenAIVideoReadToolUnsupportedMessage, gjson.GetBytes(w1.Body.Bytes(), "error.message").String())
		for _, c := range h.upstream.snapshot() {
			require.Equal(t, int64(9501), c.accountID)
		}

		// Second call skips cached-unsupported 9501 at selection time and succeeds on 9502.
		w2 := postVideoRead(h, fileID)
		require.Equal(t, http.StatusOK, w2.Code, "%s", w2.Body.String())
		require.Equal(t, "Video verified on account 9502", gjson.GetBytes(w2.Body.Bytes(), "output.1.content.0.text").String())
	})

	t.Run("pool with 6 Team accounts ahead of 1 Plus account reaches Plus on first cold request despite MaxAccountSwitches=3", func(t *testing.T) {
		accounts := make([]service.Account, 0, 7)
		for i := 1; i <= 6; i++ {
			accounts = append(accounts, newPlanAccount(int64(9600+i), i, "team"))
		}
		accounts = append(accounts, newPlanAccount(9699, 7, "plus"))
		h := newVideoRouteHarness(t, true, service.PlatformOpenAI, accounts)
		require.Equal(t, 3, h.cfg.Gateway.MaxAccountSwitches)

		h.upstream.customReply = func(accountID int64, req *http.Request, body []byte) *http.Response {
			if accountID < 9699 && req.URL.String() == "https://chatgpt.com/backend-api/ps/mcp" && gjson.GetBytes(body, "method").String() == "tools/list" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"jsonrpc":"2.0","id":100,"result":{"tools":[]}}`)),
				}
			}
			return nil
		}

		wUpload := httptest.NewRecorder()
		h.router.ServeHTTP(wUpload, buildMultipartMP4Request(t, "/v1/files", "sk-video-alice", routeTestMP4Bytes()))
		require.Equal(t, http.StatusOK, wUpload.Code)
		fileID := gjson.GetBytes(wUpload.Body.Bytes(), "id").String()

		w := postVideoRead(h, fileID)
		require.Equal(t, http.StatusOK, w.Code, "%s", w.Body.String())
		require.Equal(t, "Video verified on account 9699", gjson.GetBytes(w.Body.Bytes(), "output.1.content.0.text").String())
	})
}
