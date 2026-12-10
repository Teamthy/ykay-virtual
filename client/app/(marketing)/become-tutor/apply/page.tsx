"use client";

import { useEffect } from "react";
import { useRouter } from "next/navigation";
import Link from "next/link";
import { useSession } from "@/hooks/useSession";
import { useTutorApplication } from "@/features/vetting/useTutorOnboarding";
import { ApplicationLoadError, OnboardingStepper, ProfileStep } from "@/features/vetting/components/steps";

// Tutor onboarding - step 1 of 5 (stateful multi-page flow).

export default function BecomeTutorApplyPage() {
  const router = useRouter();
  const { user, isLoading } = useSession();
  const app = useTutorApplication(user?.id);

  useEffect(() => {
    if (!isLoading && !user) {
      router.replace("/login?next=/become-tutor/apply");
    }
  }, [isLoading, user, router]);

  // Returning applicant (new device, cleared storage): a profile already
  // exists on the server, so creating one again would be rejected. Resume at
  // the step they had reached instead.
  const resumePath = !app.resolving && app.profileId ? app.next.path : null;
  useEffect(() => {
    if (resumePath) router.replace(resumePath);
  }, [resumePath, router]);

  if (isLoading || !user || app.resolving || resumePath) {
    return <main className="container-x py-20 text-center text-[#0F2A1A]/65">Loading…</main>;
  }
  if (app.isError) {
    return <ApplicationLoadError onRetry={() => void app.refetch()} />;
  }

  return (
    <main className="container-x py-12 max-w-2xl">
      <Link href="/become-tutor" className="text-sm text-[#0F2A1A] font-semibold hover:underline">← Back to Become a Tutor</Link>
      <div className="mt-6 text-center">
        <p className="font-display text-3xl tracking-[0.02em] text-[#0F2A1A]">You belong here!</p>
        <p className="mt-2 text-sm text-[#0F2A1A]/65">Create your tutor profile and start earning money teaching what you love.</p>
      </div>
      <div className="mt-6">
        <OnboardingStepper current={0} />
        <ProfileStep
          onCreated={(p) => {
            app.adopt(p);
            router.push("/become-tutor/subjects");
          }}
        />
      </div>
    </main>
  );
}
