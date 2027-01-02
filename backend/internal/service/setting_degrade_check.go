package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	degradeCheckAutoMinIntervalMinutes     = 5
	degradeCheckAutoMaxIntervalMinutes     = 7 * 24 * 60
	degradeCheckAutoDefaultIntervalMinutes = 60
)

// DegradeCheckAutoSettings 控制自动降智检测的全局配置。
type DegradeCheckAutoSettings struct {
	Enabled         bool   `json:"enabled"`
	IntervalMinutes int    `json:"interval_minutes"`
	Model           string `json:"model"`
}

func defaultDegradeCheckAutoSettings() *DegradeCheckAutoSettings {
	return &DegradeCheckAutoSettings{
		Enabled:         false,
		IntervalMinutes: degradeCheckAutoDefaultIntervalMinutes,
		Model:           "",
	}
}

func normalizeDegradeCheckAutoSettings(settings *DegradeCheckAutoSettings) {
	if settings == nil {
		return
	}
	if settings.IntervalMinutes < degradeCheckAutoMinIntervalMinutes {
		settings.IntervalMinutes = degradeCheckAutoMinIntervalMinutes
	}
	if settings.IntervalMinutes > degradeCheckAutoMaxIntervalMinutes {
		settings.IntervalMinutes = degradeCheckAutoMaxIntervalMinutes
	}
	settings.Model = strings.TrimSpace(settings.Model)
}

// GetDegradeCheckAutoSettings 返回自动降智检测配置；未配置时返回默认值（关闭）。
func (s *SettingService) GetDegradeCheckAutoSettings(ctx context.Context) (*DegradeCheckAutoSettings, error) {
	defaults := defaultDegradeCheckAutoSettings()
	if s == nil || s.settingRepo == nil {
		return defaults, nil
	}
	value, err := s.settingRepo.GetValue(ctx, SettingKeyDegradeCheckAutoSettings)
	if err != nil {
		if errors.Is(err, ErrSettingNotFound) {
			return defaults, nil
		}
		return nil, fmt.Errorf("get degrade check auto settings: %w", err)
	}
	if strings.TrimSpace(value) == "" {
		return defaults, nil
	}
	settings := *defaults
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return nil, fmt.Errorf("parse degrade check auto settings: %w", err)
	}
	normalizeDegradeCheckAutoSettings(&settings)
	return &settings, nil
}

// SetDegradeCheckAutoSettings 校验并持久化自动降智检测配置。
func (s *SettingService) SetDegradeCheckAutoSettings(ctx context.Context, settings *DegradeCheckAutoSettings) error {
	if s == nil || s.settingRepo == nil {
		return fmt.Errorf("setting repository is unavailable")
	}
	if settings == nil {
		return infraerrors.BadRequest("INVALID_DEGRADE_CHECK_AUTO_SETTINGS", "settings cannot be nil")
	}
	if settings.IntervalMinutes < degradeCheckAutoMinIntervalMinutes || settings.IntervalMinutes > degradeCheckAutoMaxIntervalMinutes {
		return infraerrors.BadRequest(
			"INVALID_DEGRADE_CHECK_AUTO_INTERVAL",
			fmt.Sprintf("interval_minutes must be between %d and %d", degradeCheckAutoMinIntervalMinutes, degradeCheckAutoMaxIntervalMinutes),
		)
	}
	normalizeDegradeCheckAutoSettings(settings)
	if settings.Enabled && settings.Model == "" {
		return infraerrors.BadRequest("INVALID_DEGRADE_CHECK_AUTO_MODEL", "model is required when automatic degrade check is enabled")
	}
	data, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("marshal degrade check auto settings: %w", err)
	}
	return s.settingRepo.Set(ctx, SettingKeyDegradeCheckAutoSettings, string(data))
}
