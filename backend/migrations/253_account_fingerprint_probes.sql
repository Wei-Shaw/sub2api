CREATE TABLE IF NOT EXISTS account_fingerprint_probe_schedule (
    account_id        BIGINT PRIMARY KEY REFERENCES accounts(id) ON DELETE CASCADE,
    config            JSONB,
    next_run_at       TIMESTAMPTZ,
    claimed_at        TIMESTAMPTZ,
    lease_until       TIMESTAMPTZ,
    last_projected_at TIMESTAMPTZ
);

CREATE INDEX IF NOT EXISTS idx_accounts_active_fingerprint_probe ON accounts (id)
    WHERE deleted_at IS NULL AND status = 'active' AND platform = 'openai'
      AND type IN ('oauth', 'setup-token', 'apikey')
      AND extra @> '{"openai_fingerprint_probe_config":{"enabled":true}}'::jsonb;
