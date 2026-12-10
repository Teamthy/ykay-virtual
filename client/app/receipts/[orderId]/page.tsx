"use client";

import { useParams } from "next/navigation";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import Link from "next/link";
import { toast } from "sonner";
import { getOrderReceipt, verifyOrder } from "@/features/portal/api";
import { initiatePayment } from "@/features/bookings/api/create";
import type { PaymentProvider } from "@/features/bookings/types";
import { apiErrorStatus } from "@/lib/api-error";
import { useSession } from "@/hooks/useSession";
import { homeForRoles } from "@/hooks/useDashboardRoute";
import { RECEIPT_POLL_INTERVAL_MS, RECEIPT_POLL_WINDOW_MS, receiptErrorKind, shouldPollReceipt } from "@/lib/receipt-polling";
import { trackEvent } from "@/lib/analytics";
import { YKVirtualReceipt } from "@/components/receipt/YKVirtualReceipt";
import { DashboardPage } from "@/components/dashboard/DashboardPage";

export default function ReceiptPage() {
  const params = useParams<{ orderId: string }>();
  const queryClient = useQueryClient();
  const { user } = useSession();
  const [verifying, setVerifying] = useState(false);
  const [paying, setPaying] = useState(false);
  const autoVerified = useRef(false);
  // Polling is capped: an abandoned payment must not spin "waiting for
  // confirmation" forever. pollStart marks the current window; timedOut flips
  // when it elapses and "Check again" opens a fresh one.
  const [pollStart, setPollStart] = useState(() => Date.now());
  const [timedOut, setTimedOut] = useState(false);

  const q = useQuery({
    queryKey: ["receipt", params.orderId],
    queryFn: () => getOrderReceipt(params.orderId),
    enabled: !!params.orderId,
    // Payers land here straight from the payment gateway, often before the
    // webhook settles the order. Poll while PENDING so the page flips to
    // PAID on its own (webhook round-trip is the source of truth).
    refetchInterval: (query) =>
      shouldPollReceipt(query.state.data?.order.status, pollStart, Date.now())
        ? RECEIPT_POLL_INTERVAL_MS
        : false,
    // A 403/404 is final - retrying only delays the message.
    retry: (count, err) => receiptErrorKind(err) === "unavailable" && count < 2,
  });

  const status = q.data?.order.status;

  useEffect(() => {
    if (status !== "PENDING") return;
    const left = pollStart + RECEIPT_POLL_WINDOW_MS - Date.now();
    if (left <= 0) {
      setTimedOut(true);
      return;
    }
    setTimedOut(false);
    const t = setTimeout(() => setTimedOut(true), left);
    return () => clearTimeout(t);
  }, [status, pollStart]);

  // Funnel goal: the receipt observed a paid order (fires once per page
  // view — the ref guard keeps effect re-runs from double-counting).
  const paidTracked = useRef(false);
  useEffect(() => {
    if (status !== "PAID" && status !== "COMPLETED") return;
    if (paidTracked.current) return;
    paidTracked.current = true;
    trackEvent("receipt_paid");
  }, [status]);

  // F-3: the moment a PENDING receipt renders, ask the API to verify against
  // the gateway directly — don't sit waiting for a possibly-lost webhook.
  // Idempotent: if the webhook already settled the order, the server skips
  // the gateway call and returns the paid status immediately.
  useEffect(() => {
    if (status !== "PENDING" || autoVerified.current || !params.orderId) return;
    autoVerified.current = true;
    void (async () => {
      try {
        await verifyOrder(params.orderId);
        await queryClient.invalidateQueries({
          queryKey: ["receipt", params.orderId],
        });
      } catch {
        /* gateway hiccup - polling continues as the fallback, and the
           manual "Confirm payment now" reports its own errors */
      }
    })();
  }, [status, params.orderId, queryClient]);

  async function confirmNow() {
    if (!params.orderId || verifying) return;
    setVerifying(true);
    try {
      const res = await verifyOrder(params.orderId);
      await queryClient.invalidateQueries({
        queryKey: ["receipt", params.orderId],
      });
      if (res.order_status === "PENDING") {
        toast.message("Not confirmed yet", {
          description: "The payment gateway has not reported a completed payment for this order.",
        });
      }
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not check with the payment gateway. Try again.");
    } finally {
      setVerifying(false);
    }
  }

  // "Check again" after the polling window elapsed: one gateway check, then
  // a fresh polling window.
  async function checkAgain() {
    setPollStart(Date.now());
    await confirmNow();
  }

  // Re-open the hosted checkout for this SAME order (no duplicate order).
  // The gateway is asked first so a payment that did go through is never
  // charged twice.
  async function payAgain() {
    if (!params.orderId || paying) return;
    setPaying(true);
    try {
      const check = await verifyOrder(params.orderId);
      if (check.order_status !== "PENDING") {
        await queryClient.invalidateQueries({ queryKey: ["receipt", params.orderId] });
        return;
      }
      if (!user?.email) {
        toast.error("Sign in again to continue with payment.");
        return;
      }
      const last = [...(q.data?.payments ?? [])].reverse().find((p) => p.status === "PENDING");
      const provider: PaymentProvider = last?.provider === "FLUTTERWAVE" ? "FLUTTERWAVE" : "PAYSTACK";
      const payment = await initiatePayment({
        order_id: params.orderId,
        provider,
        email: user.email,
        callback_url: `/receipts/${params.orderId}`,
      });
      if (payment.payment_link) {
        window.location.assign(payment.payment_link);
      } else {
        toast.error("The payment page could not be opened. Try again.");
      }
    } catch (e) {
      toast.error(e instanceof Error ? e.message : "Could not restart payment. Try again.");
    } finally {
      setPaying(false);
    }
  }

  const errorKind = q.error && !q.data ? receiptErrorKind(q.error) : null;
  const dashboardHref = homeForRoles(user?.roles ?? []);

  return (
    <DashboardPage>
      {q.isLoading && <p className="text-[#0F2A1A]/65">Loading receipt…</p>}
      {errorKind === "forbidden" && (
        <div role="alert">
          <p className="text-red-600">
            This receipt is not available on your account.
          </p>
          <Link href={dashboardHref} className="mt-3 inline-block text-sm font-bold text-[#0F2A1A] underline">
            Back to my dashboard
          </Link>
        </div>
      )}
      {errorKind === "signed-out" && (
        <p className="text-[#0F2A1A]/65" role="status">Redirecting to sign in…</p>
      )}
      {errorKind === "unavailable" && (
        <div role="alert">
          <p className="text-red-600">
            We couldn&apos;t load this receipt{apiErrorStatus(q.error) ? ` (error ${apiErrorStatus(q.error)})` : ""}. Check your
            connection and try again - your order is not affected.
          </p>
          <button
            type="button"
            onClick={() => void q.refetch()}
            disabled={q.isFetching}
            className="mt-3 rounded-full bg-[#0F2A1A] px-5 py-2 text-sm font-bold text-white disabled:opacity-50"
          >
            {q.isFetching ? "Retrying…" : "Retry"}
          </button>
        </div>
      )}
      {q.data && (
        <>
          {status === "PENDING" && timedOut && (
            <div className="mb-4 rounded-xl border border-amber-200 bg-amber-50 px-4 py-3 text-sm font-semibold text-amber-800" role="status">
              This payment is still not confirmed. If you did not finish paying,
              you can pay now - it is the same order, so you will not be charged
              twice.
              <span className="mt-3 flex flex-wrap gap-3 font-normal">
                <button
                  type="button"
                  onClick={() => void payAgain()}
                  disabled={paying || verifying}
                  className="rounded-full bg-[#0F2A1A] px-5 py-2 text-sm font-bold text-white disabled:opacity-50"
                >
                  {paying ? "Opening payment…" : "Pay again"}
                </button>
                <button
                  type="button"
                  onClick={() => void checkAgain()}
                  disabled={paying || verifying}
                  className="font-bold text-[#0F2A1A] underline disabled:opacity-50"
                >
                  {verifying ? "Checking with the gateway…" : "Check again"}
                </button>
                <Link href={dashboardHref} className="font-bold text-[#0F2A1A] underline">
                  Back to my dashboard
                </Link>
              </span>
            </div>
          )}
          {status === "PENDING" && !timedOut && (
            <div className="mb-4 rounded-xl border border-amber-200 bg-amber-50 px-4 py-3 text-sm font-semibold text-amber-800">
              ⏳ Waiting for payment confirmation… this page refreshes
              automatically. If you completed payment, your seat will be
              confirmed in a moment.
              <span className="mt-2 block font-normal">
                Paid and still waiting?{" "}
                <button
                  type="button"
                  onClick={() => void confirmNow()}
                  disabled={verifying}
                  className="font-bold text-[#0F2A1A] underline disabled:opacity-50"
                >
                  {verifying
                    ? "Checking with the gateway…"
                    : "Confirm payment now"}
                </button>
              </span>
            </div>
          )}
          {(status === "PAID" || status === "COMPLETED") && (
            <div className="mb-4 rounded-xl border border-green-200 bg-green-50 px-4 py-3 text-sm font-semibold text-green-700">
              ✅ Payment confirmed — your enrolment is secured. See it in your
              dashboard.
            </div>
          )}
          {status === "CANCELLED" && (
            <div className="mb-4 rounded-xl border border-red-200 bg-red-50 px-4 py-3 text-sm font-semibold text-red-700">
              This order was cancelled. If you were charged, contact support and
              we will resolve it.
            </div>
          )}
          {status === "FAILED" && (
            <div className="mb-4 rounded-xl border border-red-200 bg-red-50 px-4 py-3 text-sm font-semibold text-red-700">
              Payment for this order failed and nothing was confirmed. You can
              start the booking again from your dashboard. If money left your
              account, contact support with the order number below.
              <span className="mt-2 block font-normal">
                <Link href={dashboardHref} className="font-bold underline">Back to my dashboard</Link>
                {" · "}
                <Link href="/contact" className="font-bold underline">Contact support</Link>
              </span>
            </div>
          )}
          {status === "REFUNDED" && (
            <div className="mb-4 rounded-xl border border-black/10 bg-white px-4 py-3 text-sm font-semibold text-[#0F2A1A]">
              This order was refunded. Refunds can take a few working days to
              reach your bank or card.
            </div>
          )}
          <div className="mb-4 flex justify-end print:hidden">
            <button
              type="button"
              onClick={() => window.print()}
              className="rounded-full bg-[#0F2A1A] px-5 py-2 text-sm font-bold text-white"
            >
              Print / Save PDF
            </button>
          </div>
          <YKVirtualReceipt
            orderNumber={q.data.order.order_number}
            status={q.data.order.status}
            createdAt={q.data.order.created_at}
            currency={q.data.order.currency}
            total={q.data.order.total_amount}
            items={q.data.items}
          />
        </>
      )}
    </DashboardPage>
  );
}
