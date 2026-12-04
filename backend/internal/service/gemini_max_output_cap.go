package service

import (
	"math"
	"net/http"
	"sort"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// GeminiMaxOutputTokensCapCredentialKey 给 Gemini apikey 号按上游模型设最大输出上限：
//
//	"max_output_tokens_cap": {"gemini-4-carbon-c-native": 32768, "gemini-3.*": 65536}
//
// 键是发往上游的模型名（model_mapping 映射之后的名字，支持 * 通配，最长的通配优先），值是上限。
// 有的上游（例如 AI Studio 网页逆向）对超过模型上限的 maxOutputTokens 直接回 400，而 Claude Code、
// 编程 Agent 常带 128000；配了上限的号，发上游前把 generationConfig.maxOutputTokens 压到上限，
// 没带或不超过上限的不动。原生、Claude Messages、Chat、Responses 各路径都经 doGeminiUpstream
// 发出，所以在那里统一处理；OpenAI Chat 上游模式的号在协议转换前压，转换后的 max_tokens 也就跟着压了。
const GeminiMaxOutputTokensCapCredentialKey = "max_output_tokens_cap"

// geminiMaxOutputTokensCap 返回该号对上游模型 upstreamModel 的上限；没配或配置无效时 ok=false。
func (a *Account) geminiMaxOutputTokensCap(upstreamModel string) (int64, bool) {
	if a == nil || a.Platform != PlatformGemini || a.Type != AccountTypeAPIKey || a.Credentials == nil {
		return 0, false
	}
	raw, ok := a.Credentials[GeminiMaxOutputTokensCapCredentialKey].(map[string]any)
	if !ok || len(raw) == 0 {
		return 0, false
	}
	model := strings.TrimSpace(upstreamModel)
	if model == "" {
		return 0, false
	}
	if v, ok := raw[model]; ok {
		return geminiMaxOutputTokensCapValue(v)
	}
	var patterns []string
	for pattern := range raw {
		if strings.Contains(pattern, "*") && matchWildcard(pattern, model) {
			patterns = append(patterns, pattern)
		}
	}
	if len(patterns) == 0 {
		return 0, false
	}
	sort.Slice(patterns, func(i, j int) bool {
		if len(patterns[i]) != len(patterns[j]) {
			return len(patterns[i]) > len(patterns[j])
		}
		return patterns[i] < patterns[j]
	})
	return geminiMaxOutputTokensCapValue(raw[patterns[0]])
}

func geminiMaxOutputTokensCapValue(value any) (int64, bool) {
	v, ok := modelOverrideFloat(value)
	if !ok || v < 1 || v != math.Trunc(v) || v > math.MaxInt32 {
		return 0, false
	}
	return int64(v), true
}

// capGeminiMaxOutputTokens 把请求体里超过 limit 的 maxOutputTokens（驼峰或下划线写法）压到 limit。
// 没改动时返回原 body 和 false。
func capGeminiMaxOutputTokens(body []byte, limit int64) ([]byte, bool) {
	changed := false
	for _, path := range []string{"generationConfig.maxOutputTokens", "generationConfig.max_output_tokens", "generation_config.max_output_tokens", "generation_config.maxOutputTokens"} {
		value := gjson.GetBytes(body, path)
		if !value.Exists() || value.Type != gjson.Number || value.Float() <= float64(limit) {
			continue
		}
		updated, err := sjson.SetBytes(body, path, limit)
		if err != nil {
			continue
		}
		body = updated
		changed = true
	}
	return body, changed
}

// applyGeminiMaxOutputTokensCap 在发上游前按号的上限改写请求；不需要改写时原样返回 req。
// 改写时会建一份新请求（同 URL、同请求头），原请求体立即放掉；新请求的请求体由调用方在 Do 之后放。
func applyGeminiMaxOutputTokensCap(req *http.Request, account *Account) *http.Request {
	if req == nil || req.Method != http.MethodPost {
		return req
	}
	model, action, ok := parseGeminiModelActionPath(req.URL)
	if !ok || action == "countTokens" {
		return req
	}
	limit, ok := account.geminiMaxOutputTokensCap(model)
	if !ok {
		return req
	}
	body, err := readGeminiUpstreamRequestBody(req)
	if err != nil || len(body) == 0 {
		return req
	}
	capped, changed := capGeminiMaxOutputTokens(body, limit)
	if !changed {
		return req
	}
	newReq, err := newGeminiUpstreamRequest(req.Context(), req.Method, req.URL.String(), capped)
	if err != nil {
		return req
	}
	newReq.Header = req.Header.Clone()
	newReq.Host = req.Host
	releaseGeminiUpstreamRequestBody(req)
	return newReq
}
