//go:build unit

package service

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWSPassthroughUsageMeta_InitFromFirstFrame_MappedModelCandidate(t *testing.T) {
	body := []byte(`{"type":"response.create","model":"sol","reasoning":{"effort":"max"}}`)

	meta := newOpenAIWSPassthroughUsageMeta("sol", body)
	meta.initFromFirstFrame(body, "gpt-5.6-sol")

	got := meta.reasoningEffort.Load()
	require.NotNil(t, got, "reasoning effort should be set")
	require.Equal(t, "max", *got, "mapped model gpt-5.6-sol should preserve max")
}

func TestWSPassthroughUsageMeta_InitFromFirstFrame_LegacyMax(t *testing.T) {
	body := []byte(`{"type":"response.create","model":"gpt-5.4","reasoning":{"effort":"max"}}`)

	meta := newOpenAIWSPassthroughUsageMeta("gpt-5.4", body)
	meta.initFromFirstFrame(body, "gpt-5.4")
	meta.captureRequestedReasoningEffort(body, "gpt-5.4")

	got := meta.reasoningEffort.Load()
	require.NotNil(t, got)
	require.Equal(t, "xhigh", *got)
	requested := meta.requestedReasoningEffort.Load()
	require.NotNil(t, requested)
	require.Equal(t, "max", *requested, "usage should keep the pre-mapping requested effort")

	meta.updateFromResponseCreate(body, "future-model", "gpt-5.4")
	require.Equal(t, "max", *meta.reasoningEffort.Load())
}

func TestWSPassthroughUsageMeta_UpdateFromResponseCreate_MappedModelCandidate(t *testing.T) {
	body := []byte(`{"type":"response.create","model":"sol","reasoning":{"effort":"max"}}`)

	meta := newOpenAIWSPassthroughUsageMeta("sol", body)
	meta.updateFromResponseCreate(body, "gpt-5.6-sol", "sol")

	got := meta.reasoningEffort.Load()
	require.NotNil(t, got)
	require.Equal(t, "max", *got, "mapped model should preserve max on multi-turn update")
}

func TestWSPassthroughUsageMeta_GPT63PersistentAndDowngradedAlias(t *testing.T) {
	original := []byte(`{"type":"response.create","model":"public","reasoning":{"effort":"disabled"}}`)
	downgraded := []byte(`{"type":"response.create","model":"gpt-6.3-astra","reasoning":{"effort":"high"}}`)

	meta := newOpenAIWSPassthroughUsageMeta("public", original)
	meta.initFromFirstFrame(downgraded, "gpt-6.3-astra")
	meta.captureRequestedReasoningEffort(original, "gpt-6.3-astra")

	require.NotNil(t, meta.requestedReasoningEffort.Load())
	require.Equal(t, "persistent", *meta.requestedReasoningEffort.Load())
	require.NotNil(t, meta.reasoningEffort.Load())
	require.Equal(t, "high", *meta.reasoningEffort.Load())

	// Unbounded follow-up turn omitting model with experimental.persistent
	followUp := []byte(`{"type":"response.create","reasoning":{"experimental":{"persistent":{"deadline":"24h"}}}}`)
	meta.captureRequestedReasoningEffort(followUp, "gpt-6.3-astra", "public")
	meta.updateFromResponseCreate(followUp, "gpt-6.3-astra", "public")

	require.NotNil(t, meta.requestedReasoningEffort.Load())
	require.Equal(t, "persistent", *meta.requestedReasoningEffort.Load())
	require.NotNil(t, meta.reasoningEffort.Load())
	require.Equal(t, "persistent", *meta.reasoningEffort.Load())

	// Follow-up turn without explicit effort mapped to suffix model must NOT leak admin suffix into requested effort.
	plainFollowUp := []byte(`{"type":"response.create","model":"public","input":"hi"}`)
	meta.captureRequestedReasoningEffort(plainFollowUp, "gpt-5.4-max", "public")
	require.Nil(t, meta.requestedReasoningEffort.Load())
}
