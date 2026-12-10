-- 000084_coupon_redemption_release — a coupon redemption is recorded when the
-- order is created (before payment). When that order is cancelled / expires /
-- is refunded the redemption must be given back, otherwise abandoned
-- checkouts permanently burn limited coupons. Released rows are kept (audit
-- trail) and flagged instead of deleted, so a late payment that revives the
-- order can re-claim the same row.
ALTER TABLE coupon_redemptions ADD COLUMN IF NOT EXISTS released_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_coupon_redemptions_order ON coupon_redemptions(order_id);
