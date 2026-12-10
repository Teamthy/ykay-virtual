"use client";

// Tutor dashboard error boundary - renders inside the app shell.
import { RouteError, type RouteErrorProps } from "@/components/RouteError";

export default function TutorDashboardError(props: RouteErrorProps) {
  return <RouteError {...props} scope="tutor-dashboard" homeHref="/tutor-dashboard" homeLabel="Back to dashboard" />;
}
