// The UTME cycle year is derived from the date - never hard-coded. These
// boundaries are what keeps "UTME 2026" from being shown after the 2026
// sitting is over.

import { describe, expect, it } from "vitest";
import { currentUtmeYear, currentYear, jambLabel, utmeLabel } from "@/lib/exam-year";
import { examCycleYearOf, isPastCyclePost, pickFeatured } from "@/lib/blog-featured";

// Lagos is UTC+1 all year.
const lagos = (isoLocal: string) => new Date(`${isoLocal}+01:00`);

describe("currentUtmeYear", () => {
  it("is the calendar year up to and including 31 May", () => {
    expect(currentUtmeYear(lagos("2026-01-01T00:00:00"))).toBe(2026);
    expect(currentUtmeYear(lagos("2026-04-15T12:00:00"))).toBe(2026);
    expect(currentUtmeYear(lagos("2026-05-31T23:59:59"))).toBe(2026);
  });

  it("rolls to next year from 1 June", () => {
    expect(currentUtmeYear(lagos("2026-06-01T00:00:00"))).toBe(2027);
    expect(currentUtmeYear(lagos("2026-12-10T09:00:00"))).toBe(2027);
    expect(currentUtmeYear(lagos("2026-12-31T23:59:59"))).toBe(2027);
    expect(currentUtmeYear(lagos("2027-01-01T00:00:00"))).toBe(2027);
    expect(currentUtmeYear(lagos("2027-05-31T23:59:59"))).toBe(2027);
    expect(currentUtmeYear(lagos("2027-06-01T00:00:00"))).toBe(2028);
  });

  it("uses the Lagos calendar date, not UTC or the server zone", () => {
    // 31 May 23:30 UTC is already 1 June 00:30 in Lagos.
    expect(currentUtmeYear(new Date("2026-05-31T23:30:00Z"))).toBe(2027);
    // 31 May 22:30 UTC is still 31 May 23:30 in Lagos.
    expect(currentUtmeYear(new Date("2026-05-31T22:30:00Z"))).toBe(2026);
    // New Year: 31 Dec 23:30 UTC is 1 Jan in Lagos.
    expect(currentYear(new Date("2026-12-31T23:30:00Z"))).toBe(2027);
    expect(currentYear(new Date("2026-12-31T22:30:00Z"))).toBe(2026);
  });

  it("labels", () => {
    const d = lagos("2026-12-10T09:00:00");
    expect(utmeLabel(d)).toBe("UTME 2027");
    expect(jambLabel(d)).toBe("JAMB 2027");
  });
});

describe("blog featured post", () => {
  const now = lagos("2026-12-10T09:00:00"); // current cycle: 2027
  const jamb2026 = {
    id: "2",
    slug: "jamb-2026-biology-topics",
    title: "JAMB 2026 Biology: Most-Predicted Topics",
    published_at: "2026-07-28",
  };
  const curriculum = {
    id: "3",
    slug: "british-vs-nigerian-curriculum",
    title: "British vs Nigerian Curriculum: Which Path for Your Child?",
    published_at: "2026-07-20",
  };

  it("detects the exam cycle a post targets", () => {
    expect(examCycleYearOf(jamb2026)).toBe(2026);
    expect(examCycleYearOf({ slug: "utme-2027-maths", title: "Maths plan" })).toBe(2027);
    expect(examCycleYearOf(curriculum)).toBeNull();
  });

  it("treats a past-cycle guide as archive, a current one as current", () => {
    expect(isPastCyclePost(jamb2026, now)).toBe(true);
    expect(isPastCyclePost(jamb2026, lagos("2026-03-01T09:00:00"))).toBe(false);
    expect(isPastCyclePost(curriculum, now)).toBe(false);
    expect(isPastCyclePost({ slug: "utme-2027-maths", title: "x" }, now)).toBe(false);
  });

  it("never features the past-cycle guide while a current post exists", () => {
    expect(pickFeatured([jamb2026, curriculum], now)?.id).toBe("3");
  });

  it("features the newest current post", () => {
    const newer = { id: "9", slug: "study-routine", title: "Study routine", published_at: "2026-11-01" };
    expect(pickFeatured([curriculum, jamb2026, newer], now)?.id).toBe("9");
  });

  it("falls back to the newest archive post when nothing else exists", () => {
    expect(pickFeatured([jamb2026], now)?.id).toBe("2");
    expect(pickFeatured([], now)).toBeUndefined();
  });
});
