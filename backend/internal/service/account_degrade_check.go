package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	lmfpd "github.com/Ikaleio/dubias/sdk/go"
)

// 降智检测（模型指纹检测）服务。
//
// 复用 Dubias (lm.ikale.io) 的 Go SDK：让模型写几百个整数，再与参考库比对给出最接近的候选模型。
// 两种取样方式：
//   - API Key / 上游透传账号：SDK 直接用账号的 base_url + api_key 发请求并评分。
//   - OpenAI OAuth 账号：SDK 不支持 Codex 通道的自定义请求头，因此复用账号测试链路
//     （access_token、Codex 头、模型映射、账号代理）发挑战，再用 SDK 离线评分。
//
// 检测结果只是参考库内的封闭集合排序，不构成模型身份证明。

const (
	// maxConcurrentDegradeChecks 限制同时进行的检测数，避免管理员批量点击时打爆上游。
	maxConcurrentDegradeChecks = 2
	// degradeCheckSampleTimeout 单次取样的等待上限（SSE 为首字节，JSON 为整个响应）。
	degradeCheckSampleTimeout = 120 * time.Second
	// degradeCheckMaxCandidates 返回给前端的候选数量上限。
	degradeCheckMaxCandidates = 5

	// DegradeCheckSuspectExtraKey 是写入账号 extra 的「疑似降智」标记键。
	DegradeCheckSuspectExtraKey = "degrade_suspect"

	defaultAnthropicDegradeCheckBaseURL = "https://api.anthropic.com"
	defaultGeminiDegradeCheckBaseURL    = "https://generativelanguage.googleapis.com/v1beta"
)

// DegradeCheckSampler 为 OAuth 账号提供一次自定义提示词取样。
// 由 AccountTestService 实现：复用完整的账号鉴权 / 请求头 / 代理 / SSE 解析链路。
type DegradeCheckSampler interface {
	RunPromptSample(ctx context.Context, accountID int64, modelID, prompt string, omitInstructions bool) (text string, errMsg string, err error)
}

// DegradeCheckInputError 表示请求参数或账号本身不满足检测条件（客户端错误）。
type DegradeCheckInputError struct {
	Message string
}

func (e *DegradeCheckInputError) Error() string { return e.Message }

func newDegradeCheckInputError(format string, args ...any) error {
	return &DegradeCheckInputError{Message: fmt.Sprintf(format, args...)}
}

// DegradeCheckRequest 是一次检测请求的可调参数。
type DegradeCheckRequest struct {
	// Model 请求上游时使用的模型名，必填。
	Model string `json:"model"`
	// API 协议：auto（按平台推断）/ responses / chat_completions / messages / gemini。
	// OAuth 账号固定走账号自身的 Codex 通道，此字段被忽略。
	API string `json:"api"`
	// Count 每轮挑战数，1–3，0 表示 3。
	Count int `json:"count"`
	// NoStream 关闭 SSE，改用普通 JSON 响应（仅 API Key 直连路径支持）。
	NoStream bool `json:"no_stream"`
	// Effort 推理强度，留空不发送。
	Effort string `json:"effort"`
	// Strict 严格模式：三条样本都必须完整有效。
	Strict bool `json:"strict"`
}

// DegradeCheckCandidate 是参考库中的一个候选模型。
type DegradeCheckCandidate struct {
	Model       string   `json:"model"`
	DisplayName string   `json:"display_name"`
	Family      string   `json:"family"`
	FamilyName  string   `json:"family_name"`
	Score       float64  `json:"score"`
	Probability *float64 `json:"probability"`
}

// DegradeCheckSample 是一条取样的结果摘要（不含原始回答正文）。
type DegradeCheckSample struct {
	State         string  `json:"state"`
	Count         int     `json:"count"`
	ExpectedCount int     `json:"expected_count"`
	FirstByteMs   *int64  `json:"first_byte_ms"`
	ResponseModel *string `json:"response_model"`
	Error         *string `json:"error"`
}

// DegradeCheckResult 是一次检测的完整结果。
type DegradeCheckResult struct {
	AccountID int64  `json:"account_id"`
	Platform  string `json:"platform"`
	API       string `json:"api"`
	BaseURL   string `json:"base_url"`
	Model     string `json:"model"`

	Decision             string   `json:"decision"`
	Prediction           string   `json:"prediction"`
	PredictionName       string   `json:"prediction_name"`
	FamilyPredictionName string   `json:"family_prediction_name"`
	Probability          *float64 `json:"probability"`
	ProbabilityStatus    string   `json:"probability_status"`
	RankingScore         *float64 `json:"ranking_score"`
	UsedOutputs          int      `json:"used_outputs"`
	EvidenceLabel        string   `json:"evidence_label"`
	EvidenceReason       string   `json:"evidence_reason"`

	Candidates []DegradeCheckCandidate `json:"candidates"`
	Samples    []DegradeCheckSample    `json:"samples"`

	// Error 说明这一轮为什么没有排名；为 nil 时一定有候选。
	Error *string `json:"error"`

	// EffectiveModel 是实际发往上游的模型名（OAuth 账号会先套用账号模型映射与上游归一化）。
	EffectiveModel string `json:"effective_model"`
	// DegradeSuspect 表示第一候选与实际请求的模型名对不上（宽松判定：只看名字，不看置信度）。
	DegradeSuspect bool `json:"degrade_suspect"`

	BankBuiltAt string `json:"bank_built_at"`
	DurationMs  int64  `json:"duration_ms"`
}

// AccountDegradeCheckService 负责加载参考数据并对单个账号执行一轮检测。
// Detector 可并发复用；参考数据首次使用时联网下载并缓存到系统缓存目录。
type AccountDegradeCheckService struct {
	mu       sync.Mutex
	detector *lmfpd.Detector
	sem      chan struct{}
	sampler  DegradeCheckSampler
}

// NewAccountDegradeCheckService 创建降智检测服务。
// sampler 可为 nil（此时仅支持 API Key / 上游透传账号）。
func NewAccountDegradeCheckService(sampler DegradeCheckSampler) *AccountDegradeCheckService {
	return &AccountDegradeCheckService{
		sem:     make(chan struct{}, maxConcurrentDegradeChecks),
		sampler: sampler,
	}
}

// ProvideAccountDegradeCheckService 构造降智检测服务，取样器为账号测试服务。
func ProvideAccountDegradeCheckService(accountTestService *AccountTestService) *AccountDegradeCheckService {
	var sampler DegradeCheckSampler
	if accountTestService != nil {
		sampler = accountTestService
	}
	return NewAccountDegradeCheckService(sampler)
}

// isOpenAIOAuthDegradeCheckAccount 报告账号是否为走 Codex 通道的 OpenAI OAuth 账号。
func isOpenAIOAuthDegradeCheckAccount(account *Account) bool {
	if account == nil || !account.IsOpenAI() || account.ParentAccountID != nil {
		return false
	}
	return account.Type == AccountTypeOAuth || account.Type == AccountTypeSetupToken
}

// SupportsDegradeCheck 报告账号是否可以执行降智检测。
func SupportsDegradeCheck(account *Account) bool {
	if account == nil || account.ParentAccountID != nil {
		return false
	}
	if isOpenAIOAuthDegradeCheckAccount(account) {
		return true
	}
	switch account.Type {
	case AccountTypeAPIKey, AccountTypeUpstream:
	default:
		return false
	}
	switch account.Platform {
	case PlatformAntigravity, PlatformComposite:
		return false
	}
	return strings.TrimSpace(account.GetCredential("api_key")) != ""
}

func (s *AccountDegradeCheckService) loadDetector(ctx context.Context) (*lmfpd.Detector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.detector != nil {
		return s.detector, nil
	}
	detector, err := lmfpd.Load(ctx, lmfpd.LoadOptions{})
	if err != nil {
		return nil, fmt.Errorf("load model fingerprint reference data: %w", err)
	}
	s.detector = detector
	return detector, nil
}

func (s *AccountDegradeCheckService) acquire(ctx context.Context) (func(), error) {
	select {
	case s.sem <- struct{}{}:
		return func() { <-s.sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func newDegradeCheckResult(account *Account, api, baseURL, model string) *DegradeCheckResult {
	return &DegradeCheckResult{
		AccountID:  account.ID,
		Platform:   account.Platform,
		API:        api,
		BaseURL:    baseURL,
		Model:      model,
		Candidates: []DegradeCheckCandidate{},
		Samples:    []DegradeCheckSample{},
	}
}

func (s *AccountDegradeCheckService) applyAnalysis(out *DegradeCheckResult, analysis *lmfpd.Analysis) {
	if analysis == nil {
		return
	}
	out.Decision = analysis.Decision
	out.Prediction = analysis.Prediction
	out.PredictionName = analysis.PredictionName
	out.FamilyPredictionName = analysis.FamilyPredictionName
	out.Probability = analysis.Probability
	out.ProbabilityStatus = analysis.ProbabilityStatus
	out.RankingScore = analysis.RankingScore
	out.UsedOutputs = analysis.UsedOutputs
	out.EvidenceLabel = analysis.Evidence.Label
	out.EvidenceReason = analysis.Evidence.Reason
	for i, candidate := range analysis.Results {
		if i >= degradeCheckMaxCandidates {
			break
		}
		out.Candidates = append(out.Candidates, DegradeCheckCandidate{
			Model:       candidate.Model,
			DisplayName: candidate.DisplayName,
			Family:      candidate.Family,
			FamilyName:  candidate.FamilyName,
			Score:       candidate.Score,
			Probability: candidate.Probability,
		})
	}
	if len(analysis.Results) == 0 && out.Error == nil {
		reason := analysis.Evidence.Reason
		out.Error = &reason
	}
}

// BuildDegradeSuspectMarker 构造写入账号 extra 的疑似降智标记。
// 手动检测（handler）与自动检测（runner）共用，保证标记结构一致。
func BuildDegradeSuspectMarker(account *Account, result *DegradeCheckResult) map[string]any {
	marker := map[string]any{
		"requested_model": result.Model,
		"effective_model": result.EffectiveModel,
		"prediction":      result.Prediction,
		"prediction_name": result.PredictionName,
		"decision":        result.Decision,
		"probability":     result.Probability,
		"detected_at":     time.Now().Format(time.RFC3339),
		"bank_built_at":   result.BankBuiltAt,
	}
	// 记录调度是否由检测关闭，解除时只恢复自己关掉的那部分。
	if account != nil {
		marker["schedulable_disabled_by_check"] = account.Schedulable
	}
	return marker
}

// IsDegradeSuspectAccount 报告账号是否已带疑似降智标记。
func IsDegradeSuspectAccount(account *Account) bool {
	if account == nil || account.Extra == nil {
		return false
	}
	marker, ok := account.Extra[DegradeCheckSuspectExtraKey].(map[string]any)
	return ok && marker != nil
}

// normalizeDegradeCheckModelName 归一化模型名用于比对：忽略大小写、首尾空白与 models/ 前缀。
func normalizeDegradeCheckModelName(name string) string {
	trimmed := strings.ToLower(strings.TrimSpace(name))
	return strings.TrimPrefix(trimmed, "models/")
}

// degradeCheckModelMatches 判断候选是否就是请求的模型。
// 参考库的显示名可能带别名（如 "gpt-6-astra/6.1-sol"），按 "/" 拆开后逐个比对。
func degradeCheckModelMatches(requested string, candidate DegradeCheckCandidate) bool {
	want := normalizeDegradeCheckModelName(requested)
	if want == "" {
		// 没有可比对的请求模型名时不做判定，避免误标。
		return true
	}
	for _, raw := range []string{candidate.Model, candidate.DisplayName} {
		for _, part := range strings.Split(raw, "/") {
			if normalizeDegradeCheckModelName(part) == want {
				return true
			}
		}
	}
	return false
}

// evaluateDegradeSuspect 按宽松规则判定疑似降智：只要有第一候选且名字与实际请求模型对不上就标记。
// 没有候选（无法评分 / 不像模型回答）时不标记。
func evaluateDegradeSuspect(out *DegradeCheckResult, effectiveModel string) {
	if out == nil {
		return
	}
	out.EffectiveModel = effectiveModel
	if len(out.Candidates) == 0 || strings.TrimSpace(out.Prediction) == "" {
		out.DegradeSuspect = false
		return
	}
	out.DegradeSuspect = !degradeCheckModelMatches(effectiveModel, out.Candidates[0])
}

// Check 对账号上游执行一轮检测并返回排名。
// 只有配置无效或参考数据不可用时才返回 error；取样失败写在结果的 samples / error 里。
func (s *AccountDegradeCheckService) Check(ctx context.Context, account *Account, req DegradeCheckRequest) (*DegradeCheckResult, error) {
	if s == nil {
		return nil, errors.New("degrade check service unavailable")
	}
	if account == nil {
		return nil, newDegradeCheckInputError("account not found")
	}
	model := strings.TrimSpace(req.Model)
	if model == "" {
		return nil, newDegradeCheckInputError("model is required")
	}
	if req.Count < 0 || req.Count > 3 {
		return nil, newDegradeCheckInputError("count must be an integer from 1 to 3")
	}
	if req.Strict && req.Count != 0 && req.Count != 3 {
		return nil, newDegradeCheckInputError("strict requires count 3")
	}

	if isOpenAIOAuthDegradeCheckAccount(account) {
		return s.checkOpenAIOAuth(ctx, account, model, req)
	}

	baseURL, apiKey, api, err := resolveDegradeCheckTarget(account, req.API)
	if err != nil {
		return nil, err
	}

	release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	detector, err := s.loadDetector(ctx)
	if err != nil {
		return nil, err
	}

	startedAt := time.Now()
	result, err := detector.Detect(ctx, lmfpd.DetectConfig{
		BaseURL:  baseURL,
		APIKey:   apiKey,
		Model:    model,
		API:      api,
		Effort:   strings.TrimSpace(req.Effort),
		NoStream: req.NoStream,
		Strict:   req.Strict,
		Count:    req.Count,
		Timeout:  degradeCheckSampleTimeout,
	})
	if err != nil {
		return nil, err
	}

	out := newDegradeCheckResult(account, string(api), baseURL, model)
	out.Error = result.Error
	out.BankBuiltAt = detector.BuiltAt()
	out.DurationMs = time.Since(startedAt).Milliseconds()
	for _, sample := range result.Samples {
		out.Samples = append(out.Samples, DegradeCheckSample{
			State:         sample.State,
			Count:         sample.Count,
			ExpectedCount: sample.ExpectedCount,
			FirstByteMs:   sample.FirstByteMs,
			ResponseModel: sample.ResponseModel,
			Error:         sample.Error,
		})
	}
	s.applyAnalysis(out, result.Analysis)
	evaluateDegradeSuspect(out, model)
	return out, nil
}

// checkOpenAIOAuth 通过账号测试链路对 OpenAI OAuth（Codex 通道）账号取样，再用 SDK 离线评分。
func (s *AccountDegradeCheckService) checkOpenAIOAuth(ctx context.Context, account *Account, model string, req DegradeCheckRequest) (*DegradeCheckResult, error) {
	if s.sampler == nil {
		return nil, errors.New("account test service unavailable for oauth sampling")
	}

	release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	detector, err := s.loadDetector(ctx)
	if err != nil {
		return nil, err
	}

	count := req.Count
	if count == 0 {
		count = 3
	}
	challenges, err := lmfpd.GenerateChallenges(count)
	if err != nil {
		return nil, newDegradeCheckInputError("%s", err.Error())
	}

	startedAt := time.Now()
	out := newDegradeCheckResult(account, string(lmfpd.APIResponses), chatgptCodexAPIURL, model)
	out.EffectiveModel = normalizeOpenAIModelForUpstream(account, account.GetMappedModel(model))
	out.Samples = make([]DegradeCheckSample, len(challenges))
	texts := make([]string, len(challenges))

	var wg sync.WaitGroup
	for i, challenge := range challenges {
		wg.Add(1)
		go func(index int, challenge lmfpd.Challenge) {
			defer wg.Done()
			sample := DegradeCheckSample{State: "failed", ExpectedCount: challenge.ExpectedCount}
			text, errMsg, sampleErr := s.sampler.RunPromptSample(ctx, account.ID, model, challenge.Prompt, true)
			switch {
			case sampleErr != nil || errMsg != "":
				message := errMsg
				if message == "" && sampleErr != nil {
					message = sampleErr.Error()
				}
				sample.Error = &message
			default:
				sample.State = "complete"
				sample.Count = len(lmfpd.ParseNumbers(text))
				texts[index] = text
			}
			out.Samples[index] = sample
		}(i, challenge)
	}
	wg.Wait()

	outputs := make([]lmfpd.Output, 0, len(challenges))
	for i, sample := range out.Samples {
		if sample.State == "complete" {
			outputs = append(outputs, lmfpd.Output{Text: texts[i], ExpectedCount: sample.ExpectedCount})
		}
	}

	out.BankBuiltAt = detector.BuiltAt()
	out.DurationMs = time.Since(startedAt).Milliseconds()

	if len(outputs) == 0 || (req.Strict && len(outputs) != 3) {
		message := "No valid samples. This round cannot be scored."
		if req.Strict {
			message = fmt.Sprintf("Strict mode requires 3/3 successful samples; received %d/3.", len(outputs))
		}
		out.Error = &message
		return out, nil
	}

	analysis, err := detector.Analyze(outputs, req.Strict)
	if err != nil {
		return nil, err
	}
	s.applyAnalysis(out, analysis)
	// 与真实转发一致：OAuth 账号先套用账号模型映射，再做上游模型名归一化。
	evaluateDegradeSuspect(out, normalizeOpenAIModelForUpstream(account, account.GetMappedModel(model)))
	return out, nil
}

// resolveDegradeCheckTarget 从账号凭证解析检测所需的 base_url、api_key 与协议。
// 只支持凭 base_url + api_key 直连上游的账号类型；OAuth 账号走 checkOpenAIOAuth。
func resolveDegradeCheckTarget(account *Account, apiOverride string) (string, string, lmfpd.API, error) {
	if account.ParentAccountID != nil {
		return "", "", "", newDegradeCheckInputError("shadow accounts do not hold credentials")
	}
	switch account.Type {
	case AccountTypeAPIKey, AccountTypeUpstream:
	default:
		return "", "", "", newDegradeCheckInputError("only apikey / upstream accounts can be checked directly")
	}
	switch account.Platform {
	case PlatformAntigravity, PlatformComposite:
		return "", "", "", newDegradeCheckInputError("platform %s is not supported", account.Platform)
	}

	apiKey := strings.TrimSpace(account.GetCredential("api_key"))
	if apiKey == "" {
		return "", "", "", newDegradeCheckInputError("account has no api_key credential")
	}

	credentialBaseURL := strings.TrimSpace(account.GetCredential("base_url"))
	baseURL := credentialBaseURL
	api := lmfpd.APIChatCompletions

	switch account.Platform {
	case PlatformAnthropic:
		api = lmfpd.APIMessages
		if baseURL == "" {
			baseURL = defaultAnthropicDegradeCheckBaseURL
		}
	case PlatformGemini:
		api = lmfpd.APIGemini
		if baseURL == "" {
			baseURL = defaultGeminiDegradeCheckBaseURL
		}
	case PlatformGrok:
		if grokBaseURL := strings.TrimSpace(account.GetGrokBaseURL()); grokBaseURL != "" {
			baseURL = grokBaseURL
		}
	default:
		// OpenAI 协议族：openai 原生、国产 OpenAI 兼容供应商、OpenCode Go、Ollama Cloud 等。
		if account.IsAnthropicProtocol() {
			api = lmfpd.APIMessages
			if protocolBaseURL := strings.TrimSpace(account.GetAnthropicProtocolBaseURL()); protocolBaseURL != "" {
				baseURL = protocolBaseURL
			}
		} else if openAIBaseURL := strings.TrimSpace(account.GetOpenAIBaseURL()); openAIBaseURL != "" {
			baseURL = openAIBaseURL
		}
		if account.IsOpenAI() && isOfficialOpenAIAPIHost(baseURL) {
			api = lmfpd.APIResponses
		}
	}

	if baseURL == "" {
		return "", "", "", newDegradeCheckInputError("account has no base_url to check against")
	}

	if override := strings.ToLower(strings.TrimSpace(apiOverride)); override != "" && override != "auto" {
		switch override {
		case string(lmfpd.APIResponses):
			api = lmfpd.APIResponses
		case string(lmfpd.APIChatCompletions), "chatcompletion", "cc":
			api = lmfpd.APIChatCompletions
		case string(lmfpd.APIMessages), "message":
			api = lmfpd.APIMessages
		case string(lmfpd.APIGemini):
			api = lmfpd.APIGemini
		default:
			return "", "", "", newDegradeCheckInputError("api must be auto, responses, chat_completions, messages, or gemini")
		}
	}

	return baseURL, apiKey, api, nil
}

func isOfficialOpenAIAPIHost(baseURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(parsed.Hostname(), ".")
	return strings.EqualFold(host, "api.openai.com")
}
