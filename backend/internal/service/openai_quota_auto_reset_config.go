package service

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	OpenAIAutoResetCreditEnabledExtraKey       = "auto_reset_credit_enabled"
	OpenAIAutoResetCredit5hThresholdExtraKey   = "auto_reset_credit_5h_threshold"
	OpenAIAutoResetCredit7dThresholdExtraKey   = "auto_reset_credit_7d_threshold"
	OpenAIAutoResetCredit5hDisabledExtraKey    = "auto_reset_credit_5h_disabled"
	OpenAIAutoResetCredit7dDisabledExtraKey    = "auto_reset_credit_7d_disabled"
	OpenAIAutoResetCreditExpiryEnabledExtraKey = "auto_reset_credit_expiry_enabled"
	OpenAIAutoResetCreditExpiryMinutesExtraKey = "auto_reset_credit_expiry_minutes"
	OpenAIAutoResetCreditStateExtraKey         = "codex_auto_reset_credit_state"

	openAIAutoResetCreditDefaultThreshold     = 1.0
	openAIAutoResetCreditMinimumThreshold     = 0.001
	openAIAutoResetCreditDefaultExpiryMinutes = 60
)

// OpenAIAutoResetCreditConfig 是账号级自动用卡配置。阈值采用 0-1 比例，
// 避免后端调度与前端百分比展示混用同一数值语义。
type OpenAIAutoResetCreditConfig struct {
	Enabled       bool
	Threshold5h   float64
	Threshold7d   float64
	Disabled5h    bool
	Disabled7d    bool
	ExpiryEnabled bool
	ExpiryMinutes int
}

// ResolveOpenAIAutoResetCreditConfig 只接受 OpenAI OAuth 母账号；历史账号未配置时
// 始终保持关闭，防止升级后产生意外消费。
func ResolveOpenAIAutoResetCreditConfig(account *Account) OpenAIAutoResetCreditConfig {
	config := OpenAIAutoResetCreditConfig{
		Threshold5h:   openAIAutoResetCreditDefaultThreshold,
		Threshold7d:   openAIAutoResetCreditDefaultThreshold,
		ExpiryMinutes: openAIAutoResetCreditDefaultExpiryMinutes,
	}
	if !isOpenAIAutoResetCreditAccount(account) || account.Extra == nil {
		return config
	}
	// 和管理端开关及写入校验保持一致，旧数据中的字符串或数字不能授权自动消费。
	config.Enabled, _ = account.Extra[OpenAIAutoResetCreditEnabledExtraKey].(bool)
	config.Disabled5h = resolveAccountExtraBool(account.Extra, OpenAIAutoResetCredit5hDisabledExtraKey)
	config.Disabled7d = resolveAccountExtraBool(account.Extra, OpenAIAutoResetCredit7dDisabledExtraKey)
	config.ExpiryEnabled, _ = account.Extra[OpenAIAutoResetCreditExpiryEnabledExtraKey].(bool)
	if value, ok := parseOpenAIAutoResetThreshold(account.Extra[OpenAIAutoResetCreditExpiryMinutesExtraKey]); ok && validOpenAIAutoResetExpiryMinutes(value) {
		config.ExpiryMinutes = int(value)
	}
	if value, ok := resolveAccountExtraNumber(account.Extra, OpenAIAutoResetCredit5hThresholdExtraKey); ok && isValidOpenAIAutoResetThreshold(value) {
		config.Threshold5h = value
	}
	if value, ok := resolveAccountExtraNumber(account.Extra, OpenAIAutoResetCredit7dThresholdExtraKey); ok && isValidOpenAIAutoResetThreshold(value) {
		config.Threshold7d = value
	}
	return config
}

func isOpenAIAutoResetCreditAccount(account *Account) bool {
	return account != nil && account.Platform == PlatformOpenAI && account.Type == AccountTypeOAuth && !account.IsShadow()
}

// normalizeOpenAIAutoResetCreditExtra 校验管理请求中的配置并剥离服务运行态。
// enabled=true 时补齐两个 100% 默认阈值；未配置条件的旧账号默认启用两个窗口。
func normalizeOpenAIAutoResetCreditExtra(platform, accountType string, isShadow bool, extra map[string]any) (map[string]any, error) {
	if extra == nil {
		return nil, nil
	}
	normalized := cloneOpenAIAutoResetExtra(extra)
	delete(normalized, OpenAIAutoResetCreditStateExtraKey)

	_, hasEnabled := normalized[OpenAIAutoResetCreditEnabledExtraKey]
	_, has5h := normalized[OpenAIAutoResetCredit5hThresholdExtraKey]
	_, has7d := normalized[OpenAIAutoResetCredit7dThresholdExtraKey]
	_, hasDisabled5h := normalized[OpenAIAutoResetCredit5hDisabledExtraKey]
	_, hasDisabled7d := normalized[OpenAIAutoResetCredit7dDisabledExtraKey]
	_, hasExpiryEnabled := normalized[OpenAIAutoResetCreditExpiryEnabledExtraKey]
	expiryMinutes, hasExpiryMinutes := normalized[OpenAIAutoResetCreditExpiryMinutesExtraKey]
	if !hasEnabled && !has5h && !has7d && !hasDisabled5h && !hasDisabled7d && !hasExpiryEnabled && !hasExpiryMinutes {
		return normalized, nil
	}
	if platform != PlatformOpenAI || accountType != AccountTypeOAuth || isShadow {
		return nil, infraerrors.New(http.StatusBadRequest, "OPENAI_AUTO_RESET_CREDIT_ACCOUNT_INVALID", "automatic reset credits are only supported for OpenAI OAuth parent accounts")
	}

	enabled := false
	if hasEnabled {
		value, ok := normalized[OpenAIAutoResetCreditEnabledExtraKey].(bool)
		if !ok {
			return nil, infraerrors.New(http.StatusBadRequest, "OPENAI_AUTO_RESET_CREDIT_ENABLED_INVALID", "auto_reset_credit_enabled must be a boolean")
		}
		enabled = value
	}
	for _, key := range []string{
		OpenAIAutoResetCredit5hDisabledExtraKey,
		OpenAIAutoResetCredit7dDisabledExtraKey,
		OpenAIAutoResetCreditExpiryEnabledExtraKey,
	} {
		if value, ok := normalized[key]; ok {
			if _, valid := value.(bool); !valid {
				return nil, infraerrors.Newf(http.StatusBadRequest, "OPENAI_AUTO_RESET_CREDIT_CONDITION_INVALID", "%s must be a boolean", key)
			}
		}
	}
	expiryEnabled := normalized[OpenAIAutoResetCreditExpiryEnabledExtraKey] == true
	if hasExpiryMinutes {
		value, ok := parseOpenAIAutoResetThreshold(expiryMinutes)
		if !ok || !validOpenAIAutoResetExpiryMinutes(value) {
			return nil, infraerrors.BadRequest("OPENAI_AUTO_RESET_CREDIT_EXPIRY_INVALID", "auto_reset_credit_expiry_minutes must be an integer between 1 and 525600")
		}
		normalized[OpenAIAutoResetCreditExpiryMinutesExtraKey] = int(value)
	} else if expiryEnabled {
		normalized[OpenAIAutoResetCreditExpiryMinutesExtraKey] = openAIAutoResetCreditDefaultExpiryMinutes
	}
	if enabled && !expiryEnabled && normalized[OpenAIAutoResetCredit5hDisabledExtraKey] == true && normalized[OpenAIAutoResetCredit7dDisabledExtraKey] == true {
		return nil, infraerrors.New(http.StatusBadRequest, "OPENAI_AUTO_RESET_CREDIT_CONDITION_REQUIRED", "at least one automatic reset credit condition must be selected")
	}
	for _, key := range []string{
		OpenAIAutoResetCredit5hThresholdExtraKey,
		OpenAIAutoResetCredit7dThresholdExtraKey,
	} {
		raw, ok := normalized[key]
		if !ok {
			if enabled {
				normalized[key] = openAIAutoResetCreditDefaultThreshold
			}
			continue
		}
		value, valid := parseOpenAIAutoResetThreshold(raw)
		if !valid || !isValidOpenAIAutoResetThreshold(value) {
			return nil, infraerrors.Newf(http.StatusBadRequest, "OPENAI_AUTO_RESET_CREDIT_THRESHOLD_INVALID", "%s must be between 0.001 and 1.0", key)
		}
		normalized[key] = value
	}
	return normalized, nil
}

func stripOpenAIAutoResetCreditManagedExtra(extra map[string]any, stripConfig bool) map[string]any {
	if extra == nil {
		return nil
	}
	delete(extra, OpenAIAutoResetCreditStateExtraKey)
	if stripConfig {
		delete(extra, OpenAIAutoResetCreditEnabledExtraKey)
		delete(extra, OpenAIAutoResetCredit5hThresholdExtraKey)
		delete(extra, OpenAIAutoResetCredit7dThresholdExtraKey)
		delete(extra, OpenAIAutoResetCredit5hDisabledExtraKey)
		delete(extra, OpenAIAutoResetCredit7dDisabledExtraKey)
		delete(extra, OpenAIAutoResetCreditExpiryEnabledExtraKey)
		delete(extra, OpenAIAutoResetCreditExpiryMinutesExtraKey)
	}
	return extra
}

func validOpenAIAutoResetExpiryMinutes(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 1 && value <= 525600 && math.Trunc(value) == value
}

func parseOpenAIAutoResetThreshold(value any) (float64, bool) {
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

func isValidOpenAIAutoResetThreshold(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= openAIAutoResetCreditMinimumThreshold && value <= 1
}

func cloneOpenAIAutoResetExtra(source map[string]any) map[string]any {
	if source == nil {
		return nil
	}
	cloned := make(map[string]any, len(source))
	for key, value := range source {
		cloned[key] = value
	}
	return cloned
}
