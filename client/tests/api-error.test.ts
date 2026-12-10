// ApiError contract: both fetch wrappers carry the HTTP status so callers can
// tell "signed out" (401) from "server down" (5xx) from "no such record"
// (404) - the distinction behind the session-expiry, receipt and ISR fixes.

import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { http, HttpResponse } from "msw";
import { setupServer } from "msw/node";
import { ApiError, apiFetch, resetLoginRedirectForTests } from "@/lib/api";
import {
  apiErrorStatus,
  isMissingRecord,
  isTransientError,
  isUnauthorized,
  nullIfMissing,
} from "@/lib/api-error";
import { getCurrentUser } from "@/features/auth/api";
import { getMyProfile } from "@/features/vetting/api";

const server = setupServer(
  http.get("/api/v1/boom", () =>
    HttpResponse.json({ error: { code: "INTERNAL", message: "db down" } }, { status: 503 }),
  ),
  http.get("/api/v1/missing", () =>
    HttpResponse.json({ error: { code: "NOT_FOUND", message: "no such thing" } }, { status: 404 }),
  ),
  http.get("/api/v1/me/private", () =>
    HttpResponse.json({ error: { code: "UNAUTHORIZED", message: "sign in" } }, { status: 401 }),
  ),
);

const assign = vi.fn();
function stubLocation(pathname: string, search = "") {
  vi.stubGlobal("location", { pathname, search, assign, href: `http://localhost${pathname}${search}` });
}

beforeAll(() => server.listen({ onUnhandledRequest: "error" }));
afterAll(() => server.close());
beforeEach(() => {
  assign.mockReset();
  resetLoginRedirectForTests();
});
afterEach(() => {
  server.resetHandlers();
  vi.unstubAllGlobals();
});

describe("apiFetch throws ApiError with the HTTP status", () => {
  it("keeps the envelope message and adds status + code", async () => {
    const err = await apiFetch("/boom").catch((e) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err).toBeInstanceOf(Error);
    expect(err.message).toBe("db down");
    expect(err.status).toBe(503);
    expect(err.code).toBe("INTERNAL");
  });

  it("classifies errors", async () => {
    const notFound = await apiFetch("/missing").catch((e) => e);
    expect(apiErrorStatus(notFound)).toBe(404);
    expect(isMissingRecord(notFound)).toBe(true);
    expect(isTransientError(notFound)).toBe(false);

    const down = await apiFetch("/boom").catch((e) => e);
    expect(isMissingRecord(down)).toBe(false);
    expect(isTransientError(down)).toBe(true);

    expect(isTransientError(new TypeError("Failed to fetch"))).toBe(true);
    expect(apiErrorStatus(new Error("x"))).toBeNull();
  });
});

describe("global 401 handler", () => {
  it("redirects to /login WITH the current page as return target", async () => {
    stubLocation("/receipts/abc", "?reference=XYZ");
    const err = await apiFetch("/me/private").catch((e) => e);
    expect(isUnauthorized(err)).toBe(true);
    expect(assign).toHaveBeenCalledTimes(1);
    expect(assign).toHaveBeenCalledWith(
      `/login?next=${encodeURIComponent("/receipts/abc?reference=XYZ")}`,
    );
  });

  it("fires once even when several requests 401 together", async () => {
    stubLocation("/dashboard");
    await Promise.allSettled([apiFetch("/me/private"), apiFetch("/me/private"), apiFetch("/me/private")]);
    expect(assign).toHaveBeenCalledTimes(1);
  });

  it.each(["/login", "/register", "/login-code", "/forgot-password", "/onboarding"])(
    "does not loop when already on %s",
    async (path) => {
      stubLocation(path);
      await apiFetch("/me/private").catch(() => undefined);
      expect(assign).not.toHaveBeenCalled();
    },
  );

  it("never redirects for /auth/* calls (the session probe itself)", async () => {
    stubLocation("/dashboard");
    server.use(
      http.get("/api/v1/auth/me", () =>
        HttpResponse.json({ error: { code: "UNAUTHORIZED", message: "no session" } }, { status: 401 }),
      ),
    );
    await expect(getCurrentUser()).resolves.toBeNull();
    expect(assign).not.toHaveBeenCalled();
  });
});

describe("getCurrentUser - null ONLY when signed out", () => {
  it("returns the user on 200", async () => {
    server.use(
      http.get("/api/v1/auth/me", () => HttpResponse.json({ data: { id: "u1", email: "a@b.c", roles: ["PARENT"] } })),
    );
    await expect(getCurrentUser()).resolves.toMatchObject({ id: "u1" });
  });

  it("rethrows a 5xx instead of pretending the user is signed out", async () => {
    server.use(
      http.get("/api/v1/auth/me", () =>
        HttpResponse.json({ error: { code: "INTERNAL", message: "upstream down" } }, { status: 502 }),
      ),
    );
    const err = await getCurrentUser().catch((e) => e);
    expect(err).toBeInstanceOf(ApiError);
    expect(err.status).toBe(502);
  });
});

describe("getMyProfile (tutor application) - null ONLY for 404", () => {
  it("null when the applicant has no profile yet", async () => {
    server.use(
      http.get("/api/v1/tutors/me/vetting/profile", () =>
        HttpResponse.json({ error: { code: "NOT_FOUND", message: "not found" } }, { status: 404 }),
      ),
    );
    await expect(getMyProfile()).resolves.toBeNull();
  });

  it("rethrows a server error (must not look like 'no application')", async () => {
    server.use(
      http.get("/api/v1/tutors/me/vetting/profile", () =>
        HttpResponse.json({ error: { code: "INTERNAL", message: "boom" } }, { status: 500 }),
      ),
    );
    await expect(getMyProfile()).rejects.toMatchObject({ status: 500 });
  });
});

describe("nullIfMissing - detail pages 404 only for a real 404", () => {
  it("null for 404/410 and unparsable ids (400/422)", async () => {
    for (const status of [404, 410, 400, 422]) {
      await expect(
        nullIfMissing(async () => {
          throw new ApiError("x", status);
        }),
      ).resolves.toBeNull();
    }
  });

  it("rethrows timeouts, open breaker and 5xx (never cached as a 404)", async () => {
    for (const status of [0, 500, 502, 503, 429]) {
      await expect(
        nullIfMissing(async () => {
          throw new ApiError("x", status);
        }),
      ).rejects.toMatchObject({ status });
    }
    await expect(
      nullIfMissing(async () => {
        throw new TypeError("fetch failed");
      }),
    ).rejects.toBeInstanceOf(TypeError);
  });

  it("passes the value through", async () => {
    await expect(nullIfMissing(async () => ({ id: 1 }))).resolves.toEqual({ id: 1 });
  });
});
