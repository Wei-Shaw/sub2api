package service

// PlatformSupportsSystemOne 报告平台的 API Key 账号是否说原生 System One 协议。
// Ollama Cloud 仍然同时提供其常规协议，System One 只是新增入口。
func PlatformSupportsSystemOne(platform string) bool {
	switch platform {
	case PlatformTypeSafe, PlatformOllamaCloud:
		return true
	default:
		return false
	}
}

// SystemOneCapablePlatforms 返回可说原生 System One 协议的平台清单（按登记顺序）。
func SystemOneCapablePlatforms() []string {
	return []string{PlatformTypeSafe, PlatformOllamaCloud}
}
