// Blog index: which post is "featured", and which posts are archive.
//
// The index used to pin one hard-coded slug (a guide for a specific exam
// year) as "Featured guide" forever - long after that sitting had passed.
// Featured is now simply the newest post that is not about a past exam
// cycle; past-cycle guides stay listed, labelled as archive.

import { currentUtmeYear } from "@/lib/exam-year";

export type FeaturablePost = {
  id: string;
  slug: string;
  title: string;
  published_at?: string;
};

/** The exam-cycle year a post is written for ("JAMB 2026 ...", "utme-2025-..."), if any. */
export function examCycleYearOf(post: Pick<FeaturablePost, "slug" | "title">): number | null {
  const m = `${post.slug} ${post.title}`.match(/\b(?:jamb|utme)[\s-]*(20\d{2})\b/i);
  return m ? Number(m[1]) : null;
}

/** True when the post targets an exam sitting that has already happened. */
export function isPastCyclePost(
  post: Pick<FeaturablePost, "slug" | "title">,
  now: Date = new Date(),
): boolean {
  const year = examCycleYearOf(post);
  return year !== null && year < currentUtmeYear(now);
}

function publishedTime(post: FeaturablePost): number {
  const t = post.published_at ? Date.parse(post.published_at) : NaN;
  return Number.isNaN(t) ? 0 : t;
}

/**
 * Newest current post; if every post is past-cycle, the newest of those
 * (the page labels it "From the archive"). Undefined for an empty list.
 */
export function pickFeatured<T extends FeaturablePost>(posts: T[], now: Date = new Date()): T | undefined {
  const newestFirst = [...posts].sort((a, b) => publishedTime(b) - publishedTime(a));
  return newestFirst.find((p) => !isPastCyclePost(p, now)) ?? newestFirst[0];
}
