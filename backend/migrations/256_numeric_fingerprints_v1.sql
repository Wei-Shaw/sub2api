-- Sources are attribution only. No account foreign keys or cascading deletes.
CREATE TABLE IF NOT EXISTS numeric_fp_versions (
 model TEXT NOT NULL,
 effort TEXT NOT NULL,
 suite TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK(revision>0),
 samples JSONB NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 PRIMARY KEY(model,effort,suite,revision)
);
CREATE TABLE IF NOT EXISTS numeric_fp_runs (
 id BIGSERIAL PRIMARY KEY,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 result JSONB NOT NULL
);
CREATE TABLE IF NOT EXISTS numeric_fp_lock (
 singleton BOOLEAN PRIMARY KEY CHECK(singleton),
 owner TEXT NOT NULL,
 available_at TIMESTAMPTZ NOT NULL
);
INSERT INTO numeric_fp_lock VALUES(true,'',now()) ON CONFLICT DO NOTHING;
