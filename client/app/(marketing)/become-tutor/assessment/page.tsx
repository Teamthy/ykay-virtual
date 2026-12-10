"use client";

import { useEffect } from "react";
import { useRouter } from "next/navigation";
import Link from "next/link";
import { useSession } from "@/hooks/useSession";
import { useTutorApplication } from "@/features/vetting/useTutorOnboarding";
import { ApplicationLoadError, OnboardingStepper, AssessmentStep } from "@/features/vetting/components/steps";

// Tutor onboarding - step 4 of 5.

export default function BecomeTutorAssessmentPage() {
  const router = useRouter();
  const { user, isLoading } = useSession();
  const app = useTutorApplication(user?.id);
  const { save, profileId } = app;

  useEffect(() => {
    if (isLoading) return;
    if (!user) router.replace("/login?next=/become-tutor/assessment");
    // The profile id comes from the server (localStorage is only a cache), so
    // wait for that lookup before deciding there is no application.
    else if (!app.resolving && !app.isError && !profileId) router.replace("/become-tutor/apply");
  }, [isLoading, user, app.resolving, app.isError, profileId, router]);

  if (app.isError && !app.resolving) {
    return <ApplicationLoadError onRetry={() => void app.refetch()} />;
  }
  if (isLoading || !user || app.resolving || !profileId) {
    return <main className="container-x py-20 text-center text-[#0F2A1A]/65">Loading…</main>;
  }

  return (
    <main className="container-x py-12 max-w-2xl">
      <Link href="/become-tutor/documents" className="text-sm text-[#0F2A1A] font-semibold hover:underline">← Back</Link>
      <div className="mt-4">
        <OnboardingStepper current={3} />
        <AssessmentStep
          profileId={profileId}
          onDone={() => {
            save({ step: "status" });
            router.push("/become-tutor/status");
          }}
        />
      </div>
    </main>
  );
}
