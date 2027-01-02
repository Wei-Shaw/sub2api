//go:build unit

package service

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

func TestBatchImageTruncationKeepsValidUTF8(t *testing.T) {
	long := strings.Repeat("中", 400)

	msg := truncateBatchImageMessage(long, batchImageMaxErrorMessageLength)
	require.Equal(t, strings.Repeat("中", 333), msg)
	require.Equal(t, strings.Repeat("a", 1000), truncateBatchImageMessage(strings.Repeat("a", 1200), 1000))
	require.Equal(t, "short", truncateBatchImageMessage(" short ", 1000))

	require.True(t, utf8.ValidString(sanitizeBatchImagePublicMessage("x"+long)))
	require.Equal(t, strings.Repeat("中", 85), sanitizeBatchImageMetadata(map[string]string{"k": long})["k"])
}

func TestBatchImageProviderProcessor_FailedStatusStoresValidUTF8Message(t *testing.T) {
	accountID := int64(10)
	providerJob := "providers/job"
	repo := newFakeBatchImageRepository()
	repo.jobs["imgbatch_utf8"] = &BatchImageJob{BatchID: "imgbatch_utf8", Status: BatchImageJobStatusRunning, Provider: "fake", AccountID: &accountID, ProviderJobName: &providerJob}
	provider := &fakeProcessorProvider{status: &BatchProviderStatus{InternalState: BatchProviderStateFailed, ErrorMessage: strings.Repeat("中", 400)}}

	got, err := newTestBatchImageProcessor(repo, provider).Process(context.Background(), "imgbatch_utf8")
	require.NoError(t, err)
	require.True(t, got.Terminal)
	stored := batchImageDerefString(repo.jobs["imgbatch_utf8"].LastErrorMessage)
	require.NotEmpty(t, stored)
	require.True(t, utf8.ValidString(stored))
}
