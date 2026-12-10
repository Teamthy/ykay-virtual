"use client";

// Public pages: a failed catalogue fetch (tutor, programme, cohort) lands here instead of a cached 404.
import { RouteError, type RouteErrorProps } from "@/components/RouteError";

export default function MarketingError(props: RouteErrorProps) {
  return <RouteError {...props} scope="marketing" message="We could not load this page just now. Please try again in a moment." />;
}
