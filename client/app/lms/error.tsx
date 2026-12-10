"use client";

// LMS error boundary - renders inside the app shell.
import { RouteError, type RouteErrorProps } from "@/components/RouteError";

export default function LmsError(props: RouteErrorProps) {
  return <RouteError {...props} scope="lms" homeHref="/lms" homeLabel="Back to my learning" />;
}
