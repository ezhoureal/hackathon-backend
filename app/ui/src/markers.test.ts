import { expect, test } from "vitest";
import { placeSignal, snapToBar, toSeconds } from "./markers";

const MIN = 60;
const bars = [0, 60, 120, 300]; // a gap from 180 to 300

test.each([
  [0, 0], // the bar's open
  [59, 0], // still inside the first bar
  [60, 60],
  [179, 120], // inside the last bar before the gap
  [200, 300], // in the gap: the next bar is the first that can react
  [359, 300], // inside the last bar
  [360, null], // after the last bar closed
  [-1, null], // before the first bar
])("a moment at %i s snaps to %s", (at, want) => {
  expect(snapToBar(bars, at, MIN)).toBe(want);
});

test("no bars, no marker", () => {
  expect(snapToBar([], 10, MIN)).toBeNull();
});

test("a daily signal at midnight UTC lands on its own daily bar", () => {
  const days = ["2026-12-09", "2026-12-10", "2026-12-11"].map((d) => toSeconds(`${d}T00:00:00Z`));
  expect(snapToBar(days, toSeconds("2026-12-10T00:00:00Z"), 86_400)).toBe(days[1]);
  expect(snapToBar(days, toSeconds("2026-12-10T15:30:12.480Z"), 86_400)).toBe(days[1]);
});

test("a signal newer than the last published bar is placed on it as late, within 10 intervals", () => {
  // Twelve Data at 13:18:16 had 13:16:00 as its last 1min bar.
  const minutes = [0, 60, 120].map((m) => toSeconds("2026-12-12T13:14:00Z") + m);
  const firedAt = toSeconds("2026-12-12T13:18:10Z");
  expect(snapToBar(minutes, firedAt, MIN)).toBeNull(); // the pure snap still says "no loaded bar"
  expect(placeSignal(minutes, firedAt, MIN)).toEqual({ time: minutes[2], where: "late" });
  expect(placeSignal(minutes, minutes[2]! + 11 * MIN - 1, MIN).where).toBe("late");
  expect(placeSignal(minutes, minutes[2]! + 11 * MIN, MIN)).toEqual({ time: null, where: "after" });
});

test("a signal inside a bar or before the first one", () => {
  expect(placeSignal(bars, 61, MIN)).toEqual({ time: 60, where: "bar" });
  expect(placeSignal(bars, -5, MIN)).toEqual({ time: null, where: "before" });
  expect(placeSignal([], 5, MIN)).toEqual({ time: null, where: "before" });
});
