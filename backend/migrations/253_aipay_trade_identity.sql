-- A signed AI Pay transaction may fund only one balance order.
-- Pending checkouts have no upstream transaction ID yet.
CREATE UNIQUE INDEX IF NOT EXISTS payment_orders_aipay_paid_trade_uq
    ON payment_orders (payment_trade_no)
    WHERE payment_type = 'aipay' AND paid_at IS NOT NULL AND payment_trade_no <> '';
