"use client";

// First-time 3-page wizard (G6 polish): after login, new users walk
// Welcome → Profile setup → Goals, then land on their role dashboard.
// Idempotent: completing it POSTs /auth/me/onboarded; returning users
// with the flag set are redirected straight through.

import Link from "next/link";
import { localDateInputValue } from "@/lib/format";
import { useRouter, useSearchParams } from "next/navigation";
import { Suspense, useEffect, useState } from "react";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { toast } from "sonner";
import { useSession } from "@/hooks/useSession";
import { markOnboarded } from "@/features/auth/api";
import { createLearner, ensureOwnLearner } from "@/features/onboarding/api";
import { CurriculumLevelSelect } from "@/features/onboarding/CurriculumLevelSelect";
import { homeForRoles } from "@/hooks/useDashboardRoute";
import { safeNextPath, withNext } from "@/lib/safe-next";
import { Button } from "@/components/ui/button";

const GOALS = [
  { id: "exams", label: "Exam success (UTME · IGCSE · WAEC)", icon: "📝" },
  { id: "grades", label: "Better school grades", icon: "📈" },
  { id: "confidence", label: "Confidence & study habits", icon: "💪" },
  { id: "abroad", label: "Studying abroad", icon: "✈️" },
  { id: "digital", label: "Digital & tech skills", icon: "💻" },
];

function WizardInner() {
  const { user, isLoading } = useSession();
  const router = useRouter();
  const qc = useQueryClient();
  const sp = useSearchParams();
  const next = safeNextPath(sp.get("next"));
  const [step, setStep] = useState(0);
  const [sessionTries, setSessionTries] = useState(0);
  const [firstName, setFirstName] = useState("");
  const [level, setLevel] = useState("");
  const [goals, setGoals] = useState<string[]>([]);
  const [saving, setSaving] = useState(false);

  const isParent = !!user?.roles.includes("PARENT");
  const isStudent = !!user?.roles.includes("STUDENT");
  const isTutor = !!user?.roles.includes("TUTOR");

  // Returning users skip the wizard entirely. Google cookie can lag one
  // /auth/me read — retry before bouncing to login.
  useEffect(() => {
    if (isLoading) return;
    if (!user) {
      if (sessionTries < 5) {
        const t = setTimeout(() => {
          void qc.invalidateQueries({ queryKey: ["session"] });
          setSessionTries((n) => n + 1);
        }, 350);
        return () => clearTimeout(t);
      }
      router.replace(withNext("/login", next));
      return;
    }
    if (user.onboarded) router.replace(next ?? homeForRoles(user.roles));
  }, [user, isLoading, router, next, sessionTries, qc]);

  const [dob, setDob] = useState("");
  const isMinor = (() => {
    if (!dob) return false;
    const bd = new Date(dob);
    const now = new Date();
    let age = now.getFullYear() - bd.getFullYear();
    if (
      now.getMonth() < bd.getMonth() ||
      (now.getMonth() === bd.getMonth() && now.getDate() < bd.getDate())
    )
      age--;
    return age < 15;
  })();

  const complete = useMutation({
    mutationFn: markOnboarded,
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ["session"] });
      toast.success("You're all set - welcome to YK-Virtual!");
      router.replace(next ?? homeForRoles(user?.roles ?? []));
    },
    onError: () => toast.error("Could not save - please try again"),
  });

  const finish = async () => {
    try {
      if (isParent && firstName.trim()) {
        await createLearner({
          first_name: firstName.trim(),
          last_name: user?.last_name || "Learner",
          current_level: level || undefined,
          relationship: "PARENT",
        });
      }
      if (isStudent) {
        await ensureOwnLearner({
          first_name: (
            user?.first_name ||
            firstName ||
            user?.email.split("@")[0] ||
            "Learner"
          ).trim(),
          last_name: (user?.last_name || "YK-Virtual").trim(),
          current_level: level || undefined,
          date_of_birth: dob || undefined,
        });
      }
    } catch {
      // learner creation is best-effort; the wizard must never trap the user
    }
    setSaving(true);
    complete.mutate();
  };

  if (isLoading || !user) {
    return <div className="min-h-screen bg-white" />;
  }

  const roleLabel = isTutor ? "tutor" : isStudent ? "learner" : "parent";

  return (
    <main className="min-h-screen bg-white flex items-center justify-center p-6">
      <div className="w-full max-w-lg rounded-3xl border border-black/10 bg-white p-8 shadow-card">
        {/* Stepper */}
        <ol
          className="flex items-center gap-2 mb-8"
          aria-label="Wizard progress"
        >
          {[
            "Welcome",
            isParent
              ? "Your learner"
              : isStudent
                ? "Your level"
                : "Your subjects",
            "Goals",
          ].map((label, i) => (
            <li key={label} className="flex-1">
              <div
                className={`h-1.5 rounded-full ${i <= step ? "bg-[#D6FF57]" : "bg-[#F9F6ED]"}`}
              />
              <p
                className={`mt-2 text-[11px] font-bold uppercase tracking-wide ${i <= step ? "text-[#0F2A1A]" : "text-[#0F2A1A]/65"}`}
              >
                {i + 1}. {label}
              </p>
            </li>
          ))}
        </ol>

        {step === 0 && (
          <section>
            <p className="tag-handwritten mb-2">Welcome</p>
            <h1 className="font-display text-3xl text-[#0F2A1A]">
              Let&apos;s set you up,{" "}
              {user.first_name || user.email.split("@")[0]}
            </h1>
            <p className="mt-3 text-sm text-[#0F2A1A]/70 leading-relaxed">
              You&apos;re signed in as a <strong>{roleLabel}</strong>. In two
              quick steps we&apos;ll personalise your dashboard, recommendations
              and notifications.
            </p>
            <div className="mt-6 flex flex-wrap items-center justify-between gap-3">
              <Link
                href="/onboarding?step=3"
                className="text-sm font-semibold text-[#0F2A1A] hover:underline"
              >
                Choose a different role
              </Link>
              <Button onClick={() => setStep(1)}>Continue</Button>
            </div>
          </section>
        )}

        {step === 1 && isParent && (
          <section>
            <h2 className="font-display text-2xl text-[#0F2A1A]">
              Add your first learner
            </h2>
            <p className="mt-2 text-sm text-[#0F2A1A]/70">
              We use their level to recommend cohorts, programmes and tutors.
            </p>
            <label className="mt-6 block text-xs font-bold uppercase tracking-wide text-[#0F2A1A]/65">
              First name
            </label>
            <input
              value={firstName}
              onChange={(e) => setFirstName(e.target.value)}
              placeholder="e.g. Kemi"
              className="mt-2 w-full rounded-xl border border-black/10 px-4 py-3 text-sm focus:border-[#D6FF57] focus:outline-none focus:ring-2 focus:ring-[#D6FF57]/30"
            />
            <div className="mt-4">
              <CurriculumLevelSelect value={level} onChange={setLevel} />
            </div>
            <div className="mt-8 flex justify-between">
              <Button variant="ghost" onClick={() => setStep(0)}>
                Back
              </Button>
              <Button onClick={() => setStep(2)} disabled={!firstName.trim()}>
                Continue
              </Button>
            </div>
          </section>
        )}

        {step === 1 && isStudent && (
          <section>
            <h2 className="font-display text-2xl text-[#0F2A1A]">
              What level are you at?
            </h2>
            <p className="mt-2 text-sm text-[#0F2A1A]/70">
              Recommendations and quizzes tune to your level.
            </p>
            <div className="mt-6">
              <CurriculumLevelSelect value={level} onChange={setLevel} />
            </div>
            <label className="mt-4 block text-xs font-bold uppercase tracking-wide text-[#0F2A1A]/65">
              Date of birth
            </label>
            <input
              type="date"
              value={dob}
              max={localDateInputValue()}
              onChange={(e) => setDob(e.target.value)}
              className="mt-2 w-full rounded-xl border border-black/10 px-4 py-3 text-sm focus:border-[#D6FF57] focus:outline-none focus:ring-2 focus:ring-[#D6FF57]/30"
            />
            {dob && isMinor && (
              <p className="mt-2 rounded-xl bg-[#F9F6ED] px-4 py-3 text-xs font-semibold text-[#0F2A1A]">
                🛡️ You&apos;re under 15, so this will be a{" "}
                <strong>parent-guided account</strong> — a parent or guardian
                manages bookings and payments for you. Everything you see here
                still works.
              </p>
            )}
            <div className="mt-8 flex justify-between">
              <Button variant="ghost" onClick={() => setStep(0)}>
                Back
              </Button>
              <Button onClick={() => setStep(2)}>Continue</Button>
            </div>
          </section>
        )}

        {step === 1 && isTutor && (
          <section>
            <h2 className="font-display text-2xl text-[#0F2A1A]">
              What do you teach?
            </h2>
            <p className="mt-2 text-sm text-[#0F2A1A]/70">
              You&apos;ll pick subjects during vetting - for now, tell us your
              strongest area so we can order your onboarding.
            </p>
            <div className="mt-6 flex flex-wrap gap-2">
              {[
                "Mathematics",
                "English",
                "Sciences",
                "Computer Science",
                "Exam Prep",
              ].map((s) => (
                <button
                  key={s}
                  onClick={() => setLevel(s)}
                  className={`rounded-full px-4 py-2 text-xs font-bold transition-colors ${
                    level === s
                      ? "bg-[#D6FF57] text-[#0F2A1A]"
                      : "border border-black/10 text-[#0F2A1A]/70 hover:bg-[#F9F6ED]"
                  }`}
                >
                  {s}
                </button>
              ))}
            </div>
            <div className="mt-8 flex justify-between">
              <Button variant="ghost" onClick={() => setStep(0)}>
                Back
              </Button>
              <Button onClick={() => setStep(2)}>Continue</Button>
            </div>
          </section>
        )}

        {step === 1 && !isParent && !isStudent && !isTutor && (
          <section>
            <h2 className="font-display text-2xl text-[#0F2A1A]">Almost there</h2>
            <p className="mt-2 text-sm text-[#0F2A1A]/70">
              Your admin console is ready - pick your goals to finish setup.
            </p>
            <div className="mt-8 flex justify-between">
              <Button variant="ghost" onClick={() => setStep(0)}>
                Back
              </Button>
              <Button onClick={() => setStep(2)}>Continue</Button>
            </div>
          </section>
        )}

        {step === 2 && (
          <section>
            <h2 className="font-display text-2xl text-[#0F2A1A]">
              What are your goals?
            </h2>
            <p className="mt-2 text-sm text-[#0F2A1A]/70">
              Pick as many as you like - they shape your “For you” feed.
            </p>
            <div className="mt-6 space-y-2">
              {GOALS.map((g) => {
                const active = goals.includes(g.id);
                return (
                  <button
                    key={g.id}
                    onClick={() =>
                      setGoals((prev) =>
                        active
                          ? prev.filter((x) => x !== g.id)
                          : [...prev, g.id],
                      )
                    }
                    className={`flex w-full items-center gap-3 rounded-2xl border px-4 py-3 text-left text-sm font-semibold transition-colors ${
                      active
                        ? "border-[#D6FF57] bg-[#D6FF57]/10 text-[#0F2A1A]"
                        : "border-black/10 text-[#0F2A1A]/70 hover:bg-[#F9F6ED]"
                    }`}
                  >
                    <span aria-hidden>{g.icon}</span> {g.label}
                  </button>
                );
              })}
            </div>
            <div className="mt-8 flex justify-between">
              <Button variant="ghost" onClick={() => setStep(1)}>
                Back
              </Button>
              <Button onClick={() => void finish()} disabled={saving}>
                {saving ? "Saving…" : "Finish - take me to my dashboard"}
              </Button>
            </div>
          </section>
        )}
      </div>
    </main>
  );
}

export default function WizardPage() {
  return (
    <Suspense fallback={<div className="min-h-screen bg-white" />}>
      <WizardInner />
    </Suspense>
  );
}
