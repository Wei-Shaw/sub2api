-- Keep list/search independent of decryption and of large, TOASTed payloads.
-- Session IDs are scoped digests. No credential or raw header is an index key.
CREATE TABLE IF NOT EXISTS gateway_session_recordings (
    id           text PRIMARY KEY,
    session_id   text NOT NULL,
    user_id      bigint NOT NULL,
    api_key_id   bigint NOT NULL,
    group_id     bigint NOT NULL,
    client       text NOT NULL,
    agent        text NOT NULL,
    started_at   timestamptz NOT NULL,
    expires_at   timestamptz,
    summary      jsonb NOT NULL,
    payload      text,
    payload_size integer NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_gateway_recordings_recent
    ON gateway_session_recordings (started_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_gateway_recordings_session
    ON gateway_session_recordings (session_id, started_at, id);
CREATE INDEX IF NOT EXISTS idx_gateway_recordings_user
    ON gateway_session_recordings (user_id, started_at DESC);
CREATE INDEX IF NOT EXISTS idx_gateway_recordings_expiry
    ON gateway_session_recordings (expires_at) WHERE expires_at IS NOT NULL;

-- Deduplicate detail-view audit events across replicas, including live polling.
CREATE TABLE IF NOT EXISTS gateway_session_views (
    viewer_id bigint NOT NULL,
    session_id text NOT NULL,
    viewed_at timestamptz NOT NULL,
    PRIMARY KEY (viewer_id, session_id)
);
CREATE INDEX IF NOT EXISTS idx_gateway_session_views_age ON gateway_session_views (viewed_at);

-- Derived exclusively from usage_logs and ops_error_logs, independent of
-- recording opt-in. No names, user agents or content in the daily rollup.
CREATE TABLE IF NOT EXISTS gateway_model_usage_daily (
    day date NOT NULL,
    user_id bigint NOT NULL,
    api_key_id bigint NOT NULL,
    group_id bigint NOT NULL,
    platform text NOT NULL,
    model text NOT NULL,
    coding boolean NOT NULL,
    requests bigint NOT NULL,
    failures bigint NOT NULL,
    input_tokens bigint NOT NULL,
    cache_tokens bigint NOT NULL,
    output_tokens bigint NOT NULL,
    duration_ms bigint NOT NULL,
    last_used timestamptz NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_gateway_model_usage_day ON gateway_model_usage_daily(day);
CREATE TABLE IF NOT EXISTS gateway_model_usage_days (
    day date PRIMARY KEY,
    calculated_at timestamptz NOT NULL
);
