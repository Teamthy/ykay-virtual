"use client";

// Shared body for the route-segment error boundaries (app/**/error.tsx).
// An unhandled render/data error shows a clear message with a retry and a
// way out, inside the segment's layout (nav, sidebar and footer stay up)
// instead of falling through to the bare global-error page.

import { useEffect } from "react";
import Link from "next/link";

export type RouteErrorProps = {
  error: Error & { digest?: string };
  reset: () => void;
};

export function RouteError({
  error,
  reset,
  scope,
  title = "Something went wrong",
  message = "This page could not be loaded. It is usually a brief connection or server problem - please try again.",
  homeHref = "/",
  homeLabel = "Back to home",
}: RouteErrorProps & {
  /** Short tag for the console log, e.g. "marketing". */
  scope: string;
  title?: string;
  message?: string;
  homeHref?: string;
  homeLabel?: string;
}) {
  useEffect(() => {
    console.error(`${scope} page error:`, error);
  }, [scope, error]);

  return (
    <main className="mx-auto max-w-2xl px-6 py-20">
      <div className="rounded-3xl border border-black/10 bg-white p-8 text-center shadow-card" role="alert">
        <h1 className="font-display text-2xl text-[#0F2A1A]">{title}</h1>
        <p className="mt-2 text-sm text-[#0F2A1A]/70">{message}</p>
        <div className="mt-6 flex flex-wrap justify-center gap-3">
          <button
            type="button"
            onClick={reset}
            className="rounded-full bg-[#D6FF57] px-6 py-2.5 text-sm font-bold text-[#0F2A1A] hover:bg-[#C8F030]"
          >
            Try again
          </button>
          <Link
            href={homeHref}
            className="rounded-full border border-black/10 px-6 py-2.5 text-sm font-semibold text-[#0F2A1A]/75"
          >
            {homeLabel}
          </Link>
        </div>
        {error.digest ? (
          <p className="mt-6 text-xs text-[#0F2A1A]/65">Reference: {error.digest}</p>
        ) : null}
      </div>
    </main>
  );
}
