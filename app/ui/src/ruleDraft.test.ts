import { expect, test } from "vitest";
import {
  addSymbols, conditionRows, draftCondition, draftKind, draftRequest, emptyDraft, operand, row, withIndicator,
  type RuleDraft,
} from "./ruleDraft";

const draft = (patch: Partial<RuleDraft>): RuleDraft => ({ ...emptyDraft(), symbols: ["AAPL"], ...patch });

test("symbols are uppercased and deduplicated; EVAL: names keep their case", () => {
  expect(addSymbols(["BTC/USD"], "btc/usd, aapl eval:Alpha")).toEqual(["BTC/USD", "AAPL", "EVAL:Alpha"]);
});

test("MACD and Bollinger outputs and parameters go into the indicator", () => {
  const macd = withIndicator(operand("indicator", { interval: "1h" }), "macd");
  const bb = { ...withIndicator(operand("indicator", { interval: "1day" }), "bbands"), output: "lower_band" };
  const d = draft({ rows: [row({ left: macd, op: "crosses_above", right: { ...macd, output: "macd_signal" } }), row({ left: operand("price"), op: "lt", right: bb })] });
  expect(draftCondition(d)).toEqual({
    all: [
      {
        left: { indicator: { name: "macd", interval: "1h", fast_period: 12, slow_period: 26, signal_period: 9, output: "macd" } },
        op: "crosses_above",
        right: { indicator: { name: "macd", interval: "1h", fast_period: 12, slow_period: 26, signal_period: 9, output: "macd_signal" } },
      },
      { left: { price: {} }, op: "lt", right: { indicator: { name: "bbands", interval: "1day", time_period: 20, sd: 2, output: "lower_band" } } },
    ],
  });
  expect(draftKind(d)).toBe("mixed");
});

test("a daily API indicator and a fundamentals field", () => {
  const adx = { ...withIndicator(operand("indicator"), ""), customName: "ADX", params: { time_period: "" } };
  const d = draft({ rows: [row({ left: adx, op: "gt", right: operand("field", { field: "statistics.valuations_metrics.trailing_pe" }) })] });
  expect(draftRequest(d)).toEqual({
    name: "ADX 1day > statistics.valuations_metrics.trailing_pe",
    symbols: ["AAPL"],
    condition: { left: { indicator: { name: "adx", interval: "1day" } }, op: "gt", right: { field: "statistics.valuations_metrics.trailing_pe" } },
  });
  expect(draftKind(d)).toBe("daily");
});

test("missing input is named before anything is sent", () => {
  expect(() => draftRequest(draft({ symbols: [] }))).toThrow("Add at least one symbol");
  expect(() => draftRequest(draft({}))).toThrow("The right side: enter a number.");
  expect(() => draftRequest(draft({ json: "{oops" }))).toThrow("isn't valid JSON");
  expect(() => draftRequest(draft({ json: '{"all": []}' }))).toThrow("condition.all: expected a non-empty list");
});

test("news rules and JSON mode", () => {
  expect(draftRequest(draft({ type: "news", name: "Apple PR" }))).toEqual({ name: "Apple PR", symbols: ["AAPL"], condition: { news: {} } });
  const nested = { all: [{ any: [{ left: { price: {} }, op: "gt", right: { value: 1 } }] }] };
  expect(draftRequest(draft({ json: JSON.stringify(nested), name: "x" })).condition).toEqual(nested);
  expect(conditionRows(nested as never)).toBeNull();
});

test("a flat condition goes back into builder rows", () => {
  const c = { any: [{ left: { indicator: { name: "rsi", interval: "5min", time_period: 7 } }, op: "lt", right: { value: 30 } }] };
  const rows = conditionRows(c)!;
  expect(rows.match).toBe("any");
  expect(draftCondition(draft({ ...rows, match: "any" }))).toEqual(c.any[0]);
});
