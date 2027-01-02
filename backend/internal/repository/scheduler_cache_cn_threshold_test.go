//go:build unit

package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// In a pool that mixes platform families, candidates read from the snapshot are not checked again on the full account.
func TestSchedulerCacheCNThresholdSelection(t *testing.T) {
	const model = "shared-model"
	now := time.Now().UTC().Truncate(time.Second)
	reset, passed := now.Add(time.Hour).Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339)

	selected := func(t *testing.T, platform, mode string, extra map[string]any, session string) (string, int) {
		groupID := int64(8)
		cache, mr := newSchedulerCacheUnitWithRedis(t)
		rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
		t.Cleanup(func() { _ = rdb.Close() })
		cfg := &config.Config{}
		cfg.Gateway.Scheduling.LoadBatchEnabled = true
		repo := &snapshotThresholdRepo{}
		limiter := service.NewRateLimitService(repo, nil, cfg, nil, nil)
		limiter.SetSettingService(service.NewSettingService(nil, cfg))
		snapshot := service.NewSchedulerSnapshotService(cache, nil, repo, nil, cfg)
		gateway := service.NewGatewayService(repo, nil, nil, nil, nil, nil, nil, NewGatewayCache(rdb), cfg, snapshot,
			service.NewConcurrencyService(NewConcurrencyCache(rdb, 1, 1)), nil, limiter,
			nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)

		ctx := context.WithValue(context.Background(), ctxkey.Group, &service.Group{ID: groupID, Platform: service.PlatformComposite, Status: service.StatusActive, Hydrated: true})
		ctx = service.WithCompositeCandidatePlatforms(ctx, []string{service.PlatformAnthropic, platform})
		for i, p := range []string{platform, service.PlatformAnthropic} {
			account := service.Account{
				ID: int64(i + 1), Platform: p, Type: service.AccountTypeAPIKey, Status: service.StatusActive, Schedulable: true, Priority: i, Concurrency: 1,
				AccountGroups: []service.AccountGroup{{AccountID: int64(i + 1), GroupID: groupID}},
				Credentials:   map[string]any{"model_mapping": map[string]any{model: model}, "account_scheduling_threshold": 80},
			}
			if p == platform {
				account.Extra = extra
				if mode != "" {
					account.Credentials["account_mode"] = mode
				}
			}
			bucket := service.SchedulerBucket{GroupID: groupID, Platform: p, Mode: service.SchedulerModeForced}
			token, err := cache.CaptureBucketWriteToken(ctx, bucket)
			require.NoError(t, err)
			require.NoError(t, cache.SetSnapshot(ctx, bucket, token, []service.Account{account}))
		}
		if session != "" {
			require.NoError(t, gateway.BindStickySession(ctx, &groupID, session, 1))
		}
		selection, err := gateway.SelectAccountWithLoadAwareness(ctx, &groupID, session, model, nil, "", 0)
		require.NoError(t, err)
		return selection.Account.Platform, repo.accountPauses
	}

	for platform, plan := range map[string]struct {
		mode    string
		windows []string
	}{
		service.PlatformKimi:        {service.AccountModeCoding, []string{"5h", "weekly", "monthly"}},
		service.PlatformZhipu:       {service.AccountModeCoding, []string{"5h", "weekly"}},
		service.PlatformMiniMax:     {service.AccountModeCoding, []string{"5h", "weekly"}},
		service.PlatformOpenCodeGo:  {service.AccountModeGo, []string{"5h", "weekly", "monthly"}},
		service.PlatformCommandCode: {service.AccountModePayG, []string{"5h", "weekly", "monthly"}},
	} {
		for _, window := range plan.windows {
			t.Run(platform+" "+window, func(t *testing.T) {
				usage := func(percent float64, resetAt string) map[string]any {
					return map[string]any{platform + "_" + window + "_used_percent": percent, platform + "_" + window + "_reset_at": resetAt}
				}
				for name, session := range map[string]string{"new session": "", "bound session": "session"} {
					t.Run(name, func(t *testing.T) {
						got, pauses := selected(t, platform, plan.mode, usage(95, reset), session)
						require.Equal(t, service.PlatformAnthropic, got)
						require.Equal(t, 1, pauses)
					})
				}

				for name, extra := range map[string]map[string]any{"below the threshold": usage(40, reset), "window has reset": usage(95, passed)} {
					got, pauses := selected(t, platform, plan.mode, extra, "")
					require.Equal(t, platform, got, name)
					require.Zero(t, pauses, name)
				}
			})
		}
	}

	for platform, mode := range map[string]string{
		service.PlatformKimi: service.AccountModePayG, service.PlatformZhipu: service.AccountModePayG,
		service.PlatformMiniMax: service.AccountModePayG, service.PlatformOpenCodeGo: service.AccountModeZen,
	} {
		if mode == service.AccountModePayG {
			t.Run(platform+" moved from a plan to no mode", func(t *testing.T) {
				got, pauses := selected(t, platform, "", map[string]any{platform + "_weekly_used_percent": 95.0, platform + "_weekly_reset_at": reset}, "")
				require.Equal(t, platform, got)
				require.Zero(t, pauses)
			})
		}
		t.Run(platform+" moved from a plan to "+mode, func(t *testing.T) {
			extra := map[string]any{platform + "_weekly_used_percent": 95.0, platform + "_weekly_reset_at": reset}
			got, pauses := selected(t, platform, mode, extra, "")
			require.Equal(t, platform, got)
			require.Zero(t, pauses)
			account := &service.Account{Platform: platform, Extra: extra, Credentials: map[string]any{"account_mode": mode, "account_scheduling_threshold": 80}}
			require.False(t, service.EvaluateAccountSchedulingThreshold(account, nil, now).ShouldPause)
		})
	}

	t.Run("purchased credits lift the windows", func(t *testing.T) {
		for credits, want := range map[float64]string{5: service.PlatformCommandCode, 0: service.PlatformAnthropic} {
			got, _ := selected(t, service.PlatformCommandCode, service.AccountModePayG, map[string]any{
				"command_code_weekly_used_percent": 95.0, "command_code_weekly_reset_at": reset, "command_code_purchased_credits": credits,
			}, "")
			require.Equal(t, want, got, "credits=%v", credits)
		}
	})
}
