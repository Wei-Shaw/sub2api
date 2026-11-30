package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// AccountModelOverridesExtraKey holds per-model scheduling and pricing values
// for one account, so a single upstream key can sit at different priorities
// and prices for different models without being split into several accounts:
//
//	"model_overrides": {
//	  "gemini-4-neon":  {"priority": 5},
//	  "gemini-4-argon": {"rate_multiplier": 1.8, "sell_rate_multiplier": 3.6},
//	  "gemini-3.*":     {"priority": 1}
//	}
//
// Keys are the model names clients request (the same names model_mapping is
// keyed by). A key matches exactly first, then after the Gemini lookup
// normalization, then as a wildcard pattern (longest pattern wins). Every field
// is optional; a missing or invalid field falls back to the account's own
// priority / rate_multiplier / sell_rate_multiplier.
//
// The values are applied by Account.ForModel when the gateway lists candidates
// for a request and when it hydrates the selected account, so ordering, the
// profit gate, the sell-rate range filter, usage billing
// (usage_logs.account_rate_multiplier) and the Router rate headers all see the
// same per-model numbers.
const AccountModelOverridesExtraKey = "model_overrides"

// AccountModelOverride is one parsed model_overrides entry. Nil fields are not
// overridden.
type AccountModelOverride struct {
	Priority           *int
	RateMultiplier     *float64
	SellRateMultiplier *float64
}

func (o AccountModelOverride) empty() bool {
	return o.Priority == nil && o.RateMultiplier == nil && o.SellRateMultiplier == nil
}

// ModelOverride returns the override that applies to requestedModel, if any.
func (a *Account) ModelOverride(requestedModel string) (AccountModelOverride, bool) {
	if a == nil || a.Extra == nil {
		return AccountModelOverride{}, false
	}
	raw, ok := a.Extra[AccountModelOverridesExtraKey].(map[string]any)
	if !ok || len(raw) == 0 {
		return AccountModelOverride{}, false
	}
	model := strings.TrimSpace(requestedModel)
	if model == "" {
		return AccountModelOverride{}, false
	}
	key, ok := matchModelOverrideKey(raw, model)
	if !ok {
		if normalized := normalizeRequestedModelForLookup(a.Platform, model); normalized != model {
			key, ok = matchModelOverrideKey(raw, normalized)
		}
	}
	if !ok {
		return AccountModelOverride{}, false
	}
	override := parseAccountModelOverride(raw[key])
	return override, !override.empty()
}

// ForModel returns the account as it should be scheduled and billed for
// requestedModel: a shallow copy with the per-model priority, cost and sell
// multipliers in place. It returns a itself when no override applies and never
// mutates a, so snapshot-cached accounts stay untouched.
func (a *Account) ForModel(requestedModel string) *Account {
	override, ok := a.ModelOverride(requestedModel)
	if !ok {
		return a
	}
	view := *a
	if view.modelOverrideBase == nil {
		view.modelOverrideBase = &accountModelOverrideBase{
			priority:           a.Priority,
			rateMultiplier:     a.RateMultiplier,
			sellRateMultiplier: a.SellRateMultiplier,
		}
	}
	if override.Priority != nil {
		view.Priority = *override.Priority
	}
	if override.RateMultiplier != nil {
		rate := *override.RateMultiplier
		view.RateMultiplier = &rate
	}
	if override.SellRateMultiplier != nil {
		rate := *override.SellRateMultiplier
		view.SellRateMultiplier = &rate
	}
	return &view
}

// accountModelOverrideBase keeps the account-level values a ForModel view
// replaced.
type accountModelOverrideBase struct {
	priority           int
	rateMultiplier     *float64
	sellRateMultiplier *float64
}

// WithoutModelOverride undoes ForModel: it returns the account with its own
// priority and multipliers, for code that writes an in-request account back to
// a shared store (the scheduler cache). Accounts that are not views are
// returned as is.
func (a *Account) WithoutModelOverride() *Account {
	if a == nil || a.modelOverrideBase == nil {
		return a
	}
	base := *a
	base.Priority = a.modelOverrideBase.priority
	base.RateMultiplier = a.modelOverrideBase.rateMultiplier
	base.SellRateMultiplier = a.modelOverrideBase.sellRateMultiplier
	base.modelOverrideBase = nil
	return &base
}

// applyAccountModelOverrides returns accounts with ForModel applied. The input
// slice may be shared with the scheduler snapshot cache, so it is copied only
// when at least one account has an override for the model.
func applyAccountModelOverrides(accounts []Account, requestedModel string) []Account {
	if strings.TrimSpace(requestedModel) == "" {
		return accounts
	}
	var out []Account
	for i := range accounts {
		view := accounts[i].ForModel(requestedModel)
		if view == &accounts[i] {
			continue
		}
		if out == nil {
			out = make([]Account, len(accounts))
			copy(out, accounts)
		}
		out[i] = *view
	}
	if out == nil {
		return accounts
	}
	return out
}

type accountModelOverrideModelKey struct{}

// withAccountModelOverrideModel records the requested model that
// listSchedulableAccounts and hydrateSelectedAccount resolve overrides for.
func withAccountModelOverrideModel(ctx context.Context, requestedModel string) context.Context {
	requestedModel = strings.TrimSpace(requestedModel)
	if ctx == nil || requestedModel == "" {
		return ctx
	}
	if current, _ := ctx.Value(accountModelOverrideModelKey{}).(string); current == requestedModel {
		return ctx
	}
	return context.WithValue(ctx, accountModelOverrideModelKey{}, requestedModel)
}

func accountModelOverrideModelFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	model, _ := ctx.Value(accountModelOverrideModelKey{}).(string)
	return model
}

func matchModelOverrideKey(raw map[string]any, model string) (string, bool) {
	if _, ok := raw[model]; ok {
		return model, true
	}
	var patterns []string
	for pattern := range raw {
		if strings.Contains(pattern, "*") && matchWildcard(pattern, model) {
			patterns = append(patterns, pattern)
		}
	}
	if len(patterns) == 0 {
		return "", false
	}
	sort.Slice(patterns, func(i, j int) bool {
		if len(patterns[i]) != len(patterns[j]) {
			return len(patterns[i]) > len(patterns[j])
		}
		return patterns[i] < patterns[j]
	})
	return patterns[0], true
}

// parseAccountModelOverride reads one entry leniently: fields that are absent
// or invalid are left nil, so bad data falls back to the account's own values
// instead of failing the request. Admin writes are validated strictly by
// validateAccountModelOverridesExtra.
func parseAccountModelOverride(value any) AccountModelOverride {
	entry, ok := value.(map[string]any)
	if !ok {
		return AccountModelOverride{}
	}
	var out AccountModelOverride
	if v, ok := modelOverrideInt(entry["priority"]); ok && v >= 0 {
		out.Priority = &v
	}
	if v, ok := modelOverrideFloat(entry["rate_multiplier"]); ok && v >= 0 {
		out.RateMultiplier = &v
	}
	if v, ok := modelOverrideFloat(entry["sell_rate_multiplier"]); ok && v >= 0 {
		out.SellRateMultiplier = &v
	}
	return out
}

var accountModelOverrideFields = map[string]bool{
	"priority":             true,
	"rate_multiplier":      true,
	"sell_rate_multiplier": true,
}

// validateAccountModelOverridesExtra rejects a malformed model_overrides value
// on admin create/update so a typo cannot silently fall back to account-level
// pricing. A missing key or null value is accepted (no overrides).
func validateAccountModelOverridesExtra(extra map[string]any) error {
	if extra == nil {
		return nil
	}
	value, exists := extra[AccountModelOverridesExtraKey]
	if !exists || value == nil {
		return nil
	}
	raw, ok := value.(map[string]any)
	if !ok {
		return modelOverrideError("model_overrides must be an object keyed by model name")
	}
	for model, entryValue := range raw {
		if strings.TrimSpace(model) == "" || strings.TrimSpace(model) != model {
			return modelOverrideError(fmt.Sprintf("model_overrides key %q must be a non-empty model name without surrounding spaces", model))
		}
		entry, ok := entryValue.(map[string]any)
		if !ok {
			return modelOverrideError(fmt.Sprintf("model_overrides[%q] must be an object", model))
		}
		if len(entry) == 0 {
			return modelOverrideError(fmt.Sprintf("model_overrides[%q] must set priority, rate_multiplier or sell_rate_multiplier", model))
		}
		for field, fieldValue := range entry {
			if !accountModelOverrideFields[field] {
				return modelOverrideError(fmt.Sprintf("model_overrides[%q] has unknown field %q", model, field))
			}
			switch field {
			case "priority":
				v, ok := modelOverrideInt(fieldValue)
				if !ok || v < 0 {
					return modelOverrideError(fmt.Sprintf("model_overrides[%q].priority must be a non-negative integer", model))
				}
			default:
				v, ok := modelOverrideFloat(fieldValue)
				if !ok || v < 0 || v > maxSellRateMultiplier {
					return modelOverrideError(fmt.Sprintf("model_overrides[%q].%s must be a finite number between 0 and %v", model, field, maxSellRateMultiplier))
				}
			}
		}
	}
	return nil
}

func modelOverrideError(message string) error {
	return infraerrors.BadRequest("INVALID_MODEL_OVERRIDES", message)
}

func modelOverrideFloat(value any) (float64, bool) {
	var v float64
	switch x := value.(type) {
	case float64:
		v = x
	case float32:
		v = float64(x)
	case int:
		v = float64(x)
	case int64:
		v = float64(x)
	case json.Number:
		parsed, err := x.Float64()
		if err != nil {
			return 0, false
		}
		v = parsed
	default:
		return 0, false
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

func modelOverrideInt(value any) (int, bool) {
	switch x := value.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) || x != math.Trunc(x) || math.Abs(x) > math.MaxInt32 {
			return 0, false
		}
		return int(x), true
	case json.Number:
		parsed, err := strconv.ParseInt(x.String(), 10, 32)
		if err != nil {
			return 0, false
		}
		return int(parsed), true
	}
	return 0, false
}
