package service

import (
	"bytes"
	"regexp"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Gemini 号走 /v1/chat/completions、/v1/messages 进来时，请求要先转成 Claude 格式再转成 Gemini
// generateContent，原来最后一步只带 max_tokens / temperature / top_p / stop，客户传的思考强度
// （reasoning_effort、thinking、output_config.effort）全被丢掉，上游一律按模型默认思考（11-30 实测：
// 3.8-flash 传 minimal / low / high 都是 5–6 万思考 token、4–9 分钟）。这里把客户要的强度换成
// generationConfig.thinkingConfig 补回去：
//   - 客户没传就什么都不加，保持模型默认；
//   - Gemini 3 及以上（含 gemini-4-*）用 thinkingLevel：minimal / low / medium / high，
//     xhigh / max 归到 high，只给了预算的按区间换档（与 geminiThinkingToReasoningEffort 的反向换算一致）；
//   - Gemini 2.5 用 thinkingBudget（要关思考时 Flash 发 0、Pro 不能关发最小 128）；
//   - Gemini 1.x / 2.0 不支持思考，什么都不加；
//   - 账号 credentials 设 gemini_thinking_passthrough=false 可以对单个号关掉；
//   - 上游回「不支持这个思考档位」的 400 时同号重试：minimal 先降成 low，再不认就去掉强度（见调用方）。
// 原生 /v1beta 入口的 thinkingConfig 本来就原样透传，不走这里。

// geminiThinkingIntent 是客户请求里的思考强度：Level 和 Budget 至少有一个。
type geminiThinkingIntent struct {
	Level  string // minimal / low / medium / high（已归一）
	Budget *int   // 客户直接给的预算 token 数
}

func (i geminiThinkingIntent) empty() bool { return i.Level == "" && i.Budget == nil }

// normalizeGeminiThinkingLevel 把各协议的强度词归一成 Gemini 的四档，认不出的返回空。
func normalizeGeminiThinkingLevel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "none", "minimal", "off", "disabled":
		return "minimal"
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high", "xhigh", "max":
		return "high"
	}
	return ""
}

func gjsonIntPtr(r gjson.Result) *int {
	if !r.Exists() || r.Type != gjson.Number {
		return nil
	}
	v := int(r.Int())
	return &v
}

// geminiThinkingIntentFromChatBody 读 OpenAI Chat Completions 请求里的思考强度：
// reasoning_effort / reasoning.effort 优先，其次 extra_body.google.thinking_config（router 对 Gemini
// 只在没有 reasoning_effort 时才保留它）。
func geminiThinkingIntentFromChatBody(body []byte) geminiThinkingIntent {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return geminiThinkingIntent{}
	}
	for _, path := range []string{"reasoning_effort", "reasoning.effort"} {
		if level := normalizeGeminiThinkingLevel(gjson.GetBytes(body, path).String()); level != "" {
			return geminiThinkingIntent{Level: level}
		}
	}
	for _, prefix := range []string{"extra_body.google.thinking_config", "google.thinking_config", "thinking_config"} {
		tc := gjson.GetBytes(body, prefix)
		if !tc.Exists() {
			continue
		}
		intent := geminiThinkingIntent{}
		for _, key := range []string{"thinking_level", "thinkingLevel"} {
			if level := normalizeGeminiThinkingLevel(tc.Get(key).String()); level != "" {
				intent.Level = level
				break
			}
		}
		if intent.Level == "" {
			for _, key := range []string{"thinking_budget", "thinkingBudget"} {
				if b := gjsonIntPtr(tc.Get(key)); b != nil {
					intent.Budget = b
					break
				}
			}
		}
		if !intent.empty() {
			return intent
		}
	}
	return geminiThinkingIntent{}
}

// geminiThinkingIntentFromClaudeBody 读 Anthropic Messages 请求里的思考强度：
// output_config.effort 优先；其次 thinking.type=disabled → minimal、thinking.budget_tokens → 预算。
// thinking.type=enabled/adaptive 但没给预算时不算指定了强度。
func geminiThinkingIntentFromClaudeBody(body []byte) geminiThinkingIntent {
	if len(body) == 0 || !gjson.ValidBytes(body) {
		return geminiThinkingIntent{}
	}
	if level := normalizeGeminiThinkingLevel(gjson.GetBytes(body, "output_config.effort").String()); level != "" {
		return geminiThinkingIntent{Level: level}
	}
	thinking := gjson.GetBytes(body, "thinking")
	if !thinking.Exists() {
		return geminiThinkingIntent{}
	}
	if strings.EqualFold(strings.TrimSpace(thinking.Get("type").String()), "disabled") {
		return geminiThinkingIntent{Level: "minimal"}
	}
	if b := gjsonIntPtr(thinking.Get("budget_tokens")); b != nil && *b > 0 {
		return geminiThinkingIntent{Budget: b}
	}
	return geminiThinkingIntent{}
}

var (
	// Gemini 1.x、2.0 没有思考，带 thinkingConfig 只会换来 400。
	geminiNoThinkingModelRe = regexp.MustCompile(`(^|/)gemini-(1(\.|-)|2\.0(\.|-|$))`)
	// 其余 2.x（2.5 起）只认 thinkingBudget。
	geminiBudgetThinkingModelRe = regexp.MustCompile(`(^|/)gemini-2(\.|-)`)
)

// geminiModelSupportsThinking：Gemini 1.x / 2.0 不支持思考配置。
func geminiModelSupportsThinking(model string) bool {
	return !geminiNoThinkingModelRe.MatchString(strings.ToLower(strings.TrimSpace(model)))
}

// geminiModelUsesThinkingBudget：Gemini 2.5 只认 thinkingBudget，3 及以上（含 gemini-4-* 和别名）用 thinkingLevel。
func geminiModelUsesThinkingBudget(model string) bool {
	return geminiBudgetThinkingModelRe.MatchString(strings.ToLower(strings.TrimSpace(model)))
}

// geminiModelLacksMinimalThinking：Pro 系列不能把思考压到 minimal，最低是 low（router 对 3.1-pro 也这么换）。
func geminiModelLacksMinimalThinking(model string) bool {
	m := strings.ToLower(model)
	return strings.Contains(m, "-pro")
}

func geminiThinkingLevelFromBudget(budget int) string {
	switch {
	case budget <= 0:
		return "minimal"
	case budget <= 2048:
		return "low"
	case budget <= 12288:
		return "medium"
	default:
		return "high"
	}
}

// geminiThinkingBudgetFromLevel 给 Gemini 2.5 换预算。minimal 表示客户要关思考（thinking disabled /
// reasoning_effort none / minimal）：Flash 系列发 0 真关掉；Pro 不能关，发最小值 128。
func geminiThinkingBudgetFromLevel(model, level string) int {
	switch level {
	case "minimal":
		if geminiModelLacksMinimalThinking(model) {
			return 128
		}
		return 0
	case "low":
		return 1024
	case "medium":
		return 8192
	default:
		return 24576
	}
}

// geminiThinkingConfigFor 按上游模型把思考强度换成 generationConfig.thinkingConfig；没指定强度返回 nil。
func geminiThinkingConfigFor(model string, intent geminiThinkingIntent) map[string]any {
	if intent.empty() || !geminiModelSupportsThinking(model) {
		return nil
	}
	if geminiModelUsesThinkingBudget(model) {
		budget := 0
		if intent.Budget != nil {
			budget = *intent.Budget
		} else {
			budget = geminiThinkingBudgetFromLevel(model, intent.Level)
		}
		if budget < 0 {
			budget = -1 // 动态思考
		}
		return map[string]any{"thinkingBudget": budget}
	}
	level := intent.Level
	if level == "" && intent.Budget != nil {
		if *intent.Budget < 0 {
			return nil // -1 = 交给模型自己定，等同没指定
		}
		level = geminiThinkingLevelFromBudget(*intent.Budget)
	}
	if level == "minimal" && geminiModelLacksMinimalThinking(model) {
		level = "low"
	}
	return map[string]any{"thinkingLevel": level}
}

// geminiThinkingPassthroughEnabled：账号 credentials 里 gemini_thinking_passthrough=false 时不往上游带思考强度。
func geminiThinkingPassthroughEnabled(account *Account) bool {
	if account == nil || account.Credentials == nil {
		return true
	}
	if v, ok := account.Credentials["gemini_thinking_passthrough"]; ok {
		switch t := v.(type) {
		case bool:
			return t
		case string:
			return !strings.EqualFold(strings.TrimSpace(t), "false")
		}
	}
	return true
}

// applyGeminiThinkingConfig 把 thinkingConfig 写进 Gemini 请求体的 generationConfig；tc 为空原样返回。
// 只覆盖强度字段，请求里已有的 includeThoughts 等保留。
func applyGeminiThinkingConfig(geminiReq []byte, tc map[string]any) []byte {
	if len(tc) == 0 || len(geminiReq) == 0 {
		return geminiReq
	}
	out := geminiReq
	for _, key := range []string{"thinkingLevel", "thinkingBudget"} {
		if stripped, err := sjson.DeleteBytes(out, "generationConfig.thinkingConfig."+key); err == nil {
			out = stripped
		}
	}
	for key, value := range tc {
		updated, err := sjson.SetBytes(out, "generationConfig.thinkingConfig."+key, value)
		if err != nil {
			return geminiReq
		}
		out = updated
	}
	return out
}

// stripGeminiThinkingStrength 去掉 thinkingConfig 里的强度字段（上游不认这个档位时重试用）。
func stripGeminiThinkingStrength(geminiReq []byte) []byte {
	out := geminiReq
	for _, key := range []string{"thinkingLevel", "thinkingBudget"} {
		if stripped, err := sjson.DeleteBytes(out, "generationConfig.thinkingConfig."+key); err == nil {
			out = stripped
		}
	}
	if tc := gjson.GetBytes(out, "generationConfig.thinkingConfig"); tc.Exists() && tc.IsObject() && len(tc.Map()) == 0 {
		if stripped, err := sjson.DeleteBytes(out, "generationConfig.thinkingConfig"); err == nil {
			out = stripped
		}
	}
	return out
}

// isGeminiThinkingConfigUnsupportedError 识别上游不认思考档位 / 预算的 400，例如
// "Thinking level is unsupported: THINKING_LEVEL_MINIMAL"、
// "thinking level minimal is not supported for this model"、"Unknown name \"thinkingLevel\""、
// "thinking_budget ... out of range"、「不支持关闭思考」。
func isGeminiThinkingConfigUnsupportedError(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	lower := bytes.ToLower(body)
	if bytes.Contains(lower, []byte("不支持关闭思考")) {
		return true
	}
	mentionsThinking := bytes.Contains(lower, []byte("thinking_level")) ||
		bytes.Contains(lower, []byte("thinkinglevel")) ||
		bytes.Contains(lower, []byte("thinking level")) ||
		bytes.Contains(lower, []byte("thinking_budget")) ||
		bytes.Contains(lower, []byte("thinkingbudget")) ||
		bytes.Contains(lower, []byte("thinking budget")) ||
		bytes.Contains(lower, []byte("thinking_config")) ||
		bytes.Contains(lower, []byte("thinkingconfig"))
	if !mentionsThinking {
		return false
	}
	for _, marker := range []string{"unsupported", "not supported", "unknown name", "invalid", "out of range", "cannot", "must be"} {
		if bytes.Contains(lower, []byte(marker)) {
			return true
		}
	}
	return false
}

// nextGeminiThinkingFallback 决定上游不认思考档位后下一次重试带什么：minimal 先降成 low 再试
// （11-30 灰度实测 1131 的 gemini-4-neon 拒 minimal，直接去掉强度会让它按默认重度思考，
// 客户要的「少思考」反而变成最重）；其他档位、预算没有更保守的替代，返回 nil = 去掉强度。
func nextGeminiThinkingFallback(tc map[string]any) map[string]any {
	if level, _ := tc["thinkingLevel"].(string); level == "minimal" {
		return map[string]any{"thinkingLevel": "low"}
	}
	return nil
}

// geminiRequestAfterThinkingFallback 按 next 改写请求体：next 为空就去掉强度，否则换成 next。
func geminiRequestAfterThinkingFallback(geminiReq []byte, next map[string]any) []byte {
	if len(next) == 0 {
		return stripGeminiThinkingStrength(geminiReq)
	}
	return applyGeminiThinkingConfig(geminiReq, next)
}

// geminiResponsesWantsThoughtSummary：Responses 请求的 reasoning.summary 有值（auto / concise /
// detailed）时，客户端要看思考摘要，Gemini 只有 includeThoughts=true 才回 thought 片段。
func geminiResponsesWantsThoughtSummary(body []byte) bool {
	summary := strings.ToLower(strings.TrimSpace(gjson.GetBytes(body, "reasoning.summary").String()))
	return summary != "" && summary != "none"
}

// stripGeminiIncludeThoughts 去掉 includeThoughts（只用于我们自己补的那个：上游不认 thinkingConfig
// 时连它一起撤掉），thinkingConfig 空了就整个删掉。
func stripGeminiIncludeThoughts(geminiReq []byte) []byte {
	out := geminiReq
	if stripped, err := sjson.DeleteBytes(out, "generationConfig.thinkingConfig.includeThoughts"); err == nil {
		out = stripped
	}
	if tc := gjson.GetBytes(out, "generationConfig.thinkingConfig"); tc.Exists() && tc.IsObject() && len(tc.Map()) == 0 {
		if stripped, err := sjson.DeleteBytes(out, "generationConfig.thinkingConfig"); err == nil {
			out = stripped
		}
	}
	return out
}
