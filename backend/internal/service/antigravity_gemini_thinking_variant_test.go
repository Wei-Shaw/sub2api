package service

import (
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/stretchr/testify/require"
)

func newAntigravityAccountWithMapping(mapping map[string]string) *Account {
	mappingAny := make(map[string]any, len(mapping))
	for k, v := range mapping {
		mappingAny[k] = v
	}
	return &Account{
		ID:       1,
		Name:     "ag",
		Platform: PlatformAntigravity,
		Credentials: map[string]any{
			"model_mapping": mappingAny,
		},
	}
}

func TestGeminiThinkingLevelFromBody(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"empty body", ``, "high"},
		{"no thinkingConfig", `{"contents":[]}`, "high"},
		{"budget -1 dynamic", `{"generationConfig":{"thinkingConfig":{"thinkingBudget":-1}}}`, "high"},
		{"budget 0 off", `{"generationConfig":{"thinkingConfig":{"thinkingBudget":0}}}`, "low"},
		{"budget 1000 (agy low)", `{"generationConfig":{"thinkingConfig":{"thinkingBudget":1000}}}`, "low"},
		{"budget 4000 (agy medium)", `{"generationConfig":{"thinkingConfig":{"thinkingBudget":4000}}}`, "medium"},
		{"budget 24576", `{"generationConfig":{"thinkingConfig":{"thinkingBudget":24576}}}`, "high"},
		{"thinkingLevel wins over budget", `{"generationConfig":{"thinkingConfig":{"thinkingBudget":24576,"thinkingLevel":"low"}}}`, "low"},
		{"thinkingLevel minimal", `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"MINIMAL"}}}`, "low"},
		{"thinkingLevel medium", `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"MEDIUM"}}}`, "medium"},
		{"thinkingLevel xhigh", `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"XHIGH"}}}`, "xhigh"},
		{"thinkingLevel max", `{"generationConfig":{"thinkingConfig":{"thinkingLevel":"MAX"}}}`, "xhigh"},
		{"invalid json", `{"generationConfig":`, "high"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, geminiThinkingLevelFromBody([]byte(tt.body)))
		})
	}
}

func TestResolveGeminiThinkingVariant(t *testing.T) {
	// 与生产 Antigravity 账号从上游同步来的目录一致：只有带后缀的变体，没有裸名。
	catalog := map[string]string{
		"gemini-3.8-flash-low":    "gemini-3.8-flash-low",
		"gemini-3.8-flash-medium": "gemini-3.8-flash-medium",
		"gemini-3.8-flash-high":   "gemini-3.8-flash-high",
		"gemini-3.8-flash-tiered": "gemini-3.8-flash-tiered",
		"gemini-3.6-flash-high":   "gemini-3.6-flash-high",
		"gemini-3.1-pro-high":     "gemini-3.1-pro-high",
		"gemini-2.5-flash":        "gemini-2.5-flash",
	}
	budget := func(v string) []byte {
		return []byte(`{"contents":[],"generationConfig":{"thinkingConfig":{"thinkingBudget":` + v + `}}}`)
	}

	tests := []struct {
		name      string
		mapping   map[string]string
		model     string
		body      []byte
		want      string
		wantMatch bool
	}{
		{"agy high (-1) -> -high", catalog, "gemini-3.8-flash", budget("-1"), "gemini-3.8-flash-high", true},
		{"agy medium (4000) -> -medium", catalog, "gemini-3.8-flash", budget("4000"), "gemini-3.8-flash-medium", true},
		{"agy low (1000) -> -low", catalog, "gemini-3.8-flash", budget("1000"), "gemini-3.8-flash-low", true},
		{"models/ prefix stripped", catalog, "models/gemini-3.8-flash", budget("1000"), "gemini-3.8-flash-low", true},
		{"no thinkingConfig -> -high", catalog, "gemini-3.8-flash", []byte(`{"contents":[]}`), "gemini-3.8-flash-high", true},
		{"only -high exists: low request degrades to high", map[string]string{
			"gemini-3.5-flash-high": "gemini-3.5-flash-high",
		}, "gemini-3.5-flash", budget("1000"), "gemini-3.5-flash-high", true},
		// gemini-3.6/3.7/3.8-flash 的四个变体会被 resolveModelMapping 自动补齐（存量显式映射账号的兼容透传）。
		{"injected default variants are usable", catalog, "gemini-3.6-flash", budget("1000"), "gemini-3.6-flash-low", true},
		{"already suffixed: untouched", catalog, "gemini-3.8-flash-low", budget("-1"), "", false},
		{"bare name explicitly mapped: untouched", catalog, "gemini-2.5-flash", budget("-1"), "", false},
		{"no variants in mapping: untouched", catalog, "gemini-9.9-flash", budget("-1"), "", false},
		{"non-gemini model: untouched", catalog, "claude-sonnet-4-6", budget("-1"), "", false},
		{"explicit bare alias wins over variants", map[string]string{
			"gemini-3.8-flash":      "gemini-3.8-flash-tiered",
			"gemini-3.8-flash-high": "gemini-3.8-flash-high",
		}, "gemini-3.8-flash", budget("-1"), "", false},
		{"variant value is itself a mapping target", map[string]string{
			"gemini-3.8-flash-high": "gemini-3.8-flash-tiered",
		}, "gemini-3.8-flash", budget("-1"), "gemini-3.8-flash-tiered", true},
		// 前端持久化的默认目录含裸名自映射；-low 由默认透传补齐，按预算命中。
		{"persisted default bare identity passthrough still resolves when variants exist", map[string]string{
			"gemini-3.8-flash":      "gemini-3.8-flash",
			"gemini-3.8-flash-high": "gemini-3.8-flash-high",
		}, "gemini-3.8-flash", budget("1000"), "gemini-3.8-flash-low", true},
		{"bare identity passthrough resolves a configured variant outside the default passthroughs", map[string]string{
			"gemini-3.5-flash":      "gemini-3.5-flash",
			"gemini-3.5-flash-high": "gemini-3.5-flash-high",
		}, "gemini-3.5-flash", budget("1000"), "gemini-3.5-flash-high", true},
		{"wildcard mapping does not fabricate variants for non-tiered bare model", map[string]string{
			"gemini-2.5*": "gemini-2.5-flash",
		}, "gemini-2.5-flash", budget("-1"), "", false},
		{"bare model absent from whitelist: configured variant still resolved", map[string]string{
			"gemini-3.7-flash-medium": "gemini-3.7-flash-medium",
		}, "gemini-3.7-flash", budget("4000"), "gemini-3.7-flash-medium", true},
		// 空 credentials 映射保留默认目录兼容行为。
		{"empty mapping falls back to default catalog", map[string]string{}, "gemini-3.8-flash", budget("-1"), "gemini-3.8-flash-high", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			account := newAntigravityAccountWithMapping(tt.mapping)
			got, matched := resolveGeminiThinkingVariant(account, tt.model, tt.body)
			require.Equal(t, tt.wantMatch, matched)
			require.Equal(t, tt.want, got)
		})
	}

	t.Run("nil account", func(t *testing.T) {
		got, matched := resolveGeminiThinkingVariant(nil, "gemini-3.8-flash", budget("-1"))
		require.False(t, matched)
		require.Empty(t, got)
	})
}

func TestGeminiThinkingLevelFromClaudeThinking(t *testing.T) {
	tests := []struct {
		name     string
		thinking *antigravity.ThinkingConfig
		want     string
	}{
		{"nil thinking", nil, "high"},
		{"disabled", &antigravity.ThinkingConfig{Type: "disabled"}, "low"},
		{"enabled without budget", &antigravity.ThinkingConfig{Type: "enabled"}, "high"},
		{"budget 1024 -> low", &antigravity.ThinkingConfig{Type: "enabled", BudgetTokens: 1024}, "low"},
		{"budget 4000 -> medium", &antigravity.ThinkingConfig{Type: "enabled", BudgetTokens: 4000}, "medium"},
		{"budget 20000 -> high", &antigravity.ThinkingConfig{Type: "enabled", BudgetTokens: 20000}, "high"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, geminiThinkingLevelFromClaudeThinking(tt.thinking))
		})
	}
}

// 锁定线上 404 回归：Chat Completions / Messages 兼容层收到裸 Gemini 模型名时，
// 必须和 Gemini 原生路径一样解析到带后缀的上游变体，而不是把裸名透传给上游。
func TestResolveGeminiThinkingVariantForLevel_CompatPathResolvesBareModel(t *testing.T) {
	catalog := map[string]string{
		"gemini-3.8-flash-low":    "gemini-3.8-flash-low",
		"gemini-3.8-flash-medium": "gemini-3.8-flash-medium",
		"gemini-3.8-flash-high":   "gemini-3.8-flash-high",
	}
	account := newAntigravityAccountWithMapping(catalog)

	for _, tc := range []struct{ level, want string }{
		{"low", "gemini-3.8-flash-low"},
		{"medium", "gemini-3.8-flash-medium"},
		{"high", "gemini-3.8-flash-high"},
		{"", "gemini-3.8-flash-high"},
	} {
		t.Run("level="+tc.level, func(t *testing.T) {
			got, matched := resolveGeminiThinkingVariantForLevel(account, "gemini-3.8-flash", tc.level)
			require.True(t, matched)
			require.Equal(t, tc.want, got)
		})
	}

	t.Run("already suffixed model is untouched", func(t *testing.T) {
		got, matched := resolveGeminiThinkingVariantForLevel(account, "gemini-3.8-flash-high", "low")
		require.False(t, matched)
		require.Empty(t, got)
	})
}

// 同一请求无论走 Gemini 原生还是兼容层，都必须落到同一个上游变体。
func TestGeminiThinkingLevel_NativeAndCompatAgree(t *testing.T) {
	native := geminiThinkingLevelFromBody([]byte(`{"generationConfig":{"thinkingConfig":{"thinkingBudget":4000}}}`))
	compat := geminiThinkingLevelFromClaudeThinking(&antigravity.ThinkingConfig{Type: "enabled", BudgetTokens: 4000})
	require.Equal(t, native, compat)
}

// 回归锁：裸名解析必须发生在 getMappedModel 这一层，从而覆盖全部 Antigravity
// 转发入口（/v1beta 原生、/v1/chat/completions、/v1/messages）以及账号测试。
// 早前只在单个入口打补丁，导致 /v1/messages 仍把裸名透传给上游并触发
// 404 "Requested entity was not found."
func TestGetMappedModelResolvesBareGeminiModelForAllEntrypoints(t *testing.T) {
	svc := &AntigravityGatewayService{}
	account := newAntigravityAccountWithMapping(map[string]string{
		"gemini-3.8-flash-low":    "gemini-3.8-flash-low",
		"gemini-3.8-flash-medium": "gemini-3.8-flash-medium",
		"gemini-3.8-flash-high":   "gemini-3.8-flash-high",
	})

	t.Run("default entrypoint falls back to high", func(t *testing.T) {
		require.Equal(t, "gemini-3.8-flash-high", svc.getMappedModel(account, "gemini-3.8-flash"))
	})

	t.Run("caller supplied level wins", func(t *testing.T) {
		require.Equal(t, "gemini-3.8-flash-low",
			svc.getMappedModelForThinkingLevel(account, "gemini-3.8-flash", "low"))
		require.Equal(t, "gemini-3.8-flash-medium",
			svc.getMappedModelForThinkingLevel(account, "gemini-3.8-flash", "medium"))
	})

	t.Run("models/ prefix is handled", func(t *testing.T) {
		require.Equal(t, "gemini-3.8-flash-high", svc.getMappedModel(account, "models/gemini-3.8-flash"))
	})

	t.Run("suffixed model keeps normal mapping", func(t *testing.T) {
		require.Equal(t, "gemini-3.8-flash-low", svc.getMappedModel(account, "gemini-3.8-flash-low"))
	})

	t.Run("unsupported model still reports unsupported", func(t *testing.T) {
		require.Empty(t, svc.getMappedModel(account, "gemini-9.9-flash"))
	})
}

// AGY Desktop / CC Switch 按教程把档位写进模型 ID（gemini-4-neon-medium、gemini-4-neon-xhigh …），
// 并在 generationConfig.thinkingConfig 里带上同档位。已带档位后缀的 ID（含 -xhigh）必须原样转发，
// 不能被当作裸名再次解析或被 body 里的 thinkingConfig 改写到其他档位。
func TestGetMappedModelKeepsSuffixedGemini4TierIDs(t *testing.T) {
	svc := &AntigravityGatewayService{}
	account := newAntigravityAccountWithMapping(map[string]string{
		"gemini-4-neon-low":       "gemini-4-neon-low",
		"gemini-4-neon-medium":    "gemini-4-neon-medium",
		"gemini-4-neon-high":      "gemini-4-neon-high",
		"gemini-4-neon-xhigh":     "gemini-4-neon-xhigh",
		"gemini-4-carbon-low":     "gemini-4-carbon-low",
		"gemini-4-carbon-medium":  "gemini-4-carbon-medium",
		"gemini-4-carbon-high":    "gemini-4-carbon-high",
		"gemini-4-hydrogen-xhigh": "gemini-4-hydrogen-xhigh",
	})

	for _, model := range []string{
		"gemini-4-neon-low", "gemini-4-neon-medium", "gemini-4-neon-high", "gemini-4-neon-xhigh",
		"gemini-4-carbon-low", "gemini-4-carbon-medium", "gemini-4-carbon-high", "gemini-4-hydrogen-xhigh",
	} {
		t.Run(model, func(t *testing.T) {
			require.True(t, hasGeminiThinkingVariantSuffix(model))
			for _, body := range []string{
				``,
				`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"low"}}}`,
				`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"high"}}}`,
				`{"generationConfig":{"thinkingConfig":{"thinkingBudget":-1}}}`,
			} {
				require.Equal(t, model,
					svc.getMappedModelForThinkingLevel(account, model, geminiThinkingLevelFromBody([]byte(body))))
			}
		})
	}

	t.Run("bare neon still resolves through the tier catalog", func(t *testing.T) {
		require.Equal(t, "gemini-4-neon-medium", svc.getMappedModelForThinkingLevel(account, "gemini-4-neon", "medium"))
		// 裸名解析不会因为目录里有 -xhigh 而主动升档。
		require.Equal(t, "gemini-4-neon-high", svc.getMappedModelForThinkingLevel(account, "gemini-4-neon", "high"))
		// 显式请求 thinkingLevel=XHIGH 或 compat output_config.effort=xhigh/max 时命中 -xhigh；
		// 目标模型无 -xhigh 变体时自动降级到 -high。
		require.Equal(t, "gemini-4-neon-xhigh",
			svc.getMappedModelForThinkingLevel(account, "gemini-4-neon",
				geminiThinkingLevelFromBody([]byte(`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"XHIGH"}}}`))))
		require.Equal(t, "gemini-4-neon-xhigh",
			svc.getMappedModelForThinkingLevel(account, "gemini-4-neon",
				geminiThinkingLevelFromClaudeBody([]byte(`{"output_config":{"effort":"xhigh"}}`), nil)))
		require.Equal(t, "gemini-4-neon-low",
			svc.getMappedModelForThinkingLevel(account, "gemini-4-neon",
				geminiThinkingLevelFromClaudeBody([]byte(`{"thinking":{"type":"disabled"},"output_config":{"effort":"xhigh"}}`), &antigravity.ThinkingConfig{Type: "disabled"})))
		require.Equal(t, "gemini-4-carbon-high",
			svc.getMappedModelForThinkingLevel(account, "gemini-4-carbon",
				geminiThinkingLevelFromBody([]byte(`{"generationConfig":{"thinkingConfig":{"thinkingLevel":"XHIGH"}}}`))))
	})
}

func TestTrimGeminiThinkingTierSuffix(t *testing.T) {
	tests := []struct {
		model    string
		wantBase string
		wantOK   bool
	}{
		{"gemini-4-neon-xhigh", "gemini-4-neon", true},
		{"gemini-4-neon-high", "gemini-4-neon", true},
		{"gemini-4-carbon-medium", "gemini-4-carbon", true},
		{"gemini-3.8-flash-tiered", "gemini-3.8-flash", true},
		{"Gemini-4-Neon-HIGH", "Gemini-4-Neon", true},
		{"gemini-4-neon", "gemini-4-neon", false},
		{"gemini-2.5-flash-lite", "gemini-2.5-flash-lite", false},
		{"-high", "-high", false},
	}
	for _, tt := range tests {
		t.Run(tt.model, func(t *testing.T) {
			base, ok := trimGeminiThinkingTierSuffix(tt.model)
			require.Equal(t, tt.wantOK, ok)
			require.Equal(t, tt.wantBase, base)
		})
	}
	require.True(t, geminiModelNameCarriesThinkingTier(" gemini-4-neon-xhigh "))
	require.False(t, geminiModelNameCarriesThinkingTier("gemini-4-carbon"))
}
