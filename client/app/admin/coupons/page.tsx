"use client";

import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { Ticket } from "lucide-react";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { EmptyState } from "@/components/ui/empty-state";
import { Skeleton } from "@/components/ui/skeleton";
import { StatusBadge, statusKindFor } from "@/components/ui/status-badge";
import {
  couponState,
  createCoupon,
  listCoupons,
  setCouponActive,
  type Coupon,
  type CouponDiscountType,
} from "@/features/coupons/api";

const field =
  "w-full rounded-xl border border-black/15 bg-white px-3.5 py-2.5 text-sm text-[#0F2A1A] outline-none focus:border-[#0F2A1A] focus:ring-2 focus:ring-[#D6FF57]";
const label = "mb-1.5 block text-xs font-bold text-[#0F2A1A]";

const blank = {
  code: "",
  description: "",
  discount_type: "PERCENT" as CouponDiscountType,
  discount_value: "",
  min_order_amount: "",
  max_discount_amount: "",
  usage_limit: "",
  per_user_limit: "1",
  valid_until: "",
};

function describe(c: Coupon) {
  return c.discount_type === "PERCENT"
    ? `${c.discount_value}% off`
    : `₦${c.discount_value.toLocaleString()} off`;
}

export default function AdminCouponsPage() {
  const qc = useQueryClient();
  const [page, setPage] = useState(1);
  const [form, setForm] = useState(blank);
  const [open, setOpen] = useState(false);

  const coupons = useQuery({
    queryKey: ["admin", "coupons", page],
    queryFn: () => listCoupons(page),
    staleTime: 30_000,
  });

  const create = useMutation({
    mutationFn: () => {
      const value = Number(form.discount_value);
      if (!form.code.trim()) throw new Error("Enter a coupon code");
      if (!Number.isFinite(value) || value <= 0) throw new Error("Enter a discount greater than zero");
      if (form.discount_type === "PERCENT" && value > 100) throw new Error("A percentage discount cannot exceed 100");
      return createCoupon({
        code: form.code.trim().toUpperCase(),
        description: form.description.trim() || undefined,
        discount_type: form.discount_type,
        discount_value: value,
        currency: "NGN",
        min_order_amount: Number(form.min_order_amount) || 0,
        max_discount_amount: form.max_discount_amount ? Number(form.max_discount_amount) : undefined,
        usage_limit: Number(form.usage_limit) || 0,
        per_user_limit: Number(form.per_user_limit) || 0,
        // End of the chosen day, local time — a coupon "valid until the 30th"
        // should still work on the evening of the 30th.
        valid_until: form.valid_until ? new Date(`${form.valid_until}T23:59:59`).toISOString() : undefined,
      });
    },
    onSuccess: (c) => {
      toast.success(`Coupon ${c.code} created`);
      setForm(blank);
      setOpen(false);
      qc.invalidateQueries({ queryKey: ["admin", "coupons"] });
    },
    onError: (e) => toast.error(e instanceof Error ? e.message : "Could not create the coupon"),
  });

  const toggle = useMutation({
    mutationFn: (c: Coupon) => setCouponActive(c.id, !c.is_active),
    onSuccess: (c) => {
      toast.success(c.is_active ? `${c.code} is live again` : `${c.code} paused — it can no longer be redeemed`);
      qc.invalidateQueries({ queryKey: ["admin", "coupons"] });
    },
    onError: (e) => toast.error(e instanceof Error ? e.message : "Could not update the coupon"),
  });

  const data = coupons.data?.data ?? [];
  const meta = coupons.data?.meta;
  const set = (k: keyof typeof blank) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) =>
    setForm((f) => ({ ...f, [k]: e.target.value }));

  return (
    <div className="space-y-6">
      <div className="flex flex-wrap items-end justify-between gap-4">
        <div>
          <h1 className="text-3xl font-extrabold">Coupons</h1>
          <p className="mt-1 text-sm text-[#0F2A1A]/70">
            Create promotional codes, see how often each has been used, and pause one the moment it leaks.
          </p>
        </div>
        <Button onClick={() => setOpen((v) => !v)}>{open ? "Close" : "New coupon"}</Button>
      </div>

      {open && (
        <form
          className="grid gap-4 rounded-2xl border border-black/10 bg-white p-5 sm:grid-cols-2 lg:grid-cols-3"
          onSubmit={(e) => {
            e.preventDefault();
            create.mutate();
          }}
        >
          <div>
            <label className={label} htmlFor="c-code">Code</label>
            <input id="c-code" className={`${field} uppercase`} value={form.code} onChange={set("code")} placeholder="WELCOME10" maxLength={40} required />
          </div>
          <div>
            <label className={label} htmlFor="c-type">Discount type</label>
            <select id="c-type" className={field} value={form.discount_type} onChange={set("discount_type")}>
              <option value="PERCENT">Percentage off</option>
              <option value="FIXED">Fixed amount off (₦)</option>
            </select>
          </div>
          <div>
            <label className={label} htmlFor="c-value">{form.discount_type === "PERCENT" ? "Percent off" : "Amount off (₦)"}</label>
            <input id="c-value" className={field} type="number" min="0" step="any" value={form.discount_value} onChange={set("discount_value")} required />
          </div>
          <div>
            <label className={label} htmlFor="c-min">Minimum order (₦)</label>
            <input id="c-min" className={field} type="number" min="0" step="any" value={form.min_order_amount} onChange={set("min_order_amount")} placeholder="0" />
          </div>
          <div>
            <label className={label} htmlFor="c-cap">Maximum discount (₦)</label>
            <input id="c-cap" className={field} type="number" min="0" step="any" value={form.max_discount_amount} onChange={set("max_discount_amount")} placeholder="No cap" />
          </div>
          <div>
            <label className={label} htmlFor="c-until">Valid until</label>
            <input id="c-until" className={field} type="date" value={form.valid_until} onChange={set("valid_until")} />
          </div>
          <div>
            <label className={label} htmlFor="c-limit">Total uses allowed</label>
            <input id="c-limit" className={field} type="number" min="0" step="1" value={form.usage_limit} onChange={set("usage_limit")} placeholder="Unlimited" />
          </div>
          <div>
            <label className={label} htmlFor="c-per">Uses per customer</label>
            <input id="c-per" className={field} type="number" min="0" step="1" value={form.per_user_limit} onChange={set("per_user_limit")} placeholder="Unlimited" />
          </div>
          <div>
            <label className={label} htmlFor="c-desc">Internal note</label>
            <input id="c-desc" className={field} value={form.description} onChange={set("description")} placeholder="e.g. January open day" maxLength={200} />
          </div>
          <div className="sm:col-span-2 lg:col-span-3">
            <Button type="submit" disabled={create.isPending}>
              {create.isPending ? "Creating…" : "Create coupon"}
            </Button>
          </div>
        </form>
      )}

      {coupons.isLoading ? (
        <div className="space-y-3">
          <Skeleton className="h-12 w-full" />
          <Skeleton className="h-12 w-full" />
        </div>
      ) : coupons.isError ? (
        <div className="rounded-2xl border border-red-200 bg-red-50 p-5 text-sm text-red-800" role="alert">
          Could not load coupons.{" "}
          <button className="font-bold underline" onClick={() => coupons.refetch()}>
            Try again
          </button>
        </div>
      ) : data.length === 0 ? (
        <EmptyState icon={<Ticket size={20} />} title="No coupons yet" description="Create your first promotional code to offer a discount at checkout." />
      ) : (
        <div className="overflow-x-auto rounded-2xl border">
          <table className="w-full min-w-[760px] text-sm">
            <thead className="bg-[#F9F6ED] text-left text-xs text-[#0F2A1A]/70">
              <tr>
                <th className="px-5 py-3 font-semibold">Code</th>
                <th className="px-5 py-3 font-semibold">Discount</th>
                <th className="px-5 py-3 font-semibold">Used</th>
                <th className="px-5 py-3 font-semibold">Valid until</th>
                <th className="px-5 py-3 font-semibold">Status</th>
                <th className="px-5 py-3 font-semibold">
                  <span className="sr-only">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {data.map((c) => {
                const state = couponState(c);
                return (
                  <tr key={c.id} className="border-t border-black/10">
                    <td className="px-5 py-3">
                      <p className="font-mono font-bold">{c.code}</p>
                      {c.description && <p className="text-xs text-[#0F2A1A]/70">{c.description}</p>}
                    </td>
                    <td className="px-5 py-3">
                      <p className="font-semibold">{describe(c)}</p>
                      {c.min_order_amount > 0 && (
                        <p className="text-xs text-[#0F2A1A]/70">Orders from ₦{c.min_order_amount.toLocaleString()}</p>
                      )}
                    </td>
                    <td className="px-5 py-3">
                      {c.used_count}
                      {c.usage_limit > 0 ? ` / ${c.usage_limit}` : ""}
                    </td>
                    <td className="px-5 py-3 text-xs text-[#0F2A1A]/70">
                      {c.valid_until ? new Date(c.valid_until).toLocaleDateString() : "No expiry"}
                    </td>
                    <td className="px-5 py-3">
                      <StatusBadge label={state} kind={statusKindFor(state === "USED UP" ? "EXPIRED" : state)} />
                    </td>
                    <td className="px-5 py-3 text-right">
                      <Button size="sm" variant="outline" disabled={toggle.isPending} onClick={() => toggle.mutate(c)}>
                        {c.is_active ? "Pause" : "Resume"}
                      </Button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}

      {meta && meta.total_pages > 1 && (
        <div className="flex justify-center gap-2">
          <Button size="sm" variant="outline" disabled={page <= 1} onClick={() => setPage(page - 1)}>
            Prev
          </Button>
          <span className="self-center text-sm text-[#0F2A1A]/70">
            Page {meta.page} / {meta.total_pages}
          </span>
          <Button size="sm" variant="outline" disabled={!meta.has_next} onClick={() => setPage(page + 1)}>
            Next
          </Button>
        </div>
      )}
    </div>
  );
}
