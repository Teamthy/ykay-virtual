import { apiFetch, type Envelope } from "@/lib/api";

export type CouponDiscountType = "PERCENT" | "FIXED";

export type Coupon = {
  id: string;
  code: string;
  description?: string;
  discount_type: CouponDiscountType;
  discount_value: number;
  currency: string;
  min_order_amount: number;
  max_discount_amount?: number;
  usage_limit: number; // 0 = unlimited
  per_user_limit: number; // 0 = unlimited
  used_count: number;
  valid_from?: string;
  valid_until?: string;
  is_active: boolean;
  created_at: string;
};

export type CreateCouponInput = {
  code: string;
  description?: string;
  discount_type: CouponDiscountType;
  discount_value: number;
  currency: string;
  min_order_amount: number;
  max_discount_amount?: number;
  usage_limit: number;
  per_user_limit: number;
  valid_from?: string;
  valid_until?: string;
};

export async function listCoupons(page = 1): Promise<Envelope<Coupon[]>> {
  return apiFetch<Coupon[]>(`/admin/coupons?page=${page}`);
}

export async function createCoupon(input: CreateCouponInput): Promise<Coupon> {
  const res = await apiFetch<Coupon>("/admin/coupons", { method: "POST", body: JSON.stringify(input) });
  return res.data;
}

export async function setCouponActive(id: string, isActive: boolean): Promise<Coupon> {
  const res = await apiFetch<Coupon>(`/admin/coupons/${id}/active`, {
    method: "POST",
    body: JSON.stringify({ is_active: isActive }),
  });
  return res.data;
}

/** Human state of a coupon right now — drives the status badge. */
export function couponState(c: Coupon, now = new Date()): "ACTIVE" | "PAUSED" | "SCHEDULED" | "EXPIRED" | "USED UP" {
  if (!c.is_active) return "PAUSED";
  if (c.valid_until && new Date(c.valid_until) < now) return "EXPIRED";
  if (c.usage_limit > 0 && c.used_count >= c.usage_limit) return "USED UP";
  if (c.valid_from && new Date(c.valid_from) > now) return "SCHEDULED";
  return "ACTIVE";
}
