"use client";

// Account error boundary - renders inside the app shell.
import { RouteError, type RouteErrorProps } from "@/components/RouteError";

export default function AccountError(props: RouteErrorProps) {
  return <RouteError {...props} scope="account" homeHref="/account" homeLabel="Back to account" />;
}
