-- One lease per upstream identity, with a local fallback for unbound accounts.
-- Keep the legacy singleton intact for rollback. Upgrade between probes.
CREATE TABLE IF NOT EXISTS numeric_fp_account_locks (
    account_key TEXT PRIMARY KEY,
    owner TEXT NOT NULL,
    available_at TIMESTAMPTZ NOT NULL
);

-- Preserve any remaining cooldown of the last completed probe, without
-- delaying other accounts. A local mapping check never acquired a lease.
INSERT INTO numeric_fp_account_locks (account_key, owner, available_at)
SELECT coalesce(nullif(last_run.result#>>'{Sample,Origin}', ''), 'local:' || (last_run.result->>'Account')),
       '', legacy.available_at
FROM numeric_fp_lock AS legacy
CROSS JOIN (
    SELECT result FROM numeric_fp_runs
    WHERE result->>'State' <> 'mapping' AND result->>'Account' IS NOT NULL
    ORDER BY id DESC LIMIT 1
) AS last_run
WHERE legacy.singleton AND legacy.owner = '' AND legacy.available_at > now()
ON CONFLICT DO NOTHING;
