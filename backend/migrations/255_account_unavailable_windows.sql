ALTER TABLE accounts ADD COLUMN IF NOT EXISTS unavailable_windows jsonb NOT NULL DEFAULT '[]'::jsonb;
