"use client";

import { useEffect } from "react";
import { useRouter } from "next/navigation";
import Link from "next/link";
import { useMutation } from "@tanstack/react-query";
import { useSession } from "@/hooks/useSession";
import { useTutorApplication } from "@/features/vetting/useTutorOnboarding";
import { ApplicationLoadError, OnboardingStepper, SubmittedState } from "@/features/vetting/components/steps";
import { submitForReview } from "@/features/vetting/api";
import { homeForRoles } from "@/hooks/useDashboardRoute";
import { Skeleton } from "@/components/ui/skeleton";

// Tutor onboarding - step 5 of 5: live application status.

export default function BecomeTutorStatusPage() {
  const router = useRouter();
  const { user, isLoading } = useSession();
  // Server-backed: the profile id is the signed-in user's own, even on a new
  // device where nothing is stored locally.
  const app = useTutorApplication(user?.id);
  const profile = { data: app.profile, isLoading: app.resolving, refetch: app.refetch };
  const profileId = app.profileId;

  // Submit the completed application for review — the final step of the
  // tutor journey (was previously only reachable from the API).
  const submit = useMutation({
    mutationFn: (profileId: string) => submitForReview(profileId),
    onSuccess: async () => {
      await profile.refetch();
    },
  });

  useEffect(() => {
    if (isLoading) return;
    if (!user) router.replace("/login?next=/become-tutor/status");
  }, [isLoading, user, router]);

  if (isLoading || !user) {
    return <main className="container-x py-20 text-center text-[#0F2A1A]/65">Loading…</main>;
  }

  return (
    <main className="container-x py-12 max-w-2xl">
      <Link href="/become-tutor" className="text-sm text-[#0F2A1A] font-semibold hover:underline">← Back to Become a Tutor</Link>
      <div className="mt-4">
        <OnboardingStepper current={4} />
        {profile.isLoading ? (
          <Skeleton className="h-40 w-full" />
        ) : app.isError ? (
          <ApplicationLoadError onRetry={() => void app.refetch()} />
        ) : profile.data ? (
          <SubmittedState profile={profile.data} />
        ) : (
          <div className="border rounded-2xl p-8 text-center">
            <p className="text-[#0F2A1A]/65">No application yet - start with your profile.</p>
            <Link href="/become-tutor/apply" className="btn-gold mt-4 inline-block">Start application</Link>
          </div>
        )}
        {profile.data && profile.data.status === "DRAFT" && profileId && (
          <div className="mt-6 text-center">
            <button
              type="button"
              disabled={submit.isPending}
              onClick={() => {
                if (profileId) submit.mutate(profileId);
              }}
              className="rounded-full bg-[#D6FF57] px-8 py-3.5 text-sm font-bold text-[#0F2A1A] transition-all hover:-translate-y-0.5 hover:bg-[#D6FF57]/90 disabled:cursor-not-allowed disabled:opacity-60"
            >
              {submit.isPending ? "Submitting…" : "Submit application for review"}
            </button>
            {submit.isError && (
              <p className="mt-2 text-xs font-medium text-red-600">
                {submit.error instanceof Error && submit.error.message
                  ? submit.error.message
                  : "Could not submit — make sure every step is complete, then try again."}
              </p>
            )}
          </div>
        )}
        <p className="mt-6 text-center text-xs text-[#0F2A1A]/65">
          Application id: {profileId ? profileId.slice(0, 8) : "-"} · saved to your account so you can return anytime
        </p>
        <div className="mt-6 flex flex-col items-center gap-3 sm:flex-row sm:justify-center">
          <Link
            href={homeForRoles(user.roles ?? [])}
            className="inline-flex items-center justify-center gap-2 rounded-full bg-[#D6FF57] px-6 py-3 text-sm font-bold text-[#0F2A1A] transition-all hover:bg-[#C8F030] hover:-translate-y-0.5"
          >
            Go to my dashboard
          </Link>
          {(!profile.data || profile.data.status === "DRAFT") && (
            <Link
              href={app.next.path}
              className="inline-flex items-center justify-center gap-2 rounded-full border border-black/10 px-6 py-3 text-sm font-bold text-[#0F2A1A]/85 transition-all hover:border-[#D6FF57]"
            >
              Continue application
            </Link>
          )}
        </div>
      </div>
    </main>
  );
}
