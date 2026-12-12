import { expect, test, vi } from "vitest";
import { fetchSignals, type Signal } from "./api";
import { merge } from "./useDesk";

const signal = (n: number, detected_at: string): Signal => ({
  alert_id: `a_${n}`, rule_id: "r1", symbol: "EUR/USD", triggered_at: detected_at, detected_at, values: null,
});
const at = (ms: number) => new Date(Date.UTC(2026, 11, 12) + ms).toISOString();
const never = new AbortController().signal;

test("fetchSignals pages until a short page, without duplicates", async () => {
  const all = Array.from({ length: 10_001 }, (_, i) => signal(i, at(i)));
  const fetcher = vi.fn(async (url: string) => {
    const since = new URL(url, "http://x").searchParams.get("since");
    const from = since ? Date.parse(since) : 0;
    return Response.json({ alerts: all.filter((s) => Date.parse(s.detected_at) >= from).slice(0, 10_000) });
  });
  vi.stubGlobal("fetch", fetcher);
  expect(await fetchSignals("a/b", null, never)).toEqual(all);
  expect(fetcher).toHaveBeenCalledTimes(2);
  expect(fetcher.mock.calls[0]![0]).toMatch(/^\/users\/a%2Fb\/alerts\?/);
});

test("fetchSignals stops when a full page has the same time", async () => {
  const page = Array.from({ length: 10_000 }, (_, i) => signal(i, at(0)));
  vi.stubGlobal("fetch", async () => Response.json({ alerts: page }));
  expect(await fetchSignals("u", null, never)).toHaveLength(10_000);
});

test("the engine's reason reaches the caller", async () => {
  vi.stubGlobal("fetch", async () => Response.json({ error: "since: empty" }, { status: 400 }));
  await expect(fetchSignals("u", null, never)).rejects.toThrow("since: empty");
});

test("merge puts new signals first and keeps the list when nothing is new", () => {
  const one = merge([], [signal(1, at(0)), signal(2, at(0))], 0);
  expect(one.map((s) => s.alert_id)).toEqual(["a_2", "a_1"]);
  expect(merge(one, [signal(1, at(0))], 5)).toBe(one);
  const two = merge(one, [signal(2, at(0)), signal(3, at(9))], 5);
  expect(two.map((s) => [s.alert_id, s.arrivedAt])).toEqual([["a_3", 5], ["a_2", 0], ["a_1", 0]]);
});
