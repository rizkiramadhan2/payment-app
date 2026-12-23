DROP INDEX IF EXISTS idx_payments_gpay_pending_amount;
ALTER TABLE payments DROP COLUMN IF EXISTS requested_amount;
