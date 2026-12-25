//go:build unit

package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyAuthPinnedAccountHeaderBoundary(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const (
		probeGroupID  int64 = 99
		normalGroupID int64 = 2
	)

	makeKey := func(id int64, groupID *int64) *service.APIKey {
		var group *service.Group
		if groupID != nil {
			group = &service.Group{
				ID:       *groupID,
				Name:     "group",
				Platform: service.PlatformOpenAI,
				Status:   service.StatusActive,
			}
		}
		return &service.APIKey{
			ID:      id,
			UserID:  10,
			Key:     "sk-test",
			Status:  service.StatusActive,
			GroupID: groupID,
			Group:   group,
			User: &service.User{
				ID:          10,
				Email:       "user@example.com",
				Role:        service.RoleUser,
				Status:      service.StatusActive,
				Balance:     100,
				Concurrency: 5,
			},
		}
	}

	probeGID := probeGroupID
	normalGID := normalGroupID

	cases := []struct {
		name           string
		method         string
		runMode        string
		probeCfgID     int64
		apiKey         *service.APIKey
		headerValues   []string
		wantStatus     int
		wantPinnedID   int64
		wantPinnedFlag bool
	}{
		{
			name:           "feature disabled normal key without header passes",
			runMode:        config.RunModeStandard,
			probeCfgID:     0,
			apiKey:         makeKey(1, &normalGID),
			wantStatus:     http.StatusOK,
			wantPinnedID:   0,
			wantPinnedFlag: false,
		},
		{
			name:         "feature disabled rejects header with 403",
			runMode:      config.RunModeStandard,
			probeCfgID:   0,
			apiKey:       makeKey(1, &normalGID),
			headerValues: []string{"42"},
			wantStatus:   http.StatusForbidden,
		},
		{
			name:         "feature disabled rejects empty header with 403",
			runMode:      config.RunModeStandard,
			probeCfgID:   0,
			apiKey:       makeKey(1, &normalGID),
			headerValues: []string{""},
			wantStatus:   http.StatusForbidden,
		},
		{
			name:           "normal group key without header passes unchanged",
			runMode:        config.RunModeStandard,
			probeCfgID:     probeGroupID,
			apiKey:         makeKey(2, &normalGID),
			wantStatus:     http.StatusOK,
			wantPinnedID:   0,
			wantPinnedFlag: false,
		},
		{
			name:         "normal group key with pinned header rejected 403",
			runMode:      config.RunModeStandard,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(2, &normalGID),
			headerValues: []string{"42"},
			wantStatus:   http.StatusForbidden,
		},
		{
			name:         "normal group key with empty header rejected 403 on HTTP",
			runMode:      config.RunModeStandard,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(2, &normalGID),
			headerValues: []string{""},
			wantStatus:   http.StatusForbidden,
		},
		{
			name:         "normal group key with whitespace header rejected 403 on WS GET",
			method:       http.MethodGet,
			runMode:      config.RunModeStandard,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(2, &normalGID),
			headerValues: []string{"   "},
			wantStatus:   http.StatusForbidden,
		},
		{
			name:         "ungrouped key with pinned header rejected 403",
			runMode:      config.RunModeStandard,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(3, nil),
			headerValues: []string{"42"},
			wantStatus:   http.StatusForbidden,
		},
		{
			name:           "probe group key with valid pinned account id passes and attaches ctx",
			runMode:        config.RunModeStandard,
			probeCfgID:     probeGroupID,
			apiKey:         makeKey(4, &probeGID),
			headerValues:   []string{" 202 "},
			wantStatus:     http.StatusOK,
			wantPinnedID:   202,
			wantPinnedFlag: true,
		},
		{
			name:           "probe group key without header passes without pinned ctx",
			runMode:        config.RunModeStandard,
			probeCfgID:     probeGroupID,
			apiKey:         makeKey(4, &probeGID),
			wantStatus:     http.StatusOK,
			wantPinnedID:   0,
			wantPinnedFlag: false,
		},
		{
			name:         "probe group key with empty header rejected 400 on HTTP",
			runMode:      config.RunModeStandard,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(4, &probeGID),
			headerValues: []string{""},
			wantStatus:   http.StatusBadRequest,
		},
		{
			name:         "probe group key with whitespace header rejected 400 on WS GET",
			method:       http.MethodGet,
			runMode:      config.RunModeStandard,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(4, &probeGID),
			headerValues: []string{"   "},
			wantStatus:   http.StatusBadRequest,
		},
		{
			name:         "probe group key with duplicate headers rejected 400",
			runMode:      config.RunModeStandard,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(4, &probeGID),
			headerValues: []string{"15", "16"},
			wantStatus:   http.StatusBadRequest,
		},
		{
			name:         "probe group key with non-numeric header rejected 400",
			runMode:      config.RunModeStandard,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(4, &probeGID),
			headerValues: []string{"abc"},
			wantStatus:   http.StatusBadRequest,
		},
		{
			name:         "probe group key with zero id rejected 400",
			runMode:      config.RunModeStandard,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(4, &probeGID),
			headerValues: []string{"0"},
			wantStatus:   http.StatusBadRequest,
		},
		{
			name:         "probe group key with negative id rejected 400",
			runMode:      config.RunModeStandard,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(4, &probeGID),
			headerValues: []string{"-5"},
			wantStatus:   http.StatusBadRequest,
		},
		{
			name:           "simple mode also enforces probe group pinning",
			runMode:        config.RunModeSimple,
			probeCfgID:     probeGroupID,
			apiKey:         makeKey(5, &probeGID),
			headerValues:   []string{"77"},
			wantStatus:     http.StatusOK,
			wantPinnedID:   77,
			wantPinnedFlag: true,
		},
		{
			name:         "simple mode rejects non-probe key with pinned header",
			runMode:      config.RunModeSimple,
			probeCfgID:   probeGroupID,
			apiKey:       makeKey(6, &normalGID),
			headerValues: []string{"77"},
			wantStatus:   http.StatusForbidden,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				RunMode: tc.runMode,
				Gateway: config.GatewayConfig{
					ProbeGroupID: tc.probeCfgID,
				},
			}
			repo := &stubApiKeyRepo{
				getByKey: func(context.Context, string) (*service.APIKey, error) {
					return tc.apiKey, nil
				},
			}
			svc := service.NewAPIKeyService(repo, nil, nil, nil, nil, nil, cfg)

			var gotID int64
			var gotOK bool
			r := gin.New()
			r.Use(gin.HandlerFunc(NewAPIKeyAuthMiddleware(svc, nil, cfg)))
			handler := func(c *gin.Context) {
				gotID, gotOK = service.PinnedAccountIDFromContext(c.Request.Context())
				c.Status(http.StatusOK)
			}
			r.POST("/v1/responses", handler)
			r.GET("/v1/responses", handler)

			method := tc.method
			if method == "" {
				method = http.MethodPost
			}
			w := httptest.NewRecorder()
			req := httptest.NewRequest(method, "/v1/responses", nil)
			req.Header.Set("Authorization", "Bearer sk-test")
			for _, v := range tc.headerValues {
				req.Header.Add(service.PinnedAccountHeader, v)
			}
			r.ServeHTTP(w, req)

			require.Equal(t, tc.wantStatus, w.Code, "body=%s", w.Body.String())
			if tc.wantStatus == http.StatusOK {
				require.Equal(t, tc.wantPinnedFlag, gotOK)
				require.Equal(t, tc.wantPinnedID, gotID)
			}
		})
	}
}
