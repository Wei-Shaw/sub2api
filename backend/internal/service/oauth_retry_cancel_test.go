//go:build unit

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/stretchr/testify/require"
)

func TestWaitOAuthRetry(t *testing.T) {
	t.Run("delay elapses", func(t *testing.T) {
		started := time.Now()
		require.NoError(t, waitOAuthRetry(context.Background(), 30*time.Millisecond))
		require.GreaterOrEqual(t, time.Since(started), 25*time.Millisecond, "a normal retry wait must preserve the requested delay")
	})

	t.Run("zero delay", func(t *testing.T) {
		require.NoError(t, waitOAuthRetry(context.Background(), 0))
	})

	t.Run("already canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		started := time.Now()
		require.ErrorIs(t, waitOAuthRetry(ctx, 5*time.Second), context.Canceled)
		require.Less(t, time.Since(started), time.Second)
	})

	t.Run("canceled while waiting", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		stop := time.AfterFunc(20*time.Millisecond, cancel)
		defer stop.Stop()
		started := time.Now()
		require.ErrorIs(t, waitOAuthRetry(ctx, 5*time.Second), context.Canceled)
		require.Less(t, time.Since(started), time.Second)
	})

	t.Run("deadline while waiting", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		started := time.Now()
		require.ErrorIs(t, waitOAuthRetry(ctx, 5*time.Second), context.DeadlineExceeded)
		require.Less(t, time.Since(started), time.Second)
	})
}

func TestGeminiOAuthService_RefreshToken_StopsOnContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	calls := 0
	client := &mockGeminiOAuthClient{
		refreshTokenFunc: func(context.Context, string, string, string) (*geminicli.TokenResponse, error) {
			calls++
			cancel()
			return nil, errors.New("temporary network error")
		},
	}
	svc := NewGeminiOAuthService(nil, client, nil, nil, &config.Config{})
	t.Cleanup(svc.Stop)

	started := time.Now()
	_, err := svc.RefreshToken(ctx, "code_assist", "rt", "")
	elapsed := time.Since(started)

	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, calls, "a canceled refresh must not issue another upstream call")
	require.Less(t, elapsed, 2*time.Second, "a canceled refresh must not sit through the 1s+2s+4s retry backoff")
}

// The cancellation tests above exercise the error path. This test guards the
// complementary contract: a normal retry still waits through the configured
// ~1s first backoff before calling upstream again.
func TestGeminiOAuthService_RefreshToken_PreservesRetryBackoff(t *testing.T) {
	calls := 0
	client := &mockGeminiOAuthClient{
		refreshTokenFunc: func(context.Context, string, string, string) (*geminicli.TokenResponse, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("temporary network error")
			}
			return &geminicli.TokenResponse{AccessToken: "recovered", ExpiresIn: 3600}, nil
		},
	}
	svc := NewGeminiOAuthService(nil, client, nil, nil, &config.Config{})
	t.Cleanup(svc.Stop)

	started := time.Now()
	info, err := svc.RefreshToken(context.Background(), "code_assist", "rt", "")
	elapsed := time.Since(started)

	require.NoError(t, err)
	require.Equal(t, "recovered", info.AccessToken)
	require.Equal(t, 2, calls)
	require.GreaterOrEqual(t, elapsed, 900*time.Millisecond, "the first retry must keep its ~1s backoff")
	require.Less(t, elapsed, 2*time.Second)
}

func TestGeminiOAuthService_FetchProjectID_StopsOnboardingOnContextCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	onboardCalls := 0
	codeAssist := &mockGeminiCodeAssistClient{
		loadCodeAssistFunc: func(context.Context, string, string, *geminicli.LoadCodeAssistRequest) (*geminicli.LoadCodeAssistResponse, error) {
			return &geminicli.LoadCodeAssistResponse{}, nil
		},
		onboardUserFunc: func(context.Context, string, string, *geminicli.OnboardUserRequest) (*geminicli.OnboardUserResponse, error) {
			onboardCalls++
			cancel()
			return &geminicli.OnboardUserResponse{Done: false}, nil
		},
	}
	svc := NewGeminiOAuthService(nil, nil, codeAssist, nil, &config.Config{})
	t.Cleanup(svc.Stop)

	started := time.Now()
	_, _, err := svc.fetchProjectID(ctx, "access-token", "")
	elapsed := time.Since(started)

	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, 1, onboardCalls, "a canceled onboarding wait must not issue another upstream call")
	require.Less(t, elapsed, 2*time.Second, "a canceled onboarding wait must not sit through the 2s polling sleeps")
}

func TestAntigravityOAuth_LoadProjectIDWithRetry_ContextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	svc := &AntigravityOAuthService{}
	started := time.Now()
	_, err := svc.loadProjectIDWithRetry(ctx, "access-token", "", 3)
	elapsed := time.Since(started)

	require.Error(t, err)
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, elapsed, 2*time.Second, "a canceled project lookup must not sit through the 1s+2s+4s retry backoff")
}
