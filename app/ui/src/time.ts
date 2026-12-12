const sameDay = (a: Date, b: Date) => a.toDateString() === b.toDateString();

const day = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short" });
const utcDay = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", timeZone: "UTC" });
const clock = new Intl.DateTimeFormat("en-GB", { timeStyle: "medium" });

/** Local time, with the date unless it is today. */
export function formatTime(iso: string, now = new Date()): string {
  const t = new Date(iso);
  return sameDay(t, now) ? clock.format(t) : `${day.format(t)}, ${clock.format(t)}`;
}

/** The date of a daily candle. It is midnight UTC, so a local date could be the day before. */
export const formatCandleDate = (iso: string) => utcDay.format(new Date(iso));

export const isMidnightUTC = (iso: string) => Date.parse(iso) % 86_400_000 === 0;
