// Pure decision logic behind the session / role / checkout / receipt /
// tutor-application fixes.

import { describe, expect, it } from "vitest";
import { NextRequest } from "next/server";
import { existsSync } from "node:fs";
import path from "node:path";
import { dashboardRedirectFor } from "@/hooks/useDashboardRoute";
import { nextActionForBooking, type Order } from "@/features/bookings/types";
import {
  RECEIPT_POLL_WINDOW_MS,
  receiptErrorKind,
  shouldPollReceipt,
} from "@/lib/receipt-polling";
import { ApiError } from "@/lib/api-error";
import { sessionCookieSecure } from "@/lib/auth-session";
import { formatInTimeZone, localDateInputValue } from "@/lib/format";
import { nextStepFor } from "@/features/vetting/useTutorOnboarding";
import { isAuthPath } from "@/lib/safe-next";
import { middleware, config as middlewareConfig } from "@/middleware";
import { MARKETING_PAGES } from "@/app/sitemap";
import robots from "@/app/robots";

describe("dashboardRedirectFor - role guard", () => {
  it("lets a user stay on their own console", () => {
    expect(dashboardRedirectFor("/dashboard", ["PARENT"])).toBeNull();
    expect(dashboardRedirectFor("/student-dashboard", ["STUDENT"])).toBeNull();
    expect(dashboardRedirectFor("/tutor-dashboard", ["TUTOR"])).toBeNull();
  });

  it("sends a user on the wrong console to their own home", () => {
    expect(dashboardRedirectFor("/tutor-dashboard", ["STUDENT"])).toBe("/student-dashboard");
    expect(dashboardRedirectFor("/dashboard", ["STUDENT"])).toBe("/student-dashboard");
    expect(dashboardRedirectFor("/student-dashboard", ["PARENT"])).toBe("/dashboard");
    expect(dashboardRedirectFor("/dashboard", ["TUTOR"])).toBe("/tutor-dashboard");
    expect(dashboardRedirectFor("/tutor-dashboard", ["PARENT"])).toBe("/dashboard");
  });

  it("admins may view any console", () => {
    for (const home of ["/dashboard", "/student-dashboard", "/tutor-dashboard", "/admin"]) {
      expect(dashboardRedirectFor(home, ["SUPER_ADMIN"])).toBeNull();
      expect(dashboardRedirectFor(home, ["ACADEMIC_ADMIN"])).toBeNull();
    }
  });

  it("a non-admin never stays on /admin", () => {
    expect(dashboardRedirectFor("/admin", ["PARENT"])).toBe("/dashboard");
    expect(dashboardRedirectFor("/admin", ["INSTITUTION_ADMIN"])).toBe("/dashboard");
  });

  it("never loops: an account whose fallback home is this console stays", () => {
    expect(dashboardRedirectFor("/dashboard", [])).toBeNull();
    expect(dashboardRedirectFor("/dashboard", ["INSTITUTION_ADMIN"])).toBeNull();
  });

  it("multi-role users may use each of their consoles", () => {
    expect(dashboardRedirectFor("/dashboard", ["PARENT", "TUTOR"])).toBeNull();
    expect(dashboardRedirectFor("/tutor-dashboard", ["PARENT", "TUTOR"])).toBeNull();
  });
});

describe("nextActionForBooking - a replayed order is not a paid order", () => {
  const order = (status: Order["status"]) => ({ order: { status } as Order });

  it("continues to payment for a PENDING order, replayed or not", () => {
    expect(nextActionForBooking(order("PENDING"))).toBe("pay");
  });
  it("says paid only when the order is PAID", () => {
    expect(nextActionForBooking(order("PAID"))).toBe("paid");
  });
  it("treats FAILED / CANCELLED / REFUNDED as dead (needs a fresh booking)", () => {
    expect(nextActionForBooking(order("FAILED"))).toBe("dead");
    expect(nextActionForBooking(order("CANCELLED"))).toBe("dead");
    expect(nextActionForBooking(order("REFUNDED"))).toBe("dead");
  });
});

describe("receipt polling + error classification", () => {
  it("polls only while PENDING and inside the window", () => {
    const t0 = 1_000_000;
    expect(shouldPollReceipt("PENDING", t0, t0)).toBe(true);
    expect(shouldPollReceipt("PENDING", t0, t0 + RECEIPT_POLL_WINDOW_MS - 1)).toBe(true);
    expect(shouldPollReceipt("PENDING", t0, t0 + RECEIPT_POLL_WINDOW_MS)).toBe(false);
    expect(shouldPollReceipt("PAID", t0, t0)).toBe(false);
    expect(shouldPollReceipt("FAILED", t0, t0)).toBe(false);
    expect(shouldPollReceipt(undefined, t0, t0)).toBe(false);
  });

  it("only 403/404 mean 'not on your account'", () => {
    expect(receiptErrorKind(new ApiError("x", 403))).toBe("forbidden");
    expect(receiptErrorKind(new ApiError("x", 404))).toBe("forbidden");
    expect(receiptErrorKind(new ApiError("x", 401))).toBe("signed-out");
    expect(receiptErrorKind(new ApiError("x", 500))).toBe("unavailable");
    expect(receiptErrorKind(new ApiError("timeout", 0))).toBe("unavailable");
    expect(receiptErrorKind(new TypeError("Failed to fetch"))).toBe("unavailable");
  });
});

describe("sessionCookieSecure", () => {
  it("is secure on a direct https request", () => {
    expect(sessionCookieSecure("https://virtual.ykaycollege.com/auth/x", null, "development")).toBe(true);
  });
  it("is secure behind a TLS-terminating proxy (request.url is http)", () => {
    expect(sessionCookieSecure("http://app.internal:3000/auth/x", "https", "development")).toBe(true);
    expect(sessionCookieSecure("http://app.internal:3000/auth/x", "https, http", "production")).toBe(true);
  });
  it("is secure in production even with no forwarded header", () => {
    expect(sessionCookieSecure("http://virtual.ykaycollege.com/auth/x", null, "production")).toBe(true);
  });
  it("stays usable on plain-http localhost (dev and local prod builds)", () => {
    expect(sessionCookieSecure("http://localhost:3000/auth/x", null, "development")).toBe(false);
    expect(sessionCookieSecure("http://localhost:3000/auth/x", null, "production")).toBe(false);
    expect(sessionCookieSecure("http://127.0.0.1:3000/auth/x", "http", "production")).toBe(false);
  });
});

describe("date helpers", () => {
  it("localDateInputValue uses the local calendar day, zero-padded", () => {
    expect(localDateInputValue(new Date(2026, 0, 5, 0, 30))).toBe("2026-01-05");
    expect(localDateInputValue(new Date(2026, 11, 31, 23, 59))).toBe("2026-12-31");
  });

  it("formatInTimeZone renders the time in the lesson's zone", () => {
    const opts = { hour: "2-digit", minute: "2-digit", hour12: false } as const;
    // 15:00 UTC is 16:00 in Lagos and 10:00 in New York (EST, December).
    const lagos = formatInTimeZone("2026-12-10T15:00:00Z", "Africa/Lagos", opts, "en-GB");
    expect(lagos).toEqual({ text: "16:00", zoneLabel: "Africa/Lagos" });
    const ny = formatInTimeZone("2026-12-10T15:00:00Z", "America/New_York", opts, "en-GB");
    expect(ny).toEqual({ text: "10:00", zoneLabel: "America/New_York" });
  });

  it("formatInTimeZone survives an invalid or missing zone", () => {
    const opts = { hour: "2-digit", minute: "2-digit" } as const;
    const bad = formatInTimeZone("2026-12-10T15:00:00Z", "Not/AZone", opts);
    expect(bad.text).not.toBe("");
    expect(bad.zoneLabel).toBe("your local time");
    expect(formatInTimeZone("2026-12-10T15:00:00Z", undefined, opts).zoneLabel).toBe("your local time");
    expect(formatInTimeZone("garbage", "Africa/Lagos", opts)).toEqual({ text: "", zoneLabel: "" });
  });
});

describe("nextStepFor - resuming a tutor application from the server profile", () => {
  it("no profile -> start at apply", () => {
    expect(nextStepFor(null, 0).path).toBe("/become-tutor/apply");
  });
  it("draft with no subjects -> subjects", () => {
    expect(nextStepFor({ status: "DRAFT" }, 0).path).toBe("/become-tutor/subjects");
  });
  it("draft with subjects -> documents", () => {
    expect(nextStepFor({ status: "DRAFT" }, 2).path).toBe("/become-tutor/documents");
  });
  it("anything already submitted -> status", () => {
    for (const status of ["SUBMITTED", "UNDER_REVIEW", "APPROVED", "REJECTED"] as const) {
      expect(nextStepFor({ status }, 0).path).toBe("/become-tutor/status");
    }
  });
});

describe("middleware", () => {
  it("sends a signed-out visitor to /login with path + query as next", () => {
    const res = middleware(new NextRequest("http://localhost:3000/receipts/abc?reference=R-1&x=2"));
    const loc = new URL(res.headers.get("location") as string);
    expect(loc.pathname).toBe("/login");
    expect(loc.searchParams.get("next")).toBe("/receipts/abc?reference=R-1&x=2");
    // The /login URL itself stays clean - only `next`.
    expect([...loc.searchParams.keys()]).toEqual(["next"]);
  });

  it("lets a request with a session cookie through", () => {
    const req = new NextRequest("http://localhost:3000/receipts/abc", {
      headers: { cookie: "ykv_session=tok" },
    });
    expect(middleware(req).headers.get("location")).toBeNull();
  });

  it("protects /receipts and keeps public pages public", () => {
    expect(middlewareConfig.matcher).toContain("/receipts/:path*");
    expect(middleware(new NextRequest("http://localhost:3000/tutors")).headers.get("location")).toBeNull();
    expect(middleware(new NextRequest("http://localhost:3000/onboarding")).headers.get("location")).toBeNull();
  });
});

describe("isAuthPath", () => {
  it("matches the auth pages only", () => {
    expect(isAuthPath("/login")).toBe(true);
    expect(isAuthPath("/reset-password/abc")).toBe(true);
    expect(isAuthPath("/logins")).toBe(false);
    expect(isAuthPath("/dashboard")).toBe(false);
  });
});

describe("sitemap / robots / redirects", () => {
  it("every static marketing sitemap entry has a page file", () => {
    const root = path.resolve(__dirname, "..", "app");
    for (const { path: p } of MARKETING_PAGES) {
      const candidates = [
        path.join(root, "(marketing)", p, "page.tsx"),
        path.join(root, p, "page.tsx"),
      ];
      expect(candidates.some((c) => existsSync(c)), `no page for ${p}`).toBe(true);
    }
  });

  it("lists the year-less UTME pages and nothing year-stamped or noindex", () => {
    const paths = MARKETING_PAGES.map((p) => p.path);
    expect(paths).toContain("/utme");
    expect(paths).toContain("/utme/pricing");
    expect(paths).not.toContain("/utme/faq"); // noindex
    expect(paths.some((p) => /20\d\d/.test(p))).toBe(false);
    expect(new Set(paths).size).toBe(paths.length);
  });

  it("robots disallows the authenticated surfaces", () => {
    const rules = robots().rules;
    const disallow = (Array.isArray(rules) ? rules[0] : rules).disallow as string[];
    for (const p of ["/student-dashboard", "/lms", "/saved", "/chat", "/receipts", "/onboarding", "/auth", "/logout", "/search"]) {
      expect(disallow).toContain(p);
    }
  });

  it("old /utme-2026 URLs permanently redirect to /utme", async () => {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const nextConfig = require("../next.config.js");
    const redirects: { source: string; destination: string; permanent: boolean }[] =
      await nextConfig.redirects();
    expect(redirects).toContainEqual({ source: "/utme-2026", destination: "/utme", permanent: true });
    expect(redirects).toContainEqual({
      source: "/utme-2026/:path*",
      destination: "/utme/:path*",
      permanent: true,
    });
  });

  it("sends a Permissions-Policy header and keeps the CSP", async () => {
    // eslint-disable-next-line @typescript-eslint/no-require-imports
    const nextConfig = require("../next.config.js");
    const [{ headers }] = await nextConfig.headers();
    const keys = headers.map((h: { key: string }) => h.key);
    expect(keys).toContain("Permissions-Policy");
    expect(keys).toContain("Content-Security-Policy");
    const pp = headers.find((h: { key: string }) => h.key === "Permissions-Policy").value;
    expect(pp).toContain("camera=()");
    expect(pp).toContain("microphone=()");
  });
});
