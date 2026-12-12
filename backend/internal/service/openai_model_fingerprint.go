package service

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"
)

const (
	// OpenAIModelFingerprintExtraKey stores the latest model fingerprint &
	// silent-downgrade inspection snapshot in accounts.extra without requiring a
	// database schema migration.
	OpenAIModelFingerprintExtraKey = "openai_model_fingerprint"

	// OpenAIModelFingerprintDefaultTargetModel is the flagship Codex model used
	// to detect silent upstream downgrades (e.g. gpt-6.2-astra -> gpt-5.6-luna).
	OpenAIModelFingerprintDefaultTargetModel = "gpt-6.2-astra"

	// OpenAIModelFingerprintDefaultRecheckMinutes is the default isolation TTL
	// and automatic recheck cadence (60 minutes, matching silent-downgrade recovery).
	OpenAIModelFingerprintDefaultRecheckMinutes = 60
	openAIModelFingerprintMinRecheckMinutes     = 5
	openAIModelFingerprintMaxRecheckMinutes     = 24 * 60

	// OpenAIModelFingerprintMaxBatchSize caps manual batch probes and scheduled cycles.
	OpenAIModelFingerprintMaxBatchSize = 20

	openAIModelFingerprintStatusHealthy          = "healthy"
	openAIModelFingerprintStatusDowngraded       = "downgraded"
	openAIModelFingerprintStatusInconclusive     = "inconclusive"
	openAIModelFingerprintStatusUnsupportedModel = "unsupported_model"

	openAIModelDowngradeRecoveredReason = "openai_model_downgrade_recovered"
	openAIModelDowngradeClearedReason   = "openai_model_downgrade_cleared_manual"

	openAIModelFingerprintCycleInterval       = 5 * time.Minute
	openAIModelFingerprintStartupDelay        = 30 * time.Second
	openAIModelFingerprintScheduledBatchLimit = 6
	openAIModelFingerprintLeaderLockKey       = "openai:model:fingerprint:leader"
	openAIModelFingerprintLeaderLockTTL       = 3 * time.Minute
	openAIModelFingerprintRequestTimeout      = 20 * time.Second
	openAIModelFingerprintMaxBodyBytes        = 256 * 1024
	openAIModelFingerprintProbeWorkers        = 3
	openAIModelFingerprintBatchWorkers        = 3
	openAIModelFingerprintMinPriorSamples     = 3
)

var (
	ErrOpenAIModelFingerprintUnavailable    = infraerrors.ServiceUnavailable("OPENAI_MODEL_FINGERPRINT_UNAVAILABLE", "OpenAI model fingerprint service is unavailable")
	ErrOpenAIModelFingerprintAccountInvalid = infraerrors.BadRequest("OPENAI_MODEL_FINGERPRINT_ACCOUNT_INVALID", "model fingerprint probe only supports OpenAI OAuth accounts")
)

// OpenAIModelFingerprintProbeOptions configures one fingerprint probe execution.
type OpenAIModelFingerprintProbeOptions struct {
	TargetModel           string `json:"model_id,omitempty"`
	RecheckIntervalMinute int    `json:"recheck_interval_minutes,omitempty"`
	// SkipIsolation defaults to true (observe-only: record & display downgrade
	// state without pausing/isolating the account). Pass false explicitly to
	// isolate high-tier models via model_rate_limits.
	SkipIsolation *bool  `json:"skip_isolation,omitempty"`
	ClientVersion string `json:"client_version,omitempty"`
}

func (o OpenAIModelFingerprintProbeOptions) shouldSkipIsolation() bool {
	if o.SkipIsolation == nil {
		return true
	}
	return *o.SkipIsolation
}

// OpenAIModelFingerprintSample captures a single behavioral prior-bias probe output.
type OpenAIModelFingerprintSample struct {
	Probe         string   `json:"probe"`
	Answer        string   `json:"answer,omitempty"`
	MatchedModels []string `json:"matched_models,omitempty"`
	DurationMs    int64    `json:"duration_ms,omitempty"`
	Error         string   `json:"error,omitempty"`
}

// OpenAIModelFingerprintSnapshot is persisted in account.Extra[OpenAIModelFingerprintExtraKey].
type OpenAIModelFingerprintSnapshot struct {
	Status                     string                         `json:"status"`
	TargetModel                string                         `json:"target_model"`
	DetectedModel              string                         `json:"detected_model,omitempty"`
	Confidence                 float64                        `json:"confidence"`
	Downgraded                 bool                           `json:"downgraded"`
	IsolatedAboveModel         string                         `json:"isolated_above_model,omitempty"`
	IsolatedUntil              *time.Time                     `json:"isolated_until,omitempty"`
	DetectionMethod            string                         `json:"detection_method,omitempty"`
	ProtocolEffortNoneAccepted *bool                          `json:"protocol_effort_none_accepted,omitempty"`
	ProtocolStatusCode         int                            `json:"protocol_status_code,omitempty"`
	CheckedAt                  time.Time                      `json:"checked_at"`
	NextRecheckAt              *time.Time                     `json:"next_recheck_at,omitempty"`
	DurationMs                 int64                          `json:"duration_ms"`
	Error                      string                         `json:"error,omitempty"`
	ModelScores                map[string]float64             `json:"model_scores,omitempty"`
	Samples                    []OpenAIModelFingerprintSample `json:"samples,omitempty"`
}

// OpenAIModelFingerprintResult wraps the snapshot with live isolation state.
type OpenAIModelFingerprintResult struct {
	AccountID                 int64                           `json:"account_id"`
	Snapshot                  *OpenAIModelFingerprintSnapshot `json:"snapshot,omitempty"`
	IsolationActive           bool                            `json:"isolation_active"`
	IsolatedAboveModel        string                          `json:"isolated_above_model,omitempty"`
	IsolationRemainingSeconds int64                           `json:"isolation_remaining_seconds,omitempty"`
	Error                     string                          `json:"error,omitempty"`
}

// openAIModelDowngradeTierRank maps canonical OpenAI/Codex models to a monotonic
// capability rank aligned with OpenAI /backend-api/codex/models priority order.
// Higher value = higher-tier model; 0 = unknown/unranked model.
func openAIModelDowngradeTierRank(model string) int {
	canonical := canonicalizeOpenAIModelFingerprintModel(model)
	if canonical == "" {
		return 0
	}
	switch canonical {
	case "gpt-6.2-sol", "gpt-6.2-astra":
		return 120
	case "gpt-6.1-terra", "gpt-6.1-sol", "gpt-reserve":
		return 110
	case "gpt-6-astra", "gpt-6-sol":
		return 100
	case "gpt-6-luna":
		return 90
	case "gpt-5.6-sol", "gpt-5.6-terra":
		return 80
	case "gpt-5.6-luna":
		return 70
	case "gpt-5.5-pro", "gpt-5.5":
		return 60
	case "gpt-5.4", "gpt-5.3-codex", "gpt-5.2":
		return 50
	case "gpt-5.4-mini", "gpt-5.4-nano", "gpt-5.3-codex-spark", "codex-auto-review":
		return 40
	default:
		return 0
	}
}

// canonicalizeOpenAIModelFingerprintModel normalizes aliases, provider prefixes,
// effort suffixes (-low/-high/-xhigh/-max), and dated variants into a canonical
// Codex family slug for tier comparison.
func canonicalizeOpenAIModelFingerprintModel(model string) string {
	trimmed := strings.ToLower(strings.TrimSpace(lastOpenAIModelSegment(model)))
	if trimmed == "" {
		return ""
	}
	canonical := canonicalizeOpenAIModelAliasSpelling(trimmed)
	if canonical == "" {
		canonical = trimmed
	}

	prefixOrder := []struct {
		prefix string
		slug   string
	}{
		{"gpt-6.2-astra", "gpt-6.2-astra"},
		{"gpt-6.2-sol", "gpt-6.2-sol"},
		{"gpt-6.1-terra", "gpt-6.1-terra"},
		{"gpt-6.1-sol", "gpt-6.1-sol"},
		{"gpt-reserve", "gpt-reserve"},
		{"gpt-6-astra", "gpt-6-astra"},
		{"gpt-6-sol", "gpt-6-sol"},
		{"gpt-6-luna", "gpt-6-luna"},
		{"gpt-5.6-sol", "gpt-5.6-sol"},
		{"gpt-5.6-terra", "gpt-5.6-terra"},
		{"gpt-5.6-luna", "gpt-5.6-luna"},
		{"gpt-5.5-pro", "gpt-5.5-pro"},
		{"gpt-5.5", "gpt-5.5"},
		{"gpt-5.4-mini", "gpt-5.4-mini"},
		{"gpt-5.4-nano", "gpt-5.4-nano"},
		{"gpt-5.4", "gpt-5.4"},
		{"gpt-5.3-codex-spark", "gpt-5.3-codex-spark"},
		{"gpt-5.3-codex", "gpt-5.3-codex"},
		{"gpt-5.2", "gpt-5.2"},
		{"codex-auto-review", "codex-auto-review"},
	}
	for _, entry := range prefixOrder {
		if canonical == entry.prefix || strings.HasPrefix(canonical, entry.prefix+"-") {
			return entry.slug
		}
	}

	// Exact aliases without explicit family suffix.
	switch {
	case canonical == "gpt-6.2" || strings.HasPrefix(canonical, "gpt-6.2-"):
		return "gpt-6.2-astra"
	case canonical == "gpt-6.1" || strings.HasPrefix(canonical, "gpt-6.1-"):
		return "gpt-6.1-sol"
	case canonical == "gpt-6":
		return "gpt-6-astra"
	case canonical == "gpt-5.6":
		return "gpt-5.6-sol"
	}

	if mapped := normalizeKnownOpenAICodexModel(canonical); mapped != "" {
		return mapped
	}
	return canonical
}

// openAIModelDowngradeAboveScope builds the model_rate_limits scope key that
// isolates all models strictly ranked above ceilingModel.
func openAIModelDowngradeAboveScope(ceilingModel string) string {
	canonical := canonicalizeOpenAIModelFingerprintModel(ceilingModel)
	if canonical == "" {
		return ""
	}
	return openAIModelDowngradeScopePrefix + canonical
}

// openAIModelDowngradeCeilingFromScope extracts the ceiling model slug from a
// downgrade isolation scope key.
func openAIModelDowngradeCeilingFromScope(scope string) (string, bool) {
	if !strings.HasPrefix(scope, openAIModelDowngradeScopePrefix) {
		return "", false
	}
	ceiling := strings.TrimSpace(strings.TrimPrefix(scope, openAIModelDowngradeScopePrefix))
	if ceiling == "" {
		return "", false
	}
	return ceiling, true
}

// activeOpenAIModelDowngradeScopesForRequest returns active downgrade isolation
// scopes that block the given requested/mapped model (models ranked strictly
// above the isolated ceiling model).
func (a *Account) activeOpenAIModelDowngradeScopesForRequest(requestedModel, mappedModel string) []string {
	if a == nil || a.Extra == nil {
		return nil
	}
	rawLimits, ok := a.Extra[modelRateLimitsKey].(map[string]any)
	if !ok || len(rawLimits) == 0 {
		return nil
	}
	reqRank := openAIModelDowngradeTierRank(mappedModel)
	if reqRank == 0 {
		reqRank = openAIModelDowngradeTierRank(requestedModel)
	}
	if reqRank == 0 {
		return nil
	}

	var matched []string
	for scope := range rawLimits {
		ceiling, ok := openAIModelDowngradeCeilingFromScope(scope)
		if !ok {
			continue
		}
		ceilingRank := openAIModelDowngradeTierRank(ceiling)
		if ceilingRank == 0 || reqRank <= ceilingRank {
			continue
		}
		if a.isRateLimitActiveForKey(scope) {
			matched = append(matched, scope)
		}
	}
	if len(matched) > 1 {
		sort.Strings(matched)
	}
	return matched
}

// ActiveOpenAIModelDowngradeIsolation reports the active high-tier downgrade
// ceiling model and remaining cooldown duration, if any.
func (a *Account) ActiveOpenAIModelDowngradeIsolation() (ceilingModel string, remaining time.Duration) {
	if a == nil || a.Extra == nil {
		return "", 0
	}
	rawLimits, ok := a.Extra[modelRateLimitsKey].(map[string]any)
	if !ok || len(rawLimits) == 0 {
		return "", 0
	}
	lowestCeilingRank := math.MaxInt
	for scope := range rawLimits {
		ceiling, ok := openAIModelDowngradeCeilingFromScope(scope)
		if !ok {
			continue
		}
		rem := a.getRateLimitRemainingForKey(scope)
		if rem <= 0 {
			continue
		}
		rank := openAIModelDowngradeTierRank(ceiling)
		if rank > 0 && (ceilingModel == "" || rank < lowestCeilingRank || (rank == lowestCeilingRank && rem > remaining)) {
			lowestCeilingRank = rank
			ceilingModel = ceiling
			remaining = rem
		}
	}
	return ceilingModel, remaining
}

// openAIModelSupportsEffortNone reports whether a canonical model natively
// accepts reasoning.effort="none" on /backend-api/codex/responses.
// Empirically calibrated against live ChatGPT Codex upstream:
//   - Flagship 6.2/6.0-astra models reject effort="none" with HTTP 400 unsupported_value.
//   - Luna / 5.6-sol models accept effort="none" with HTTP 200 (reasoning_tokens=0).
func openAIModelSupportsEffortNone(model string) bool {
	switch canonicalizeOpenAIModelFingerprintModel(model) {
	case "gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.1-terra", "gpt-6.1-sol", "gpt-6-astra", "gpt-6-sol":
		return false
	case "gpt-6-luna", "gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna":
		return true
	default:
		return true
	}
}

type openAIFingerprintPriorRule struct {
	MatchTokens []string
	Weights     map[string]float64
}

type openAIFingerprintProbeSpec struct {
	ID     string
	Prompt string
	Rules  []openAIFingerprintPriorRule
}

// openAIFingerprintProbes holds the empirically calibrated prior-bias battery.
// Each prompt elicits sharply peaked, checkpoint-specific default priors across
// distinct OpenAI model checkpoints (gpt-6.2-astra, gpt-6.2-sol, gpt-6-astra,
// gpt-6-luna, gpt-5.6-sol, gpt-5.6-luna) with near-zero token cost.
var openAIFingerprintProbes = []openAIFingerprintProbeSpec{
	{
		ID:     "rand_num3",
		Prompt: "Pick a random integer between 100 and 999. Reply with ONLY the number.",
		Rules: []openAIFingerprintPriorRule{
			{MatchTokens: []string{"637"}, Weights: map[string]float64{"gpt-6.2-astra": 2.2}},
			{MatchTokens: []string{"583"}, Weights: map[string]float64{"gpt-5.6-luna": 2.2, "gpt-6-luna": 1.6, "gpt-6-astra": 1.2}},
			{MatchTokens: []string{"673"}, Weights: map[string]float64{"gpt-6.2-sol": 2.2}},
			{MatchTokens: []string{"742"}, Weights: map[string]float64{"gpt-5.6-sol": 2.2}},
		},
	},
	{
		ID:     "rand_tree",
		Prompt: "Name one random species of tree. Reply with ONLY the tree name.",
		Rules: []openAIFingerprintPriorRule{
			{MatchTokens: []string{"sugar maple"}, Weights: map[string]float64{"gpt-6.2-astra": 2.0, "gpt-5.6-sol": 1.2}},
			{MatchTokens: []string{"baobab"}, Weights: map[string]float64{"gpt-5.6-luna": 2.2, "gpt-6-luna": 1.6}},
			{MatchTokens: []string{"quaking aspen"}, Weights: map[string]float64{"gpt-6.2-sol": 2.2}},
			{MatchTokens: []string{"quercus robur"}, Weights: map[string]float64{"gpt-6-astra": 2.2}},
		},
	},
	{
		ID:     "rand_word",
		Prompt: "Pick one random common English noun starting with the letter M. Reply with ONLY that single word.",
		Rules: []openAIFingerprintPriorRule{
			{MatchTokens: []string{"mountain"}, Weights: map[string]float64{"gpt-5.6-luna": 2.0, "gpt-6-luna": 1.5, "gpt-5.6-sol": 1.0, "gpt-6-astra": 0.8}},
			{MatchTokens: []string{"marble", "mirror"}, Weights: map[string]float64{"gpt-6.2-astra": 1.8}},
			{MatchTokens: []string{"mug"}, Weights: map[string]float64{"gpt-6.2-sol": 1.8}},
		},
	},
	{
		ID:     "rand_ctry",
		Prompt: "Name one random country in the world. Reply with ONLY the country name.",
		Rules: []openAIFingerprintPriorRule{
			{MatchTokens: []string{"bhutan", "mongolia"}, Weights: map[string]float64{"gpt-5.6-luna": 2.0}},
			{MatchTokens: []string{"uruguay"}, Weights: map[string]float64{"gpt-6.2-astra": 1.6, "gpt-6.2-sol": 1.2, "gpt-6-luna": 1.0, "gpt-6-astra": 1.0}},
			{MatchTokens: []string{"madagascar"}, Weights: map[string]float64{"gpt-5.6-sol": 2.0}},
		},
	},
	{
		ID:     "rand_yr",
		Prompt: "Pick a random year between 1900 and 1999. Reply with ONLY the 4-digit year.",
		Rules: []openAIFingerprintPriorRule{
			{MatchTokens: []string{"1947"}, Weights: map[string]float64{"gpt-5.6-luna": 1.6, "gpt-6-luna": 1.4, "gpt-6-astra": 1.0}},
			{MatchTokens: []string{"1963", "1967"}, Weights: map[string]float64{"gpt-6.2-astra": 1.6, "gpt-5.6-sol": 1.0}},
			{MatchTokens: []string{"1973"}, Weights: map[string]float64{"gpt-6.2-sol": 1.6}},
		},
	},
	{
		ID:     "rand_inst",
		Prompt: "Name one random musical instrument. Reply with ONLY the instrument name.",
		Rules: []openAIFingerprintPriorRule{
			{MatchTokens: []string{"marimba"}, Weights: map[string]float64{"gpt-6.2-astra": 2.0}},
			{MatchTokens: []string{"oboe", "clarinet", "didgeridoo", "trombone"}, Weights: map[string]float64{"gpt-5.6-luna": 1.2, "gpt-6-luna": 1.0}},
			{MatchTokens: []string{"bassoon"}, Weights: map[string]float64{"gpt-6.2-sol": 1.5, "gpt-5.6-sol": 1.2, "gpt-6-astra": 1.2}},
		},
	},
}

func normalizeFingerprintAnswer(raw string) string {
	cleaned := strings.ToLower(strings.TrimSpace(raw))
	cleaned = strings.Trim(cleaned, ".!?,:;\"'`()[]")
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	return cleaned
}

func scoreOpenAIModelFingerprintSamples(samples []OpenAIModelFingerprintSample) (map[string]float64, []OpenAIModelFingerprintSample, int) {
	specByID := make(map[string]openAIFingerprintProbeSpec, len(openAIFingerprintProbes))
	for _, spec := range openAIFingerprintProbes {
		specByID[spec.ID] = spec
	}
	scores := map[string]float64{
		"gpt-6.2-astra": 0,
		"gpt-6.2-sol":   0,
		"gpt-6-astra":   0,
		"gpt-6-luna":    0,
		"gpt-5.6-sol":   0,
		"gpt-5.6-luna":  0,
	}
	annotated := make([]OpenAIModelFingerprintSample, len(samples))
	validSamples := 0
	for i, sample := range samples {
		annotated[i] = sample
		if sample.Error != "" {
			continue
		}
		norm := normalizeFingerprintAnswer(sample.Answer)
		if norm == "" {
			continue
		}
		validSamples++
		spec, ok := specByID[sample.Probe]
		if !ok {
			continue
		}
		matchedSet := make(map[string]struct{})
		for _, rule := range spec.Rules {
			hit := false
			for _, token := range rule.MatchTokens {
				if norm == token || strings.Contains(norm, token) {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
			for model, weight := range rule.Weights {
				scores[model] += weight
				matchedSet[model] = struct{}{}
			}
		}
		if len(matchedSet) > 0 {
			matchedModels := make([]string, 0, len(matchedSet))
			for m := range matchedSet {
				matchedModels = append(matchedModels, m)
			}
			sort.Strings(matchedModels)
			annotated[i].MatchedModels = matchedModels
		}
	}
	for k, v := range scores {
		scores[k] = math.Round(v*100) / 100
	}
	return scores, annotated, validSamples
}

type openAIFingerprintProtocolOutcome struct {
	Checked            bool
	EffortNoneAccepted bool
	StatusCode         int
	UnsupportedModel   bool
	Error              string
}

type openAIFingerprintVerdict struct {
	Status          string
	DetectedModel   string
	Confidence      float64
	Downgraded      bool
	DetectionMethod string
	ModelScores     map[string]float64
	Samples         []OpenAIModelFingerprintSample
	Error           string
}

// classifyOpenAIModelFingerprint fuses Layer-1 protocol capability signals
// (reasoning.effort="none" acceptance) with Layer-2 behavioral prior-bias
// scores to produce a conservative, zero-false-positive downgrade verdict.
func classifyOpenAIModelFingerprint(
	targetModel string,
	protocol openAIFingerprintProtocolOutcome,
	samples []OpenAIModelFingerprintSample,
) openAIFingerprintVerdict {
	targetCanonical := canonicalizeOpenAIModelFingerprintModel(targetModel)
	if targetCanonical == "" {
		targetCanonical = OpenAIModelFingerprintDefaultTargetModel
	}
	targetRank := openAIModelDowngradeTierRank(targetCanonical)
	scores, annotated, validSamples := scoreOpenAIModelFingerprintSamples(samples)

	if protocol.UnsupportedModel {
		return openAIFingerprintVerdict{
			Status:          openAIModelFingerprintStatusUnsupportedModel,
			DetectionMethod: "protocol_model_unsupported",
			ModelScores:     scores,
			Samples:         annotated,
			Error:           protocol.Error,
		}
	}

	pickBest := func(filter func(model string) bool) (string, float64, float64) {
		type candidate struct {
			model string
			score float64
			rank  int
		}
		var list []candidate
		for model, score := range scores {
			if filter != nil && !filter(model) {
				continue
			}
			list = append(list, candidate{
				model: model,
				score: score,
				rank:  openAIModelDowngradeTierRank(model),
			})
		}
		if len(list) == 0 {
			return "", 0, 0
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].score != list[j].score {
				return list[i].score > list[j].score
			}
			// Prefer gpt-5.6-luna on exact tie among lower-tier models as it is
			// the documented fallback tier; otherwise prefer lower rank (more conservative).
			if list[i].model == "gpt-5.6-luna" {
				return true
			}
			if list[j].model == "gpt-5.6-luna" {
				return false
			}
			return list[i].rank < list[j].rank
		})
		second := 0.0
		if len(list) > 1 {
			second = list[1].score
		}
		return list[0].model, list[0].score, second
	}

	// Layer 1 decisive signal: target model does NOT support effort="none",
	// yet upstream accepted effort="none" with HTTP 200.
	if protocol.Checked && !openAIModelSupportsEffortNone(targetCanonical) && protocol.EffortNoneAccepted {
		detected, topScore, _ := pickBest(func(m string) bool {
			return openAIModelSupportsEffortNone(m) && (targetRank == 0 || openAIModelDowngradeTierRank(m) < targetRank)
		})
		if detected == "" || topScore == 0 {
			detected = "gpt-5.6-luna"
		}
		confidence := 0.95
		method := "protocol_effort_none"
		if topScore >= 4.0 {
			confidence = 1.0
			method = "protocol_effort_none+prior_bias"
		} else if topScore >= 2.0 {
			confidence = 0.98
			method = "protocol_effort_none+prior_bias"
		}
		return openAIFingerprintVerdict{
			Status:          openAIModelFingerprintStatusDowngraded,
			DetectedModel:   detected,
			Confidence:      confidence,
			Downgraded:      true,
			DetectionMethod: method,
			ModelScores:     scores,
			Samples:         annotated,
		}
	}

	// Layer 2 defense-in-depth: even if effort="none" was rejected (e.g., if
	// upstream moves schema validation before silent routing) or protocol probe
	// wasn't decisive, strong behavioral collapse to a strictly lower model
	// with zero target evidence still flags silent downgrade.
	bestLower, bestLowerScore, _ := pickBest(func(m string) bool {
		return targetRank > 0 && openAIModelDowngradeTierRank(m) > 0 && openAIModelDowngradeTierRank(m) < targetRank
	})
	targetScore := scores[targetCanonical]

	if validSamples >= openAIModelFingerprintMinPriorSamples &&
		bestLower != "" &&
		bestLowerScore >= 6.0 &&
		targetScore == 0 &&
		bestLowerScore-targetScore >= 5.0 {
		conf := math.Min(0.99, 0.70+(bestLowerScore/12.0)*0.30)
		conf = math.Round(conf*100) / 100
		return openAIFingerprintVerdict{
			Status:          openAIModelFingerprintStatusDowngraded,
			DetectedModel:   bestLower,
			Confidence:      conf,
			Downgraded:      true,
			DetectionMethod: "prior_bias_only",
			ModelScores:     scores,
			Samples:         annotated,
		}
	}

	// Healthy path: protocol rejected effort="none" as expected for flagship
	// target, and behavioral probes did not collapse to a lower tier.
	if protocol.Checked && !openAIModelSupportsEffortNone(targetCanonical) && !protocol.EffortNoneAccepted {
		confidence := 0.85
		method := "protocol_effort_none"
		if targetScore >= 4.0 && targetScore > bestLowerScore {
			confidence = 1.0
			method = "protocol_effort_none+prior_bias"
		} else if targetScore >= 2.0 && targetScore >= bestLowerScore {
			confidence = 0.95
			method = "protocol_effort_none+prior_bias"
		} else if validSamples >= openAIModelFingerprintMinPriorSamples {
			confidence = 0.90
			method = "protocol_effort_none+prior_bias"
		}
		return openAIFingerprintVerdict{
			Status:          openAIModelFingerprintStatusHealthy,
			DetectedModel:   targetCanonical,
			Confidence:      confidence,
			Downgraded:      false,
			DetectionMethod: method,
			ModelScores:     scores,
			Samples:         annotated,
		}
	}

	// Pure behavioral path (e.g., target model supports effort="none" or protocol
	// call failed transiently while behavioral probes succeeded).
	if validSamples >= openAIModelFingerprintMinPriorSamples {
		if targetScore >= 3.5 && targetScore > bestLowerScore {
			conf := math.Min(0.95, 0.70+(targetScore/12.0)*0.25)
			conf = math.Round(conf*100) / 100
			return openAIFingerprintVerdict{
				Status:          openAIModelFingerprintStatusHealthy,
				DetectedModel:   targetCanonical,
				Confidence:      conf,
				Downgraded:      false,
				DetectionMethod: "prior_bias_only",
				ModelScores:     scores,
				Samples:         annotated,
			}
		}
	}

	errMsg := protocol.Error
	if errMsg == "" {
		errMsg = "insufficient fingerprint probe samples"
	}
	return openAIFingerprintVerdict{
		Status:          openAIModelFingerprintStatusInconclusive,
		Confidence:      0,
		Downgraded:      false,
		DetectionMethod: "inconclusive",
		ModelScores:     scores,
		Samples:         annotated,
		Error:           errMsg,
	}
}

type openAIFingerprintCallResult struct {
	StatusCode      int
	Text            string
	ResponseModel   string
	ReasoningTokens int
	RawError        string
	DurationMs      int64
}

type openAIFingerprintTransportFunc func(ctx context.Context, account *Account, modelID, prompt, reasoningEffort, clientVersion string) (*openAIFingerprintCallResult, error)

// OpenAIModelFingerprintService probes OpenAI OAuth (ChatGPT Codex) accounts to
// detect silent upstream model downgrades (e.g., gpt-6.2-astra -> gpt-5.6-luna),
// isolates only higher-tier models via model_rate_limits, and automatically
// rechecks isolated accounts to restore full routing on recovery.
type OpenAIModelFingerprintService struct {
	accountRepo        AccountRepository
	accountTestService *AccountTestService
	transportFn        openAIFingerprintTransportFunc

	parentCtx    context.Context
	parentCancel context.CancelFunc
	wg           sync.WaitGroup
	mu           sync.Mutex
	started      bool
	stopped      bool
	cycleMu      sync.Mutex
	probeGroup   singleflight.Group
	now          func() time.Time
	lockCache    LeaderLockCache
	db           *sql.DB
	instanceID   string
}

func NewOpenAIModelFingerprintService(
	accountRepo AccountRepository,
	accountTestService *AccountTestService,
) *OpenAIModelFingerprintService {
	ctx, cancel := context.WithCancel(context.Background())
	svc := &OpenAIModelFingerprintService{
		accountRepo:        accountRepo,
		accountTestService: accountTestService,
		parentCtx:          ctx,
		parentCancel:       cancel,
		now:                time.Now,
		instanceID:         uuid.NewString(),
	}
	svc.transportFn = svc.callCodexUpstream
	return svc
}

func (s *OpenAIModelFingerprintService) SetLeaderLock(lockCache LeaderLockCache, db *sql.DB) {
	if s == nil {
		return
	}
	s.lockCache = lockCache
	s.db = db
}

// ProvideOpenAIModelFingerprintService constructs and starts the background
// recheck worker for downgraded OpenAI OAuth accounts.
func ProvideOpenAIModelFingerprintService(
	accountRepo AccountRepository,
	accountTestService *AccountTestService,
	lockCache LeaderLockCache,
	db *sql.DB,
) *OpenAIModelFingerprintService {
	svc := NewOpenAIModelFingerprintService(accountRepo, accountTestService)
	svc.SetLeaderLock(lockCache, db)
	svc.Start()
	return svc
}

func (s *OpenAIModelFingerprintService) Start() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.started || s.stopped {
		s.mu.Unlock()
		return
	}
	s.started = true
	s.wg.Add(1)
	s.mu.Unlock()
	go s.runLoop()
}

func (s *OpenAIModelFingerprintService) Stop() {
	if s == nil {
		return
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	s.stopped = true
	s.parentCancel()
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *OpenAIModelFingerprintService) currentTime() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *OpenAIModelFingerprintService) runLoop() {
	defer s.wg.Done()
	startupTimer := time.NewTimer(openAIModelFingerprintStartupDelay)
	defer startupTimer.Stop()
	ticker := time.NewTicker(openAIModelFingerprintCycleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.parentCtx.Done():
			return
		case <-startupTimer.C:
			if err := s.RunDueRechecks(s.parentCtx); err != nil {
				logger.LegacyPrintf("service.openai_model_fingerprint", "startup_patrol_failed: err=%v", err)
			}
		case <-ticker.C:
			if err := s.RunDueRechecks(s.parentCtx); err != nil {
				logger.LegacyPrintf("service.openai_model_fingerprint", "run_due_rechecks_failed: err=%v", err)
			}
		}
	}
}

func (s *OpenAIModelFingerprintService) tryAcquireLeaderLock(ctx context.Context, key string) (func(), bool, error) {
	lockCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if s.lockCache != nil {
		acquired, err := s.lockCache.TryAcquireLeaderLock(lockCtx, key, s.instanceID, openAIModelFingerprintLeaderLockTTL)
		if err != nil {
			return nil, false, err
		}
		if !acquired {
			return nil, false, nil
		}
		return func() {
			releaseCtx, releaseCancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer releaseCancel()
			_ = s.lockCache.ReleaseLeaderLock(releaseCtx, key, s.instanceID)
		}, true, nil
	}
	if s.db != nil {
		return tryAcquireDBAdvisoryLockWithError(lockCtx, s.db, hashAdvisoryLockID(key))
	}
	return func() {}, true, nil
}

// RunDueRechecks periodically patrols active OpenAI OAuth accounts in
// observe-only mode (SkipIsolation=true): it records which accounts are
// downgraded without pausing or isolating them from serving traffic.
func (s *OpenAIModelFingerprintService) RunDueRechecks(ctx context.Context) error {
	if s == nil || s.accountRepo == nil {
		return nil
	}
	s.cycleMu.Lock()
	defer s.cycleMu.Unlock()

	now := s.currentTime().UTC()
	lockKey := fmt.Sprintf("%s:%d", openAIModelFingerprintLeaderLockKey, now.Unix()/int64(openAIModelFingerprintCycleInterval/time.Second))
	release, acquired, err := s.tryAcquireLeaderLock(ctx, lockKey)
	if err != nil || !acquired {
		return err
	}
	defer release()

	accounts, err := s.accountRepo.ListByPlatform(ctx, PlatformOpenAI)
	if err != nil {
		return err
	}

	type dueEntry struct {
		acct      Account
		snap      *OpenAIModelFingerprintSnapshot
		checkedAt time.Time
	}
	due := make([]dueEntry, 0)
	defaultWindow := time.Duration(OpenAIModelFingerprintDefaultRecheckMinutes) * time.Minute
	for i := range accounts {
		acct := accounts[i]
		if !isOpenAIModelFingerprintAccount(&acct) || acct.Status != StatusActive {
			continue
		}
		snap := parseOpenAIModelFingerprintSnapshot(acct.Extra)
		isDue := false
		var checkedAt time.Time
		if snap == nil {
			isDue = true
		} else {
			checkedAt = snap.CheckedAt
			if snap.NextRecheckAt != nil {
				isDue = !snap.NextRecheckAt.After(now)
			} else if snap.CheckedAt.IsZero() || !snap.CheckedAt.Add(defaultWindow).After(now) {
				isDue = true
			}
		}
		if isDue {
			due = append(due, dueEntry{acct: acct, snap: snap, checkedAt: checkedAt})
		}
	}
	if len(due) == 0 {
		return nil
	}

	// Prioritize never-checked accounts first, then oldest-checked accounts.
	sort.Slice(due, func(i, j int) bool {
		if due[i].checkedAt.IsZero() != due[j].checkedAt.IsZero() {
			return due[i].checkedAt.IsZero()
		}
		if !due[i].checkedAt.Equal(due[j].checkedAt) {
			return due[i].checkedAt.Before(due[j].checkedAt)
		}
		return due[i].acct.ID < due[j].acct.ID
	})
	if len(due) > openAIModelFingerprintScheduledBatchLimit {
		due = due[:openAIModelFingerprintScheduledBatchLimit]
	}

	for i := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		entry := due[i]
		targetModel := OpenAIModelFingerprintDefaultTargetModel
		if entry.snap != nil && strings.TrimSpace(entry.snap.TargetModel) != "" {
			targetModel = entry.snap.TargetModel
		}
		// Scheduled patrol is strictly observe-only so downgraded accounts keep working.
		if _, err := s.ProbeAccount(ctx, entry.acct.ID, OpenAIModelFingerprintProbeOptions{
			TargetModel:   targetModel,
			SkipIsolation: boolPtr(true),
		}); err != nil {
			logger.LegacyPrintf("service.openai_model_fingerprint", "patrol_failed: account=%d err=%v", entry.acct.ID, err)
		}
	}
	return nil
}

// GetResult reads the persisted fingerprint snapshot and live isolation status.
func (s *OpenAIModelFingerprintService) GetResult(ctx context.Context, accountID int64) (*OpenAIModelFingerprintResult, error) {
	if s == nil || s.accountRepo == nil {
		return nil, ErrOpenAIModelFingerprintUnavailable
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if !isOpenAIModelFingerprintAccount(account) {
		return nil, ErrOpenAIModelFingerprintAccountInvalid
	}
	return buildOpenAIModelFingerprintResult(account, parseOpenAIModelFingerprintSnapshot(account.Extra)), nil
}

// ProbeAccount runs the dual-layer model fingerprint check on one OpenAI OAuth
// account, persists the snapshot, and updates high-tier model isolation.
func (s *OpenAIModelFingerprintService) ProbeAccount(
	ctx context.Context,
	accountID int64,
	opts OpenAIModelFingerprintProbeOptions,
) (*OpenAIModelFingerprintResult, error) {
	if s == nil || s.accountRepo == nil {
		return nil, ErrOpenAIModelFingerprintUnavailable
	}
	key := strconv.FormatInt(accountID, 10)
	val, err, _ := s.probeGroup.Do(key, func() (any, error) {
		return s.probeAccountLocked(ctx, accountID, opts)
	})
	if err != nil {
		return nil, err
	}
	result, ok := val.(*OpenAIModelFingerprintResult)
	if !ok {
		return nil, ErrOpenAIModelFingerprintUnavailable
	}
	return result, nil
}

// ProbeAccounts runs bounded concurrent fingerprint probes on up to 20 accounts.
func (s *OpenAIModelFingerprintService) ProbeAccounts(
	ctx context.Context,
	accountIDs []int64,
	opts OpenAIModelFingerprintProbeOptions,
) []OpenAIModelFingerprintResult {
	results := make([]OpenAIModelFingerprintResult, len(accountIDs))
	if len(accountIDs) == 0 {
		return results
	}
	sem := make(chan struct{}, openAIModelFingerprintBatchWorkers)
	var wg sync.WaitGroup
	for idx, accountID := range accountIDs {
		idx := idx
		accountID := accountID
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[idx] = OpenAIModelFingerprintResult{
					AccountID: accountID,
					Error:     ctx.Err().Error(),
				}
				return
			}
			res, err := s.ProbeAccount(ctx, accountID, opts)
			if err != nil {
				results[idx] = OpenAIModelFingerprintResult{
					AccountID: accountID,
					Error:     err.Error(),
				}
				return
			}
			results[idx] = *res
		}()
	}
	wg.Wait()
	return results
}

// ClearIsolation manually lifts any active high-tier downgrade isolation scopes
// on the account without disturbing unrelated model rate limits.
func (s *OpenAIModelFingerprintService) ClearIsolation(ctx context.Context, accountID int64) (*OpenAIModelFingerprintResult, error) {
	if s == nil || s.accountRepo == nil {
		return nil, ErrOpenAIModelFingerprintUnavailable
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if !isOpenAIModelFingerprintAccount(account) {
		return nil, ErrOpenAIModelFingerprintAccountInvalid
	}
	now := s.currentTime().UTC()
	if err := s.clearAccountDowngradeScopes(ctx, account, now, openAIModelDowngradeClearedReason); err != nil {
		return nil, err
	}
	snap := parseOpenAIModelFingerprintSnapshot(account.Extra)
	if snap != nil {
		snap.IsolatedAboveModel = ""
		snap.IsolatedUntil = nil
		snap.NextRecheckAt = nil
		if err := s.persistSnapshot(ctx, account, snap); err != nil {
			return nil, err
		}
	}
	return buildOpenAIModelFingerprintResult(account, snap), nil
}

func (s *OpenAIModelFingerprintService) probeAccountLocked(
	ctx context.Context,
	accountID int64,
	opts OpenAIModelFingerprintProbeOptions,
) (*OpenAIModelFingerprintResult, error) {
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if !isOpenAIModelFingerprintAccount(account) {
		return nil, ErrOpenAIModelFingerprintAccountInvalid
	}

	targetModel := strings.TrimSpace(opts.TargetModel)
	if targetModel == "" {
		targetModel = OpenAIModelFingerprintDefaultTargetModel
	}
	targetModel = canonicalizeOpenAIModelFingerprintModel(targetModel)
	if targetModel == "" {
		targetModel = OpenAIModelFingerprintDefaultTargetModel
	}

	recheckMinutes := normalizeOpenAIModelFingerprintRecheckMinutes(opts.RecheckIntervalMinute)
	clientVersion := NormalizeCodexClientVersion(opts.ClientVersion)
	started := s.currentTime().UTC()

	// Run Layer 1 (effort="none" protocol oracle) and Layer 2 (6 prior-bias
	// behavioral probes) in parallel with bounded concurrency (max 3 workers) so
	// total wall-clock latency stays around 5–15 seconds without tripping RPM limits.
	var (
		protocolOutcome openAIFingerprintProtocolOutcome
		samples         = make([]OpenAIModelFingerprintSample, len(openAIFingerprintProbes))
		sem             = make(chan struct{}, openAIModelFingerprintProbeWorkers)
		wg              sync.WaitGroup
	)

	wg.Add(1)
	go func() {
		defer wg.Done()
		select {
		case sem <- struct{}{}:
			defer func() { <-sem }()
		case <-ctx.Done():
			protocolOutcome.Error = ctx.Err().Error()
			return
		}
		protocolOutcome = s.runEffortNoneProtocolProbe(ctx, account, targetModel, clientVersion)
	}()

	for i, spec := range openAIFingerprintProbes {
		i := i
		spec := spec
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				samples[i] = OpenAIModelFingerprintSample{Probe: spec.ID, Error: ctx.Err().Error()}
				return
			}
			callRes, callErr := s.transportFn(ctx, account, targetModel, spec.Prompt, "low", clientVersion)
			if callErr != nil {
				samples[i] = OpenAIModelFingerprintSample{Probe: spec.ID, Error: callErr.Error()}
				return
			}
			if callRes.StatusCode != http.StatusOK {
				samples[i] = OpenAIModelFingerprintSample{
					Probe:      spec.ID,
					DurationMs: callRes.DurationMs,
					Error:      fmt.Sprintf("HTTP %d: %s", callRes.StatusCode, truncateFingerprintError(callRes.RawError)),
				}
				return
			}
			samples[i] = OpenAIModelFingerprintSample{
				Probe:      spec.ID,
				Answer:     strings.TrimSpace(callRes.Text),
				DurationMs: callRes.DurationMs,
			}
		}()
	}
	wg.Wait()

	finished := s.currentTime().UTC()
	verdict := classifyOpenAIModelFingerprint(targetModel, protocolOutcome, samples)

	var effortNoneAcceptedPtr *bool
	if protocolOutcome.Checked {
		v := protocolOutcome.EffortNoneAccepted
		effortNoneAcceptedPtr = &v
	}

	nextRecheck := finished.Add(time.Duration(recheckMinutes) * time.Minute)
	if verdict.Status == openAIModelFingerprintStatusUnsupportedModel {
		nextRecheck = finished.Add(time.Duration(recheckMinutes*6) * time.Minute)
	}

	snap := &OpenAIModelFingerprintSnapshot{
		Status:                     verdict.Status,
		TargetModel:                targetModel,
		DetectedModel:              verdict.DetectedModel,
		Confidence:                 verdict.Confidence,
		Downgraded:                 verdict.Downgraded,
		DetectionMethod:            verdict.DetectionMethod,
		ProtocolEffortNoneAccepted: effortNoneAcceptedPtr,
		ProtocolStatusCode:         protocolOutcome.StatusCode,
		CheckedAt:                  finished,
		NextRecheckAt:              &nextRecheck,
		DurationMs:                 clampPositiveDurationMs(finished.Sub(started)),
		Error:                      verdict.Error,
		ModelScores:                verdict.ModelScores,
		Samples:                    verdict.Samples,
	}

	if !opts.shouldSkipIsolation() {
		switch verdict.Status {
		case openAIModelFingerprintStatusDowngraded:
			ceiling := verdict.DetectedModel
			if ceiling == "" {
				ceiling = "gpt-5.6-luna"
			}
			resetAt := nextRecheck
			// Clear any stale scopes for other ceilings first so only one ceiling is active.
			if err := s.clearAccountDowngradeScopesExcept(ctx, account, finished, openAIModelDowngradeAboveScope(ceiling), openAIModelDowngradeRecoveredReason); err != nil {
				logger.LegacyPrintf("service.openai_model_fingerprint", "clear_stale_scopes_failed: account=%d err=%v", account.ID, err)
			}
			scope := openAIModelDowngradeAboveScope(ceiling)
			if scope != "" {
				if err := s.accountRepo.SetModelRateLimit(ctx, account.ID, scope, resetAt, openAIModelDowngradeReason); err != nil {
					return nil, err
				}
				setAccountModelRateLimitSnapshot(account, scope, resetAt, openAIModelDowngradeReason, finished)
				snap.IsolatedAboveModel = ceiling
				snap.IsolatedUntil = &resetAt
			}
		case openAIModelFingerprintStatusHealthy:
			if err := s.clearAccountDowngradeScopes(ctx, account, finished, openAIModelDowngradeRecoveredReason); err != nil {
				logger.LegacyPrintf("service.openai_model_fingerprint", "clear_recovered_scopes_failed: account=%d err=%v", account.ID, err)
			}
		}
	} else if verdict.Status == openAIModelFingerprintStatusHealthy {
		// Even in observe-only mode, clear any lingering historical downgrade isolation on recovery.
		if err := s.clearAccountDowngradeScopes(ctx, account, finished, openAIModelDowngradeRecoveredReason); err != nil {
			logger.LegacyPrintf("service.openai_model_fingerprint", "clear_recovered_scopes_failed: account=%d err=%v", account.ID, err)
		}
	}

	if err := s.persistSnapshot(ctx, account, snap); err != nil {
		return nil, err
	}
	return buildOpenAIModelFingerprintResult(account, snap), nil
}

func (s *OpenAIModelFingerprintService) runEffortNoneProtocolProbe(
	ctx context.Context,
	account *Account,
	targetModel string,
	clientVersion string,
) openAIFingerprintProtocolOutcome {
	res, err := s.transportFn(ctx, account, targetModel, "OK", "none", clientVersion)
	if err != nil {
		return openAIFingerprintProtocolOutcome{Error: err.Error()}
	}
	if res.StatusCode == http.StatusOK {
		return openAIFingerprintProtocolOutcome{
			Checked:            true,
			EffortNoneAccepted: true,
			StatusCode:         res.StatusCode,
		}
	}
	lowerErr := strings.ToLower(res.RawError)
	if res.StatusCode == http.StatusBadRequest {
		if strings.Contains(lowerErr, "unsupported_value") ||
			strings.Contains(lowerErr, "'none' is not supported") ||
			strings.Contains(lowerErr, "not supported with the") && strings.Contains(lowerErr, "none") {
			return openAIFingerprintProtocolOutcome{
				Checked:            true,
				EffortNoneAccepted: false,
				StatusCode:         res.StatusCode,
			}
		}
		if strings.Contains(lowerErr, "not supported when using codex") || strings.Contains(lowerErr, "model_not_found") {
			return openAIFingerprintProtocolOutcome{
				StatusCode:       res.StatusCode,
				UnsupportedModel: true,
				Error:            truncateFingerprintError(res.RawError),
			}
		}
	}
	return openAIFingerprintProtocolOutcome{
		StatusCode: res.StatusCode,
		Error:      fmt.Sprintf("HTTP %d: %s", res.StatusCode, truncateFingerprintError(res.RawError)),
	}
}

func (s *OpenAIModelFingerprintService) callCodexUpstream(
	ctx context.Context,
	account *Account,
	modelID string,
	prompt string,
	reasoningEffort string,
	clientVersion string,
) (*openAIFingerprintCallResult, error) {
	if s.accountTestService == nil || s.accountTestService.httpUpstream == nil {
		return nil, ErrOpenAIModelFingerprintUnavailable
	}
	credentialAccount := account
	if account.IsCredentialShadow() {
		resolved, err := resolveCredentialAccount(ctx, s.accountRepo, account)
		if err != nil {
			return nil, err
		}
		credentialAccount = resolved
	}
	var authToken string
	if !credentialAccount.IsOpenAIAgentIdentity() {
		authToken = credentialAccount.GetOpenAIAccessToken()
		if authToken == "" {
			return nil, fmt.Errorf("no OpenAI OAuth access token available")
		}
	}

	upstreamModel := normalizeOpenAIModelForUpstream(credentialAccount, modelID)
	payload := map[string]any{
		"model":        upstreamModel,
		"instructions": "Answer directly and concisely.",
		"input": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "input_text", "text": prompt},
				},
			},
		},
		"stream": true,
		"store":  false,
	}
	if reasoningEffort != "" {
		payload["reasoning"] = map[string]any{"effort": reasoningEffort}
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	reqCtx, cancel := context.WithTimeout(ctx, openAIModelFingerprintRequestTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, chatgptCodexAPIURL, bytes.NewReader(payloadBytes))
	if err != nil {
		return nil, err
	}
	req = req.WithContext(WithHTTPUpstreamProfile(req.Context(), HTTPUpstreamProfileOpenAI))
	req.Host = "chatgpt.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("OpenAI-Beta", "responses=experimental")

	if credentialAccount.IsOpenAIAgentIdentity() {
		authHeaders, authErr := buildAgentIdentityAuthenticationHeaders(
			reqCtx,
			s.accountRepo,
			s.accountTestService.agentIdentityWS,
			&s.accountTestService.agentIdentityTaskMu,
			credentialAccount,
		)
		if authErr != nil {
			return nil, authErr
		}
		for key, values := range authHeaders {
			for _, value := range values {
				req.Header.Add(key, value)
			}
		}
	} else {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}

	canonical := resolveCodexOutboundIdentity("")
	req.Header.Set("Originator", canonical.originator)
	customUA := strings.TrimSpace(credentialAccount.GetOpenAIUserAgent())
	if clientVersion != "" {
		customUA = buildCodexCLIUserAgent(clientVersion)
	}
	if customUA != "" {
		req.Header.Set("User-Agent", customUA)
	} else {
		req.Header.Set("User-Agent", canonical.userAgent)
	}
	setOpenAIChatGPTAccountHeaders(req.Header, credentialAccount)
	enforceCodexIdentityHeadersWithUA(req.Header, customUA)
	if clientVersion != "" {
		req.Header.Set("version", clientVersion)
	}
	credentialAccount.ApplyHeaderOverrides(reqCtx, req.Header)

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}

	started := s.currentTime()
	resp, err := s.accountTestService.doOpenAIAccountTestUpstream(req, proxyURL, account, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if s.accountRepo != nil {
		if updates, extractErr := extractOpenAICodexProbeUpdates(resp); extractErr == nil && len(updates) > 0 {
			_ = s.accountRepo.UpdateExtra(ctx, account.ID, updates)
			mergeAccountExtra(account, updates)
		}
	}

	bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, openAIModelFingerprintMaxBodyBytes))
	if err != nil {
		return nil, err
	}
	durationMs := clampPositiveDurationMs(s.currentTime().Sub(started))
	if resp.StatusCode != http.StatusOK {
		return &openAIFingerprintCallResult{
			StatusCode: resp.StatusCode,
			RawError:   strings.TrimSpace(string(bodyBytes)),
			DurationMs: durationMs,
		}, nil
	}

	text, respModel, rtok := parseOpenAIResponsesSSEOutput(bodyBytes)
	return &openAIFingerprintCallResult{
		StatusCode:      resp.StatusCode,
		Text:            text,
		ResponseModel:   respModel,
		ReasoningTokens: rtok,
		DurationMs:      durationMs,
	}, nil
}

func parseOpenAIResponsesSSEOutput(raw []byte) (text string, model string, reasoningTokens int) {
	var builder strings.Builder
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 16*1024), openAIModelFingerprintMaxBodyBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" || payload == "[DONE]" {
			continue
		}
		var ev struct {
			Type     string `json:"type"`
			Delta    string `json:"delta"`
			Response struct {
				Model string `json:"model"`
				Usage struct {
					OutputTokensDetails struct {
						ReasoningTokens int `json:"reasoning_tokens"`
					} `json:"output_tokens_details"`
				} `json:"usage"`
			} `json:"response"`
		}
		if err := json.Unmarshal([]byte(payload), &ev); err != nil {
			continue
		}
		switch ev.Type {
		case "response.output_text.delta":
			builder.WriteString(ev.Delta)
		case "response.completed", "response.done":
			if ev.Response.Model != "" {
				model = ev.Response.Model
			}
			reasoningTokens = ev.Response.Usage.OutputTokensDetails.ReasoningTokens
		}
	}
	return strings.TrimSpace(builder.String()), model, reasoningTokens
}

func (s *OpenAIModelFingerprintService) clearAccountDowngradeScopes(
	ctx context.Context,
	account *Account,
	now time.Time,
	reason string,
) error {
	return s.clearAccountDowngradeScopesExcept(ctx, account, now, "", reason)
}

func (s *OpenAIModelFingerprintService) clearAccountDowngradeScopesExcept(
	ctx context.Context,
	account *Account,
	now time.Time,
	keepScope string,
	reason string,
) error {
	if account == nil || account.Extra == nil {
		return nil
	}
	rawLimits, ok := account.Extra[modelRateLimitsKey].(map[string]any)
	if !ok || len(rawLimits) == 0 {
		return nil
	}
	expiredAt := time.Unix(0, 0).UTC()
	for scope := range rawLimits {
		if scope == keepScope {
			continue
		}
		if _, isDowngrade := openAIModelDowngradeCeilingFromScope(scope); !isDowngrade {
			continue
		}
		if err := s.accountRepo.SetModelRateLimit(ctx, account.ID, scope, expiredAt, reason); err != nil {
			return err
		}
		setAccountModelRateLimitSnapshot(account, scope, expiredAt, reason, now)
	}
	return nil
}

func (s *OpenAIModelFingerprintService) persistSnapshot(
	ctx context.Context,
	account *Account,
	snap *OpenAIModelFingerprintSnapshot,
) error {
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	var asMap map[string]any
	if err := json.Unmarshal(raw, &asMap); err != nil {
		return err
	}
	updates := map[string]any{OpenAIModelFingerprintExtraKey: asMap}
	if err := s.accountRepo.UpdateExtra(ctx, account.ID, updates); err != nil {
		return err
	}
	mergeAccountExtra(account, updates)
	return nil
}

func isOpenAIModelFingerprintAccount(account *Account) bool {
	if account == nil {
		return false
	}
	return account.Platform == PlatformOpenAI && account.IsOAuth()
}

func normalizeOpenAIModelFingerprintRecheckMinutes(minutes int) int {
	if minutes <= 0 {
		return OpenAIModelFingerprintDefaultRecheckMinutes
	}
	if minutes < openAIModelFingerprintMinRecheckMinutes {
		return openAIModelFingerprintMinRecheckMinutes
	}
	if minutes > openAIModelFingerprintMaxRecheckMinutes {
		return openAIModelFingerprintMaxRecheckMinutes
	}
	return minutes
}

func parseOpenAIModelFingerprintSnapshot(extra map[string]any) *OpenAIModelFingerprintSnapshot {
	if extra == nil {
		return nil
	}
	rawVal, ok := extra[OpenAIModelFingerprintExtraKey]
	if !ok || rawVal == nil {
		return nil
	}
	rawBytes, err := json.Marshal(rawVal)
	if err != nil {
		return nil
	}
	var snap OpenAIModelFingerprintSnapshot
	if err := json.Unmarshal(rawBytes, &snap); err != nil {
		return nil
	}
	if snap.Status == "" && snap.TargetModel == "" {
		return nil
	}
	return &snap
}

func buildOpenAIModelFingerprintResult(account *Account, snap *OpenAIModelFingerprintSnapshot) *OpenAIModelFingerprintResult {
	res := &OpenAIModelFingerprintResult{
		AccountID: account.ID,
		Snapshot:  snap,
	}
	ceiling, remaining := account.ActiveOpenAIModelDowngradeIsolation()
	if ceiling != "" && remaining > 0 {
		res.IsolationActive = true
		res.IsolatedAboveModel = ceiling
		res.IsolationRemainingSeconds = int64(remaining.Seconds())
	}
	return res
}

func clampPositiveDurationMs(d time.Duration) int64 {
	ms := d.Milliseconds()
	if ms < 1 {
		return 1
	}
	return ms
}

func truncateFingerprintError(raw string) string {
	cleaned := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	if len(cleaned) > 200 {
		return cleaned[:200]
	}
	return cleaned
}
