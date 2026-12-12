// Plain-language text for operands, operators and alert values. An operand or operator this file
// does not know still shows up, as its JSON or its API name.
import type { Operand } from "./api";

const OPERATORS: Record<string, string> = {
  gt: ">",
  gte: "≥",
  lt: "<",
  lte: "≤",
  crosses_above: "crosses above",
  crosses_below: "crosses below",
};

const words = (s: string) => s.replaceAll("_", " ");

export const describeOperator = (op: string) => OPERATORS[op] ?? words(op);

export const formatNumber = (n: number) =>
  n.toLocaleString("en-US", { maximumSignificantDigits: 8 });

/** {name: "macd", interval: "5min", output: "macd_signal", …} → "MACD signal (fast 12, …) 5min" */
function describeIndicator(arg: unknown): string {
  const { name, interval, output, ...params } = arg as Record<string, unknown>;
  const id = String(name);
  const args = Object.entries(params).map(([k, v]) =>
    k === "time_period" ? String(v) : `${words(k.replace(/_period$/, ""))} ${v}`,
  );
  let text = id.toUpperCase();
  if (output && output !== id) text += ` ${words(String(output).replace(`${id}_`, ""))}`;
  if (args.length > 0) text += ` (${args.join(", ")})`;
  return `${text} ${interval}`;
}

const OPERANDS: Record<string, (arg: unknown) => string> = {
  value: (v) => formatNumber(Number(v)),
  price: () => "price",
  indicator: describeIndicator,
  field: String,
};

export function describeOperand(operand: Operand): string {
  const [kind, arg] = Object.entries(operand)[0] ?? [];
  const describe = kind === undefined ? undefined : OPERANDS[kind];
  return describe ? describe(arg) : JSON.stringify(operand);
}

// The engine labels an indicator value "macd(fast_period=12,…)@5min.macd_signal".
const INDICATOR_LABEL = /^(\w+)\((.*)\)@(\w+)(?:\.(\w+))?$/;

export function describeLabel(label: string): string {
  const m = INDICATOR_LABEL.exec(label);
  if (!m) return label;
  const [, name, params, interval, output] = m;
  const pairs = params ? params.split(",").map((p) => p.split("=")) : [];
  return describeIndicator({ name, interval, output, ...Object.fromEntries(pairs) });
}
