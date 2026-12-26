package service

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/tidwall/gjson"
)

const (
	ZhipuAutoResetEnabledExtraKey     = "zhipu_auto_reset_enabled"
	ZhipuAutoReset5hThresholdExtraKey = "zhipu_auto_reset_5h_threshold"
	ZhipuAutoReset7dThresholdExtraKey = "zhipu_auto_reset_7d_threshold"
	ZhipuAutoReset5hDisabledExtraKey  = "zhipu_auto_reset_5h_disabled"
	ZhipuAutoReset7dDisabledExtraKey  = "zhipu_auto_reset_7d_disabled"
	ZhipuAutoResetStateExtraKey       = "zhipu_auto_reset_state"
	ZhipuFairUseLimitedAtExtraKey     = "zhipu_fair_use_limited_at"

	zhipuAutoResetDefaultThreshold = 1.0
	zhipuAutoResetMinimumThreshold = 0.001
	zhipuAutoResetFairUsePauseWin  = 24 * time.Hour
)

// ZhipuAutoResetConfig holds per-account automatic reset card configuration for
// Zhipu GLM Coding Plan accounts. Thresholds are stored as 0-1 ratios to match
// OpenAI auto-reset semantics and avoid mixing percentage and ratio units.
type ZhipuAutoResetConfig struct {
	Enabled     bool
	Threshold5h float64
	Threshold7d float64
	Disabled5h  bool
	Disabled7d  bool
}

// ResolveZhipuAutoResetConfig returns the effective auto-reset configuration.
// Ineligible and legacy accounts always default to Enabled=false.
func ResolveZhipuAutoResetConfig(account *Account) ZhipuAutoResetConfig {
	config := ZhipuAutoResetConfig{
		Threshold5h: zhipuAutoResetDefaultThreshold,
		Threshold7d: zhipuAutoResetDefaultThreshold,
	}
	if !isZhipuAutoResetAccount(account) || account.Extra == nil {
		return config
	}
	// Require a strict boolean so legacy strings or numbers cannot authorize card consumption.
	config.Enabled, _ = account.Extra[ZhipuAutoResetEnabledExtraKey].(bool)
	config.Disabled5h = resolveAccountExtraBool(account.Extra, ZhipuAutoReset5hDisabledExtraKey)
	config.Disabled7d = resolveAccountExtraBool(account.Extra, ZhipuAutoReset7dDisabledExtraKey)
	if value, ok := resolveAccountExtraNumber(account.Extra, ZhipuAutoReset5hThresholdExtraKey); ok && isValidZhipuAutoResetThreshold(value) {
		config.Threshold5h = value
	}
	if value, ok := resolveAccountExtraNumber(account.Extra, ZhipuAutoReset7dThresholdExtraKey); ok && isValidZhipuAutoResetThreshold(value) {
		config.Threshold7d = value
	}
	return config
}

func isZhipuAutoResetAccount(account *Account) bool {
	return account != nil && !account.IsShadow() && account.Type == AccountTypeAPIKey && validateZhipuResetAccount(account) == nil
}

func accountBaseURLFromCredentials(credentials map[string]any) string {
	if len(credentials) == 0 {
		return ""
	}
	protocol, _ := credentials["api_protocol"].(string)
	if strings.TrimSpace(protocol) == APIProtocolAdaptive {
		if baseURLs, ok := credentials["api_base_urls"].(map[string]any); ok {
			if raw, ok := baseURLs[APIProtocolChatCompletions].(string); ok && strings.TrimSpace(raw) != "" {
				return strings.TrimSpace(raw)
			}
		}
	}
	if raw, ok := credentials["base_url"].(string); ok {
		return strings.TrimSpace(raw)
	}
	return ""
}

func isZhipuAutoResetEligible(platform, accountType string, isShadow bool, credentials map[string]any) bool {
	if platform != PlatformZhipu || accountType != AccountTypeAPIKey || isShadow {
		return false
	}
	mode, _ := credentials["account_mode"].(string)
	if strings.TrimSpace(mode) != AccountModeCoding {
		return false
	}
	return zhipuQuotaHost(accountBaseURLFromCredentials(credentials)) == zhipuResetSupportedHost
}

// normalizeZhipuAutoResetExtra validates admin-supplied auto-reset keys and
// strips service-managed runtime keys from extra.
func normalizeZhipuAutoResetExtra(platform, accountType string, isShadow bool, credentials, extra map[string]any) (map[string]any, error) {
	if extra == nil {
		return nil, nil
	}
	normalized := cloneZhipuAutoResetExtra(extra)
	delete(normalized, ZhipuAutoResetStateExtraKey)
	delete(normalized, ZhipuFairUseLimitedAtExtraKey)

	_, hasEnabled := normalized[ZhipuAutoResetEnabledExtraKey]
	_, has5h := normalized[ZhipuAutoReset5hThresholdExtraKey]
	_, has7d := normalized[ZhipuAutoReset7dThresholdExtraKey]
	_, hasDisabled5h := normalized[ZhipuAutoReset5hDisabledExtraKey]
	_, hasDisabled7d := normalized[ZhipuAutoReset7dDisabledExtraKey]
	if !hasEnabled && !has5h && !has7d && !hasDisabled5h && !hasDisabled7d {
		return normalized, nil
	}
	if !isZhipuAutoResetEligible(platform, accountType, isShadow, credentials) {
		return nil, infraerrors.New(http.StatusBadRequest, "ZHIPU_AUTO_RESET_ACCOUNT_INVALID", "automatic reset cards are only supported for Zhipu GLM coding plan API key accounts on open.bigmodel.cn")
	}

	enabled := false
	if hasEnabled {
		value, ok := normalized[ZhipuAutoResetEnabledExtraKey].(bool)
		if !ok {
			return nil, infraerrors.New(http.StatusBadRequest, "ZHIPU_AUTO_RESET_ENABLED_INVALID", "zhipu_auto_reset_enabled must be a boolean")
		}
		enabled = value
	}
	for _, key := range []string{
		ZhipuAutoReset5hDisabledExtraKey,
		ZhipuAutoReset7dDisabledExtraKey,
	} {
		if value, ok := normalized[key]; ok {
			if _, valid := value.(bool); !valid {
				return nil, infraerrors.Newf(http.StatusBadRequest, "ZHIPU_AUTO_RESET_CONDITION_INVALID", "%s must be a boolean", key)
			}
		}
	}
	if enabled && normalized[ZhipuAutoReset5hDisabledExtraKey] == true && normalized[ZhipuAutoReset7dDisabledExtraKey] == true {
		return nil, infraerrors.New(http.StatusBadRequest, "ZHIPU_AUTO_RESET_CONDITION_REQUIRED", "at least one automatic reset card condition must be selected")
	}
	for _, key := range []string{
		ZhipuAutoReset5hThresholdExtraKey,
		ZhipuAutoReset7dThresholdExtraKey,
	} {
		raw, ok := normalized[key]
		if !ok {
			if enabled {
				normalized[key] = zhipuAutoResetDefaultThreshold
			}
			continue
		}
		value, valid := parseZhipuAutoResetThreshold(raw)
		if !valid || !isValidZhipuAutoResetThreshold(value) {
			return nil, infraerrors.Newf(http.StatusBadRequest, "ZHIPU_AUTO_RESET_THRESHOLD_INVALID", "%s must be between 0.001 and 1.0", key)
		}
		normalized[key] = value
	}
	return normalized, nil
}

func stripZhipuAutoResetManagedExtra(extra map[string]any, stripConfig bool) map[string]any {
	if extra == nil {
		return nil
	}
	delete(extra, ZhipuAutoResetStateExtraKey)
	delete(extra, ZhipuFairUseLimitedAtExtraKey)
	if stripConfig {
		delete(extra, ZhipuAutoResetEnabledExtraKey)
		delete(extra, ZhipuAutoReset5hThresholdExtraKey)
		delete(extra, ZhipuAutoReset7dThresholdExtraKey)
		delete(extra, ZhipuAutoReset5hDisabledExtraKey)
		delete(extra, ZhipuAutoReset7dDisabledExtraKey)
	}
	return extra
}

func parseZhipuAutoResetThreshold(value any) (float64, bool) {
	switch typed := value.(type) {
	case float64:
		return typed, true
	case float32:
		return float64(typed), true
	case int:
		return float64(typed), true
	case int64:
		return float64(typed), true
	case json.Number:
		parsed, err := typed.Float64()
		return parsed, err == nil
	case string:
		parsed, err := strconv.ParseFloat(strings.TrimSpace(typed), 64)
		return parsed, err == nil
	default:
		return 0, false
	}
}

func isValidZhipuAutoResetThreshold(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= zhipuAutoResetMinimumThreshold && value <= 1
}

func cloneZhipuAutoResetExtra(source map[string]any) map[string]any {
	if source == nil {
		return nil
	}
	cloned := make(map[string]any, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}

// isZhipuFairUseErrorBody reports whether a Zhipu upstream error body carries
// fair-use restriction code 1313.
func isZhipuFairUseErrorBody(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	if extractUpstreamErrorCode(body) == "1313" {
		return true
	}
	return strings.TrimSpace(gjson.GetBytes(body, "code").String()) == "1313"
}

// isZhipuFairUsePaused reports whether automatic reset card consumption must
// pause due to a recent or active Zhipu 1313 fair-use restriction.
func isZhipuFairUsePaused(account *Account, now time.Time) bool {
	if account == nil {
		return false
	}
	if account.Extra != nil {
		if raw, ok := account.Extra[ZhipuFairUseLimitedAtExtraKey].(string); ok && strings.TrimSpace(raw) != "" {
			if limitedAt, err := time.Parse(time.RFC3339, strings.TrimSpace(raw)); err == nil {
				elapsed := now.Sub(limitedAt)
				if elapsed >= 0 && elapsed < zhipuAutoResetFairUsePauseWin {
					return true
				}
			}
		}
	}
	if account.TempUnschedulableUntil != nil && account.TempUnschedulableUntil.After(now) &&
		strings.Contains(account.TempUnschedulableReason, "1313") {
		return true
	}
	if account.RateLimitResetAt != nil && account.RateLimitResetAt.After(now) &&
		strings.Contains(account.ErrorMessage, "1313") {
		return true
	}
	return false
}
