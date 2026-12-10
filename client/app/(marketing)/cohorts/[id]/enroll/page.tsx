import type { Metadata } from "next";
import { notFound } from "next/navigation";
import { buildMetadata } from "@/lib/seo";
import { PageHero } from "@/components/layout/PageHero";
import { getCohortSSR } from "@/features/cohorts/api/get";
import { nullIfMissing } from "@/lib/api-error";
import { CheckoutClient } from "@/features/bookings/components/CheckoutClient";

export const revalidate = 120;

type Props = { params: Promise<{ id: string }> };

export const metadata: Metadata = buildMetadata({
  title: "Enrol - Secure Checkout",
  description:
    "Enrol securely in a YK-Virtual cohort. Funds are held in escrow until lessons are delivered.",
  path: "/cohorts/enroll",
  noIndex: true,
});

export default async function CohortEnrollPage(props: Props) {
  const params = await props.params;
  // 404 only for a missing cohort; API blips rethrow (never a cached 404).
  const cohort = await nullIfMissing(() => getCohortSSR(params.id));
  if (!cohort || cohort.status !== "PUBLISHED") notFound();

  return (
    <main>
      <PageHero
        cover="/hero/checkout.jpg"
        title={`Enrol in ${cohort.title}`}
        subtitle={`Your enrolment is confirmed after payment. Lessons follow the published schedule in ${cohort.timezone}. Payment is held in escrow until lessons are delivered.`}
        crumbs={[
          { name: "Home", href: "/" },
          { name: "Cohorts", href: "/cohorts" },
          { name: cohort.title, href: `/cohorts/${cohort.id}` },
          { name: "Enrol" },
        ]}
        image={{
          src: "/hero/utme.jpg",
          alt: "Students in a live YK-Virtual cohort class",
        }}
      />

      <div className="container-x mx-auto max-w-5xl space-y-8 pb-20 pt-16 md:pt-20">
        <CheckoutClient cohort={cohort} />
        <section className="rounded-2xl border border-black/10 bg-white p-6 shadow-soft">
          <h2 className="font-display text-lg tracking-[0.02em] text-[#0F2A1A]">
            What you get
          </h2>
          <ul className="mt-3 list-disc space-y-2 pl-5 text-sm text-[#0F2A1A]/70">
            <li>Live lessons with an approved, vetted tutor</li>
            <li>Recordings, resources and homework after every lesson</li>
            <li>Weekly progress reports for parents</li>
            <li>Unused escrow balances are refundable per policy</li>
          </ul>
        </section>
      </div>
    </main>
  );
}
