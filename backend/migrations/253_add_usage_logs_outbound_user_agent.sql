-- Add outbound_user_agent column to usage_logs table to record the final
-- User-Agent sent to the upstream provider (e.g. after client identity
-- spoofing or header_overrides), complementing the inbound user_agent column.

ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS outbound_user_agent VARCHAR(512);

COMMENT ON COLUMN usage_logs.outbound_user_agent IS 'Final outbound User-Agent header sent to the upstream provider';
