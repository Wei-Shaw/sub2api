-- Retain the original client payload for upstream cyber/safeguard evidence.
-- Existing logs have no payload; request bodies are fetched only on detail view.
ALTER TABLE content_moderation_logs
    ADD COLUMN IF NOT EXISTS request_body TEXT NOT NULL DEFAULT '';
