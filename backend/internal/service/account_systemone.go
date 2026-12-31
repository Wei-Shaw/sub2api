package service

import "strings"

// IsSystemOneCapable 报告账号是否为会说原生 System One 协议的 API Key 账号。
func (a *Account) IsSystemOneCapable() bool {
	return a != nil && a.Type == AccountTypeAPIKey && PlatformSupportsSystemOne(a.Platform)
}

// GetSystemOneAPIKey 返回 System One 转发使用的 API Key。
func (a *Account) GetSystemOneAPIKey() string {
	if a == nil || a.Type != AccountTypeAPIKey {
		return ""
	}
	switch a.Platform {
	case PlatformTypeSafe:
		return a.GetTypeSafeAPIKey()
	case PlatformOllamaCloud:
		return strings.TrimSpace(a.GetOpenAIProtocolAPIKey())
	default:
		return ""
	}
}

// GetSystemOneBaseURL 返回 System One 转发使用的上游基址（不含 /v1）。
// System One 路径自带 /v1/systemone，因此 base_url 末尾的 /v1 会被去掉，
// 与 GetTypeSafeBaseURL 的既有策略一致。不支持的平台返回空串。
func (a *Account) GetSystemOneBaseURL() string {
	if a == nil || a.Type != AccountTypeAPIKey {
		return ""
	}
	switch a.Platform {
	case PlatformTypeSafe:
		return a.GetTypeSafeBaseURL()
	case PlatformOllamaCloud:
		baseURL := strings.TrimSpace(a.GetCredential("base_url"))
		if baseURL == "" {
			if baseURLs, ok := a.Credentials["api_base_urls"].(map[string]any); ok {
				if value, ok := baseURLs[APIProtocolChatCompletions].(string); ok {
					baseURL = strings.TrimSpace(value)
				}
			}
		}
		if baseURL == "" {
			baseURL = DefaultOllamaCloudAnthropicBaseURL
		}
		baseURL = strings.TrimRight(baseURL, "/")
		if len(baseURL) >= 3 && strings.EqualFold(baseURL[len(baseURL)-3:], "/v1") {
			baseURL = strings.TrimRight(baseURL[:len(baseURL)-3], "/")
		}
		return baseURL
	default:
		return ""
	}
}
