"use client";

import { useEffect, useState } from "react";
import { useRouter } from "next/navigation";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { loginWithReturn } from "@/lib/safe-next";
import { getCurrentUser, getSessionContext, logout, type CurrentUser } from "@/features/auth/api";
import { clearOnboardingDraft } from "@/lib/onboarding";
import { clearTutorOnboarding } from "@/features/vetting/useTutorOnboarding";

// Session hook - resolves the httpOnly-cookie session via /auth/me.
// Used by the header nav and any authenticated surface.

export function useSession() {
  const query = useQuery({
    queryKey: ["session"],
    queryFn: getCurrentUser,
    staleTime: 60_000,
    retry: false,
  });
  const context = useQuery({
    queryKey: ["session", "context"],
    queryFn: getSessionContext,
    enabled: !!query.data,
    staleTime: 60_000,
    retry: false,
  });
  return {
    user: query.data ?? null,
    context: context.data ?? null,
    isLoading: query.isLoading || context.isLoading,
    isAuthenticated: !!query.data,
    // The session lookup itself failed (5xx / network) - NOT "signed out".
    // getCurrentUser returns null for a 401 and throws for everything else.
    isError: query.isError,
    error: query.error,
    isRefetching: query.isFetching,
    refetch: query.refetch,
  };
}

// Right after an SSO callback /auth/me can lag the cookie by a beat, so one
// empty read is not proof of "signed out": re-check a few times first.
const SIGNED_OUT_RECHECKS = 4;
const SIGNED_OUT_RECHECK_MS = 350;

/**
 * For authenticated surfaces: once the session has loaded with NO user
 * (expired cookie - middleware only checks that the cookie exists), re-check
 * briefly and then send the visitor to /login with a return target.
 * Pass `signedOut = !isLoading && !isError && !user`.
 */
export function useSignedOutRedirect(signedOut: boolean) {
  const router = useRouter();
  const qc = useQueryClient();
  const [tries, setTries] = useState(0);

  useEffect(() => {
    if (!signedOut) {
      if (tries !== 0) setTries(0);
      return;
    }
    if (isLoggingOut()) return;
    if (tries < SIGNED_OUT_RECHECKS) {
      const t = setTimeout(() => {
        void qc.invalidateQueries({ queryKey: ["session"], exact: true });
        setTries((n) => n + 1);
      }, SIGNED_OUT_RECHECK_MS);
      return () => clearTimeout(t);
    }
    router.replace(loginWithReturn());
  }, [signedOut, tries, qc, router]);
}

// True from the moment the user confirms logout until the hard navigation
// home. Guards that redirect "no user" to /login (AppShell) check this so a
// deliberate logout is not turned into a /login?next=... bounce.
let loggingOut = false;
export function isLoggingOut() {
  return loggingOut;
}

export function useLogout() {
  const qc = useQueryClient();
  return async () => {
    // A-27: clear the in-progress onboarding draft so the next user on this
    // browser starts signup fresh (never inherits the previous user's state).
    clearOnboardingDraft();
    // Same for the tutor-application draft pointer (profile id + step).
    clearTutorOnboarding();
    loggingOut = true;
    try {
      await logout();
    } catch (e) {
      loggingOut = false;
      throw e;
    }
    await qc.invalidateQueries({ queryKey: ["session"] });
    await qc.clear();
    window.location.href = "/";
  };
}

export type { CurrentUser };
