import { jsonLd as ldJson } from "@/lib/json-ld";
import type { Metadata } from "next";
import { notFound } from "next/navigation";
import { buildMetadata, courseJsonLd, faqJsonLd } from "@/lib/seo";
import { Breadcrumbs } from "@/components/Breadcrumbs";
import { InnerHero } from "@/components/layout/InnerHero";
import { API_BASE, apiFetchSSR } from "@/lib/server-api";
import { nullIfMissing } from "@/lib/api-error";
import Link from "next/link";
import { ProgrammeDetailTabs } from "@/features/programmes/components/ProgrammeDetailTabs";
import { LeadCapture } from "@/features/leads/LeadCapture";

export const revalidate = 300;

type Props = { params: Promise<{ slug: string }> };

type ProgrammeDetail = {
  id: string;
  title: string;
  slug: string;
  summary?: string;
  description?: string;
  format: string;
  curriculum_name?: string;
  level_name?: string;
  exam_name?: string;
  subjects?: string[];
  price_min?: number;
  price_max?: number;
  currency: string;
  is_featured: boolean;
  next_start?: string;
};

export async function generateMetadata(props: Props): Promise<Metadata> {
  const params = await props.params;
  let p: ProgrammeDetail | null = null;
  try {
    const res = await apiFetchSSR<ProgrammeDetail>(
      `/programmes/${params.slug}`,
    );
    p = res.data;
  } catch {
    p = null;
  }
  if (!p) {
    return buildMetadata({
      title: "Programme Not Found",
      description: "Programme not found",
      path: `/programmes/${params.slug}`,
      noIndex: true,
    });
  }
  return buildMetadata({
    title: p.title,
    description:
      p.summary ??
      `${p.title} - ${[p.curriculum_name, p.level_name, p.exam_name].filter(Boolean).join(" · ")} at YK-Virtual.`,
    path: `/programmes/${params.slug}`,
  });
}

// Reusable programme detail template (working-doc §8.3): breadcrumb, title
// with curriculum/level/subject, ENROL/BOOK CTAs, tabs (Overview | Topics |
// Cohorts | Private Tuition | Tutors | FAQ).
export default async function ProgrammeDetailPage(props: Props) {
  const params = await props.params;
  // 404 only when the API says the programme does not exist; a timeout/5xx
  // is rethrown (error boundary) so ISR never caches a 404 for a live page.
  const p = await nullIfMissing(async () => {
    const res = await apiFetchSSR<ProgrammeDetail>(
      `/programmes/${params.slug}`,
    );
    return res.data ?? null;
  });
  if (!p) return notFound();

  const course = courseJsonLd({
    name: p.title,
    description: p.summary ?? p.title,
    provider: "YK-Virtual",
    url: `https://virtual.ykaycollege.com/programmes/${p.slug}`,
  });
  const faq = faqJsonLd([
    {
      question: "Who is this programme for?",
      answer: `${p.title} is designed for learners at the ${p.level_name ?? "appropriate"} level${p.exam_name ? ` preparing for ${p.exam_name}` : ""}.`,
    },
    {
      question: "How do I join?",
      answer:
        "Choose a cohort from the Cohorts tab and enrol securely - your fee is held in escrow until lessons are delivered. Private tuition is also available.",
    },
  ]);

  return (
    <main className="container-x py-12">
      <script
        type="application/ld+json"
        dangerouslySetInnerHTML={{ __html: ldJson(course) }}
      />
      <script
        type="application/ld+json"
        dangerouslySetInnerHTML={{ __html: ldJson(faq) }}
      />
      <Breadcrumbs
        items={[
          { name: "Home", href: "/" },
          { name: "Programmes", href: "/programmes" },
          { name: p.title },
        ]}
      />

      {/* Header - PrebuiltUI template background (InnerHero preserves content) */}
      <InnerHero cover="/hero/programmes.jpg">
        <div className="flex flex-wrap items-start justify-between gap-8">
          <div className="max-w-3xl">
            <div className="flex flex-wrap gap-2 text-[10px] font-bold uppercase tracking-wide">
              {[
                p.curriculum_name,
                p.level_name,
                p.exam_name,
                p.format.replace(/_/g, " "),
              ]
                .filter(Boolean)
                .map((tag) => (
                  <span
                    key={tag}
                    className="rounded-full bg-[#F9F6ED] px-3 py-1 text-[#0F2A1A]"
                  >
                    {tag}
                  </span>
                ))}
            </div>
            <h1 className="mt-3 font-display text-4xl tracking-[0.02em] text-[#0F2A1A] md:text-5xl">
              {p.title}
            </h1>
            {p.summary && (
              <p className="mt-3 text-[#0F2A1A]/70 leading-relaxed">{p.summary}</p>
            )}
            {(p.subjects?.length ?? 0) > 0 && (
              <div className="mt-3 flex flex-wrap gap-1.5">
                {p.subjects!.map((s) => (
                  <span
                    key={s}
                    className="rounded-full bg-[#F9F6ED] px-2.5 py-1 text-xs font-semibold text-[#0F2A1A]"
                  >
                    {s}
                  </span>
                ))}
              </div>
            )}
          </div>

          {/* Sticky CTA card */}
          <div className="card w-full space-y-4 p-6 sm:w-72">
            {p.next_start && (
              <p className="text-xs text-[#0F2A1A]/65">
                Next cohort starts{" "}
                <span className="font-semibold text-[#0F2A1A]/85">
                  {new Date(p.next_start).toLocaleDateString("en-GB", {
                    day: "numeric",
                    month: "short",
                    year: "numeric",
                  })}
                </span>
              </p>
            )}
            <p className="font-display text-3xl tracking-[0.02em] text-[#0F2A1A]">
              {p.price_min != null
                ? `${p.currency} ${p.price_min.toLocaleString()}${p.price_max && p.price_max !== p.price_min ? `-${p.price_max.toLocaleString()}` : ""}`
                : "Price on request"}
            </p>
            <ul className="space-y-2 text-xs text-[#0F2A1A]/70">
              <li className="flex items-center gap-2">
                <span className="grid h-4 w-4 place-items-center rounded-full bg-[#F9F6ED] text-[10px] font-bold text-[#0F2A1A]">
                  ✓
                </span>
                Live lessons with a vetted tutor
              </li>
              <li className="flex items-center gap-2">
                <span className="grid h-4 w-4 place-items-center rounded-full bg-[#F9F6ED] text-[10px] font-bold text-[#0F2A1A]">
                  ✓
                </span>
                Recordings, resources &amp; homework
              </li>
              <li className="flex items-center gap-2">
                <span className="grid h-4 w-4 place-items-center rounded-full bg-[#F9F6ED] text-[10px] font-bold text-[#0F2A1A]">
                  ✓
                </span>
                Weekly progress reports for parents
              </li>
              <li className="flex items-center gap-2">
                <span className="grid h-4 w-4 place-items-center rounded-full bg-[#F9F6ED] text-[10px] font-bold text-[#0F2A1A]">
                  ✓
                </span>
                Escrow-protected payment
              </li>
            </ul>
            <a
              href={`/cohorts?programme_id=${p.id}`}
              className="btn-primary w-full inline-flex items-center justify-center text-sm"
            >
              Find a cohort
            </a>
            <Link
              href="/private-tuition"
              className="btn-secondary w-full inline-flex items-center justify-center text-sm"
            >
              Book private tuition
            </Link>
          </div>
        </div>
      </InnerHero>

      {/* Tabs */}
      <div className="mt-10">
        <ProgrammeDetailTabs programme={p} />
      </div>
      {/* Conversion follow-up: browsing but not enrolling → ops calls back */}
      <div className="container-x pb-20">
        <div className="flex flex-wrap items-center justify-between gap-4 rounded-3xl border border-[#D6FF57] bg-[#F9F6ED] p-6">
          <div>
            <p className="font-display text-xl font-bold text-[#0F2A1A]">
              Questions about this programme?
            </p>
            <p className="mt-1 max-w-md text-sm text-[#0F2A1A]/70">
              Leave your details and our team will call you back to help you
              choose the right cohort or tutor.
            </p>
          </div>
          <LeadCapture source={`/programmes/${p.slug}`} />
        </div>
      </div>
    </main>
  );
}
