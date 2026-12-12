import type { Interval } from "./api";

export const INTERVAL_SECONDS: Record<Interval, number> = { "1min": 60, "5min": 300, "1h": 3_600, "1day": 86_400 };

/**
 * The bar a moment belongs to, as the bar's open time (Unix seconds). `bars` are open times,
 * ascending. A moment inside a bar [open, open + interval) gets that bar. A moment in a gap between
 * bars (a weekend, a halt) gets the next bar, the first one that could react to it. A moment before
 * the first bar or after the last bar closed gets null: it is outside the loaded candles.
 */
export function snapToBar(bars: readonly number[], at: number, intervalSeconds: number): number | null {
  // The last bar opening at or before `at`.
  let lo = 0;
  let hi = bars.length - 1;
  let found = -1;
  while (lo <= hi) {
    const mid = (lo + hi) >> 1;
    if (bars[mid]! <= at) {
      found = mid;
      lo = mid + 1;
    } else hi = mid - 1;
  }
  if (found === -1) return null;
  const open = bars[found]!;
  if (at < open + intervalSeconds) return open;
  return bars[found + 1] ?? null;
}

/** How far past the last loaded bar a signal may be and still count as "not published yet". */
export const LATE_BARS = 10;

export type Placement =
  | { time: number; where: "bar" } // inside (or in a gap before) a loaded bar
  | { time: number; where: "late" } // after the last bar, in a candle the data source hasn't published yet
  | { time: null; where: "before" | "after" }; // older than the first bar, or far beyond the last

/**
 * Where a signal goes on the chart. Twelve Data's intraday series lags real time by a bar or two and
 * has no forming bar, so a signal that just fired is usually after the last bar: within LATE_BARS
 * intervals it is placed on the last bar (and labelled so); the next refresh moves it to its own bar.
 */
export function placeSignal(bars: readonly number[], at: number, intervalSeconds: number): Placement {
  const time = snapToBar(bars, at, intervalSeconds);
  if (time !== null) return { time, where: "bar" };
  const last = bars.at(-1);
  if (last === undefined || at < last) return { time: null, where: "before" };
  if (at < last + (LATE_BARS + 1) * intervalSeconds) return { time: last, where: "late" };
  return { time: null, where: "after" };
}

export const toSeconds = (iso: string) => Math.floor(Date.parse(iso) / 1000);
