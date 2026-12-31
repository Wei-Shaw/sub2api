package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

const (
	maxReasoningEffortMappings = 64
	maxReasoningEffortValueLen = 64
	maxReasoningEffortModelLen = 200

	// ReasoningEffortOverLimitDowngrade rewrites values above the ceiling.
	ReasoningEffortOverLimitDowngrade = "downgrade"
	// ReasoningEffortOverLimitDeny rejects the request when the ceiling is exceeded.
	ReasoningEffortOverLimitDeny = "deny"
	// ReasoningEffortMappingDeny is a mapping target that rejects the request
	// when the matching source reasoning effort is present.
	ReasoningEffortMappingDeny = "deny"
	// ReasoningEffortPersistent is the canonical usage-log label for GPT-6.3
	// Persistent reasoning mode (Codex CLI "disabled" or Responses experimental.persistent).
	ReasoningEffortPersistent = "persistent"
)

var openAIReasoningEffortValues = []string{"minimal", "low", "medium", "high", "xhigh", "max"}
var anthropicReasoningEffortValues = []string{"low", "medium", "high", "xhigh", "max"}

func normalizeReasoningEffortMappingSource(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), "none") {
		return "none"
	}
	return NormalizeMaxReasoningEffort(raw)
}

func normalizeReasoningEffortMappingTarget(raw string) string {
	if isReasoningEffortMappingDeny(raw) {
		return ReasoningEffortMappingDeny
	}
	return NormalizeMaxReasoningEffort(raw)
}

func isReasoningEffortMappingDeny(raw string) bool {
	return strings.EqualFold(strings.TrimSpace(raw), ReasoningEffortMappingDeny)
}

type openAIReasoningEffortPolicyContextKey struct{}
type requestedReasoningEffortContextKey struct{}
type rawRequestedReasoningEffortContextKey struct{}
type pendingPersistentReasoningEffortContextKey struct{}
type requestedReasoningEffortInspectedContextKey struct{}

type openAIReasoningEffortPolicy struct {
	maxEffort string
	overLimit string
	mappings  []ReasoningEffortMapping
	model     string
}

// ReasoningEffortOverLimitError is returned when a group policy is set to deny
// requests whose explicit reasoning effort exceeds the ceiling.
type ReasoningEffortOverLimitError struct {
	Requested string
	Max       string
}

func (e *ReasoningEffortOverLimitError) Error() string {
	if e == nil {
		return "reasoning effort exceeds this group's limit"
	}
	requested := strings.TrimSpace(e.Requested)
	max := strings.TrimSpace(e.Max)
	if requested == "" && max == "" {
		return "reasoning effort exceeds this group's limit"
	}
	if requested == "" {
		return fmt.Sprintf("reasoning effort exceeds this group's limit of %q", max)
	}
	if max == "" {
		return fmt.Sprintf("reasoning effort %q exceeds this group's limit", requested)
	}
	return fmt.Sprintf("reasoning effort %q exceeds this group's limit of %q", requested, max)
}

// ReasoningEffortMappingDeniedError is returned when a group mapping target is
// set to deny the explicit reasoning effort on the request.
type ReasoningEffortMappingDeniedError struct {
	Requested string
}

func (e *ReasoningEffortMappingDeniedError) Error() string {
	if e == nil {
		return "reasoning effort is denied by this group's mapping policy"
	}
	requested := strings.TrimSpace(e.Requested)
	if requested == "" {
		return "reasoning effort is denied by this group's mapping policy"
	}
	return fmt.Sprintf("reasoning effort %q is denied by this group's mapping policy", requested)
}

// IsReasoningEffortPolicyDenied reports whether err is a local reasoning-effort
// policy rejection (ceiling deny or mapping deny).
func IsReasoningEffortPolicyDenied(err error) bool {
	if err == nil {
		return false
	}
	var overLimit *ReasoningEffortOverLimitError
	if errors.As(err, &overLimit) {
		return true
	}
	var mappingDenied *ReasoningEffortMappingDeniedError
	return errors.As(err, &mappingDenied)
}

var reasoningEffortSeparatorRemover = strings.NewReplacer("-", "", "_", "", " ", "")

// NormalizeMaxReasoningEffort validates and canonicalizes a group policy value.
// Empty means that the group does not impose a ceiling.
func NormalizeMaxReasoningEffort(raw string) string {
	value := strings.ToLower(strings.TrimSpace(raw))
	value = reasoningEffortSeparatorRemover.Replace(value)
	switch value {
	case "":
		return ""
	case "minimal":
		return "minimal"
	case "low":
		return "low"
	case "medium":
		return "medium"
	case "high":
		return "high"
	case "xhigh", "extrahigh":
		return "xhigh"
	case "max":
		return "max"
	default:
		return ""
	}
}

func reasoningEffortValuesForPlatform(platform string) []string {
	switch platform {
	case PlatformOpenAI, PlatformComposite:
		return openAIReasoningEffortValues
	case PlatformAnthropic:
		return anthropicReasoningEffortValues
	default:
		return nil
	}
}

func normalizeMaxReasoningEffortForPlatform(platform, raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}

	allowedValues := reasoningEffortValuesForPlatform(platform)
	if len(allowedValues) == 0 {
		return "", fmt.Errorf(
			"reasoning effort policy is only supported for platforms %q, %q, and %q",
			PlatformAnthropic,
			PlatformOpenAI,
			PlatformComposite,
		)
	}

	value := NormalizeMaxReasoningEffort(raw)
	for _, allowed := range allowedValues {
		if value == allowed {
			return value, nil
		}
	}
	return "", fmt.Errorf(
		"reasoning effort %q is not supported for platform %q; allowed values: %s",
		raw,
		platform,
		strings.Join(allowedValues, ", "),
	)
}

// NormalizeMaxReasoningEffortOverLimit canonicalizes the over-limit action.
// Empty means the historical default: automatically downgrade to the ceiling.
func NormalizeMaxReasoningEffortOverLimit(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", ReasoningEffortOverLimitDowngrade:
		return ReasoningEffortOverLimitDowngrade
	case ReasoningEffortOverLimitDeny:
		return ReasoningEffortOverLimitDeny
	default:
		return ""
	}
}

func normalizeMaxReasoningEffortOverLimitForPlatform(platform, raw string) (string, error) {
	value := NormalizeMaxReasoningEffortOverLimit(raw)
	if value == "" {
		return "", fmt.Errorf(
			"reasoning effort over-limit action %q is not supported; allowed values: %s, %s",
			raw,
			ReasoningEffortOverLimitDowngrade,
			ReasoningEffortOverLimitDeny,
		)
	}
	if value == ReasoningEffortOverLimitDowngrade {
		return value, nil
	}
	if len(reasoningEffortValuesForPlatform(platform)) == 0 {
		return "", fmt.Errorf(
			"reasoning effort policy is only supported for platforms %q, %q, and %q",
			PlatformAnthropic,
			PlatformOpenAI,
			PlatformComposite,
		)
	}
	return value, nil
}

func reasoningEffortRank(raw string) (int, bool) {
	switch NormalizeMaxReasoningEffort(raw) {
	case "minimal":
		return 1, true
	case "low":
		return 2, true
	case "medium":
		return 3, true
	case "high":
		return 4, true
	case "xhigh":
		return 5, true
	case "max":
		return 6, true
	default:
		return 0, false
	}
}

func normalizeReasoningEffortMatchType(matchType, model string) (string, error) {
	model = strings.TrimSpace(model)
	matchType = strings.ToLower(strings.TrimSpace(matchType))
	if model == "" {
		return "", nil
	}
	switch matchType {
	case "", domain.ReasoningEffortMatchExact:
		return domain.ReasoningEffortMatchExact, nil
	case domain.ReasoningEffortMatchPrefix:
		return domain.ReasoningEffortMatchPrefix, nil
	case domain.ReasoningEffortMatchSuffix:
		return domain.ReasoningEffortMatchSuffix, nil
	default:
		return "", fmt.Errorf("invalid match_type %q", matchType)
	}
}

func reasoningEffortMappingDuplicateKey(from, matchType, model string) string {
	return from + "\x00" + matchType + "\x00" + strings.ToLower(strings.TrimSpace(model))
}

func requestModelMatchesReasoningEffortMapping(requestModel, matchType, mappingModel string) bool {
	scope := strings.ToLower(strings.TrimSpace(mappingModel))
	req := strings.ToLower(strings.TrimSpace(requestModel))
	switch matchType {
	case "":
		return true
	case domain.ReasoningEffortMatchExact:
		return scope != "" && scope == req
	case domain.ReasoningEffortMatchPrefix:
		return scope != "" && req != "" && strings.HasPrefix(req, scope)
	case domain.ReasoningEffortMatchSuffix:
		return scope != "" && req != "" && strings.HasSuffix(req, scope)
	default:
		return false
	}
}

func selectReasoningEffortMapping(mappings []ReasoningEffortMapping, from, requestModel string) (ReasoningEffortMapping, bool) {
	type candidate struct {
		mapping       ReasoningEffortMapping
		matchStrength int
		patternLen    int
		index         int
	}
	candidates := make([]candidate, 0, len(mappings))
	for i, mapping := range mappings {
		if normalizeReasoningEffortMappingSource(mapping.From) != from {
			continue
		}
		model := strings.TrimSpace(mapping.Model)
		matchType, err := normalizeReasoningEffortMatchType(mapping.MatchType, model)
		if err != nil {
			continue
		}
		if !requestModelMatchesReasoningEffortMapping(requestModel, matchType, model) {
			continue
		}
		strength := 1
		patternLen := 0
		switch matchType {
		case domain.ReasoningEffortMatchExact:
			strength = 3
		case domain.ReasoningEffortMatchPrefix, domain.ReasoningEffortMatchSuffix:
			strength = 2
			patternLen = len(strings.ToLower(model))
		}
		candidates = append(candidates, candidate{
			mapping:       mapping,
			matchStrength: strength,
			patternLen:    patternLen,
			index:         i,
		})
	}
	if len(candidates) == 0 {
		return ReasoningEffortMapping{}, false
	}
	best := candidates[0]
	for _, item := range candidates[1:] {
		if item.matchStrength != best.matchStrength {
			if item.matchStrength > best.matchStrength {
				best = item
			}
			continue
		}
		if item.patternLen != best.patternLen {
			if item.patternLen > best.patternLen {
				best = item
			}
			continue
		}
		if item.index < best.index {
			best = item
		}
	}
	return best.mapping, true
}

// NormalizeReasoningEffortMappings validates group mapping rules against the
// fixed effort values supported by the selected platform. Optional model scopes are
// canonicalized to exact/prefix/suffix match; empty type and model keep the
// global all-models rule.
func NormalizeReasoningEffortMappings(platform string, raw []ReasoningEffortMapping) ([]ReasoningEffortMapping, error) {
	if len(raw) > maxReasoningEffortMappings {
		return nil, fmt.Errorf("reasoning effort mappings cannot exceed %d entries", maxReasoningEffortMappings)
	}

	normalized := make([]ReasoningEffortMapping, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for i, mapping := range raw {
		from := normalizeReasoningEffortMappingSource(mapping.From)
		to := normalizeReasoningEffortMappingTarget(mapping.To)
		if from == "" || to == "" {
			return nil, fmt.Errorf("reasoning effort mapping %d contains an empty or unknown value", i+1)
		}
		if len(from) > maxReasoningEffortValueLen || len(to) > maxReasoningEffortValueLen {
			return nil, fmt.Errorf("reasoning effort mapping %d values cannot exceed %d characters", i+1, maxReasoningEffortValueLen)
		}
		if from != "none" {
			if _, err := normalizeMaxReasoningEffortForPlatform(platform, from); err != nil {
				return nil, fmt.Errorf("reasoning effort mapping %d source: %w", i+1, err)
			}
		} else if len(reasoningEffortValuesForPlatform(platform)) == 0 {
			return nil, fmt.Errorf(
				"reasoning effort mapping %d source: reasoning effort policy is only supported for platforms %q and %q",
				i+1, PlatformOpenAI, PlatformComposite,
			)
		}
		if to != ReasoningEffortMappingDeny {
			if _, err := normalizeMaxReasoningEffortForPlatform(platform, to); err != nil {
				return nil, fmt.Errorf("reasoning effort mapping %d target: %w", i+1, err)
			}
		} else if len(reasoningEffortValuesForPlatform(platform)) == 0 {
			return nil, fmt.Errorf(
				"reasoning effort mapping %d target: reasoning effort policy is only supported for platforms %q, %q, and %q",
				i+1,
				PlatformAnthropic,
				PlatformOpenAI,
				PlatformComposite,
			)
		}
		model := strings.TrimSpace(mapping.Model)
		if len(model) > maxReasoningEffortModelLen {
			return nil, fmt.Errorf("reasoning effort mapping %d model cannot exceed %d characters", i+1, maxReasoningEffortModelLen)
		}
		matchType, err := normalizeReasoningEffortMatchType(mapping.MatchType, model)
		if err != nil {
			return nil, fmt.Errorf("reasoning effort mapping %d: %w", i+1, err)
		}
		key := reasoningEffortMappingDuplicateKey(from, matchType, model)
		if _, exists := seen[key]; exists {
			if model == "" {
				return nil, fmt.Errorf("duplicate reasoning effort mapping source %q", from)
			}
			return nil, fmt.Errorf("duplicate reasoning effort mapping source %q for %s model %q", from, matchType, strings.ToLower(model))
		}
		seen[key] = struct{}{}
		normalized = append(normalized, ReasoningEffortMapping{
			From:      from,
			To:        to,
			MatchType: matchType,
			Model:     model,
		})
	}
	return normalized, nil
}

func canonicalComparableReasoningEffort(raw string) string {
	if norm := NormalizeMaxReasoningEffort(raw); norm != "" {
		return norm
	}
	return reasoningEffortSeparatorRemover.Replace(strings.ToLower(strings.TrimSpace(raw)))
}

// ReasoningEffortValuesEqual reports whether two recorded reasoning effort
// values represent the same canonical level without collapsing distinct
// non-ceiling values (such as "none" and "persistent") together.
func ReasoningEffortValuesEqual(left, right string) bool {
	a := canonicalComparableReasoningEffort(left)
	b := canonicalComparableReasoningEffort(right)
	if a == "" && b == "" {
		return true
	}
	return a != "" && a == b
}

func hasGPT63ModelCandidate(bodyModel string, modelCandidates ...string) bool {
	for _, candidate := range modelCandidates {
		if openai.GPT63ModelID(candidate) != "" {
			return true
		}
	}
	return openai.GPT63ModelID(bodyModel) != ""
}

// WithRequestedReasoningEffort stores the client-requested effort captured from
// the inbound body before group policy or model-family remapping.
func WithRequestedReasoningEffort(ctx context.Context, effort string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	effort = strings.TrimSpace(effort)
	if effort == "" {
		return ctx
	}
	return context.WithValue(ctx, requestedReasoningEffortContextKey{}, effort)
}

func WithRawRequestedReasoningEffort(ctx context.Context, body []byte) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, captured := ctx.Value(rawRequestedReasoningEffortContextKey{}).(string); captured {
		return ctx
	}
	for _, path := range []string{"reasoning.effort", "reasoning_effort", "output_config.effort"} {
		field := gjson.GetBytes(body, path)
		if field.Type == gjson.String && strings.TrimSpace(field.String()) != "" {
			return context.WithValue(ctx, rawRequestedReasoningEffortContextKey{}, field.String())
		}
	}
	return ctx
}

func diagnosticRequestedReasoningEffortFromContext(ctx context.Context) *string {
	if ctx != nil {
		if raw, captured := ctx.Value(rawRequestedReasoningEffortContextKey{}).(string); captured {
			return &raw
		}
	}
	return RequestedReasoningEffortFromContext(ctx)
}

// WithPendingPersistentReasoningEffort marks a request whose inbound body
// carried a raw persistent reasoning marker ("disabled" or
// reasoning.experimental.persistent) under an unresolved model alias.
func WithPendingPersistentReasoningEffort(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, pendingPersistentReasoningEffortContextKey{}, true)
}

// MarkRequestedReasoningEffortInspected records that inbound requested effort
// extraction has already run on ctx so nested handler helpers do not rescan body.
func MarkRequestedReasoningEffortInspected(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestedReasoningEffortInspectedContextKey{}, true)
}

// IsRequestedReasoningEffortInspected reports whether inbound requested effort
// extraction has already run on ctx.
func IsRequestedReasoningEffortInspected(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	inspected, _ := ctx.Value(requestedReasoningEffortInspectedContextKey{}).(bool)
	return inspected
}

// RequestedReasoningEffortFromContext returns the inbound requested effort bound
// to ctx, or nil when none was captured.
func RequestedReasoningEffortFromContext(ctx context.Context) *string {
	if ctx == nil {
		return nil
	}
	value, ok := ctx.Value(requestedReasoningEffortContextKey{}).(string)
	if !ok {
		return nil
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}

// RequestedReasoningEffortFromContextForModels returns the inbound requested
// effort bound to ctx, resolving a pending persistent marker to "persistent"
// only when the first non-empty resolved model candidate (the actual effective
// upstream model) is a GPT-6.3 model.
func RequestedReasoningEffortFromContextForModels(ctx context.Context, modelCandidates ...string) *string {
	if ctx != nil {
		if pending, _ := ctx.Value(pendingPersistentReasoningEffortContextKey{}).(bool); pending {
			if openai.GPT63ModelID(firstNonEmpty(modelCandidates...)) != "" {
				value := ReasoningEffortPersistent
				return &value
			}
		}
	}
	return RequestedReasoningEffortFromContext(ctx)
}

// WithOpenAIReasoningEffortPolicy binds a group policy to a request after its
// concrete OpenAI-compatible target platform has been resolved. The policy is copied so
// retries and asynchronous forwarding cannot observe later slice mutations.
func WithOpenAIReasoningEffortPolicy(ctx context.Context, maxEffort string, mappings []ReasoningEffortMapping, overLimit string) context.Context {
	model, _ := RequestedPublicModelFromContext(ctx)
	return WithOpenAIReasoningEffortPolicyForModel(ctx, maxEffort, mappings, overLimit, model)
}

// WithOpenAIReasoningEffortPolicyForModel binds the original client model for
// mapping selection even when routing or channel mapping rewrites the body.
func WithOpenAIReasoningEffortPolicyForModel(ctx context.Context, maxEffort string, mappings []ReasoningEffortMapping, overLimit, model string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	policy := openAIReasoningEffortPolicy{
		maxEffort: maxEffort,
		overLimit: overLimit,
		mappings:  append([]ReasoningEffortMapping(nil), mappings...),
		model:     strings.TrimSpace(model),
	}
	return context.WithValue(ctx, openAIReasoningEffortPolicyContextKey{}, policy)
}

// WithOpenAIReasoningEffortPolicyForMessages preserves ordinary bridge defaults,
// but retains ceilings and none mappings for explicitly disabled thinking.
func WithOpenAIReasoningEffortPolicyForMessages(ctx context.Context, body []byte, maxEffort string, mappings []ReasoningEffortMapping, overLimit string) context.Context {
	effort := gjson.GetBytes(body, "output_config.effort")
	if effort.Type != gjson.String || strings.TrimSpace(effort.String()) == "" {
		if gjson.GetBytes(body, "thinking.type").String() != "disabled" {
			maxEffort = ""
		}
		noneMappings := make([]ReasoningEffortMapping, 0, len(mappings))
		for _, mapping := range mappings {
			if normalizeReasoningEffortMappingSource(mapping.From) == "none" {
				noneMappings = append(noneMappings, mapping)
			}
		}
		mappings = noneMappings
	}
	return WithOpenAIReasoningEffortPolicy(ctx, maxEffort, mappings, overLimit)
}

// ApplyOpenAIReasoningEffortPolicyFromContext applies a policy previously bound
// to the request. An unbound request is returned byte-for-byte unchanged.
func ApplyOpenAIReasoningEffortPolicyFromContext(ctx context.Context, body []byte) ([]byte, bool, error) {
	if ctx == nil {
		return body, false, nil
	}
	policy, ok := ctx.Value(openAIReasoningEffortPolicyContextKey{}).(openAIReasoningEffortPolicy)
	if !ok {
		return body, false, nil
	}
	model := policy.model
	if model == "" {
		model = strings.TrimSpace(gjson.GetBytes(body, "model").String())
	}
	return applyReasoningEffortPolicyForModel(body, policy.maxEffort, policy.mappings, policy.overLimit, model, diagnosticRequestedReasoningEffortFromContext(ctx))
}

func applyFinalOpenAIReasoningEffortCeiling(ctx context.Context, account *Account, body []byte, upstreamModel string) ([]byte, bool, error) {
	if ctx == nil || account == nil || !IsCNProvider(account.Platform) {
		return body, false, nil
	}
	policy, bound := ctx.Value(openAIReasoningEffortPolicyContextKey{}).(openAIReasoningEffortPolicy)
	maxRank, hasMax := reasoningEffortRank(policy.maxEffort)
	if !bound || !hasMax {
		return body, false, nil
	}
	glmModel := strings.HasPrefix(strings.ToLower(strings.TrimSpace(upstreamModel)), "glm-")
	requested := diagnosticRequestedReasoningEffortFromContext(ctx)
	if !glmModel {
		return applyReasoningEffortPolicyForModel(body, policy.maxEffort, nil, policy.overLimit, upstreamModel, requested)
	}
	tiers := []string{"high", "max"}
	if isGLMThreeTierForcedThinkingModel(upstreamModel) {
		tiers = []string{"low", "high", "max"}
	}
	result, changed := body, false
	for _, path := range []string{"reasoning.effort", "reasoning_effort", "output_config.effort"} {
		field := gjson.GetBytes(body, path)
		effort := strings.ToLower(strings.TrimSpace(field.String()))
		if field.Type != gjson.String || effort == "" || effort == "none" || effort == "minimal" {
			continue
		}
		rank, recognized := reasoningEffortRank(effort)
		original := field.String()
		if requested != nil {
			original = *requested
		}
		policyErr := &ReasoningEffortOverLimitError{Requested: original, Max: NormalizeMaxReasoningEffort(policy.maxEffort)}
		if rank > maxRank {
			if NormalizeMaxReasoningEffortOverLimit(policy.overLimit) == ReasoningEffortOverLimitDeny {
				return body, false, policyErr
			}
			rank = maxRank
		}
		target := ""
		for _, tier := range tiers {
			if tierRank, _ := reasoningEffortRank(tier); recognized && tierRank <= rank {
				target = tier
			}
		}
		if target == "" {
			ceiling := NormalizeMaxReasoningEffort(policy.maxEffort)
			return body, false, fmt.Errorf("%s has no supported native reasoning tier at or below %q: %w", upstreamModel, ceiling, policyErr)
		}
		if target != field.String() {
			updated, err := sjson.SetBytes(result, path, target)
			if err != nil {
				return body, false, err
			}
			result, changed = updated, true
		}
	}
	return result, changed, nil
}

// applyMessagesConvertedReasoningEffortPolicy validates the final outbound effort.
// CN mappings already ran on the original Messages model/effort before conversion;
// only recheck the ceiling here, since conversion/provider normalization may raise
// the effort. Reapplying mappings would chain rules or match the mapped model.
// OpenAI keeps its existing post-conversion mapping semantics.
func applyMessagesConvertedReasoningEffortPolicy(ctx context.Context, account *Account, body []byte, upstreamModel string) ([]byte, bool, error) {
	if account.Platform != PlatformOpenAI && !IsCNProvider(account.Platform) {
		return body, false, nil
	}
	updated, changed := body, false
	if account.Platform == PlatformOpenAI {
		var err error
		updated, changed, err = ApplyOpenAIReasoningEffortPolicyFromContext(ctx, body)
		if err != nil {
			return body, false, err
		}
	}
	if ctx != nil && IsCNProvider(account.Platform) {
		policy, bound := ctx.Value(openAIReasoningEffortPolicyContextKey{}).(openAIReasoningEffortPolicy)
		if bound && (policy.maxEffort != "" || len(policy.mappings) > 0) {
			glmModel := strings.HasPrefix(strings.ToLower(strings.TrimSpace(upstreamModel)), "glm-")
			if glmModel {
				if normalized, normalizedChanged := NormalizeGLMOpenAIReasoningEffort(updated, upstreamModel); normalizedChanged {
					updated, changed = normalized, true
				}
			}
			capped, cappedChanged, capErr := applyFinalOpenAIReasoningEffortCeiling(ctx, account, updated, upstreamModel)
			if capErr != nil {
				return body, false, capErr
			}
			updated, changed = capped, changed || cappedChanged
		}
	}
	return updated, changed, nil
}

func mapReasoningEffort(raw string, mappings []ReasoningEffortMapping, requestModel string) (string, bool) {
	value := strings.TrimSpace(raw)
	canonical := normalizeReasoningEffortMappingSource(value)
	if canonical == "" {
		return value, false
	}
	mapping, ok := selectReasoningEffortMapping(mappings, canonical, requestModel)
	if !ok {
		return value, false
	}
	return strings.TrimSpace(mapping.To), true
}

func sanitizeGroupReasoningEffortPolicy(group *Group) {
	if group == nil {
		return
	}
	maxEffort, maxErr := normalizeMaxReasoningEffortForPlatform(group.Platform, group.MaxReasoningEffort)
	mappings, mappingsErr := NormalizeReasoningEffortMappings(group.Platform, group.ReasoningEffortMappings)
	overLimit := NormalizeMaxReasoningEffortOverLimit(group.MaxReasoningEffortOverLimit)
	if maxErr != nil {
		maxEffort = ""
	}
	if mappingsErr != nil {
		mappings = []ReasoningEffortMapping{}
	}
	if overLimit == "" || (group.Platform != PlatformAnthropic && group.Platform != PlatformOpenAI && group.Platform != PlatformComposite) {
		overLimit = ReasoningEffortOverLimitDowngrade
	}
	group.MaxReasoningEffort = maxEffort
	group.MaxReasoningEffortOverLimit = overLimit
	group.ReasoningEffortMappings = mappings
}

// ApplyReasoningEffortPolicy applies one mapping (optionally scoped to
// the request model by exact name, prefix, or suffix) and then either caps
// known effort levels or rejects the request when the group is configured to
// deny values above the ceiling. A mapping whose target is deny rejects the
// request when that source value is present. Omitted values remain untouched
// so upstream defaults stay in control. It understands both OpenAI and
// Anthropic request field shapes, including Responses input[] configuration_update
// items used by Codex CLI for mid-session reasoning effort updates.
func ApplyReasoningEffortPolicy(body []byte, maxEffort string, mappings []ReasoningEffortMapping, overLimit string) ([]byte, bool, error) {
	return applyReasoningEffortPolicy(body, "", maxEffort, mappings, overLimit, nil, false)
}

func applyReasoningEffortPolicyForModel(body []byte, maxEffort string, mappings []ReasoningEffortMapping, overLimit, requestModel string, requested *string) ([]byte, bool, error) {
	return applyReasoningEffortPolicy(body, requestModel, maxEffort, mappings, overLimit, requested, false)
}

func applyReasoningEffortPolicy(body []byte, modelOverride, maxEffort string, mappings []ReasoningEffortMapping, overLimit string, requested *string, gpt63PersistentOnly bool) ([]byte, bool, error) {
	maxRank, hasMax := reasoningEffortRank(maxEffort)
	if len(body) == 0 || (!hasMax && (gpt63PersistentOnly || len(mappings) == 0)) {
		return body, false, nil
	}
	bodyModel := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	mappingModel := strings.TrimSpace(modelOverride)
	if mappingModel == "" {
		mappingModel = bodyModel
	}
	effectiveModel := bodyModel
	if gpt63PersistentOnly || effectiveModel == "" {
		effectiveModel = mappingModel
	}
	if gpt63PersistentOnly && openai.GPT63ModelID(effectiveModel) == "" {
		return body, false, nil
	}
	deny := hasMax && NormalizeMaxReasoningEffortOverLimit(overLimit) == ReasoningEffortOverLimitDeny
	canonicalMax := NormalizeMaxReasoningEffort(maxEffort)

	evaluateEffort := func(original string, useRequested bool) (string, bool, error) {
		effective := original
		if !gpt63PersistentOnly {
			mappedVal, mapped := mapReasoningEffort(original, mappings, mappingModel)
			effective = mappedVal
			if mapped && isReasoningEffortMappingDeny(effective) {
				inbound := normalizeReasoningEffortMappingSource(original)
				if inbound == "" {
					inbound = original
				}
				if useRequested && requested != nil {
					inbound = *requested
				}
				return "", false, &ReasoningEffortMappingDeniedError{Requested: inbound}
			}
		}
		if isGPT63PersistentEffort(effectiveModel, effective) {
			if hasMax {
				if deny {
					return "", false, &ReasoningEffortOverLimitError{Requested: "disabled", Max: canonicalMax}
				}
				effective = canonicalMax
			}
		} else if !gpt63PersistentOnly {
			if currentRank, recognized := reasoningEffortRank(effective); recognized {
				effective = NormalizeMaxReasoningEffort(effective)
				if hasMax && currentRank > maxRank {
					if deny {
						inbound := original
						if useRequested && requested != nil {
							inbound = *requested
						}
						return "", false, &ReasoningEffortOverLimitError{Requested: inbound, Max: canonicalMax}
					}
					effective = canonicalMax
				}
			}
		}
		return effective, effective != original, nil
	}

	result := body
	changed := false
	for _, path := range []string{"reasoning.effort", "reasoning_effort", "output_config.effort"} {
		field := gjson.GetBytes(result, path)
		if !field.Exists() || field.Type != gjson.String {
			continue
		}
		original := strings.TrimSpace(field.String())
		if original == "" {
			continue
		}

		effective, mutated, err := evaluateEffort(original, true)
		if err != nil {
			return body, false, err
		}
		if !mutated {
			continue
		}

		updated, err := sjson.SetBytes(result, path, effective)
		if err != nil {
			continue
		}
		result = updated
		changed = true
	}

	// 公开 Responses API 用独立的持久推理配置，降档时不能同时保留该配置和固定档位。
	const persistentPath = "reasoning.experimental.persistent"
	if hasMax && openai.GPT63ModelID(effectiveModel) != "" && gjson.GetBytes(result, persistentPath).IsObject() {
		if deny {
			return body, false, &ReasoningEffortOverLimitError{Requested: "persistent", Max: canonicalMax}
		}
		updated, err := sjson.DeleteBytes(result, persistentPath)
		if err != nil {
			return body, false, err
		}
		if len(gjson.GetBytes(updated, "reasoning.experimental").Map()) == 0 {
			updated, err = sjson.DeleteBytes(updated, "reasoning.experimental")
			if err != nil {
				return body, false, err
			}
		}
		result, err = sjson.SetBytes(updated, "reasoning.effort", canonicalMax)
		if err != nil {
			return body, false, err
		}
		changed = true
	}

	// Inspect only the active turn. Earlier updates belong to the prompt-cache prefix.
	if lastIdx, lastEffort := latestResponsesInputEffort(result, recognizedResponsesEffort(effectiveModel)); lastIdx >= 0 {
		effective, mutated, err := evaluateEffort(lastEffort, false)
		if err != nil {
			return body, false, err
		}
		if mutated {
			updated, err := sjson.SetBytes(result, fmt.Sprintf("input.%d.reasoning.effort", lastIdx), effective)
			if err == nil {
				result = updated
				changed = true
			}
		}
	}

	return result, changed, nil
}

func applyOpenAIWSReasoningEffortPolicy(payload []byte, hooks *OpenAIWSIngressHooks) ([]byte, error) {
	if hooks == nil || (hooks.MaxReasoningEffort == "" && len(hooks.ReasoningEffortMappings) == 0) {
		return payload, nil
	}
	capped, changed, err := ApplyOpenAIReasoningEffortPolicy(payload, hooks.MaxReasoningEffort, hooks.ReasoningEffortMappings, hooks.MaxReasoningEffortOverLimit)
	if err != nil {
		return payload, err
	}
	if changed {
		return capped, nil
	}
	return payload, nil
}

// enforceOpenAIWSGPT63PersistentCeiling enforces max_reasoning_effort on GPT-6.3
// Persistent mode ("disabled") once the frame's effective model is resolved
// (after session-model inheritance or channel/account model_mapping).
func enforceOpenAIWSGPT63PersistentCeiling(payload []byte, model string, hooks *OpenAIWSIngressHooks) ([]byte, error) {
	normalized, err := normalizeGPT63ResponsesRequest(payload, model)
	if err != nil {
		return payload, err
	}
	payload = normalized
	if hooks == nil || strings.TrimSpace(hooks.MaxReasoningEffort) == "" || openai.GPT63ModelID(model) == "" {
		return payload, nil
	}
	capped, changed, err := applyReasoningEffortPolicy(payload, model, hooks.MaxReasoningEffort, nil, hooks.MaxReasoningEffortOverLimit, nil, true)
	if err != nil {
		return payload, err
	}
	if changed {
		return capped, nil
	}
	return payload, nil
}

// enforceOpenAIGPT63PersistentCeilingFromContext enforces the group's
// max_reasoning_effort ceiling on GPT-6.3 Persistent mode ("disabled") once
// upstreamModel is resolved (after channel/account model_mapping), without
// re-applying ReasoningEffortMappings.
func enforceOpenAIGPT63PersistentCeilingFromContext(ctx context.Context, account *Account, upstreamModel string, body []byte) ([]byte, bool, error) {
	if account == nil || account.Platform != PlatformOpenAI || openai.GPT63ModelID(upstreamModel) == "" {
		return body, false, nil
	}
	maxEffort, overLimit := "", ""
	if ctx != nil {
		if policy, ok := ctx.Value(openAIReasoningEffortPolicyContextKey{}).(openAIReasoningEffortPolicy); ok {
			maxEffort, overLimit = policy.maxEffort, policy.overLimit
		} else if group, _ := ctx.Value(ctxkey.Group).(*Group); IsGroupContextValid(group) &&
			(group.Platform == PlatformOpenAI || group.Platform == PlatformComposite || group.Platform == PlatformAnthropic) {
			maxEffort, overLimit = group.MaxReasoningEffort, group.MaxReasoningEffortOverLimit
		}
	}
	if strings.TrimSpace(maxEffort) == "" {
		return body, false, nil
	}
	return applyReasoningEffortPolicy(body, upstreamModel, maxEffort, nil, overLimit, nil, true)
}

// ApplyOpenAIReasoningEffortPolicy is retained for OpenAI forwarding callers.
func ApplyOpenAIReasoningEffortPolicy(body []byte, maxEffort string, mappings []ReasoningEffortMapping, overLimit string) ([]byte, bool, error) {
	return ApplyReasoningEffortPolicy(body, maxEffort, mappings, overLimit)
}

// isGPT63PersistentEffort reports Codex CLI's wire value ("disabled") for
// GPT-6.3 Persistent mode, which runs beyond fixed reasoning ceilings.
func isGPT63PersistentEffort(model, effort string) bool {
	return openai.GPT63ModelID(model) != "" && strings.EqualFold(strings.TrimSpace(effort), "disabled")
}
