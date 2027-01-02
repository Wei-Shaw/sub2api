//go:build unit

package service

import (
	"context"
	"strconv"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

type predictionSettingsRepo struct {
	authSourceDefaultsRepoStub
	reads           int
	started, resume chan struct{}
}

func (r *predictionSettingsRepo) GetValue(_ context.Context, key string) (string, error) {
	r.reads++
	v, ok := r.values[key]
	if r.started != nil {
		close(r.started)
		<-r.resume
	}
	if !ok {
		return "", ErrSettingNotFound
	}
	return v, nil
}

func (r *predictionSettingsRepo) GetAll(context.Context) (map[string]string, error) {
	return r.values, nil
}

func TestFreeCodexComposerPredictionsSettings(t *testing.T) {
	ctx := context.Background()
	repo := &predictionSettingsRepo{authSourceDefaultsRepoStub: authSourceDefaultsRepoStub{values: map[string]string{}}}
	svc := NewSettingService(repo, &config.Config{})
	resetGatewayForwardingSettingsCacheForTest(t)
	defer svc.refreshCachedSettings(&SystemSettings{})
	require.False(t, svc.GetFreeCodexComposerPredictions(ctx))
	require.False(t, svc.GetFreeCodexComposerPredictions(ctx))
	require.Equal(t, 1, repo.reads)
	for _, enabled := range []bool{true, false} {
		require.NoError(t, svc.UpdateSettings(ctx, &SystemSettings{FreeCodexComposerPredictions: enabled}))
		require.Equal(t, strconv.FormatBool(enabled), repo.values[SettingKeyFreeCodexComposerPredictions])
		stored, err := svc.GetAllSettings(ctx)
		require.NoError(t, err)
		require.Equal(t, enabled, stored.FreeCodexComposerPredictions)
		require.Equal(t, enabled, svc.GetFreeCodexComposerPredictions(ctx))
		require.Equal(t, 1, repo.reads)
	}
	repo.values[SettingKeyFreeCodexComposerPredictions] = "true"
	svc.freeCodexPredictionsCache.Store(&cachedFreeCodexPredictions{})
	require.True(t, svc.GetFreeCodexComposerPredictions(ctx))
	require.Equal(t, 2, repo.reads)
}

func TestFreeCodexComposerPredictionsSaveOverridesInFlightRead(t *testing.T) {
	ctx := context.Background()
	repo := &predictionSettingsRepo{
		authSourceDefaultsRepoStub: authSourceDefaultsRepoStub{values: map[string]string{
			SettingKeyFreeCodexComposerPredictions: "true",
		}},
		started: make(chan struct{}), resume: make(chan struct{}),
	}
	svc := NewSettingService(repo, &config.Config{})
	resetGatewayForwardingSettingsCacheForTest(t)
	defer svc.refreshCachedSettings(&SystemSettings{})
	result := make(chan bool, 1)
	go func() { result <- svc.GetFreeCodexComposerPredictions(ctx) }()
	<-repo.started
	err := svc.UpdateSettings(ctx, &SystemSettings{FreeCodexComposerPredictions: false})
	close(repo.resume)
	require.NoError(t, err)
	require.False(t, <-result)
	require.False(t, svc.GetFreeCodexComposerPredictions(ctx))
	require.Equal(t, 1, repo.reads)
}
