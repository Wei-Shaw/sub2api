package handler

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCyberPolicyRequestBodyFallback(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	fallback := []byte("rewritten")
	require.Equal(t, "rewritten", cyberPolicyRequestBody(c, fallback))

	c.Set(cyberPolicyRequestBodyKey, 42)
	require.Equal(t, "rewritten", cyberPolicyRequestBody(c, fallback))

	c.Set(cyberPolicyRequestBodyKey, "")
	require.Empty(t, cyberPolicyRequestBody(c, fallback), "an empty original body is still a valid snapshot")
}

func TestCyberPolicyRecordsClientBodyBeforeGatewayRewrites(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, gateway := range []string{"openai", "generic", "delegated"} {
		t.Run(gateway, func(t *testing.T) {
			repo := &captureModerationRepo{}
			cm := service.NewContentModerationService(
				&staticHandlerSettingRepo{values: map[string]string{service.SettingKeyRiskControlEnabled: "true"}},
				repo, nil, nil, nil, nil, nil, nil,
			)
			t.Cleanup(cm.Stop)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
			original := `{"model":"public-model","messages":[{"role":"user","content":"original client question"}],"thinking":{"budget_tokens":12345}}`
			body := []byte(original)
			captureCyberPolicyRequestBody(c, body)
			body[0] = ' ' // An adapter may mutate the buffer after capture.
			rewritten := []byte(`{"model":"upstream-model","input":"rewritten question"}`)
			captureCyberPolicyRequestBody(c, rewritten) // Delegation cannot replace the snapshot.
			openAIHandler := &OpenAIGatewayHandler{contentModerationService: cm}
			genericHandler := &GatewayHandler{openAIHandler: openAIHandler}
			record := func() {
				switch gateway {
				case "openai":
					openAIHandler.recordCyberPolicyIfMarked(c, nil, nil, nil, "public-model", true, rewritten, service.ChannelUsageFields{}, "")
				case "generic":
					genericHandler.recordGatewayCyberPolicyIfMarked(c, nil, nil, nil, "public-model", true, rewritten, "", time.Time{}, service.ChannelUsageFields{})
				case "delegated":
					genericHandler.recordDelegatedCyberPolicyIfMarked(c, nil, nil, nil, "public-model", true, rewritten, service.ChannelUsageFields{})
				}
			}
			record()
			require.Empty(t, repo.snapshot(), "requests without an upstream cyber mark must not be recorded")
			service.MarkOpsCyberPolicy(c, service.CyberPolicyMark{Code: "cyber_policy", Message: "blocked", UpstreamStatus: 400})
			record()
			require.Eventually(t, func() bool { return len(repo.snapshot()) == 1 }, time.Second, time.Millisecond)
			log := repo.snapshot()[0]
			require.Equal(t, original, log.RequestBody)
			require.Contains(t, log.InputExcerpt, "original client question")
			require.NotContains(t, log.InputExcerpt, "rewritten question")
		})
	}
}
