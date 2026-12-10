// Shared helpers for Next.js auth routes that mint `ykv_session` on the APP
// host (Google callback + College SSO handoff).

/**
 * Whether the session cookie must carry `Secure`.
 *
 * `request.url` alone is NOT a reliable signal: behind a TLS-terminating
 * proxy (Vercel, Render, nginx) the app sees plain http even though the
 * visitor is on https, which used to mint the session cookie WITHOUT Secure
 * in production. So: Secure when the visitor's connection is https (direct or
 * per x-forwarded-proto), and always in production - except on a loopback
 * host, where a production build is being run locally over http and a Secure
 * cookie would be dropped by some browsers.
 */
export function sessionCookieSecure(
  requestUrl: string,
  forwardedProto?: string | null,
  nodeEnv: string | undefined = process.env.NODE_ENV,
): boolean {
  let protocol = "";
  let hostname = "";
  try {
    const u = new URL(requestUrl);
    protocol = u.protocol;
    hostname = u.hostname;
  } catch {
    // unparsable URL - fall through to the header / environment
  }
  if (protocol === "https:") return true;
  // First hop is the visitor-facing one ("https, http").
  const proto = (forwardedProto ?? "").split(",")[0].trim().toLowerCase();
  if (proto === "https") return true;
  const loopback =
    hostname === "localhost" || hostname === "127.0.0.1" || hostname === "[::1]" || hostname === "::1";
  return nodeEnv === "production" && !loopback;
}

export function applySessionCookie(
  response: { cookies: { set: (name: string, value: string, opts: Record<string, unknown>) => void } },
  token: string,
  requestUrl: string,
  forwardedProto?: string | null,
) {
  const secure = sessionCookieSecure(requestUrl, forwardedProto);
  response.cookies.set("ykv_session", token, {
    httpOnly: true,
    sameSite: "lax",
    secure,
    path: "/",
    maxAge: 30 * 24 * 60 * 60,
  });
}

export function destForUser(user?: {
  onboarded?: boolean;
  roles?: string[];
} | null): string {
  if (!user?.onboarded) return "/onboarding/wizard";
  const roles = user.roles ?? [];
  if (roles.includes("SUPER_ADMIN") || roles.includes("ACADEMIC_ADMIN"))
    return "/admin";
  if (roles.includes("TUTOR")) return "/tutor-dashboard";
  if (roles.includes("STUDENT")) return "/student-dashboard";
  return "/dashboard";
}

export function completePath(
  origin: string,
  dest: string,
): string {
  const next = dest.startsWith("/") && !dest.startsWith("//") ? dest : "/dashboard";
  return new URL(`/auth/complete?next=${encodeURIComponent(next)}`, origin).toString();
}

/** Same upstream the /api/v1 proxy uses — Google exchange must hit THIS API. */
export function apiV1Base(): string {
  const proxy = process.env.API_PROXY_TARGET?.replace(/\/$/, "");
  if (proxy) return `${proxy}/api/v1`;
  return (process.env.NEXT_PUBLIC_API_URL || "http://localhost:8080/api/v1").replace(
    /\/$/,
    "",
  );
}
