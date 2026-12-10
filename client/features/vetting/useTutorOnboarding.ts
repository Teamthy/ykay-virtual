"use client";

import { useEffect, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getMyProfile, listMySubjects } from "./api";
import type { TutorProfile } from "./types";

// Stateful multi-page tutor onboarding - profile id travels via localStorage
// so each step page (/become-tutor/{apply,subjects,documents,assessment,status})
// knows where the applicant is in the flow.
//
// IMPORTANT: state is initialised SYNCHRONOUSLY (lazy useState) from
// localStorage. A previous version hydrated in a useEffect, which raced the
// step pages' redirect guards: on first render profileId was still null, so
// /become-tutor/subjects instantly bounced returning applicants back to
// /apply - they could never reach step 2. (Caught by the become-a-tutor e2e.)

const KEY = "ykay-tutor-onboarding";

export type TutorOnboardingState = {
  profileId: string | null;
  step: "apply" | "subjects" | "documents" | "assessment" | "status";
};

function readStored(): TutorOnboardingState {
  try {
    if (typeof window !== "undefined") {
      const raw = localStorage.getItem(KEY);
      if (raw) {
        const parsed = JSON.parse(raw) as Partial<TutorOnboardingState>;
        return { profileId: parsed.profileId ?? null, step: parsed.step ?? "apply" };
      }
    }
  } catch {
    // corrupted storage → fresh start
  }
  return { profileId: null, step: "apply" };
}

export function useTutorOnboarding() {
  const [state, setState] = useState<TutorOnboardingState>(readStored);

  const save = (next: Partial<TutorOnboardingState>) => {
    setState((prev) => {
      const merged = { ...prev, ...next };
      try {
        localStorage.setItem(KEY, JSON.stringify(merged));
      } catch {
        // storage unavailable → in-memory only
      }
      return merged;
    });
  };

  const reset = () => {
    setState({ profileId: null, step: "apply" });
    try {
      localStorage.removeItem(KEY);
    } catch {
      // ignore
    }
  };

  return { state, save, reset };
}

/**
 * Drops the stored application pointer. Called on logout so the next person
 * on a shared browser never inherits the previous applicant's profile id.
 */
export function clearTutorOnboarding() {
  try {
    if (typeof window !== "undefined") localStorage.removeItem(KEY);
  } catch {
    // ignore
  }
}

/**
 * Where an applicant with this server-side profile should continue.
 * Anything past DRAFT has been submitted, so the only place left is the
 * status page; a draft resumes at subjects until at least one is chosen.
 */
export function nextStepFor(
  profile: Pick<TutorProfile, "status"> | null,
  subjectCount: number,
): { step: TutorOnboardingState["step"]; path: string } {
  if (!profile) return { step: "apply", path: "/become-tutor/apply" };
  if (profile.status !== "DRAFT") return { step: "status", path: "/become-tutor/status" };
  if (subjectCount <= 0) return { step: "subjects", path: "/become-tutor/subjects" };
  return { step: "documents", path: "/become-tutor/documents" };
}

/**
 * Server-backed view of the applicant's tutor profile.
 *
 * localStorage is only a cache of the profile id: on a new device (or after
 * storage was cleared) the id is missing, and on a shared browser it may be
 * someone else's. The server is the source of truth, so whenever a user is
 * signed in we fetch their profile and reconcile the stored id with it.
 *
 *   resolving  - still asking the server; do not redirect yet
 *   profileId  - the signed-in user's profile id (null = no application)
 *   next       - the step a returning applicant should continue from
 */
export function useTutorApplication(userId: string | null | undefined) {
  const { state, save, reset } = useTutorOnboarding();
  const qc = useQueryClient();

  /** Record a profile that was just created so every step sees it at once. */
  const adopt = (created: TutorProfile) => {
    qc.setQueryData(["vetting", "me", userId], created);
    save({ profileId: created.id, step: "subjects" });
  };

  const profile = useQuery({
    queryKey: ["vetting", "me", userId],
    queryFn: () => getMyProfile(),
    enabled: !!userId,
    staleTime: 30_000,
    retry: 1,
  });
  const serverId = profile.data?.id ?? null;
  const isDraft = profile.data?.status === "DRAFT";

  const subjects = useQuery({
    // Own key: AssessmentStep reads ["vetting","subjects",id] and must not be
    // served this (possibly pre-selection, empty) snapshot.
    queryKey: ["vetting", "resume-subjects", serverId],
    queryFn: () => listMySubjects(serverId as string),
    enabled: !!serverId && isDraft,
    staleTime: 30_000,
    retry: 1,
  });

  const resolved = !!userId && profile.isSuccess;
  useEffect(() => {
    if (!resolved) return;
    if (serverId && state.profileId !== serverId) {
      save({ profileId: serverId });
    } else if (!serverId && state.profileId) {
      // Stored id is not this user's (shared browser / deleted profile).
      reset();
    }
    // save/reset are recreated every render; the ids are the real inputs.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [resolved, serverId, state.profileId]);

  const subjectsPending = !!serverId && isDraft && subjects.isLoading;
  return {
    state,
    save,
    reset,
    adopt,
    profile: profile.data ?? null,
    /** The signed-in user's own profile id - never a stale local one. */
    profileId: resolved ? serverId : null,
    resolving: !!userId && (profile.isLoading || subjectsPending),
    isError: profile.isError,
    refetch: profile.refetch,
    next: nextStepFor(profile.data ?? null, subjects.data?.length ?? 0),
  };
}

export const ONBOARDING_STEPS = ["Profile", "Subjects", "Documents", "Quiz", "In review"] as const;
