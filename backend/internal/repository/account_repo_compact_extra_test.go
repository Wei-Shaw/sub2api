package repository

import "testing"

func TestShouldEnqueueSchedulerOutboxForExtraUpdates_CompactCapabilityKeysAreRelevant(t *testing.T) {
	updates := map[string]any{
		"openai_compact_supported":  true,
		"openai_compact_checked_at": "2026-04-10T10:00:00Z",
	}

	if !shouldEnqueueSchedulerOutboxForExtraUpdates(updates) {
		t.Fatalf("expected compact capability updates to enqueue scheduler outbox")
	}
}

func TestShouldEnqueueSchedulerOutboxForExtraUpdates_OpenAIResponsesCapabilityKeysAreRelevant(t *testing.T) {
	updates := map[string]any{
		"openai_responses_mode":      "force_chat_completions",
		"openai_responses_supported": false,
	}

	if !shouldEnqueueSchedulerOutboxForExtraUpdates(updates) {
		t.Fatalf("expected responses capability updates to enqueue scheduler outbox")
	}
}

func TestShouldEnqueueSchedulerOutboxForExtraUpdates_ZhipuResetCardKeysAreNeutral(t *testing.T) {
	updates := map[string]any{
		"zhipu_week_reset_available":   true,
		"zhipu_week_reset_count":       2,
		"zhipu_week_reset_expire_at":   "2026-12-22 23:59:59",
		"zhipu_5h_reset_available":     false,
		"zhipu_5h_reset_count":         0,
		"zhipu_5h_reset_expire_at":     nil,
		"zhipu_reset_cards_updated_at": "2026-12-22T03:00:00Z",
		"zhipu_reset_cards_snapshot":   map[string]any{"week_cards": []any{}, "five_hour_cards": []any{}},
		"zhipu_auto_reset_enabled":     true,
		"zhipu_auto_reset_state":       map[string]any{"status": "available"},
		"zhipu_fair_use_limited_at":    "2026-12-22T03:00:00Z",
	}

	if shouldEnqueueSchedulerOutboxForExtraUpdates(updates) {
		t.Fatalf("expected zhipu reset card snapshot updates to be scheduler-neutral")
	}
}
