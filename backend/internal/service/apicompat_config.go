package service

import (
	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
)

func configuredMinOutputTokens(cfg *config.Config) int {
	if cfg != nil && cfg.Gateway.MinOutputTokens >= 16 {
		return cfg.Gateway.MinOutputTokens
	}
	return apicompat.DefaultMinMaxOutputTokens
}

func chatCompletionsToResponses(cfg *config.Config, req *apicompat.ChatCompletionsRequest) (*apicompat.ResponsesRequest, error) {
	return apicompat.ChatCompletionsToResponsesWithMinOutputTokens(req, configuredMinOutputTokens(cfg))
}

// fitWebSearchTools leaves in converted web_search tools what the platform takes: OpenAI rejects domains with a path,
// and the filters and user_location of xAI differ from OpenAI's.
func fitWebSearchTools(platform string, tools []apicompat.ResponsesTool) {
	for i := range tools {
		switch platform {
		case PlatformOpenAI:
			tools[i].Filters = tools[i].Filters.BareDomains()
		case PlatformGrok:
			tools[i].Filters, tools[i].UserLocation = nil, nil
		}
	}
}

func settingServiceConfig(settingService *SettingService) *config.Config {
	if settingService == nil {
		return nil
	}
	return settingService.cfg
}
