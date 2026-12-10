/** Human-readable duration for a recorded lesson, e.g. 5400 -> "1h 30m". */
export function formatDuration(seconds?: number | null): string {
  if (!seconds || seconds <= 0) return "";
  const mins = Math.round(seconds / 60);
  if (mins < 60) return `${mins}m`;
  const h = Math.floor(mins / 60);
  const m = mins % 60;
  return m === 0 ? `${h}h` : `${h}h ${m}m`;
}

/** Short date label for a recording, e.g. "12 Mar 2026". */
export function formatRecordedDate(iso?: string): string {
  if (!iso) return "";
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return "";
  return d.toLocaleDateString("en-GB", { day: "numeric", month: "short", year: "numeric" });
}

/**
 * YYYY-MM-DD for the LOCAL calendar day of `d` - the value an
 * <input type="date"> speaks. `toISOString().slice(0, 10)` is the UTC day,
 * which is yesterday/tomorrow for part of every day outside UTC (e.g. 00:30
 * in Lagos is still the previous day in UTC), so "today" as a max/min/default
 * on a date picker was off by one around midnight.
 */
export function localDateInputValue(d: Date = new Date()): string {
  const y = d.getFullYear();
  const m = String(d.getMonth() + 1).padStart(2, "0");
  const day = String(d.getDate()).padStart(2, "0");
  return `${y}-${m}-${day}`;
}

/**
 * Formats an instant in a NAMED timezone, so a "· Africa/Lagos" label next to
 * it is true. Formatting in the browser's zone and then appending the
 * lesson's zone label showed e.g. a London viewer "15:00 · Africa/Lagos" for
 * a 16:00 Lagos class. An unknown/invalid zone falls back to the viewer's
 * zone, and `zoneLabel` reports which zone was actually used.
 */
export function formatInTimeZone(
  iso: string | Date,
  timeZone: string | null | undefined,
  options: Intl.DateTimeFormatOptions,
  locale?: string | string[],
): { text: string; zoneLabel: string } {
  const d = iso instanceof Date ? iso : new Date(iso);
  if (Number.isNaN(d.getTime())) return { text: "", zoneLabel: "" };
  if (timeZone) {
    try {
      return {
        text: d.toLocaleString(locale ?? [], { ...options, timeZone }),
        zoneLabel: timeZone,
      };
    } catch {
      // RangeError: not an IANA zone the runtime knows - fall through.
    }
  }
  return { text: d.toLocaleString(locale ?? [], options), zoneLabel: "your local time" };
}
