"use client";

// Parent dashboard error boundary - renders inside the app shell.
import { RouteError, type RouteErrorProps } from "@/components/RouteError";

export default function DashboardError(props: RouteErrorProps) {
  return <RouteError {...props} scope="dashboard" homeHref="/dashboard" homeLabel="Back to dashboard" />;
}
