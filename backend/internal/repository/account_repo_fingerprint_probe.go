package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func copyWithoutFingerprintProbeState(extra map[string]any) map[string]any {
	if _, present := extra[service.AccountFingerprintProbeStateExtraKey]; !present {
		return extra
	}
	extra = copyJSONMap(extra)
	delete(extra, service.AccountFingerprintProbeStateExtraKey)
	return extra
}

// OAuth token rotation can enrich credential metadata. Compare stable IDs when both
// versions provide them and fall back to email when there is no shared ID field.
func fingerprintProbeCredentialsMatchSQL(newCredentials string) string {
	accountIDMatches := "NULLIF(credentials ->> 'chatgpt_account_id', '') = NULLIF(" + newCredentials + " ->> 'chatgpt_account_id', '')"
	userIDMatches := "NULLIF(credentials ->> 'chatgpt_user_id', '') = NULLIF(" + newCredentials + " ->> 'chatgpt_user_id', '')"
	emailMatches := "NULLIF(credentials ->> 'email', '') = NULLIF(" + newCredentials + " ->> 'email', '')"
	return `CASE WHEN type = 'apikey' THEN
		credentials ->> 'api_key' IS NOT DISTINCT FROM ` + newCredentials + ` ->> 'api_key'
		AND credentials ->> 'base_url' IS NOT DISTINCT FROM ` + newCredentials + ` ->> 'base_url'
	WHEN type IN ('oauth', 'setup-token') THEN
		COALESCE(` + accountIDMatches + `, true)
		AND COALESCE(` + userIDMatches + `, true)
		AND COALESCE(` + accountIDMatches + `, ` + userIDMatches + `, ` + emailMatches + `, true)
	ELSE false END`
}

func (r *accountRepository) ClearAccountFingerprintProbeState(ctx context.Context, accountID int64) error {
	return r.updateFingerprintProbeState(ctx, accountID, func(client *dbent.Client) (bool, error) {
		return clearAccountFingerprintProbeState(ctx, client, accountID)
	})
}

func clearAccountFingerprintProbeState(ctx context.Context, client *dbent.Client, accountID int64) (bool, error) {
	updated, err := client.ExecContext(ctx, `
		WITH recovered AS (
			UPDATE accounts
			SET extra = extra - 'openai_fingerprint_probe_state', updated_at = NOW()
			WHERE id = $1 AND deleted_at IS NULL AND platform = 'openai'
			  AND type IN ('oauth', 'setup-token', 'apikey')
			  AND extra @> '{"openai_fingerprint_probe_state":{"degraded":true}}'::jsonb
			RETURNING id
		)
		INSERT INTO account_fingerprint_probe_schedule (account_id, last_projected_at)
		SELECT id, clock_timestamp() FROM recovered
		ON CONFLICT (account_id) DO UPDATE SET last_projected_at =
			GREATEST(account_fingerprint_probe_schedule.last_projected_at, EXCLUDED.last_projected_at)
	`, accountID)
	if err != nil {
		return false, err
	}
	if affected, err := updated.RowsAffected(); err != nil || affected == 0 {
		return false, err
	}
	return true, nil
}

func (r *accountRepository) ClaimDueAccountFingerprintProbes(
	ctx context.Context, now, leaseUntil time.Time, limit int,
) ([]service.AccountFingerprintProbeClaim, error) {
	client := clientFromContext(ctx, r.client)
	rows, err := client.QueryContext(ctx, `
		WITH due AS (
			SELECT a.id, a.extra -> 'openai_fingerprint_probe_config' AS config
			FROM accounts a
			LEFT JOIN account_fingerprint_probe_schedule s ON s.account_id = a.id
			WHERE a.deleted_at IS NULL AND a.status = 'active' AND a.platform = 'openai'
			  AND a.type IN ('oauth', 'setup-token', 'apikey')
			  AND a.extra @> '{"openai_fingerprint_probe_config":{"enabled":true}}'::jsonb
			  AND NOT a.extra @> '{"synthetic_ui_test":true}'::jsonb
			  AND (s.lease_until IS NULL OR s.lease_until <= $1)
			  AND (s.next_run_at IS NULL OR s.next_run_at <= $1
			       OR s.config IS DISTINCT FROM a.extra -> 'openai_fingerprint_probe_config')
			ORDER BY s.next_run_at NULLS FIRST, a.id
			LIMIT $3
			FOR NO KEY UPDATE OF a SKIP LOCKED
		)
		INSERT INTO account_fingerprint_probe_schedule (account_id, config, claimed_at, lease_until)
		SELECT id, config, $1, $2 FROM due
		ON CONFLICT (account_id) DO UPDATE SET
			config = EXCLUDED.config, next_run_at = NULL,
			claimed_at = EXCLUDED.claimed_at, lease_until = EXCLUDED.lease_until
		WHERE (account_fingerprint_probe_schedule.lease_until IS NULL
		       OR account_fingerprint_probe_schedule.lease_until <= $1)
		  AND (account_fingerprint_probe_schedule.next_run_at IS NULL
		       OR account_fingerprint_probe_schedule.next_run_at <= $1
		       OR account_fingerprint_probe_schedule.config IS DISTINCT FROM EXCLUDED.config)
		RETURNING account_id, config, claimed_at
	`, now, leaseUntil, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var claims []service.AccountFingerprintProbeClaim
	for rows.Next() {
		var claim service.AccountFingerprintProbeClaim
		var config []byte
		if err := rows.Scan(&claim.AccountID, &config, &claim.ClaimedAt); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(config, &claim.Config); err != nil {
			return nil, err
		}
		claims = append(claims, claim)
	}
	return claims, rows.Err()
}

func (r *accountRepository) SaveAccountFingerprintProbeResult(
	ctx context.Context, account *service.Account, claim *service.AccountFingerprintProbeClaim, result *service.AccountFingerprintProbeResult,
) error {
	return r.updateFingerprintProbeState(ctx, account.ID, func(client *dbent.Client) (bool, error) {
		return saveAccountFingerprintProbeResult(ctx, client, account, claim, result)
	})
}

// Publish the scheduler event in the same transaction as the fingerprint state.
func (r *accountRepository) updateFingerprintProbeState(ctx context.Context, accountID int64, update func(*dbent.Client) (bool, error)) error {
	client := clientFromContext(ctx, r.client)
	apply := func(client *dbent.Client) (bool, error) {
		changed, err := update(client)
		if err != nil || !changed {
			return false, err
		}
		return true, enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventAccountChanged, &accountID, nil, nil)
	}
	tx, err := client.Tx(ctx)
	if errors.Is(err, dbent.ErrTxStarted) {
		_, err := apply(client)
		return err
	}
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	changed, err := apply(tx.Client())
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if changed {
		r.syncSchedulerAccountSnapshotDetached(ctx, accountID)
	}
	return nil
}

func saveAccountFingerprintProbeResult(
	ctx context.Context, client *dbent.Client, account *service.Account,
	claim *service.AccountFingerprintProbeClaim, result *service.AccountFingerprintProbeResult,
) (bool, error) {
	// Only ranked observations from the current account identity can affect routing.
	canPublish := result.Status == service.AccountFingerprintProbeResultPassed || result.Status == service.AccountFingerprintProbeResultDegraded
	if canPublish {
		var err error
		canPublish, err = lockAndMatchProbeProxyIdentity(ctx, client, account)
		if err != nil {
			return false, err
		}
	}
	credentials, err := json.Marshal(normalizeJSONMap(account.Credentials))
	if err != nil {
		return false, err
	}
	var matchesAccount bool
	var currentConfig []byte
	// The account lock keeps the identity check and state update atomic with account edits.
	err = scanSingleRow(ctx, client, `
		SELECT platform = $2 AND type = $3 AND credentials = $4::jsonb
			   AND proxy_id IS NOT DISTINCT FROM $5,
		       extra -> 'openai_fingerprint_probe_config'
		FROM accounts
		WHERE id = $1 AND deleted_at IS NULL
		FOR NO KEY UPDATE
	`, []any{account.ID, account.Platform, account.Type, string(credentials), account.ProxyID}, &matchesAccount, &currentConfig)
	if errors.Is(err, sql.ErrNoRows) {
		return false, service.ErrAccountNotFound
	}
	if err != nil {
		return false, err
	}
	canPublish = canPublish && matchesAccount

	if claim != nil {
		nextRun := result.CreatedAt.Add(time.Duration(claim.Config.IntervalMinutes) * time.Minute)
		updated, err := client.ExecContext(ctx, `
			UPDATE account_fingerprint_probe_schedule
			SET next_run_at = $3, claimed_at = NULL, lease_until = NULL
			WHERE account_id = $1 AND claimed_at = $2
		`, account.ID, claim.ClaimedAt, nextRun)
		if err != nil {
			return false, err
		}
		affected, err := updated.RowsAffected()
		if err != nil {
			return false, err
		}
		var config service.AccountFingerprintProbeConfig
		configMatches := len(currentConfig) > 0 && json.Unmarshal(currentConfig, &config) == nil && config == claim.Config
		canPublish = canPublish && affected != 0 && configMatches
	}

	if !canPublish {
		return false, nil
	}

	// Results from probes started before a recovery or a newer ranked probe cannot overwrite it.
	updated, err := client.ExecContext(ctx, `
		INSERT INTO account_fingerprint_probe_schedule (account_id, last_projected_at)
		VALUES ($1, $2)
		ON CONFLICT (account_id) DO UPDATE SET last_projected_at = EXCLUDED.last_projected_at
		WHERE account_fingerprint_probe_schedule.last_projected_at IS NULL
		   OR account_fingerprint_probe_schedule.last_projected_at < EXCLUDED.last_projected_at
	`, account.ID, result.StartedAt)
	if err != nil {
		return false, err
	}
	affected, err := updated.RowsAffected()
	if err != nil || affected == 0 {
		return false, err
	}
	updated, err = client.ExecContext(ctx, `
		UPDATE accounts
		SET extra = jsonb_set(COALESCE(extra, '{}'::jsonb), '{openai_fingerprint_probe_state}',
		    jsonb_build_object('degraded', $2::boolean, 'requested_model', $3::text, 'detected_model', $4::text, 'tested_at', $5::text)),
		    updated_at = NOW()
		WHERE id = $1
	`, account.ID, result.Status == service.AccountFingerprintProbeResultDegraded, result.RequestedModel, result.DetectedModel,
		result.CreatedAt.UTC().Format(time.RFC3339))
	if err != nil {
		return false, err
	}
	return true, nil
}
