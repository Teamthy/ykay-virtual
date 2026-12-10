// Shared (server + client safe - NO "use client") error type for API calls.
//
// Both fetch wrappers (lib/api.ts in the browser, lib/server-api.ts in
// RSC/SSR) throw this so callers can branch on the HTTP status instead of
// guessing from the message: "signed out" (401) is not "server down" (5xx),
// and "no such record" (404) is not "API blip".
//
// `status` is the HTTP status of the response, or 0 when no response was
// received at all (network failure, timeout, open circuit breaker).

export class ApiError extends Error {
  readonly status: number;
  readonly code?: string;

  constructor(message: string, status: number, code?: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

/** HTTP status of an ApiError, or null for any other thrown value. */
export function apiErrorStatus(e: unknown): number | null {
  return e instanceof ApiError ? e.status : null;
}

/** True when the API answered and said the record does not exist. */
export function isNotFound(e: unknown): boolean {
  return apiErrorStatus(e) === 404;
}

/** True for 401 - the session is missing or expired. */
export function isUnauthorized(e: unknown): boolean {
  return apiErrorStatus(e) === 401;
}

/**
 * True when the failure says nothing about the record or the caller's
 * rights: no response at all, a timeout, or a 5xx. These are worth a retry.
 */
export function isTransientError(e: unknown): boolean {
  const s = apiErrorStatus(e);
  if (s === null) return true; // TypeError("Failed to fetch") etc.
  return s === 0 || s === 408 || s === 429 || s >= 500;
}

/**
 * True when a GET-by-id/slug says "there is no such record": 404/410, or a
 * 400/422 for an id the API cannot even parse (e.g. /cohorts/not-a-uuid).
 */
export function isMissingRecord(e: unknown): boolean {
  const s = apiErrorStatus(e);
  return s === 404 || s === 410 || s === 400 || s === 422;
}

/**
 * For detail pages: resolves to null ONLY when the API says the record does
 * not exist, and rethrows everything else (timeout, 5xx, open breaker).
 *
 * Pages call notFound() on null. Turning every failure into notFound() made
 * ISR cache a 404 for a perfectly good tutor/programme/cohort whenever the
 * API blipped during a render; rethrowing renders the error boundary instead
 * and caches nothing.
 */
export async function nullIfMissing<T>(load: () => Promise<T>): Promise<T | null> {
  try {
    return await load();
  } catch (e) {
    if (isMissingRecord(e)) return null;
    throw e;
  }
}
