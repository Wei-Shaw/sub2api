-- Codex input predictions are distinct from their HTTP or WebSocket transport.
ALTER TABLE usage_logs
    DROP CONSTRAINT IF EXISTS usage_logs_request_type_check,
    ADD CONSTRAINT usage_logs_request_type_check
    CHECK (request_type >= 0 AND request_type <= 6) NOT VALID;

ALTER TABLE usage_logs VALIDATE CONSTRAINT usage_logs_request_type_check;
