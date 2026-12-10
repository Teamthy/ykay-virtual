import type { MetadataRoute } from "next";
import { getExamPrepPages } from "@/lib/exam-prep-data";
import { API_BASE, SSR_FETCH_TIMEOUT_MS, apiFetchSSR } from "@/lib/server-api";
import { getHelpArticles } from "@/lib/help-data";

const SITE =
  process.env.NEXT_PUBLIC_SITE_URL || "https://virtual.ykaycollege.com";
const now = new Date();

type StaticPage = {
  path: string;
  changeFrequency: "daily" | "weekly" | "monthly" | "yearly";
  priority: number;
};

export const MARKETING_PAGES: StaticPage[] = [
  { path: "/utme", changeFrequency: "weekly", priority: 0.85 },
  { path: "/utme/pricing", changeFrequency: "weekly", priority: 0.7 },
  { path: "/pricing", changeFrequency: "weekly", priority: 0.8 },
  { path: "/gmat", changeFrequency: "weekly", priority: 0.7 },
  { path: "/test-prep", changeFrequency: "weekly", priority: 0.7 },
  { path: "/entrance-exam", changeFrequency: "weekly", priority: 0.7 },
  { path: "/digital-skills", changeFrequency: "weekly", priority: 0.7 },
  { path: "/curricula/british", changeFrequency: "weekly", priority: 0.75 },
  { path: "/curricula/nigerian", changeFrequency: "weekly", priority: 0.75 },
  { path: "/hometutors", changeFrequency: "weekly", priority: 0.75 },
  { path: "/how-it-works", changeFrequency: "monthly", priority: 0.6 },
  { path: "/success-stories", changeFrequency: "monthly", priority: 0.6 },
  { path: "/resources", changeFrequency: "weekly", priority: 0.6 },
  { path: "/library", changeFrequency: "weekly", priority: 0.6 },
  { path: "/plus", changeFrequency: "weekly", priority: 0.7 },
  { path: "/parent-guide", changeFrequency: "monthly", priority: 0.6 },
  { path: "/study-skills", changeFrequency: "monthly", priority: 0.6 },
  { path: "/exam-strategy", changeFrequency: "monthly", priority: 0.6 },
  { path: "/contact", changeFrequency: "monthly", priority: 0.5 },
  { path: "/download", changeFrequency: "monthly", priority: 0.4 },
  { path: "/privacy", changeFrequency: "yearly", priority: 0.3 },
  { path: "/terms", changeFrequency: "yearly", priority: 0.3 },
];

// Dynamic sitemap - static pages + live tutors/subjects/programmes/blog,
// filtered to published/active/approved only (the API only ever returns those).
// Fixes Tuteria's soft-404 sitemap bug and keeps search indexes clean.
export default async function sitemap(): Promise<MetadataRoute.Sitemap> {
  const entries: MetadataRoute.Sitemap = [
    {
      url: `${SITE}/`,
      lastModified: now,
      changeFrequency: "hourly",
      priority: 1,
    },
    {
      url: `${SITE}/tutors`,
      lastModified: now,
      changeFrequency: "hourly",
      priority: 0.9,
    },
    {
      url: `${SITE}/subjects`,
      lastModified: now,
      changeFrequency: "daily",
      priority: 0.9,
    },
    {
      url: `${SITE}/programmes`,
      lastModified: now,
      changeFrequency: "daily",
      priority: 0.9,
    },
    {
      url: `${SITE}/online-classes`,
      lastModified: now,
      changeFrequency: "daily",
      priority: 0.8,
    },
    {
      url: `${SITE}/for-schools`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.7,
    },
    {
      url: `${SITE}/corporate-training`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.7,
    },
    {
      url: `${SITE}/careers`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.5,
    },
    {
      url: `${SITE}/college`,
      lastModified: now,
      changeFrequency: "monthly",
      priority: 0.6,
    },
    {
      url: `${SITE}/exam-prep`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.85,
    },
    {
      url: `${SITE}/cbt`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.8,
    },
    {
      url: `${SITE}/cohorts`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.7,
    },
    {
      url: `${SITE}/about`,
      lastModified: now,
      changeFrequency: "monthly",
      priority: 0.6,
    },
    {
      url: `${SITE}/private-tuition`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.75,
    },
    {
      url: `${SITE}/help`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.6,
    },
    {
      url: `${SITE}/become-tutor`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.8,
    },
    {
      url: `${SITE}/blog`,
      lastModified: now,
      changeFrequency: "daily",
      priority: 0.8,
    },
    {
      url: `${SITE}/sat`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.7,
    },
    {
      url: `${SITE}/gre`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.7,
    },
  ];

  // Remaining public marketing pages. (/utme/faq is deliberately absent - it
  // is noindex.) Keep in step with the marketing routes; the sitemap test
  // asserts every path here has a page file.
  for (const page of MARKETING_PAGES)
    entries.push({
      url: `${SITE}${page.path}`,
      lastModified: now,
      changeFrequency: page.changeFrequency,
      priority: page.priority,
    });

  for (const page of getExamPrepPages())
    entries.push({
      url: `${SITE}/exam-prep/${page.exam}/${page.subject}`,
      lastModified: now,
      changeFrequency: "monthly",
      priority: 0.6,
    });

  // Live entries are BEST-EFFORT: an unreachable or slow API must never fail
  // the build. This route is statically generated, and Next aborts a route
  // that takes more than 60s per attempt ("Failed to build /sitemap.xml/route
  // after 3 attempts" → the whole `next build` exits 1), so every call is
  // hard-bounded by apiFetchSSR's timeout and the failure is swallowed below.
  // A build with the API down ships static + local-help entries only; the ISR
  // window (revalidate 300s) repopulates the live ones after the first
  // request, so crawlers still get the full sitemap.
  const fetchType = async (path: string, key: string): Promise<string[]> => {
    try {
      const res = await apiFetchSSR<Record<string, unknown>[]>(
        `${path}?page=1&page_size=100`,
        // At most 5s per call, and never beyond the global SSR budget — so a
        // tightened SSR_FETCH_TIMEOUT_MS also tightens the build.
        { timeoutMs: Math.min(5000, SSR_FETCH_TIMEOUT_MS) },
      );
      return (res.data ?? [])
        .map((d) => String((d as Record<string, unknown>)[key]))
        .filter(Boolean);
    } catch {
      return [];
    }
  };

  const [tutors, subjects, programmes, posts] = await Promise.all([
    fetchType("/tutors/search?sort=newest", "slug"),
    fetchType("/subjects", "slug"),
    fetchType("/programmes?sort=newest", "slug"),
    fetchType("/content/blog", "slug"),
  ]);

  for (const slug of tutors)
    entries.push({
      url: `${SITE}/tutors/${slug}`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.8,
    });
  for (const slug of subjects)
    entries.push({
      url: `${SITE}/subjects/${slug}`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.7,
    });
  for (const slug of programmes)
    entries.push({
      url: `${SITE}/programmes/${slug}`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.8,
    });
  for (const slug of posts)
    entries.push({
      url: `${SITE}/blog/${slug}`,
      lastModified: now,
      changeFrequency: "weekly",
      priority: 0.6,
    });
  for (const article of getHelpArticles())
    entries.push({
      url: `${SITE}/help/${article.slug}`,
      lastModified: now,
      changeFrequency: "monthly",
      priority: 0.5,
    });

  return entries;
}
