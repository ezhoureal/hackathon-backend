import { expect, test } from "vitest";
import { describeLabel, describeOperand, describeOperator, formatNumber } from "./describe";

test.each([
  [{ value: 1.085 }, "1.085"],
  [{ price: {} }, "price"],
  [{ indicator: { name: "rsi", interval: "5min", time_period: 14 } }, "RSI (14) 5min"],
  [{ indicator: { name: "ema", interval: "1h" } }, "EMA 1h"],
  [{ field: "earnings.earnings.0.surprise_prc" }, "earnings.earnings.0.surprise_prc"],
  [{ volume: { days: 5 } }, '{"volume":{"days":5}}'],
])("operand %j", (operand, want) => {
  expect(describeOperand(operand)).toBe(want);
});

test.each([
  ["price", "price"],
  ["rsi(time_period=14)@5min", "RSI (14) 5min"],
  ["macd(fast_period=12,signal_period=9,slow_period=26)@1h.macd_signal", "MACD signal (fast 12, signal 9, slow 26) 1h"],
  ["bbands(sd=2,time_period=20)@1day.lower_band", "BBANDS lower band (sd 2, 20) 1day"],
  ["obv()@1day", "OBV 1day"],
  ["statistics.valuations_metrics.trailing_pe", "statistics.valuations_metrics.trailing_pe"],
])("label %s", (label, want) => {
  expect(describeLabel(label)).toBe(want);
});

test("unknown operators keep their name", () => {
  expect(describeOperator("crosses_above")).toBe("crosses above");
  expect(describeOperator("is_near")).toBe("is near");
});

test("numbers keep forex and small crypto precision", () => {
  expect(formatNumber(1.08523)).toBe("1.08523");
  expect(formatNumber(104235.12)).toBe("104,235.12");
  expect(formatNumber(0.00001234)).toBe("0.00001234");
});
