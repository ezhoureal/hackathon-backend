import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { App } from "./App";
import { clearCandleCache } from "./useCandles";

// jsdom has no canvas, so the chart library is replaced by spies.
const chart = vi.hoisted(() => {
  const setMarkers = vi.fn();
  const setVisibleLogicalRange = vi.fn();
  const series = { setData: vi.fn(), applyOptions: vi.fn() };
  return { setMarkers, setVisibleLogicalRange, series };
});
vi.mock("lightweight-charts", () => ({
  CandlestickSeries: {},
  ColorType: { Solid: "solid" },
  createChart: () => ({
    addSeries: () => chart.series,
    applyOptions: () => {},
    remove: () => {},
    timeScale: () => ({ setVisibleLogicalRange: chart.setVisibleLogicalRange }),
  }),
  createSeriesMarkers: () => ({ setMarkers: chart.setMarkers }),
}));

const created = "2026-12-01T00:00:00.000Z";
const rules = [
  { rule_id: "r1", name: "Euro breakout", symbols: ["EUR/USD"], kind: "stream", created_at: created,
    condition: { left: { price: {} }, op: "crosses_above", right: { value: 1.085 } } },
  { rule_id: "r3", name: "Apple daily RSI", symbols: ["AAPL"], kind: "daily", created_at: created,
    condition: { left: { indicator: { name: "rsi", interval: "1day", time_period: 14 } }, op: "lt", right: { value: 30 } } },
];
const now = new Date().toISOString();
const alerts = [
  { alert_id: "a_1", rule_id: "r1", symbol: "EUR/USD", triggered_at: now, detected_at: now, values: { price: 1.0852 } },
  { alert_id: "a_4", rule_id: "r3", symbol: "AAPL", triggered_at: "2026-12-10T00:00:00.000Z", detected_at: now, values: {} },
];
const day = (d: string) => ({ time: `${d}T00:00:00Z`, open: 1, high: 2, low: 0.5, close: 1.5, volume: 10 });
const candles = { symbol: "AAPL", interval: "1day", candles: ["2026-12-09", "2026-12-10", "2026-12-11"].map(day) };

type Handler = (url: string, init: RequestInit) => Promise<Response> | Response;
let onWrite: Handler;
const calls: [string, RequestInit][] = [];

beforeEach(() => {
  localStorage.setItem("alert-engine.user", "blue");
  calls.length = 0;
  onWrite = () => Response.json({ error: "unexpected" }, { status: 500 });
  vi.stubGlobal("fetch", async (url: string, init: RequestInit = {}) => {
    calls.push([url, init]);
    if (init.method && init.method !== "GET") return onWrite(url, init);
    if (url.startsWith("/candles")) return Response.json(candles);
    return Response.json(url.includes("/alerts") ? { alerts } : { rules });
  });
});
afterEach(() => {
  cleanup();
  localStorage.clear();
  clearCandleCache();
  history.replaceState(null, "", "/");
});

const group = (name: string, inside: HTMLElement = document.body) => within(within(inside).getByRole("group", { name }));
const rulesRegion = () => within(screen.getByRole("region", { name: /^Active rules/ }));

async function openForm() {
  render(<App />);
  fireEvent.click(await screen.findByRole("button", { name: "New rule" }));
  return within(screen.getByRole("dialog", { name: "New rule" }));
}

test("the form builds the condition and posts exactly that; the rule shows at once", async () => {
  const form = await openForm();
  const symbols = form.getByLabelText("Symbols");
  fireEvent.change(symbols, { target: { value: "btc/usd" } });
  fireEvent.keyDown(symbols, { key: "Enter" });
  fireEvent.change(symbols, { target: { value: "eth/usd" } }); // typed, not yet added

  const first = form.getByRole("group", { name: "Comparison 1" });
  fireEvent.change(group("Right side", first).getByLabelText("Number"), { target: { value: "100000" } });

  fireEvent.click(form.getByRole("button", { name: "+ Add comparison" }));
  const second = form.getByRole("group", { name: "Comparison 2" });
  expect((within(second).getByLabelText("Operator") as HTMLSelectElement).value).toBe("lt");
  fireEvent.change(group("Left side", second).getByLabelText("Interval"), { target: { value: "1h" } });
  fireEvent.change(group("Right side", second).getByLabelText("Number"), { target: { value: "30" } });
  fireEvent.click(form.getByRole("radio", { name: "Any matches" }));

  expect(within(form.getByRole("region", { name: "Preview" })).getByText("Any of")).toBeTruthy();

  const rule = { rule_id: "r9", name: "BTC dip", symbols: ["BTC/USD", "ETH/USD"], kind: "stream", created_at: now,
    condition: { left: { price: {} }, op: "gt", right: { value: 1 } } };
  onWrite = () => Response.json(rule, { status: 201 });
  fireEvent.click(form.getByRole("button", { name: "Create rule" }));

  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  const [url, init] = calls.find(([, i]) => i.method === "POST")!;
  expect(url).toBe("/users/blue/rules");
  expect(JSON.parse(String(init.body))).toEqual({
    name: "price crosses above 100,000 or RSI (14) 1h < 30",
    symbols: ["BTC/USD", "ETH/USD"],
    condition: {
      any: [
        { left: { price: {} }, op: "crosses_above", right: { value: 100000 } },
        { left: { indicator: { name: "rsi", interval: "1h", time_period: 14 } }, op: "lt", right: { value: 30 } },
      ],
    },
  });
  // The polled list doesn't have it yet; it shows anyway.
  expect(rulesRegion().getByRole("button", { name: "BTC dip" })).toBeTruthy();
});

test("the engine's 400 reason is shown next to the form, verbatim", async () => {
  const form = await openForm();
  const symbols = form.getByLabelText("Symbols");
  fireEvent.change(symbols, { target: { value: "EVAL:A" } });
  fireEvent.keyDown(symbols, { key: "Enter" });
  fireEvent.click(form.getByRole("radio", { name: "News" }));
  const reason = 'symbols[0]: EVAL:A cannot have news rules; use a real stock symbol such as "AAPL"';
  onWrite = () => Response.json({ error: reason }, { status: 400 });
  fireEvent.click(form.getByRole("button", { name: "Create rule" }));
  expect((await form.findByRole("alert")).textContent).toBe(reason);
  expect(JSON.parse(String(calls.find(([, i]) => i.method === "POST")![1].body))).toEqual({
    name: "News", symbols: ["EVAL:A"], condition: { news: {} },
  });
  expect(screen.getByRole("dialog", { name: "New rule" })).toBeTruthy();
});

test("JSON mode is the source of truth for nested conditions", async () => {
  const form = await openForm();
  fireEvent.change(form.getByLabelText("Symbols"), { target: { value: "AAPL" } });
  fireEvent.click(form.getByRole("checkbox", { name: "Edit as JSON" }));
  const nested = { all: [{ any: [{ left: { price: {} }, op: "gt", right: { value: 1 } }, { left: { price: {} }, op: "lt", right: { value: 0.5 } }] }] };
  fireEvent.change(form.getByLabelText("Condition JSON"), { target: { value: JSON.stringify(nested) } });
  onWrite = (_, init) => Response.json({ ...JSON.parse(String(init.body)), rule_id: "r8", kind: "stream", created_at: now }, { status: 201 });
  fireEvent.click(form.getByRole("button", { name: "Create rule" }));
  await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  expect(JSON.parse(String(calls.find(([, i]) => i.method === "POST")![1].body)).condition).toEqual(nested);
});

test("delete asks inline, removes at once, and puts the rule back if the engine refuses", async () => {
  render(<App />);
  fireEvent.click(await screen.findByRole("button", { name: "Delete Euro breakout" }));
  fireEvent.click(screen.getByRole("button", { name: "No" }));
  expect(calls.some(([, i]) => i.method === "DELETE")).toBe(false);

  let refuse!: () => void;
  onWrite = () => new Promise((resolve) => (refuse = () => resolve(Response.json({ error: "storage is read-only" }, { status: 500 }))));
  fireEvent.click(screen.getByRole("button", { name: "Delete Euro breakout" }));
  fireEvent.click(within(screen.getByRole("group", { name: "Delete Euro breakout?" })).getByRole("button", { name: "Yes" }));
  await waitFor(() => expect(rulesRegion().queryByRole("button", { name: "Euro breakout" })).toBeNull());
  expect(calls.find(([, i]) => i.method === "DELETE")![0]).toBe("/users/blue/rules/r1");

  refuse();
  expect(await rulesRegion().findByRole("button", { name: "Euro breakout" })).toBeTruthy();
  expect(rulesRegion().getByRole("alert").textContent).toBe("Couldn't delete “Euro breakout”: storage is read-only");
});

test("a successful delete stays deleted while the poll catches up", async () => {
  render(<App />);
  onWrite = () => Response.json({ rule_id: "r1", deleted: true });
  fireEvent.click(await screen.findByRole("button", { name: "Delete Euro breakout" }));
  fireEvent.click(screen.getByRole("button", { name: "Yes" }));
  await waitFor(() => expect(calls.some(([, i]) => i.method === "DELETE")).toBe(true));
  expect(rulesRegion().queryByRole("button", { name: "Euro breakout" })).toBeNull();
  expect(rulesRegion().queryByRole("alert")).toBeNull();
});

test("a signal's symbol opens its chart at the rule's interval, with markers; Escape goes back", async () => {
  render(<App />);
  const feed = within(await screen.findByRole("region", { name: /^Signals/ }));
  fireEvent.click(feed.getByRole("button", { name: "AAPL" }));

  expect(location.search).toBe("?symbol=AAPL&interval=1day&alert=a_4");
  expect(screen.getByRole("heading", { name: "AAPL" })).toBeTruthy();
  expect((screen.getByRole("radio", { name: "1day" }) as HTMLInputElement).checked).toBe(true);
  await waitFor(() => expect(calls.some(([u]) => u === "/candles?symbol=AAPL&interval=1day&outputsize=300")).toBe(true));

  const dec10 = Date.UTC(2026, 11, 10) / 1000;
  await waitFor(() =>
    expect(chart.setMarkers).toHaveBeenLastCalledWith([expect.objectContaining({ time: dec10, text: "Apple daily RSI", size: 2 })]),
  );
  expect(chart.setVisibleLogicalRange).toHaveBeenCalledWith({ from: 1 - 60, to: 1 + 30 });

  fireEvent.keyDown(document.body, { key: "Escape" }); // steps back in history, which is asynchronous
  await waitFor(() => expect(location.search).toBe(""));
  fireEvent.click(within(await screen.findByRole("region", { name: /^Signals/ })).getByRole("button", { name: "EUR/USD" }));
  expect(location.search).toBe("?symbol=EUR%2FUSD&interval=1min&alert=a_1");
});

test("the view survives a reload: the URL alone opens the chart", async () => {
  history.replaceState(null, "", "/?symbol=AAPL&interval=5min");
  render(<App />);
  expect(await screen.findByRole("heading", { name: "AAPL" })).toBeTruthy();
  expect((screen.getByRole("radio", { name: "5min" }) as HTMLInputElement).checked).toBe(true);
  fireEvent.click(screen.getByRole("button", { name: "← Desk" }));
  expect(location.search).toBe("");
  expect(await screen.findByRole("region", { name: /^Active rules/ })).toBeTruthy();
});
