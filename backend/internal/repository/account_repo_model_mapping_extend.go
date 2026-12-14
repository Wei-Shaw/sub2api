package repository

import (
	"context"
	"encoding/json"
	"errors"

	dbent "github.com/Wei-Shaw/sub2api/ent"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

// AddModelMappingEntries merges entries into credentials.model_mapping in a
// single statement. Existing keys win, so an admin alias is never overwritten,
// and every other credential key (tokens refreshed concurrently, plan_type,
// project_id, ...) is left untouched. That is why this does not use
// UpdateCredentials, which replaces the whole credentials document.
//
// The update only applies while the account is still in whitelist mode (a
// non-empty model_mapping object). Writing entries into an empty mapping would
// turn "allow every model" into "allow only these models". It reports
// applied=false when the guard rejects the write.
func (r *accountRepository) AddModelMappingEntries(ctx context.Context, id int64, entries map[string]string) (bool, error) {
	if len(entries) == 0 {
		return false, nil
	}
	payload, err := json.Marshal(entries)
	if err != nil {
		return false, err
	}

	baseCtx := ctx
	contextTx := dbent.TxFromContext(ctx)
	client := clientFromContext(ctx, r.client)
	var tx *dbent.Tx
	if contextTx == nil && r.client != nil {
		var txErr error
		tx, txErr = r.client.Tx(ctx)
		if txErr != nil && !errors.Is(txErr, dbent.ErrTxStarted) {
			return false, txErr
		}
		if tx != nil {
			defer func() { _ = tx.Rollback() }()
			ctx = dbent.NewTxContext(ctx, tx)
			client = tx.Client()
		}
	}

	result, err := client.ExecContext(ctx, `
		UPDATE accounts
		SET credentials = jsonb_set(credentials, '{model_mapping}', $1::jsonb || (credentials -> 'model_mapping')),
			updated_at = NOW()
		WHERE id = $2
			AND deleted_at IS NULL
			AND jsonb_typeof(credentials -> 'model_mapping') = 'object'
			AND credentials -> 'model_mapping' <> '{}'::jsonb
	`, string(payload), id)
	if err != nil {
		return false, err
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if affected == 0 {
		return false, nil
	}
	if err := enqueueSchedulerOutbox(ctx, client, service.SchedulerOutboxEventAccountChanged, &id, nil, nil); err != nil {
		return false, err
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return false, err
		}
	}
	if contextTx == nil {
		r.syncSchedulerAccountSnapshot(baseCtx, id)
	}
	return true, nil
}

var _ service.ModelMappingEntryAdder = (*accountRepository)(nil)
