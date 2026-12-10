import { jsonLd as ldJson } from "@/lib/json-ld";
import type { Metadata } from "next";
import { notFound } from "next/navigation";
import { buildMetadata, courseJsonLd } from "@/lib/seo";
import { getCohortSSR } from "@/features/cohorts/api/get";
import { nullIfMissing } from "@/lib/api-error";
import { getCohortLessonsSSR } from "@/features/cohorts/api/lessons";
import Link from "next/link";
import { PageHero } from "@/components/layout/PageHero";
import { CalendarDays, Users } from "lucide-react";
import { Progress } from "@/components/ui/progress";
import { StatusBadge, statusKindFor } from "@/components/ui/status-badge";
import { LeadCapture } from "@/features/leads/LeadCapture";
import { WaitlistButton } from "@/features/cohorts/WaitlistButton";

export const revalidate = 300;

type Props = { params: Promise<{ id: string }> };

export async function generateMetadata(props: Props): Promise<Metadata> {
  const params = await props.params;
  try {
    const cohort = await getCohortSSR(params.id);
    return buildMetadata({
      title: `${cohort.title} - Cohort Sessions & Enrolment | YK-Virtual`,
      description:
        cohort.schedule_description ??
        `Join the ${cohort.title} cohort - ${cohort.capacity} seats, ${cohort.timezone}, ${cohort.currency} ${cohort.fee.toLocaleString()}. Escrow-protected.`,
      path: `/cohorts/${params.id}`,
    });
  } catch {
    return buildMetadata({
      title: "Cohort Not Found",
      description: "Cohort not found",
      path: `/cohorts/${params.id}`,
      noIndex: true,
    });
  }
}

export default async function CohortDetailPage(props: Props) {
  const params = await props.params;
  // 404 only for a cohort the API says is missing; rethrow API blips so ISR
  // does not cache a 404 for a real cohort.
  const cohort = await nullIfMissing(() => getCohortSSR(params.id));
  if (!cohort || cohort.status !== "PUBLISHED") notFound();

  let lessons: Awaited<ReturnType<typeof getCohortLessonsSSR>> = [];
  try {
    lessons = await getCohortLessonsSSR(params.id);
  } catch {
    lessons = [];
  }

  const seatsLeft = Math.max(0, cohort.capacity - cohort.enrolled_count);
  const full = seatsLeft === 0;
  const course = courseJsonLd({
    name: cohort.title,
    description:
      cohort.schedule_description ?? `${cohort.title} cohort at YK-Virtual.`,
    provider: "YK-Virtual",
    url: `https://virtual.ykaycollege.com/cohorts/${cohort.id}`,
  });

  return (
    <main>
      <script
        type="application/ld+json"
        dangerouslySetInnerHTML={{ __html: ldJson(course) }}
      />
      <PageHero
        cover="/hero/cohorts.jpg"
        announcement={`${cohort.location_mode.replace(/_/g, " ").toLowerCase()} · ${cohort.timezone}`}
        title={cohort.title}
        subtitle={
          cohort.schedule_description ??
          "A structured small-group learning cohort led by a vetted YK-Virtual tutor."
        }
        crumbs={[
          { name: "Home", href: "/" },
          { name: "Cohorts", href: "/cohorts" },
          { name: cohort.title },
        ]}
        ctas={[
          {
            label: "Enrol in this cohort",
            href: `/cohorts/${cohort.id}/enroll`,
            primary: true,
          },
        ]}
        image={{
          src: "/hero/utme.jpg",
          alt: "Small-group live class with a YK-Virtual tutor",
        }}
      />

      <div className="container-x grid items-start gap-10 pb-20 pt-16 md:pt-20 lg:grid-cols-[1.1fr_0.9fr]">
        {/* Left: info + sessions */}
        <div>
          <div className="grid gap-3 sm:grid-cols-3">
            {[
              {
                icon: (
                  <CalendarDays size={14} className="text-[#0F2A1A]" />
                ),
                label: "Starts",
                value: new Date(cohort.start_date).toLocaleDateString(),
              },
              {
                icon: (
                  <CalendarDays size={14} className="text-[#0F2A1A]" />
                ),
                label: "Ends",
                value: new Date(cohort.end_date).toLocaleDateString(),
              },
              {
                icon: <Users size={14} className="text-[#0F2A1A]" />,
                label: "Seats",
                value: `${cohort.enrolled_count}/${cohort.capacity} taken`,
              },
            ].map((st) => (
              <div key={st.label} className="card p-4 text-center">
                <div className="flex items-center justify-center gap-1.5 text-xs text-[#0F2A1A]/65">
                  {st.icon}
                  {st.label}
                </div>
                <div className="font-bold mt-0.5">{st.value}</div>
              </div>
            ))}
          </div>

          {/* Session schedule */}
          <section className="mt-8">
            <h2 className="text-xl font-extrabold mb-4">Session schedule</h2>
            {lessons.length === 0 ? (
              <p className="text-sm text-[#0F2A1A]/65 border border-dashed border-black/10 rounded-xl p-6 text-center">
                The full session schedule is released to enrolled families
                shortly before the cohort begins.
              </p>
            ) : (
              <ul className="space-y-3">
                {lessons.map((l, i) => (
                  <li
                    key={l.id}
                    className="border rounded-2xl p-4 flex items-center justify-between gap-3"
                  >
                    <div className="flex items-center gap-3 min-w-0">
                      <span className="flex h-9 w-9 shrink-0 items-center justify-center rounded-full bg-[#0F2A1A] text-white text-xs font-bold">
                        {i + 1}
                      </span>
                      <div className="min-w-0">
                        <div className="font-semibold text-sm truncate">
                          {l.title}
                        </div>
                        <div className="text-xs text-[#0F2A1A]/65">
                          {new Date(l.start_at).toLocaleString([], {
                            weekday: "short",
                            day: "numeric",
                            month: "short",
                            hour: "2-digit",
                            minute: "2-digit",
                          })}{" "}
                          · {l.timezone}
                        </div>
                      </div>
                    </div>
                    <StatusBadge
                      label={l.status}
                      kind={statusKindFor(l.status)}
                    />
                  </li>
                ))}
              </ul>
            )}
          </section>
        </div>

        {/* Right: enrol card */}
        <div>
          <div className="card space-y-4 p-6">
            <div className="flex items-baseline justify-between gap-3">
              <h2 className="font-display text-lg tracking-[0.02em] text-[#0F2A1A]">
                Enrol in this cohort
              </h2>
              <span className="font-display text-2xl tracking-[0.02em] text-[#0F2A1A]">
                {cohort.currency} {cohort.fee.toLocaleString()}
              </span>
            </div>
            <p
              className={`text-sm font-semibold ${full ? "text-brand-error" : "text-[#0F2A1A]"}`}
            >
              {full
                ? "Cohort is full"
                : `${seatsLeft} of ${cohort.capacity} seats available`}
            </p>
            <Progress
              value={
                cohort.capacity
                  ? Math.min(
                      (cohort.enrolled_count / cohort.capacity) * 100,
                      100,
                    )
                  : 0
              }
              size="sm"
              showValue={false}
              barClassName={full ? "!bg-red-500" : undefined}
            />
            <ul className="space-y-2 text-sm text-[#0F2A1A]/70">
              <li className="flex gap-2">
                <span className="grid h-5 w-5 place-items-center rounded-full bg-[#F9F6ED] text-[10px] font-bold text-[#0F2A1A]">
                  ✓
                </span>
                Live lessons with a vetted tutor
              </li>
              <li className="flex gap-2">
                <span className="grid h-5 w-5 place-items-center rounded-full bg-[#F9F6ED] text-[10px] font-bold text-[#0F2A1A]">
                  ✓
                </span>
                Recordings, resources and homework
              </li>
              <li className="flex gap-2">
                <span className="grid h-5 w-5 place-items-center rounded-full bg-[#F9F6ED] text-[10px] font-bold text-[#0F2A1A]">
                  ✓
                </span>
                Weekly progress reports for parents
              </li>
              <li className="flex gap-2">
                <span className="grid h-5 w-5 place-items-center rounded-full bg-[#F9F6ED] text-[10px] font-bold text-[#0F2A1A]">
                  ✓
                </span>
                Escrow-protected payment
              </li>
            </ul>
            {full ? (
              <div className="space-y-3">
                <button
                  disabled
                  className="btn-gold w-full opacity-50 cursor-not-allowed"
                >
                  Cohort full
                </button>
                <WaitlistButton cohortId={cohort.id} />
              </div>
            ) : (
              <Link
                href={`/cohorts/${cohort.id}/enroll`}
                className="btn-gold w-full inline-flex items-center justify-center"
              >
                Enrol now - pay securely
              </Link>
            )}
            <p className="text-[11px] text-[#0F2A1A]/65 text-center">
              Payment is held in escrow until lessons are delivered (or refunded
              per policy).
            </p>
          </div>
        </div>
      </div>
      {/* Conversion follow-up: questions before enrolling → ops calls back */}
      <div className="container-x pb-20">
        <div className="flex flex-wrap items-center justify-between gap-4 rounded-3xl border border-[#D6FF57] bg-[#F9F6ED] p-6">
          <div>
            <p className="font-display text-xl font-bold text-[#0F2A1A]">
              Not sure yet? Talk to us first.
            </p>
            <p className="mt-1 max-w-md text-sm text-[#0F2A1A]/70">
              Leave your number and a YK-Virtual advisor will call you back to
              answer questions about this cohort — no pressure, no spam.
            </p>
          </div>
          <LeadCapture source={`/cohorts/${cohort.id}`} />
        </div>
      </div>
    </main>
  );
}
