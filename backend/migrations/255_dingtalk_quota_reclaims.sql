-- Existing credits stay positive. Reclaims are recorded as negative amounts.
ALTER TABLE dingtalk_quota_grants
    DROP CONSTRAINT IF EXISTS dingtalk_quota_grants_amount_cents_check,
    ADD CONSTRAINT dingtalk_quota_grants_amount_cents_check CHECK (amount_cents <> 0);
