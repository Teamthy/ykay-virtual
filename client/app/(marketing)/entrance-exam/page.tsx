import { jsonLd as ldJson } from "@/lib/json-ld";
import type { Metadata } from "next";
import Link from "next/link";
import { buildMetadata, breadcrumbJsonLd } from "@/lib/seo";
import { PageHero } from "@/components/layout/PageHero";
import { GuaranteeBand } from "@/components/home/GuaranteeBand";
import { Check } from "lucide-react";

export const revalidate = 600;

export const metadata: Metadata = buildMetadata({
  title:
    "Entrance Exams - Prepare for Top Schools in Nigeria & Abroad | YK-Virtual",
  description:
    "Prep for WAEC, IGCSE, GCSE, BECE, 11+, Common Entrance and SAT - past papers, mocks and weekly reports. We do not publish unverified success rates.",
  path: "/entrance-exam",
});

const TRACKS = [
  { subject: "Mathematics", note: "Algebra, number, past papers" },
  { subject: "English", note: "Comprehension, writing, oral" },
  { subject: "Sciences", note: "Physics, chemistry, biology" },
];

const EXAMS = [
  { code: "WAEC", name: "West African Examinations Council" },
  { code: "IGCSE", name: "International General Certificate" },
  { code: "GCSE", name: "General Certificate of Secondary Education" },
  { code: "BECE", name: "Basic Education Certificate Exam" },
  { code: "11+", name: "Eleven Plus Entrance Exam" },
  { code: "CE", name: "Common Entrance into Top Schools" },
  { code: "SAT", name: "Scholastic Assessment Test" },
  { code: "SSCE", name: "Senior School Certificate Exam" },
];

export default function EntranceExamPage() {
  const breadcrumb = breadcrumbJsonLd([
    { name: "Home", item: "https://virtual.ykaycollege.com/" },
    {
      name: "Entrance Exams",
      item: "https://virtual.ykaycollege.com/entrance-exam",
    },
  ]);

  return (
    <main>
      <script
        type="application/ld+json"
        dangerouslySetInnerHTML={{ __html: ldJson(breadcrumb) }}
      />

      <PageHero
        eyebrow="Entrance & board exams"
        title="Prepare for entrance exams in Nigeria and the UK"
        subtitle="WAEC, IGCSE, GCSE, BECE, 11+, Common Entrance and SAT - past papers, mocks and weekly reports. We do not publish unverified success rates."
        crumbs={[{ name: "Home", href: "/" }, { name: "Entrance Exams" }]}
        align="center"
        image={{
          src: "/hero/entrance-exam.jpg",
          alt: "Young student preparing for entrance exams",
        }}
      >
        <a href="#rates" className="btn-gold">
          Book a Slot
        </a>
      </PageHero>

      {/* Success rates */}
      <section id="rates" className="scroll-mt-24 bg-white py-16">
        <div className="max-w-[1920px] mx-auto px-4 sm:px-6 lg:px-8 xl:px-12 2xl:px-16 grid lg:grid-cols-[0.9fr_1.1fr] gap-12 items-center">
          <div>
            <h2 className="font-display text-3xl tracking-[0.02em] text-[#0F2A1A] md:text-4xl">
              Get top grades in tests &amp; exams
            </h2>
            <p className="mt-4 text-[#0F2A1A]/70 leading-relaxed">
              Prepare for entrance exams into top schools in Nigeria &amp; the
              UK - Loyola Jesuit, Grange, St. Saviour&apos;s, King&apos;s
              College UK, CIS and federal schools - with past-paper practice and
              mock examinations.
            </p>
            <ul className="mt-6 space-y-3">
              {[
                "Past-paper practice for every board",
                "Mock exams with detailed feedback",
                "Small-group revision cohorts",
                "Weekly progress reports for parents",
              ].map((f) => (
                <li
                  key={f}
                  className="flex items-start gap-2.5 text-sm text-[#0F2A1A]/70"
                >
                  <Check
                    size={15}
                    className="mt-0.5 shrink-0 text-[#0F2A1A]"
                  />{" "}
                  {f}
                </li>
              ))}
            </ul>
          </div>
          <div className="grid gap-4 sm:grid-cols-3">
            {TRACKS.map((r) => (
              <div
                key={r.subject}
                className="rounded-2xl border border-black/10 bg-[#F9F6ED] p-6"
              >
                <p className="font-display text-xl text-[#0F2A1A]">
                  {r.subject}
                </p>
                <p className="mt-2 text-sm text-[#0F2A1A]/65">{r.note}</p>
              </div>
            ))}
          </div>
        </div>
      </section>

      {/* Exams covered */}
      <section className="bg-[#F9F6ED] py-16">
        <div className="max-w-[1920px] mx-auto px-4 sm:px-6 lg:px-8 xl:px-12 2xl:px-16">
          <h2 className="font-display text-2xl tracking-[0.02em] text-[#0F2A1A] md:text-3xl text-center">
            Exams we prepare for
          </h2>
          <div className="mt-10 grid grid-cols-2 md:grid-cols-4 gap-5">
            {EXAMS.map((e) => (
              <div
                key={e.code}
                className="rounded-2xl border border-black/10 bg-white p-6 text-center shadow-soft"
              >
                <div className="font-display text-3xl tracking-[0.02em] text-[#0F2A1A]">
                  {e.code}
                </div>
                <p className="mt-2 text-xs font-semibold text-[#0F2A1A]/65 leading-snug">
                  {e.name}
                </p>
              </div>
            ))}
          </div>
          <div className="mt-10 text-center">
            <Link
              href="/exam-prep"
              className="inline-block rounded-full bg-[#D6FF57] px-9 py-3.5 text-sm font-bold text-[#0F2A1A] transition-all hover:bg-[#C8F030] hover:-translate-y-0.5"
            >
              Explore exam prep programmes
            </Link>
          </div>
        </div>
      </section>

      <GuaranteeBand />
    </main>
  );
}
