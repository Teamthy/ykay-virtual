"use client";

// Root segment error boundary - renders inside the root layout (nav + footer stay).
import { RouteError, type RouteErrorProps } from "@/components/RouteError";

export default function RootError(props: RouteErrorProps) {
  return <RouteError {...props} scope="root" />;
}
