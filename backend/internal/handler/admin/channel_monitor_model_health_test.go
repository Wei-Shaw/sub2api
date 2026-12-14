//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// 这里的假仓库只实现本组测试用得到的方法，其余方法靠内嵌接口拿 nil 实现
// （真被调用到会 panic，正好能暴露「测试意外走到了没实现的方法」）。
type modelHealthRepoStub struct {
	service.ChannelMonitorRepository
	monitors []*service.ChannelMonitor
	probes   map[int64][]service.ModelProbe
	aggs     map[int64][]service.ModelHealthAggregate
	saved    map[int64][]service.ModelProbe
}

func (r *modelHealthRepoStub) GetByID(_ context.Context, id int64) (*service.ChannelMonitor, error) {
	for _, m := range r.monitors {
		if m.ID == id {
			cloned := *m
			return &cloned, nil
		}
	}
	return nil, service.ErrChannelMonitorNotFound
}

func (r *modelHealthRepoStub) List(_ context.Context, _ service.ChannelMonitorListParams) ([]*service.ChannelMonitor, int64, error) {
	out := make([]*service.ChannelMonitor, 0, len(r.monitors))
	for _, m := range r.monitors {
		cloned := *m
		out = append(out, &cloned)
	}
	return out, int64(len(out)), nil
}

func (r *modelHealthRepoStub) ListModelProbes(_ context.Context, ids []int64) (map[int64][]service.ModelProbe, error) {
	out := make(map[int64][]service.ModelProbe, len(ids))
	for _, id := range ids {
		if probes, ok := r.probes[id]; ok {
			out[id] = append([]service.ModelProbe{}, probes...)
		}
	}
	return out, nil
}

func (r *modelHealthRepoStub) ReplaceModelProbes(_ context.Context, monitorID int64, probes []service.ModelProbe) error {
	if r.saved == nil {
		r.saved = make(map[int64][]service.ModelProbe)
	}
	r.saved[monitorID] = append([]service.ModelProbe{}, probes...)
	return nil
}

func (r *modelHealthRepoStub) AggregateModelHealth(
	_ context.Context,
	ids []int64,
	_ time.Duration,
) (map[int64][]service.ModelHealthAggregate, error) {
	out := make(map[int64][]service.ModelHealthAggregate, len(ids))
	for _, id := range ids {
		if aggs, ok := r.aggs[id]; ok {
			out[id] = append([]service.ModelHealthAggregate{}, aggs...)
		}
	}
	return out, nil
}

func (r *modelHealthRepoStub) Update(_ context.Context, m *service.ChannelMonitor) error {
	for i, existing := range r.monitors {
		if existing.ID == m.ID {
			cloned := *m
			r.monitors[i] = &cloned
			return nil
		}
	}
	return service.ErrChannelMonitorNotFound
}

// modelHealthEncryptor 假加密器：加密成 ENC: 前缀，解密再剥掉。
// 与 channel_monitor_duplicate_test.go 里的做法一致，测试里不引入真实密钥。
type modelHealthEncryptor struct{}

func (modelHealthEncryptor) Encrypt(plaintext string) (string, error) {
	return "ENC:" + plaintext, nil
}

func (modelHealthEncryptor) Decrypt(ciphertext string) (string, error) {
	return strings.TrimPrefix(ciphertext, "ENC:"), nil
}

const (
	modelHealthTestMonitorID = int64(7)
	modelHealthTestPrimary   = "gpt-5.4"
	modelHealthTestExtra     = "gpt-5.4-mini"
	modelHealthTestProbeKey  = "sk-probe-secret"
)

// setupModelHealthRouter 造一个只有 model-health 与 :id 两条路由的路由器。
func setupModelHealthRouter(t *testing.T) (*gin.Engine, *modelHealthRepoStub) {
	t.Helper()
	now := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	repo := &modelHealthRepoStub{
		monitors: []*service.ChannelMonitor{{
			ID:           modelHealthTestMonitorID,
			Name:         "openai-官方",
			Provider:     service.MonitorProviderOpenAI,
			Platform:     "openai",
			Endpoint:     "https://api.openai.com",
			APIKey:       "sk-monitor-own-key", // 渠道自己的明文 key（service 读出来时在这一层已是明文）
			PrimaryModel: modelHealthTestPrimary,
			ExtraModels:  []string{modelHealthTestExtra},
			Enabled:      true,
		}},
		probes: map[int64][]service.ModelProbe{
			modelHealthTestMonitorID: {{
				Model:    modelHealthTestExtra,
				Provider: "openai",
				Endpoint: "https://api.openai.com",
				APIKey:   "ENC:" + modelHealthTestProbeKey, // 仓库里存的是密文
			}},
		},
		// 主模型有历史：10 次里 9 次成功；附加模型一条历史都没有。
		aggs: map[int64][]service.ModelHealthAggregate{
			modelHealthTestMonitorID: {{
				Model:     modelHealthTestPrimary,
				Status:    service.MonitorStatusOperational,
				LatencyMs: modelHealthIntPtr(420),
				Total:     10,
				OK:        9,
				CheckedAt: now,
			}},
		},
	}
	monitorService := service.NewChannelMonitorService(repo, modelHealthEncryptor{})
	handler := NewChannelMonitorHandler(monitorService, nil)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	// 注册顺序与 routes/admin.go 保持一致：静态路径必须排在 /:id 前面。
	router.GET("/api/v1/admin/channel-monitors/model-health", handler.ModelHealth)
	router.GET("/api/v1/admin/channel-monitors/:id", handler.Get)
	router.PUT("/api/v1/admin/channel-monitors/:id", handler.Update)
	return router, repo
}

// modelHealthIntPtr 单独起个名字：本包里 channel_handler_test.go 已经有一个 intPtr。
func modelHealthIntPtr(v int) *int { return &v }

// jsonBlob 是接口统一的响应外壳（response.Success 的格式）。
type jsonBlob struct {
	Code int             `json:"code"`
	Data json.RawMessage `json:"data"`
}

func TestModelHealthReturnsEveryModelWithUnknownState(t *testing.T) {
	router, _ := setupModelHealthRouter(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/channel-monitors/model-health?window=24h", nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var body struct {
		Code int `json:"code"`
		Data struct {
			WindowSeconds int64 `json:"window_seconds"`
			Items         []struct {
				MonitorID      int64    `json:"monitor_id"`
				MonitorName    string   `json:"monitor_name"`
				Platform       string   `json:"platform"`
				Model          string   `json:"model"`
				Status         string   `json:"status"`
				LatencyMs      *int     `json:"latency_ms"`
				SuccessRate    *float64 `json:"success_rate"`
				SampleCount    int      `json:"sample_count"`
				HasCustomProbe bool     `json:"has_custom_probe"`
				CheckedAt      *string  `json:"checked_at"`
			} `json:"items"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Equal(t, int64(86400), body.Data.WindowSeconds)
	require.Len(t, body.Data.Items, 2, "主模型 + 附加模型都要有一行")

	primary := body.Data.Items[0]
	require.Equal(t, modelHealthTestPrimary, primary.Model)
	require.Equal(t, service.MonitorStatusOperational, primary.Status)
	require.Equal(t, "openai-官方", primary.MonitorName)
	require.Equal(t, "openai", primary.Platform)
	require.NotNil(t, primary.LatencyMs)
	require.Equal(t, 420, *primary.LatencyMs)
	require.NotNil(t, primary.SuccessRate)
	require.InDelta(t, 90.0, *primary.SuccessRate, 0.001)
	require.Equal(t, 10, primary.SampleCount)
	require.False(t, primary.HasCustomProbe)
	require.NotNil(t, primary.CheckedAt)

	extra := body.Data.Items[1]
	require.Equal(t, modelHealthTestExtra, extra.Model)
	require.True(t, extra.HasCustomProbe, "该模型有专属探针")
	require.Equal(t, "", extra.Status, "没有历史时 status 必须是空串（未知），不能是 failed")
	require.Nil(t, extra.SuccessRate, "没有样本时 success_rate 必须是 null，前端才不会显示 0%")
	require.Zero(t, extra.SampleCount)
	require.Nil(t, extra.CheckedAt)
}

func TestModelHealthNeverLeaksPlaintextProbeKey(t *testing.T) {
	router, _ := setupModelHealthRouter(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/channel-monitors/model-health", nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.NotContains(t, recorder.Body.String(), modelHealthTestProbeKey)
	require.NotContains(t, recorder.Body.String(), "ENC:")
}

func TestChannelMonitorDetailMasksModelProbeKey(t *testing.T) {
	router, _ := setupModelHealthRouter(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/admin/channel-monitors/7", nil)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	body := recorder.Body.String()
	require.NotContains(t, body, modelHealthTestProbeKey, "明文 key 绝不能出现在响应里")
	require.NotContains(t, body, "ENC:", "密文也不该回给前端")
	require.Contains(t, body, `"api_key_masked":"sk-p***"`)
	require.Contains(t, body, `"platform":"openai"`)
	require.Contains(t, body, `"has_custom_probe":true`)
}

func TestUpdatePlatformAndModelProbesEncryptsKey(t *testing.T) {
	router, repo := setupModelHealthRouter(t)
	payload := `{"platform":"deepseek","model_probes":[{"model":"gpt-5.4-mini","provider":"openai",` +
		`"endpoint":"https://api.openai.com","api_key":"sk-new-secret"}]}`
	request := httptest.NewRequest(http.MethodPut, "/api/v1/admin/channel-monitors/7", strings.NewReader(payload))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.NotContains(t, recorder.Body.String(), "sk-new-secret", "保存成功后的响应也不能回明文 key")
	require.Contains(t, recorder.Body.String(), `"api_key_masked":"sk-n***"`)

	saved := repo.saved[modelHealthTestMonitorID]
	require.Len(t, saved, 1)
	require.Equal(t, modelHealthTestExtra, saved[0].Model)
	require.Equal(t, "ENC:sk-new-secret", saved[0].APIKey, "落库前必须已经加密")

	require.Equal(t, "deepseek", repo.monitors[0].Platform, "平台要真的写到渠道上")
}

func TestUpdateRejectsProbeForModelNotInMonitor(t *testing.T) {
	router, repo := setupModelHealthRouter(t)
	payload := `{"model_probes":[{"model":"not-configured","api_key":"sk-x"}]}`
	request := httptest.NewRequest(http.MethodPut, "/api/v1/admin/channel-monitors/7", strings.NewReader(payload))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusBadRequest, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "CHANNEL_MONITOR_MODEL_PROBE_UNKNOWN_MODEL")
	require.Empty(t, repo.saved[modelHealthTestMonitorID], "校验失败时不能把探针写进去")
}

func TestUpdateWithoutModelProbesKeepsExistingProbes(t *testing.T) {
	router, repo := setupModelHealthRouter(t)
	request := httptest.NewRequest(http.MethodPut, "/api/v1/admin/channel-monitors/7", strings.NewReader(`{"name":"改个名"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Nil(t, repo.saved[modelHealthTestMonitorID], "没传 model_probes 时不能动探针表")
}

func TestParseModelHealthWindow(t *testing.T) {
	cases := []struct {
		raw  string
		want time.Duration
	}{
		{"", service.MonitorModelHealthDefaultWindow},
		{"24h", 24 * time.Hour},
		{"7d", 7 * 24 * time.Hour},
		{"5m", 15 * time.Minute},           // 小于下限 15 分钟被抬到 15 分钟
		{"100d", 30 * 24 * time.Hour},     // 超过上限 30 天被压到 30 天
		{"garbage", service.MonitorModelHealthDefaultWindow},
	}
	for _, c := range cases {
		require.Equal(t, c.want, parseModelHealthWindow(c.raw), "raw=%q", c.raw)
	}
}
