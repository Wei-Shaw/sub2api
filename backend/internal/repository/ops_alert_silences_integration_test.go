//go:build integration

package repository

import (
	"context"
	"testing"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/migrations"
	"github.com/stretchr/testify/require"
)

func TestOpsAlertSilences(t *testing.T) {
	ctx := context.Background()
	repo := NewOpsRepository(integrationDB)
	ops := service.NewOpsService(repo, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	now := time.Now().UTC()
	group := int64(11)

	newRule := func(name string, filters map[string]any) int64 {
		rule, err := ops.CreateAlertRule(ctx, &service.OpsAlertRule{
			Name: name, Severity: "P2", MetricType: "error_rate", Operator: ">", Threshold: 5, WindowMinutes: 5, Filters: filters,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = ops.DeleteAlertRule(ctx, rule.ID) })
		return rule.ID
	}
	region := "west"
	other := newRule("silence: other", nil)
	_, err := ops.CreateAlertSilence(ctx, &service.OpsAlertSilence{RuleID: other + 1000, Until: now.Add(time.Hour)})
	require.Equal(t, "OPS_ALERT_RULE_NOT_FOUND", infraerrors.Reason(err))

	rules := []struct {
		name     string
		filters  map[string]any
		platform string
		group    *int64
		region   *string
		id       int64
	}{
		{name: "no filters"},
		{name: "platform", filters: map[string]any{"platform": service.PlatformOpenAI}, platform: service.PlatformOpenAI},
		{name: "group", filters: map[string]any{"group_id": group}, group: &group},
		{name: "region", filters: map[string]any{"region": region}, region: &region},
	}
	for i := range rules {
		rule := &rules[i]
		rule.id = newRule("silence: "+rule.name, rule.filters)
		t.Run("create: "+rule.name, func(t *testing.T) {
			_, err := ops.CreateAlertSilence(ctx, &service.OpsAlertSilence{RuleID: rule.id, Until: now.Add(time.Hour)})
			require.NoError(t, err)
		})
	}

	// Running the migration again keeps the silences.
	migration, err := migrations.FS.ReadFile("255_recreate_ops_alert_silences.sql")
	require.NoError(t, err)
	_, err = integrationDB.ExecContext(ctx, string(migration))
	require.NoError(t, err)

	silenced := func(rule int64, platform string, group *int64, region *string, at time.Time) bool {
		found, err := ops.IsAlertSilenced(ctx, rule, platform, group, region, at)
		require.NoError(t, err)
		return found
	}
	for _, rule := range rules {
		require.True(t, silenced(rule.id, rule.platform, rule.group, rule.region, now), rule.name)
		require.False(t, silenced(rule.id, rule.platform, rule.group, rule.region, now.Add(2*time.Hour)), rule.name)
	}
	require.False(t, silenced(other, "", nil, nil, now))
}
