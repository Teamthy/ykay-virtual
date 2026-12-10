"use client";

// Student dashboard error boundary - renders inside the app shell.
import { RouteError, type RouteErrorProps } from "@/components/RouteError";

export default function StudentDashboardError(props: RouteErrorProps) {
  return <RouteError {...props} scope="student-dashboard" homeHref="/student-dashboard" homeLabel="Back to dashboard" />;
}
