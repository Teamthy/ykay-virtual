"use client";

import Link from "next/link";
import { useSession, useSignedOutRedirect } from "@/hooks/useSession";
import { homeForRoles } from "@/hooks/useDashboardRoute";
import { isAdmin } from "@/features/auth/api";
import { AppShell } from "@/components/layout/AppShell";

function AdminSignInRedirect() {
  useSignedOutRedirect(true);
  return (
    <main className="px-6 py-20 text-center text-[#0F2A1A]/65" role="status">
      Redirecting to sign in…
    </main>
  );
}

export default function AdminLayout({ children }: { children: React.ReactNode }) {
  const { user, isLoading, isError, isRefetching, refetch } = useSession();

  if (isLoading) {
    return <main className="px-6 py-20 text-center text-[#0F2A1A]/65">Loading admin console…</main>;
  }

  // The session lookup failed (5xx / network). That is not "not an admin" -
  // say so and offer a retry instead of an access-denied screen.
  if (isError && !user) {
    return (
      <main className="px-6 py-24 text-center">
        <h1 className="text-2xl font-extrabold text-[#0F2A1A]">We couldn&apos;t reach the server</h1>
        <p className="mt-2 text-sm text-[#0F2A1A]/65">
          Your session could not be checked. Check your connection and try again.
        </p>
        <button type="button" onClick={() => void refetch()} disabled={isRefetching} className="btn-primary mt-6 inline-block">
          {isRefetching ? "Retrying…" : "Retry"}
        </button>
      </main>
    );
  }

  // Session expired: AppShell is not mounted on this branch, so redirect here.
  if (!user) {
    return <AdminSignInRedirect />;
  }

  if (!isAdmin(user)) {
    return (
      <main className="px-6 py-24 text-center">
        <div className="text-5xl">🔒</div>
        <h1 className="mt-4 text-2xl font-extrabold text-[#0F2A1A]">Admin access required</h1>
        <p className="mt-2 text-sm text-[#0F2A1A]/65">You need an administrator account to view this console.</p>
        <Link href={homeForRoles(user.roles ?? [])} className="btn-primary mt-6 inline-block">
          Go to my dashboard
        </Link>
      </main>
    );
  }

  return (
    <AppShell variant="admin">
      <div className="mx-auto w-full max-w-[1120px] px-4 py-6 md:px-8 md:py-8">{children}</div>
    </AppShell>
  );
}
