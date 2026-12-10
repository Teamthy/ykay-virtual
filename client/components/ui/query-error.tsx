"use client";

import * as React from "react";
import { cn } from "@/lib/utils";

// Error state for a panel whose query FAILED. A failed load must never be
// shown as an empty list ("No bookings") - the data may well exist.

export type QueryErrorProps = {
  /** What failed to load, e.g. "your bookings". */
  what: string;
  onRetry: () => void;
  retrying?: boolean;
  className?: string;
};

export function QueryError({ what, onRetry, retrying, className }: QueryErrorProps) {
  return (
    <div
      role="alert"
      className={cn(
        "flex flex-col items-center justify-center rounded-2xl border border-dashed border-red-200 bg-red-50 px-6 py-8 text-center",
        className,
      )}
    >
      <p className="text-sm font-semibold text-red-700">We couldn&apos;t load {what}</p>
      <p className="mt-1 max-w-sm text-sm text-red-700">
        This is usually a brief connection problem. Nothing has been lost.
      </p>
      <button
        type="button"
        onClick={onRetry}
        disabled={retrying}
        className="mt-4 rounded-full bg-[#0F2A1A] px-5 py-2 text-sm font-bold text-white disabled:opacity-50"
      >
        {retrying ? "Retrying…" : "Retry"}
      </button>
    </div>
  );
}
