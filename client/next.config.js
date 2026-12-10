/** @type {import('next').NextConfig} */
const path = require("path");

// Vercel builds the client with Root Directory = client. On Vercel we want
// a STANDARD build: no standalone output (Vercel serves .next itself and
// standalone + outputFileTracingRoot across the monorepo boundary is the
// classic source of "Application error" on Vercel), and default worker
// parallelism (Vercel build machines have real memory). The constrained-
// host workarounds below stay ON for local dev, the sandbox and CI.
const isVercel = !!process.env.VERCEL;

const nextConfig = {
  reactStrictMode: true,
  // Arena's preview iframe serves the dev server on a proxied host.
  allowedDevOrigins: ["*.e2b.app", "*.e2b.dev"],
  // Self-contained server build for the Docker image (Phase 40) — skipped
  // on Vercel, which does not need it.
  ...(isVercel
    ? {}
    : {
        output: "standalone",
        // Monorepo root (Go + client) — silences multi-lockfile inference (Next 15).
        outputFileTracingRoot: path.join(__dirname, ".."),
      }),
  // Dev-mode webpack pack-file cache allocates very large gzip buffers while
  // serializing on constrained machines (Windows dev + Docker running →
  // "Array buffer allocation failed" / heap OOM crashes in `next dev`).
  // Disable the persistent cache in dev; production builds keep it.
  // Parallelism is bounded for production builds too: constrained hosts
  // (2GB sandboxes/CI, small VMs) SIGBUS/OOM when jest-worker + static-gen
  // workers multiply peak memory.
  webpack: (config, { dev }) => {
    if (dev) {
      config.cache = false;
    }
    if (!isVercel) {
      config.parallelism = 1;
    }
    return config;
  },
  ...(isVercel
    ? {}
    : {
        experimental: {
          workerThreads: false,
          cpus: 1,
        },
      }),
  // Constrained hosts (2GB sandboxes, small VMs) OOM during next build's
  // duplicate type-check pass. CI's frontend job runs `npx tsc --noEmit`
  // BEFORE the build as the authoritative gate, so the in-build duplicate
  // check and lint pass are skipped here deliberately.
  // Vercel production builds type-check. Constrained CI/sandbox hosts skip
  // the in-build pass because CI already ran `tsc --noEmit`.
  typescript: { ignoreBuildErrors: !isVercel },
  eslint: { ignoreDuringBuilds: !isVercel },
  images: {
    remotePatterns: [
      { protocol: "https", hostname: "images.unsplash.com" },
      { protocol: "https", hostname: "*.amazonaws.com" },
      { protocol: "https", hostname: "*.cloudfront.net" },
    ]
  },
  async redirects() {
    return [
      // Healthcare offering retired (Batch 2) — old links land on the
      // closest live offering instead of a 404.
      { source: "/healthcare", destination: "/digital-skills", permanent: true },
      // The UTME pages no longer carry a year in the URL (the cycle year is
      // derived from the date - lib/exam-year.ts). Old links and search
      // results keep working.
      { source: "/utme-2026", destination: "/utme", permanent: true },
      { source: "/utme-2026/:path*", destination: "/utme/:path*", permanent: true },
    ];
  },
  async rewrites() {
    // Browser-side /api/v1 calls are proxied by app/api/v1/[...path]/route.ts
    // so the ykv_session cookie is forwarded (and Set-Cookie lands on this
    // host). Default `afterFiles` rewrites run BEFORE catch-all App Router
    // routes and would send /api/v1 straight to Render without that BFF —
    // that was the Google bounce (401 /auth/me with a cookie still present).
    // `fallback` only fires if the filesystem route is missing.
    const target = process.env.API_PROXY_TARGET || "http://localhost:8080";
    return {
      afterFiles: [
        // Dev/local object storage: the API's presigned upload/download URLs
        // must stay SAME-ORIGIN with the app or the CSP (connect-src 'self')
        // blocks them. Production S3/R2 presigns over https and is unaffected.
        { source: "/objects/:path*", destination: `${target}/objects/:path*` },
      ],
      fallback: [
        { source: "/api/v1/:path*", destination: `${target}/api/v1/:path*` },
      ],
    };
  },
  // ── Security headers applied to every response ──────────────
  // CSP is deliberately tolerant on media/frames: the LMS streams lesson
  // videos from teacher-chosen hosts and embeds meeting rooms (Zoom, Meet,
  // YouTube, Whereby...), so a tight allow-list would break live classes.
  // Everything else stays strict. Plausible analytics origins are only
  // allowed when NEXT_PUBLIC_PLAUSIBLE_DOMAIN is configured.
  async headers() {
    const plausible = process.env.NEXT_PUBLIC_PLAUSIBLE_DOMAIN
      ? " https://plausible.io"
      : "";
    return [
      {
        source: "/(.*)",
        headers: [
          { key: "X-Content-Type-Options", value: "nosniff" },
          // Arena's local development preview is embedded in an iframe.
          // Keep the production anti-framing header intact.
          ...(process.env.NODE_ENV === "production"
            ? [{ key: "X-Frame-Options", value: "DENY" }]
            : []),
          { key: "Referrer-Policy", value: "strict-origin-when-cross-origin" },
          // The app never asks for these device capabilities itself (live
          // classes open the meeting provider in its own tab, and the lesson
          // iframes are not delegated camera/microphone), so deny them for
          // this origin and every frame. If an embedded meeting room is ever
          // meant to use camera/mic in-page, allow it here AND on the iframe.
          {
            key: "Permissions-Policy",
            value: "camera=(), microphone=(), geolocation=(), usb=(), browsing-topics=()",
          },
          {
            key: "Strict-Transport-Security",
            value: "max-age=63072000; includeSubDomains",
          },
          {
            key: "Content-Security-Policy",
            value: [
              "default-src 'self'",
              // Next.js needs inline scripts for hydration; plausible.io is
              // added only when analytics is configured.
              `script-src 'self' 'unsafe-inline'${plausible}`,
              "style-src 'self' 'unsafe-inline'",
              "img-src 'self' data: blob: https:",
              "font-src 'self' data:",
              // The API is same-origin (rewritten to the Go server), plus
              // websocket chat and plausible events when configured.
              `connect-src 'self' https: wss:${plausible}`,
              // Lesson videos come from teacher-chosen hosts.
              "media-src 'self' https: blob:",
              // Live classes embed meeting rooms on these hosts.
              "frame-src 'self' https://*.zoom.us https://*.google.com https://*.youtube.com https://*.youtube-nocookie.com https://*.whereby.com https://*.meet.jit.si https://teams.microsoft.com",
              ...(process.env.NODE_ENV === "production"
                ? ["frame-ancestors 'none'"]
                : []),
              "object-src 'none'",
              "base-uri 'self'",
            ].join("; "),
          },
        ],
      },
    ];
  },
};

module.exports = nextConfig;
