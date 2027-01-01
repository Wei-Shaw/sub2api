-- Opt-in only. Bind a schedule to an immutable profile and account identity.
CREATE TABLE IF NOT EXISTS numeric_fp_schedules (
 id BIGSERIAL PRIMARY KEY,
 account_id BIGINT NOT NULL,
 model TEXT NOT NULL,
 effort TEXT NOT NULL,
 suite TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK (revision>0),
 origin TEXT NOT NULL,
 hours INTEGER NOT NULL CHECK (hours BETWEEN 1 AND 168),
 threshold INTEGER NOT NULL CHECK (threshold IN (0,3,4,5)),
 enabled BOOLEAN NOT NULL,
 generation BIGINT NOT NULL DEFAULT 1,
 next_at TIMESTAMPTZ NOT NULL,
 last_at TIMESTAMPTZ,
 streak INTEGER NOT NULL DEFAULT 0,
 note TEXT NOT NULL DEFAULT '',
 UNIQUE (account_id,model,effort,suite)
);
CREATE INDEX IF NOT EXISTS numeric_fp_due ON numeric_fp_schedules(next_at) WHERE enabled;
