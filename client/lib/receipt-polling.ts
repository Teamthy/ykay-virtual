// Receipt page polling + error classification (pure, unit-tested).

import { apiErrorStatus } from "@/lib/api-error";

export const RECEIPT_POLL_INTERVAL_MS = 4000;
/** Stop auto-polling a PENDING order after this long (abandoned payment). */
export const RECEIPT_POLL_WINDOW_MS = 2 * 60 * 1000;

/** Poll only while the order is PENDING and the window has not elapsed. */
export function shouldPollReceipt(
  status: string | undefined,
  windowStartedAt: number,
  now: number,
): boolean {
  if (status !== "PENDING") return false;
  return now - windowStartedAt < RECEIPT_POLL_WINDOW_MS;
}

/**
 * Why a receipt failed to load:
 *   forbidden   - 403/404: not this account's order (or it does not exist)
 *   signed-out  - 401: session expired (apiFetch is already redirecting)
 *   unavailable - network / timeout / 5xx: worth a retry, says nothing
 *                 about whether the order belongs to the user
 */
export type ReceiptErrorKind = "forbidden" | "signed-out" | "unavailable";

export function receiptErrorKind(e: unknown): ReceiptErrorKind {
  const status = apiErrorStatus(e);
  if (status === 403 || status === 404) return "forbidden";
  if (status === 401) return "signed-out";
  return "unavailable";
}
