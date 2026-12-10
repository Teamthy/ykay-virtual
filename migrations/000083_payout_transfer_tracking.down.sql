-- 000083 down — remove exactly what up added.
DROP INDEX IF EXISTS idx_payouts_transfer_code;
ALTER TABLE payouts DROP COLUMN IF EXISTS transfer_attempts;
ALTER TABLE payouts DROP COLUMN IF EXISTS failure_reason;
