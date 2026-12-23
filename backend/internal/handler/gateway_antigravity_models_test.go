//go:build unit

package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	middleware2 "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type antigravityModelsListResponse struct {
	Object string `json:"object"`
	Data   []struct {
		ID          string `json:"id"`
		Type        string `json:"type"`
		DisplayName string `json:"display_name"`
		CreatedAt   string `json:"created_at"`
	} `json:"data"`
}

func TestAntigravityModels_ListsExplicitMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(61)
	account := service.Account{
		ID:          1,
		Platform:    service.PlatformAntigravity,
		Status:      service.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"model_mapping": map[string]any{
				"claude-sonnet-4-6": "claude-sonnet-4-6",
				"custom-alias":      "gemini-3.8-flash-high",
			},
		},
	}
	account.SetUpstreamModelMetadataSnapshot(service.UpstreamModelMetadataSnapshot{
		Models: map[string]service.UpstreamModelMetadata{
			"gemini-3.8-flash-high": {DisplayName: "Gemini 3.8 Flash High"},
		},
	})
	h := newAntigravityModelsHandlerForTest(groupID, account)

	got := getAntigravityModelsForTest(t, h, "/antigravity/v1/models", groupID, service.GroupModelAllowlist{})
	require.Equal(t, "list", got.Object)
	require.Equal(t, []string{"claude-sonnet-4-6", "custom-alias"}, antigravityModelIDsForTest(got))
	require.NotContains(t, antigravityModelIDsForTest(got), "gemini-3.6-flash")
	require.NotContains(t, antigravityModelIDsForTest(got), "gemini-2.5-flash")

	require.Equal(t, "model", got.Data[0].Type)
	require.Equal(t, "Claude Sonnet 4.6", got.Data[0].DisplayName)
	require.Equal(t, "2026-02-17T00:00:00Z", got.Data[0].CreatedAt)

	require.Equal(t, "model", got.Data[1].Type)
	require.Equal(t, "Gemini 3.8 Flash High", got.Data[1].DisplayName)
	require.Equal(t, "2024-01-01T00:00:00Z", got.Data[1].CreatedAt)
}

func TestAntigravityModels_FallsBackToDefaultModelsWithoutMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(62)
	h := newAntigravityModelsHandlerForTest(groupID, service.Account{
		ID:          2,
		Platform:    service.PlatformAntigravity,
		Status:      service.StatusActive,
		Schedulable: true,
	})

	got := getAntigravityModelsForTest(t, h, "/antigravity/models", groupID, service.GroupModelAllowlist{})
	require.Equal(t, "list", got.Object)
	require.Equal(t, defaultAntigravityModelIDsForTest(), antigravityModelIDsForTest(got))
	require.Equal(t, "model", got.Data[0].Type)
	require.NotEmpty(t, got.Data[0].DisplayName)
	require.NotEmpty(t, got.Data[0].CreatedAt)
}

func TestAntigravityModels_AllowlistFiltersConfiguredMapping(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(63)
	h := newAntigravityModelsHandlerForTest(groupID, service.Account{
		ID:          3,
		Platform:    service.PlatformAntigravity,
		Status:      service.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"model_mapping": map[string]any{
				"claude-sonnet-4-6": "claude-sonnet-4-6",
				"custom-alias":      "gemini-3.8-flash-high",
				"gemini-2.5-flash":  "gemini-2.5-flash",
			},
		},
	})

	got := getAntigravityModelsForTest(t, h, "/antigravity/models", groupID, service.GroupModelAllowlist{
		Enabled: true,
		Models:  []string{"gemini-2.5-flash", "custom-alias"},
	})
	require.Equal(t, "list", got.Object)
	require.Equal(t, []string{"custom-alias", "gemini-2.5-flash"}, antigravityModelIDsForTest(got))
}

func TestAntigravityModels_UnknownMappedIDUsesModelIDAsDisplayName(t *testing.T) {
	gin.SetMode(gin.TestMode)

	groupID := int64(64)
	h := newAntigravityModelsHandlerForTest(groupID, service.Account{
		ID:          4,
		Platform:    service.PlatformAntigravity,
		Status:      service.StatusActive,
		Schedulable: true,
		Credentials: map[string]any{
			"model_mapping": map[string]any{
				"brand-new-alias": "gemini-3.8-flash-high",
			},
		},
	})

	got := getAntigravityModelsForTest(t, h, "/antigravity/v1/models", groupID, service.GroupModelAllowlist{})
	require.Equal(t, []string{"brand-new-alias"}, antigravityModelIDsForTest(got))
	require.Equal(t, "brand-new-alias", got.Data[0].DisplayName)
	require.Equal(t, "model", got.Data[0].Type)
	require.Equal(t, "2024-01-01T00:00:00Z", got.Data[0].CreatedAt)
}

func newAntigravityModelsHandlerForTest(groupID int64, accounts ...service.Account) *GatewayHandler {
	repo := &geminiAllowlistAccountRepoStub{gatewayModelsAccountRepoStub: gatewayModelsAccountRepoStub{
		byGroup: map[int64][]service.Account{groupID: accounts},
	}}
	return &GatewayHandler{
		geminiCompatService: service.NewGeminiMessagesCompatService(repo, nil, nil, nil, nil, nil, nil, nil, nil),
	}
}

func getAntigravityModelsForTest(t *testing.T, h *GatewayHandler, path string, groupID int64, allowlist service.GroupModelAllowlist) antigravityModelsListResponse {
	t.Helper()

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodGet, path, nil)
	c.Set(string(middleware2.ContextKeyAPIKey), &service.APIKey{
		GroupID: &groupID,
		Group: &service.Group{
			ID:             groupID,
			Platform:       service.PlatformAntigravity,
			ModelAllowlist: allowlist,
		},
	})

	h.AntigravityModels(c)
	require.Equal(t, http.StatusOK, rec.Code)

	var got antigravityModelsListResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
	return got
}

func antigravityModelIDsForTest(got antigravityModelsListResponse) []string {
	ids := make([]string, 0, len(got.Data))
	for _, model := range got.Data {
		ids = append(ids, model.ID)
	}
	return ids
}

func defaultAntigravityModelIDsForTest() []string {
	models := antigravity.DefaultModels()
	ids := make([]string, 0, len(models))
	for _, model := range models {
		ids = append(ids, model.ID)
	}
	return ids
}
