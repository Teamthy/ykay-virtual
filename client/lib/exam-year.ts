// Current exam-cycle year, derived from the date - never hard-coded.
//
// UTME (JAMB) is sat around April-May each year. Candidates preparing in
// June 2026 are preparing for UTME 2027, so the "current" cycle rolls over
// once the sitting window has closed: up to and including 31 May of year Y
// the cycle is Y; from 1 June it is Y+1.
//
// Pages that show the year are statically generated / ISR-revalidated, so the
// label rolls forward on the next revalidation after 1 June with no deploy.

/** Month index (0-based) of the last month that still belongs to cycle Y. */
const UTME_CYCLE_LAST_MONTH = 4; // May

// The business runs on Nigerian time; evaluate the calendar date there so
// the rollover does not depend on the server's (or a visitor's) timezone.
const EXAM_TIME_ZONE = "Africa/Lagos";

function lagosYearMonth(now: Date): { year: number; month: number } {
  try {
    const parts = new Intl.DateTimeFormat("en-CA", {
      timeZone: EXAM_TIME_ZONE,
      year: "numeric",
      month: "2-digit",
    }).formatToParts(now);
    const year = Number(parts.find((p) => p.type === "year")?.value);
    const month = Number(parts.find((p) => p.type === "month")?.value);
    if (Number.isFinite(year) && Number.isFinite(month) && month >= 1) {
      return { year, month: month - 1 };
    }
  } catch {
    // Intl without tz data - fall through to UTC (Lagos is UTC+1, no DST).
  }
  const shifted = new Date(now.getTime() + 60 * 60 * 1000);
  return { year: shifted.getUTCFullYear(), month: shifted.getUTCMonth() };
}

/** The UTME cycle a visitor on `now` is preparing for (e.g. 2027). */
export function currentUtmeYear(now: Date = new Date()): number {
  const { year, month } = lagosYearMonth(now);
  return month > UTME_CYCLE_LAST_MONTH ? year + 1 : year;
}

/** "UTME 2027" */
export function utmeLabel(now: Date = new Date()): string {
  return `UTME ${currentUtmeYear(now)}`;
}

/** "JAMB 2027" */
export function jambLabel(now: Date = new Date()): string {
  return `JAMB ${currentUtmeYear(now)}`;
}

/** Calendar year for copyright lines etc. (Lagos date). */
export function currentYear(now: Date = new Date()): number {
  return lagosYearMonth(now).year;
}
