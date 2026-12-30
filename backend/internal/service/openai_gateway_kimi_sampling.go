package service

import (
	"net/url"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Kimi K3-series and active Kimi Code models lock sampling parameters to fixed
// server-side defaults and return HTTP 400 (e.g. "invalid temperature: only 1
// is allowed for this model") when clients pass other values.
//
// Official reference: https://platform.kimi.ai/docs/api/models-overview.md
// ("Fixed" means the parameter cannot be modified: passing any other value
// returns an error, so do not pass it explicitly.)
//
// `n` is intentionally not stripped: silently dropping `n > 1` would alter the
// expected number of choices instead of only deferring sampling knobs.
var kimiFixedSamplingKeys = []string{"temperature", "top_p", "presence_penalty", "frequency_penalty"}

func parsedURLHostname(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

func isOfficialKimiHost(host string) bool {
	switch host {
	case "api.kimi.com", "api.kimi.ai", "api.moonshot.cn", "api.moonshot.ai":
		return true
	default:
		return false
	}
}

func targetsKimiAPIUpstream(account *Account, targetURL string) bool {
	if account == nil {
		return false
	}
	host := parsedURLHostname(targetURL)
	if host == "ollama.com" || host == "www.ollama.com" || isOfficialOpenCodeHost(targetURL) {
		return false
	}
	if account.Platform == PlatformKimi {
		return true
	}
	if account.Type != AccountTypeAPIKey {
		return false
	}
	return isOfficialKimiHost(host)
}

// isKimiFixedSamplingModel reports whether the outbound model ID is an active
// Kimi model whose upstream API locks sampling parameters and rejects
// non-default values with HTTP 400. Older variable-temperature models and
// unknown aliases return false.
func isKimiFixedSamplingModel(model string) bool {
	id := strings.ToLower(strings.TrimSpace(lastOpenAIModelSegment(model)))
	switch id {
	case "k3", "k3-256k", "kimi-k3", "kimi-k3-256k",
		"k3.1-pro", "k3.1-pro-highspeed", "kimi-k3.1-pro", "kimi-k3.1-pro-highspeed",
		"k3.2-flash", "kimi-k3.2-flash",
		"kimi-for-coding", "kimi-for-coding-highspeed":
		return true
	default:
		return false
	}
}

// stripKimiFixedSamplingParams removes locked top-level sampling fields for
// Kimi models that reject non-default values. Non-matching accounts, non-Kimi
// hosts, non-matching models, or bodies without those fields are returned
// unchanged.
func stripKimiFixedSamplingParams(account *Account, targetURL string, body []byte) []byte {
	if len(body) == 0 || !targetsKimiAPIUpstream(account, targetURL) || !gjson.ValidBytes(body) {
		return body
	}
	model := gjson.GetBytes(body, "model").String()
	if !isKimiFixedSamplingModel(model) {
		return body
	}
	out := body
	changed := false
	for _, key := range kimiFixedSamplingKeys {
		if !gjson.GetBytes(out, key).Exists() {
			continue
		}
		updated, err := sjson.DeleteBytes(out, key)
		if err != nil {
			return body
		}
		out = updated
		changed = true
	}
	if !changed {
		return body
	}
	return out
}
