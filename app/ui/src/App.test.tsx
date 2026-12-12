import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, expect, test, vi } from "vitest";
import { App } from "./App";

const rules = [
  {
    rule_id: "r1", name: "Euro breakout", symbols: ["EUR/USD"], kind: "stream", created_at: "2026-12-01T00:00:00.000Z",
    condition: {
      all: [
        { left: { price: {} }, op: "crosses_above", right: { value: 1.085 } },
        { any: [
          { left: { indicator: { name: "rsi", interval: "5min", time_period: 14 } }, op: "lt", right: { value: 40 } },
          { left: { price: {} }, op: "gt", right: { value: 2 } },
        ] },
      ],
    },
  },
  { rule_id: "r2", name: "Apple news", symbols: ["AAPL"], kind: "news", created_at: "2026-12-01T00:00:00.000Z", condition: { news: {} } },
];
const now = new Date().toISOString();
const alerts = [
  { alert_id: "a_1", rule_id: "r1", symbol: "EUR/USD", triggered_at: now, detected_at: now, values: { price: 1.0852 } },
  { alert_id: "a_2", rule_id: "r2", symbol: "AAPL", triggered_at: now, detected_at: now, values: { item_id: "x", title: "Apple opens a lab" } },
  { alert_id: "a_3", rule_id: "gone", symbol: "MSFT", triggered_at: "2026-12-11T00:00:00.000Z", detected_at: now, values: {} },
];

beforeEach(() => {
  localStorage.setItem("alert-engine.user", "blue");
  vi.stubGlobal("fetch", async (url: string) => Response.json(url.includes("/alerts") ? { alerts } : { rules }));
});
afterEach(() => {
  cleanup();
  localStorage.clear();
});

const signals = () => within(screen.getByRole("region", { name: /^Signals/ }));
const rows = () => signals().getAllByRole("row").slice(1).map((r) => r.textContent);

test("shows rules in words and signals newest first", async () => {
  render(<App />);
  expect(await screen.findByText("Any new press release")).toBeTruthy();
  const list = within(screen.getByRole("region", { name: /^Active rules/ }));
  expect(list.getByText("All of")).toBeTruthy();
  expect(list.getByText("Any of")).toBeTruthy();
  expect(list.getByText("crosses above").closest("p")!.textContent).toBe("price crosses above 1.085");

  const [first, second, third] = rows();
  expect(first).toBe("11 DecMSFTDeleted rule"); // the candle's UTC date, in any time zone
  expect(second).toContain("Apple opens a lab");
  expect(third).toContain("price1.0852");
});

test("selecting a rule narrows the signals, and selecting it again clears that", async () => {
  render(<App />);
  const button = await screen.findByRole("button", { name: "Euro breakout" });
  fireEvent.click(button);
  expect(rows()).toHaveLength(1);
  fireEvent.click(button);
  expect(rows()).toHaveLength(3);
});

test("changing the period keeps the selected rule", async () => {
  render(<App />);
  fireEvent.click(await screen.findByRole("button", { name: "Euro breakout" }));
  fireEvent.click(screen.getByRole("radio", { name: "7 days" }));
  const button = await screen.findByRole("button", { name: "Euro breakout" });
  expect(button.getAttribute("aria-pressed")).toBe("true");
  expect(rows()).toHaveLength(1);
});

test("the filter covers rules and signals", async () => {
  render(<App />);
  await screen.findByText("Any new press release");
  fireEvent.change(screen.getByRole("searchbox"), { target: { value: "aapl" } });
  expect(rows()).toHaveLength(1);
  expect(screen.queryByRole("button", { name: "Euro breakout" })).toBeNull();
});

test("says when the engine is unreachable", async () => {
  vi.stubGlobal("fetch", async () => { throw new TypeError("fetch failed"); });
  render(<App />);
  expect(await screen.findByText("Can't reach the engine. Retrying…")).toBeTruthy();
});

test("asks for a user on the first visit", async () => {
  localStorage.clear();
  render(<App />);
  fireEvent.change(screen.getByLabelText("User ID"), { target: { value: " blue " } });
  fireEvent.click(screen.getByRole("button", { name: "Show rules and signals" }));
  expect(await screen.findByText("Euro breakout", { selector: "button" })).toBeTruthy();
  expect(localStorage.getItem("alert-engine.user")).toBe("blue");
});
