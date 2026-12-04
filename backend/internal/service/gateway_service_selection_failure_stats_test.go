package service

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestCollectSelectionFailureStats(t *testing.T) {
	svc := &GatewayService{}
	model := "gpt-5.4"
	resetAt := time.Now().Add(2 * time.Minute).Format(time.RFC3339)

	accounts := []Account{
		// excluded
		{
			ID:          1,
			Platform:    PlatformOpenAI,
			Status:      StatusActive,
			Schedulable: true,
		},
		// unschedulable
		{
			ID:          2,
			Platform:    PlatformOpenAI,
			Status:      StatusActive,
			Schedulable: false,
		},
		// platform filtered
		{
			ID:          3,
			Platform:    PlatformAntigravity,
			Status:      StatusActive,
			Schedulable: true,
		},
		// model unsupported
		{
			ID:          4,
			Platform:    PlatformOpenAI,
			Status:      StatusActive,
			Schedulable: true,
			Credentials: map[string]any{
				"model_mapping": map[string]any{
					"gpt-image": "gpt-image",
				},
			},
		},
		// model rate limited
		{
			ID:          5,
			Platform:    PlatformOpenAI,
			Status:      StatusActive,
			Schedulable: true,
			Extra: map[string]any{
				"model_rate_limits": map[string]any{
					model: map[string]any{
						"rate_limit_reset_at": resetAt,
					},
				},
			},
		},
		// eligible
		{
			ID:          6,
			Platform:    PlatformOpenAI,
			Status:      StatusActive,
			Schedulable: true,
		},
	}

	excluded := map[int64]struct{}{1: {}}
	stats := svc.collectSelectionFailureStats(context.Background(), accounts, model, PlatformOpenAI, excluded, false)

	if stats.Total != 6 {
		t.Fatalf("total=%d want=6", stats.Total)
	}
	if stats.Excluded != 1 {
		t.Fatalf("excluded=%d want=1", stats.Excluded)
	}
	if stats.Unschedulable != 1 {
		t.Fatalf("unschedulable=%d want=1", stats.Unschedulable)
	}
	if stats.PlatformFiltered != 1 {
		t.Fatalf("platform_filtered=%d want=1", stats.PlatformFiltered)
	}
	if stats.ModelUnsupported != 1 {
		t.Fatalf("model_unsupported=%d want=1", stats.ModelUnsupported)
	}
	if stats.ModelRateLimited != 1 {
		t.Fatalf("model_rate_limited=%d want=1", stats.ModelRateLimited)
	}
	if stats.Eligible != 1 {
		t.Fatalf("eligible=%d want=1", stats.Eligible)
	}
}

func TestDiagnoseSelectionFailure_UnschedulableDetail(t *testing.T) {
	svc := &GatewayService{}
	acc := &Account{
		ID:          7,
		Platform:    PlatformOpenAI,
		Status:      StatusActive,
		Schedulable: false,
	}

	diagnosis := svc.diagnoseSelectionFailure(context.Background(), acc, "gpt-5.4", PlatformOpenAI, map[int64]struct{}{}, false)
	if diagnosis.Category != "unschedulable" {
		t.Fatalf("category=%s want=unschedulable", diagnosis.Category)
	}
	if diagnosis.Detail != "generic_unschedulable" {
		t.Fatalf("detail=%s want=generic_unschedulable", diagnosis.Detail)
	}
}

func TestDiagnoseSelectionFailure_ModelRateLimitedDetail(t *testing.T) {
	svc := &GatewayService{}
	model := "gpt-5.4"
	resetAt := time.Now().Add(2 * time.Minute).UTC().Format(time.RFC3339)
	acc := &Account{
		ID:          8,
		Platform:    PlatformOpenAI,
		Status:      StatusActive,
		Schedulable: true,
		Extra: map[string]any{
			"model_rate_limits": map[string]any{
				model: map[string]any{
					"rate_limit_reset_at": resetAt,
				},
			},
		},
	}

	diagnosis := svc.diagnoseSelectionFailure(context.Background(), acc, model, PlatformOpenAI, map[int64]struct{}{}, false)
	if diagnosis.Category != "model_rate_limited" {
		t.Fatalf("category=%s want=model_rate_limited", diagnosis.Category)
	}
	if !strings.Contains(diagnosis.Detail, "remaining=") {
		t.Fatalf("detail=%s want contains remaining=", diagnosis.Detail)
	}
}

func modelRateLimitExtra(model, resetAt, reason string) map[string]any {
	limit := map[string]any{
		"rate_limit_reset_at": resetAt,
	}
	if reason != "" {
		limit["reason"] = reason
	}
	return map[string]any{
		"model_rate_limits": map[string]any{
			model: limit,
		},
	}
}

// Model-level cooldowns used to be aggregated into a single
// model_rate_limited counter. The breakdown must attribute each account to the
// reason persisted by the cooldown writer, without changing the primary bucket.
func TestCollectSelectionFailureStats_ModelRateLimitReasons(t *testing.T) {
	svc := &GatewayService{}
	model := "gpt-5.4"
	resetAt := time.Now().Add(2 * time.Minute).UTC().Format(time.RFC3339)

	accounts := []Account{
		{
			ID:          21,
			Platform:    PlatformOpenAI,
			Status:      StatusActive,
			Schedulable: true,
			Extra:       modelRateLimitExtra(model, resetAt, upstreamModelNotFoundReason),
		},
		{
			ID:          22,
			Platform:    PlatformOpenAI,
			Status:      StatusActive,
			Schedulable: true,
			Extra:       modelRateLimitExtra(model, resetAt, openAIImageRateLimitReason),
		},
		{
			ID:          23,
			Platform:    PlatformOpenAI,
			Status:      StatusActive,
			Schedulable: true,
			Extra:       modelRateLimitExtra(model, resetAt, ""),
		},
		{
			ID:          24,
			Platform:    PlatformOpenAI,
			Status:      StatusActive,
			Schedulable: true,
			Extra:       modelRateLimitExtra(model, resetAt, BuildAccountSchedulingThresholdReason("weekly cap")),
		},
		{
			ID:          25,
			Platform:    PlatformOpenAI,
			Status:      StatusActive,
			Schedulable: true,
			Extra:       modelRateLimitExtra(model, resetAt, BuildTempUnschedReasonPayload("custom_rule", "temporary block")),
		},
	}

	stats := svc.collectSelectionFailureStats(context.Background(), accounts, model, PlatformOpenAI, map[int64]struct{}{}, false)

	if stats.ModelRateLimited != 5 {
		t.Fatalf("model_rate_limited=%d want=5", stats.ModelRateLimited)
	}
	want := map[string]int{
		upstreamModelNotFoundReason:               1,
		openAIImageRateLimitReason:                1,
		modelRateLimitDiagnosticOtherReason:       1,
		modelRateLimitDiagnosticThresholdReason:   1,
		modelRateLimitDiagnosticTempUnschedReason: 1,
	}
	if len(stats.ModelRateLimitedReasons) != len(want) {
		t.Fatalf("reasons=%v want=%v", stats.ModelRateLimitedReasons, want)
	}
	for reason, count := range want {
		if got := stats.ModelRateLimitedReasons[reason]; got != count {
			t.Fatalf("reason %s=%d want=%d (all=%v)", reason, got, count, stats.ModelRateLimitedReasons)
		}
	}
}

func TestNormalizeModelRateLimitDiagnosticReason(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "empty", raw: "", want: modelRateLimitDiagnosticOtherReason},
		{name: "known", raw: upstreamModelNotFoundReason, want: upstreamModelNotFoundReason},
		{name: "known suffix", raw: clinePassLimitReason + ": 7d window used up", want: clinePassLimitReason},
		{name: "threshold json", raw: BuildAccountSchedulingThresholdReason("cap"), want: modelRateLimitDiagnosticThresholdReason},
		{name: "temp unsched json", raw: BuildTempUnschedReasonPayload("custom", "blocked"), want: modelRateLimitDiagnosticTempUnschedReason},
		{name: "unknown", raw: "legacy-free-text", want: modelRateLimitDiagnosticOtherReason},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeModelRateLimitDiagnosticReason(tc.raw); got != tc.want {
				t.Fatalf("normalize(%q)=%q want=%q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestSummarizeSelectionFailureStats_LegacyFormatIsPreserved(t *testing.T) {
	stats := selectionFailureStats{
		Total:            3,
		ModelRateLimited: 3,
	}

	got := summarizeSelectionFailureStats(stats)
	want := "total=3 eligible=0 excluded=0 unschedulable=0 platform_filtered=0 model_unsupported=0 model_rate_limited=3 profit_threshold=0 profit_invalid_account_rate=0"
	if got != want {
		t.Fatalf("summary=%q want=%q", got, want)
	}
}

func TestSummarizeSelectionFailureStats_ReasonBreakdownIsAppended(t *testing.T) {
	stats := selectionFailureStats{
		Total:            3,
		ModelRateLimited: 3,
		ModelRateLimitedReasons: map[string]int{
			upstreamModelNotFoundReason:         2,
			modelRateLimitDiagnosticOtherReason: 1,
		},
	}

	got := summarizeSelectionFailureStats(stats)
	wantPrefix := "total=3 eligible=0 excluded=0 unschedulable=0 platform_filtered=0 model_unsupported=0 model_rate_limited=3 profit_threshold=0 profit_invalid_account_rate=0"
	if !strings.HasPrefix(got, wantPrefix) {
		t.Fatalf("summary=%q want prefix=%q", got, wantPrefix)
	}
	// Deterministic, sorted breakdown appended after the legacy fields.
	wantSuffix := " model_rate_limited_reasons=" + modelRateLimitDiagnosticOtherReason + ":1," + upstreamModelNotFoundReason + ":2"
	if !strings.HasSuffix(got, wantSuffix) {
		t.Fatalf("summary=%q want suffix=%q", got, wantSuffix)
	}
	// The legacy aggregate token is still present for the handler regex.
	if !strings.Contains(got, "model_rate_limited=3") {
		t.Fatalf("summary=%q must keep model_rate_limited=3", got)
	}
}
