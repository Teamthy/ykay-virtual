-- 000083_payout_transfer_tracking — make bank-transfer payouts observable and
-- retryable.
--
--  * failure_reason    — why the provider failed/reversed the transfer
--                        (transfer.failed / transfer.reversed webhooks).
--  * transfer_attempts — how many transfer attempts were started. A retry
--                        after a FAILED attempt must use a fresh provider
--                        reference ("<payout id>-rN"); the counter derives it.
ALTER TABLE payouts ADD COLUMN IF NOT EXISTS failure_reason TEXT;
ALTER TABLE payouts ADD COLUMN IF NOT EXISTS transfer_attempts INT NOT NULL DEFAULT 0;
-- Transfer webhooks that carry only the provider transfer code look the
-- payout up by it.
CREATE INDEX IF NOT EXISTS idx_payouts_transfer_code ON payouts(transfer_code) WHERE transfer_code IS NOT NULL;
