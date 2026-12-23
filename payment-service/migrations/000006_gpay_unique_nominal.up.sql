ALTER TABLE payments ADD COLUMN requested_amount BIGINT;

-- Only a pending GPay payment reserves a payable amount. After completion or
-- failure the amount can be allocated again; the ordinary trx_id remains unique.
CREATE UNIQUE INDEX idx_payments_gpay_pending_amount
    ON payments (amount)
    WHERE provider = 'gpay' AND status = 'pending';
