"use client";

import { useCallback } from "react";
import { useRouter } from "next/navigation";
import { useSession } from "@/hooks/useSession";
import { homeForRoles } from "@/hooks/useDashboardRoute";
import { LogoutDialog } from "@/components/layout/LogoutDialog";

// /logout asks for confirmation before ending the session. It used to log
// out on page load, so ANY link or redirect to /logout (an <img src>, a
// crafted link in a message, a prefetch) signed the visitor out without
// their say-so. Ending the session now needs an explicit click in the same
// LogoutDialog the app shell uses (which performs the POST /auth/logout).
export default function LogoutPage() {
  const router = useRouter();
  const { user } = useSession();
  const home = user ? homeForRoles(user.roles ?? []) : "/";
  const stay = useCallback(() => router.replace(home), [router, home]);
  return (
    <main className="min-h-[60vh] px-6 py-16 text-center text-sm text-[#0F2A1A]/65">
      <p>Confirm to log out of YK-Virtual.</p>
      <LogoutDialog open onClose={stay} />
    </main>
  );
}
