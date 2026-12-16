package admin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type handlerIQRepoStub struct {
	mu   sync.Mutex
	cfg  service.IQDetectionConfig
	runs []service.IQDetectionRun
}

func (r *handlerIQRepoStub) GetConfig(_ context.Context) (*service.IQDetectionConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.cfg
	c.GroupIDs = append([]int64(nil), r.cfg.GroupIDs...)
	c.GroupModels = make(map[int64]string, len(r.cfg.GroupModels))
	for k, v := range r.cfg.GroupModels {
		c.GroupModels[k] = v
	}
	c.GroupBenchmarks = make(map[int64][]string, len(r.cfg.GroupBenchmarks))
	for k, v := range r.cfg.GroupBenchmarks {
		c.GroupBenchmarks[k] = append([]string(nil), v...)
	}
	return &c, nil
}

func (r *handlerIQRepoStub) UpdateConfig(_ context.Context, cfg service.IQDetectionConfig, expectedVersion int64) (*service.IQDetectionConfig, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cfg.Version != expectedVersion {
		return nil, service.ErrIQDetectionConfigConflict
	}
	cfg.Version = expectedVersion + 1
	cfg.UpdatedAt = time.Now().UTC()
	copiedModels := make(map[int64]string, len(cfg.GroupModels))
	for k, v := range cfg.GroupModels {
		copiedModels[k] = v
	}
	cfg.GroupModels = copiedModels
	copiedBenchmarks := make(map[int64][]string, len(cfg.GroupBenchmarks))
	for k, v := range cfg.GroupBenchmarks {
		copiedBenchmarks[k] = append([]string(nil), v...)
	}
	cfg.GroupBenchmarks = copiedBenchmarks
	r.cfg = cfg
	c := r.cfg
	return &c, nil
}

func (r *handlerIQRepoStub) ClaimScheduledWindow(_ context.Context, _ time.Time) (*service.IQDetectionConfig, bool, error) {
	return nil, false, nil
}

func (r *handlerIQRepoStub) CreateRun(_ context.Context, run *service.IQDetectionRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	run.ID = int64(len(r.runs) + 1)
	copied := *run
	copied.Samples = append([]service.IQDetectionSample(nil), run.Samples...)
	r.runs = append([]service.IQDetectionRun{copied}, r.runs...)
	return nil
}

func (r *handlerIQRepoStub) GetLatestRunsByGroupIDs(_ context.Context, _ []int64) (map[int64]*service.IQDetectionRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int64]*service.IQDetectionRun)
	for i := range r.runs {
		gid := r.runs[i].GroupID
		if _, ok := out[gid]; !ok {
			cp := r.runs[i]
			out[gid] = &cp
		}
	}
	return out, nil
}

func (r *handlerIQRepoStub) GetLatestRunsByGroupAndBenchmark(_ context.Context, _ []int64) (map[int64]map[string]*service.IQDetectionRun, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int64]map[string]*service.IQDetectionRun)
	for i := range r.runs {
		gid := r.runs[i].GroupID
		bt := service.NormalizeIQBenchmarkType(r.runs[i].BenchmarkType)
		if out[gid] == nil {
			out[gid] = make(map[string]*service.IQDetectionRun)
		}
		if _, ok := out[gid][bt]; !ok {
			cp := r.runs[i]
			out[gid][bt] = &cp
		}
	}
	return out, nil
}

func (r *handlerIQRepoStub) ListRuns(_ context.Context, _ service.IQDetectionRunFilter) ([]service.IQDetectionRun, int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := append([]service.IQDetectionRun(nil), r.runs...)
	return cp, int64(len(cp)), nil
}

func (r *handlerIQRepoStub) PruneGroupRuns(_ context.Context, _ int64, _ int) error {
	return nil
}

type handlerIQGroupRepoStub struct {
	service.GroupRepository
	groups map[int64]*service.Group
}

func (g *handlerIQGroupRepoStub) GetByIDLite(_ context.Context, id int64) (*service.Group, error) {
	if grp, ok := g.groups[id]; ok {
		return grp, nil
	}
	return nil, errors.New("not found")
}

type handlerIQAccountRepoStub struct {
	service.AccountRepository
	accounts []service.Account
}

func (a *handlerIQAccountRepoStub) ListSchedulableByGroupIDAndPlatform(_ context.Context, _ int64, _ string) ([]service.Account, error) {
	return a.accounts, nil
}

type handlerIQProberStub struct {
	fn func(ctx context.Context, account *service.Account, model string, effort string, prompt string) (*service.IQDetectionProbeResult, error)
}

func (p *handlerIQProberStub) ProbeAccount(ctx context.Context, account *service.Account, model string, effort string, prompt string) (*service.IQDetectionProbeResult, error) {
	if p != nil && p.fn != nil {
		return p.fn(ctx, account, model, effort, prompt)
	}
	return &service.IQDetectionProbeResult{
		Protocol:        "codex_oauth_responses",
		InputTokens:     120,
		OutputTokens:    410,
		ReasoningTokens: 380,
		ResponseModel:   model,
		AnswerText:      "答案是 21",
	}, nil
}

func setupIQDetectionTestRouterWithProber(prober service.IQDetectionProber) (*gin.Engine, *handlerIQRepoStub, *service.IQDetectionService) {
	gin.SetMode(gin.TestMode)
	repo := &handlerIQRepoStub{
		cfg:  service.DefaultIQDetectionConfig(),
		runs: []service.IQDetectionRun{},
	}
	groupRepo := &handlerIQGroupRepoStub{
		groups: map[int64]*service.Group{
			11: {ID: 11, Name: "codex-group", Platform: service.PlatformOpenAI, Status: service.StatusActive},
			22: {ID: 22, Name: "gemini-group", Platform: service.PlatformGemini, Status: service.StatusActive},
			33: {ID: 33, Name: "composite-group", Platform: service.PlatformComposite, Status: service.StatusActive},
			44: {ID: 44, Name: "typesafe-group", Platform: service.PlatformTypeSafe, Status: service.StatusActive},
		},
	}
	accountRepo := &handlerIQAccountRepoStub{
		accounts: []service.Account{
			{ID: 1, Name: "codex-acc", Platform: service.PlatformOpenAI, Type: service.AccountTypeOAuth, Status: service.StatusActive, Schedulable: true},
		},
	}
	if prober == nil {
		prober = &handlerIQProberStub{}
	}
	svc := service.NewIQDetectionService(repo, groupRepo, accountRepo, prober)
	h := NewIQDetectionHandler(svc)

	r := gin.New()
	grp := r.Group("/api/v1/admin/iq-detection")
	grp.GET("/config", h.GetConfig)
	grp.PUT("/config", h.UpdateConfig)
	grp.GET("/overview", h.GetOverview)
	grp.GET("/runs", h.ListRuns)
	grp.POST("/run", h.RunNow)
	return r, repo, svc
}

func setupIQDetectionTestRouter() (*gin.Engine, *handlerIQRepoStub) {
	r, repo, _ := setupIQDetectionTestRouterWithProber(nil)
	return r, repo
}

func TestIQDetectionHandler_ConfigOverviewRunsAndRunNow(t *testing.T) {
	router, _, svc := setupIQDetectionTestRouterWithProber(nil)

	// 1. GET /config
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/admin/iq-detection/config", nil)
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// 2. POST /run without configured groups -> 400
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/iq-detection/run", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// 3. PUT /config with unsupported composite or typesafe group -> 400
	for _, payload := range []string{
		`{"version":1,"enabled":false,"interval_minutes":720,"group_ids":[33],"model":"gpt-5.4","reasoning_effort":"medium","tests_per_group":1}`,
		`{"version":1,"enabled":false,"interval_minutes":720,"group_ids":[44],"model":"gpt-5.4","reasoning_effort":"medium","tests_per_group":1}`,
	} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(payload))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		require.Equal(t, http.StatusBadRequest, rec.Code)
	}

	// 3a. PUT /config with concrete non-openai group (gemini) and per-group model -> 200
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(`{
		"version": 1,
		"enabled": false,
		"interval_minutes": 720,
		"group_ids": [11, 22],
		"group_models": {"11": "gpt-5.4", "22": "gemini-3.5-flash"},
		"model": "gpt-5.4",
		"reasoning_effort": "medium",
		"tests_per_group": 1
	}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"22":"gemini-3.5-flash"`)

	// Reset version expectation back to current (version is now 2)
	// 3b. PUT /config with unsupported interval_minutes -> 400
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(`{
		"version": 2,
		"enabled": true,
		"interval_minutes": 45,
		"group_ids": [11],
		"model": "gpt-5.4",
		"reasoning_effort": "medium",
		"tests_per_group": 1
	}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// 4. PUT /config with valid openai group and 30-minute interval -> 200
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(`{
		"version": 2,
		"enabled": true,
		"interval_minutes": 30,
		"group_ids": [11],
		"model": "gpt-5.4",
		"reasoning_effort": "medium",
		"tests_per_group": 1
	}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"interval_minutes":30`)

	// 4b. PUT /config with 60-minute (1h) interval -> 200
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(`{
		"version": 3,
		"enabled": true,
		"interval_minutes": 60,
		"group_ids": [11],
		"model": "gpt-5.4",
		"reasoning_effort": "medium",
		"tests_per_group": 1
	}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"interval_minutes":60`)

	// 4c. PUT /config legacy interval_hours fallback -> 200
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(`{
		"version": 4,
		"enabled": true,
		"interval_hours": 6,
		"group_ids": [11],
		"model": "gpt-5.4",
		"reasoning_effort": "medium",
		"tests_per_group": 1
	}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"interval_minutes":360`)

	// 5. PUT /config with stale version -> 409
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(`{
		"version": 1,
		"enabled": false,
		"interval_minutes": 720,
		"group_ids": [11],
		"model": "gpt-5.4",
		"reasoning_effort": "medium",
		"tests_per_group": 1
	}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusConflict, rec.Code)

	// 6. POST /run -> 200 immediately (async=true) and persists run in background
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/iq-detection/run", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var runResp struct {
		Data service.IQDetectionRunBatchResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &runResp))
	require.True(t, runResp.Data.Async)
	require.Equal(t, 1, runResp.Data.ExecutedGroups)
	require.Empty(t, runResp.Data.Runs)

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	require.NoError(t, svc.WaitBackground(waitCtx))

	// 7. GET /overview & GET /runs verify persisted normal run
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/iq-detection/overview", nil)
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"verdict":"normal"`)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/iq-detection/runs?page=1&page_size=20&group_id=11&verdict=normal", nil)
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"total":1`)

	// Invalid verdict query -> 400
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/iq-detection/runs?verdict=unknown_status", nil)
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// Invalid benchmark_type query -> 400
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/iq-detection/runs?benchmark_type=invalid_type", nil)
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// PUT /config with pelican_svg -> 200
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(`{
		"version": 5,
		"enabled": false,
		"interval_minutes": 720,
		"benchmark_type": "pelican_svg",
		"group_ids": [11],
		"model": "gpt-5.4",
		"reasoning_effort": "medium",
		"tests_per_group": 1
	}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"benchmark_type":"pelican_svg"`)

	// PUT /config with invalid benchmark_type -> 400
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(`{
		"version": 6,
		"enabled": false,
		"interval_minutes": 720,
		"benchmark_type": "unknown",
		"group_ids": [11],
		"model": "gpt-5.4",
		"reasoning_effort": "medium",
		"tests_per_group": 1
	}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestIQDetectionHandler_ServePelicanSandboxOverridesNonceCSP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewIQDetectionHandler(nil)

	r := gin.New()
	r.Use(middleware.SecurityHeaders(config.CSPConfig{
		Enabled: true,
		Policy:  config.DefaultCSPPolicy,
	}, nil))
	r.GET("/api/v1/iq-detection-sandbox", h.ServePelicanSandbox)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/iq-detection-sandbox", nil)
	r.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Header().Get("Content-Type"), "text/html")
	require.Equal(t, "SAMEORIGIN", rec.Header().Get("X-Frame-Options"))
	require.Equal(t, "no-referrer", rec.Header().Get("Referrer-Policy"))
	require.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))

	csp := rec.Header().Get("Content-Security-Policy")
	require.Contains(t, csp, "sandbox allow-scripts")
	require.NotContains(t, csp, "allow-same-origin")
	require.Contains(t, csp, "default-src 'none'")
	require.Contains(t, csp, "script-src 'unsafe-inline'")
	require.Contains(t, csp, "style-src 'unsafe-inline'")
	require.Contains(t, csp, "frame-ancestors 'self'")
	require.NotContains(t, csp, "'nonce-")

	body := rec.Body.String()
	require.Contains(t, body, "iq-pelican-sandbox-ready")
	require.Contains(t, body, "iq-pelican-sandbox-render")
	require.Contains(t, body, "window.self === window.top")
}

func TestIQDetectionHandler_UserVisibleConfigRoundTrip(t *testing.T) {
	router, repo := setupIQDetectionTestRouter()

	put := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	// 默认关闭，GET 返回 user_visible:false
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/iq-detection/config", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"user_visible":false`)

	// 显式开启
	rec = put(`{"version": 1, "user_visible": true, "group_ids": [11]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"user_visible":true`)
	require.True(t, repo.cfg.UserVisible)

	// 省略 user_visible → 保持当前值（true）
	rec = put(`{"version": 2, "enabled": true, "group_ids": [11]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"user_visible":true`)
	require.True(t, repo.cfg.UserVisible)

	// 显式关闭
	rec = put(`{"version": 3, "user_visible": false, "group_ids": [11]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"user_visible":false`)
	require.False(t, repo.cfg.UserVisible)

	// 乐观锁语义不变：过期 version → 409，且不改变 user_visible
	rec = put(`{"version": 1, "user_visible": true, "group_ids": [11]}`)
	require.Equal(t, http.StatusConflict, rec.Code)
	require.False(t, repo.cfg.UserVisible)

	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/iq-detection/config", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	require.Contains(t, rec.Body.String(), `"user_visible":false`)
}

func TestIQDetectionHandler_PerGroupBenchmarksRoundTripAndCompat(t *testing.T) {
	router, repo := setupIQDetectionTestRouter()

	put := func(body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(rec, req)
		return rec
	}

	// 1. 按分组分别配置题型
	rec := put(`{
		"version": 1,
		"enabled": false,
		"interval_minutes": 720,
		"group_ids": [11, 22],
		"group_benchmarks": {"11": ["candy_logic"], "22": ["pelican_svg"]},
		"model": "gpt-5.4",
		"reasoning_effort": "medium",
		"tests_per_group": 1
	}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, map[int64][]string{
		11: {service.IQBenchmarkCandyLogic},
		22: {service.IQBenchmarkPelicanSVG},
	}, repo.cfg.GroupBenchmarks)
	require.Equal(t, []string{service.IQBenchmarkCandyLogic, service.IQBenchmarkPelicanSVG}, repo.cfg.BenchmarkTypes)

	// 2. 空数组或非法题型 -> 400
	rec = put(`{"version": 2, "group_ids": [11], "group_benchmarks": {"11": []}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	rec = put(`{"version": 2, "group_ids": [11], "group_benchmarks": {"11": ["unknown"]}}`)
	require.Equal(t, http.StatusBadRequest, rec.Code)

	// 3. 旧客户端未携带 group_benchmarks 且未改全局题型 -> 保留既有分组题型
	rec = put(`{"version": 2, "enabled": true, "interval_minutes": 360, "group_ids": [11, 22]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, map[int64][]string{
		11: {service.IQBenchmarkCandyLogic},
		22: {service.IQBenchmarkPelicanSVG},
	}, repo.cfg.GroupBenchmarks)

	// 4. 旧客户端未携带 group_benchmarks 但显式修改全局 benchmark_type -> 按新全局题型覆写
	rec = put(`{"version": 3, "enabled": true, "interval_minutes": 360, "benchmark_type": "pelican_svg", "group_ids": [11, 22]}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, map[int64][]string{
		11: {service.IQBenchmarkPelicanSVG},
		22: {service.IQBenchmarkPelicanSVG},
	}, repo.cfg.GroupBenchmarks)
}

func TestIQDetectionHandler_RunNowReturnsImmediatelyWhileProbeBlocks(t *testing.T) {
	release := make(chan struct{})
	prober := &handlerIQProberStub{
		fn: func(ctx context.Context, _ *service.Account, model string, _ string, _ string) (*service.IQDetectionProbeResult, error) {
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return &service.IQDetectionProbeResult{
				Protocol:      "codex_oauth_responses",
				ResponseModel: model,
				AnswerText:    "21",
			}, nil
		},
	}

	router, _, svc := setupIQDetectionTestRouterWithProber(prober)

	// Configure group 11 with candy_logic
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/v1/admin/iq-detection/config", bytes.NewBufferString(`{
		"version": 1,
		"group_ids": [11],
		"group_benchmarks": {"11": ["candy_logic"]}
	}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	// POST /run returns immediately without waiting for release (eliminates Cloudflare 524)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/iq-detection/run", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	var firstRun struct {
		Data service.IQDetectionRunBatchResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &firstRun))
	require.True(t, firstRun.Data.Async)
	require.Equal(t, 1, firstRun.Data.ExecutedGroups)
	require.Empty(t, firstRun.Data.SkippedInFlightGroups)

	// Immediately calling GET /overview sees in_flight=true and in_flight_benchmarks=["candy_logic"]
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/iq-detection/overview", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	var ov struct {
		Data service.IQDetectionOverview `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &ov))
	require.Len(t, ov.Data.Groups, 1)
	require.True(t, ov.Data.Groups[0].InFlight)
	require.Equal(t, []string{service.IQBenchmarkCandyLogic}, ov.Data.Groups[0].InFlightBenchmarks)

	// Duplicate POST /run for candy_logic skips in-flight group 11 immediately
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/iq-detection/run", bytes.NewBufferString(`{}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var dupRun struct {
		Data service.IQDetectionRunBatchResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &dupRun))
	require.True(t, dupRun.Data.Async)
	require.Equal(t, 0, dupRun.Data.ExecutedGroups)
	require.Equal(t, []int64{11}, dupRun.Data.SkippedInFlightGroups)

	// Parallel POST /run overriding benchmark_type=pelican_svg claims pelican_svg alongside candy_logic
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/iq-detection/run", bytes.NewBufferString(`{"benchmark_type":"pelican_svg"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	var pelicanRun struct {
		Data service.IQDetectionRunBatchResult `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &pelicanRun))
	require.Equal(t, 1, pelicanRun.Data.ExecutedGroups)

	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/iq-detection/overview", nil))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &ov))
	require.Equal(t, []string{service.IQBenchmarkCandyLogic, service.IQBenchmarkPelicanSVG}, ov.Data.Groups[0].InFlightBenchmarks)

	// Release blocked probes and wait for background completion
	close(release)
	waitCtx, waitCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer waitCancel()
	require.NoError(t, svc.WaitBackground(waitCtx))

	// Overview clears in_flight and both runs are persisted
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/admin/iq-detection/overview", nil))
	var finalOv struct {
		Data service.IQDetectionOverview `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &finalOv))
	require.False(t, finalOv.Data.Groups[0].InFlight)
	require.Empty(t, finalOv.Data.Groups[0].InFlightBenchmarks)
	require.NotNil(t, finalOv.Data.Groups[0].LatestRunsByBenchmark[service.IQBenchmarkCandyLogic])
	require.NotNil(t, finalOv.Data.Groups[0].LatestRunsByBenchmark[service.IQBenchmarkPelicanSVG])
}
