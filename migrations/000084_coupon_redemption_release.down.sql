-- 000084 down — remove exactly what up added.
DROP INDEX IF EXISTS idx_coupon_redemptions_order;
ALTER TABLE coupon_redemptions DROP COLUMN IF EXISTS released_at;
