// The new-rule form's state and how it becomes the JSON the API takes. Pure, so it is tested alone.
import type { Condition, Interval, NewRule, Operand } from "./api";
import { describeOperand, describeOperator } from "./describe";

export const OPERATORS = ["crosses_above", "crosses_below", "gt", "gte", "lt", "lte"] as const;

/** Indicators the engine computes on the stream itself. Daily (1day) rules take any Twelve Data indicator. */
export const STREAM_INDICATORS = ["sma", "ema", "rsi", "macd", "bbands", "roc"] as const;
export const OTHER_INDICATOR = ""; // the name select's "other daily indicator" choice

export const OUTPUTS: Record<string, string[]> = {
  macd: ["macd", "macd_signal", "macd_hist"],
  bbands: ["upper_band", "middle_band", "lower_band"],
};

/** The parameters each indicator offers, with defaults. Others get time_period only. */
export const PARAMS: Record<string, Record<string, string>> = {
  sma: { time_period: "20" },
  ema: { time_period: "20" },
  rsi: { time_period: "14" },
  roc: { time_period: "10" },
  bbands: { time_period: "20", sd: "2" },
  macd: { fast_period: "12", slow_period: "26", signal_period: "9" },
};
const OTHER_PARAMS = { time_period: "" };

export type OperandKind = "price" | "indicator" | "field" | "value";

export interface OperandDraft {
  kind: OperandKind;
  name: string; // a STREAM_INDICATORS entry, or OTHER_INDICATOR
  customName: string; // used when name is OTHER_INDICATOR
  interval: Interval;
  params: Record<string, string>;
  output: string;
  field: string;
  value: string;
}

export interface RowDraft {
  id: number;
  left: OperandDraft;
  op: string;
  right: OperandDraft;
}

export interface RuleDraft {
  name: string;
  symbols: string[];
  type: "market" | "news";
  match: "all" | "any";
  rows: RowDraft[];
  json: string | null; // the condition as JSON text while "Edit as JSON" is on; the source of truth then
}

export function operand(kind: OperandKind, init: Partial<OperandDraft> = {}): OperandDraft {
  return {
    kind,
    name: "rsi",
    customName: "",
    interval: "5min",
    params: { ...PARAMS.rsi },
    output: "",
    field: "",
    value: "",
    ...init,
  };
}

let nextId = 1;
export const row = (init: Partial<Omit<RowDraft, "id">> = {}): RowDraft => ({
  id: nextId++,
  left: operand("price"),
  op: "crosses_above",
  right: operand("value"),
  ...init,
});

/** A blank form whose first row reads "price crosses above …": one number away from a rule. */
export const emptyDraft = (): RuleDraft => ({
  name: "",
  symbols: [],
  type: "market",
  match: "all",
  rows: [row()],
  json: null,
});

/** Switches an operand to another indicator, with that indicator's parameters and outputs. */
export function withIndicator(o: OperandDraft, name: string): OperandDraft {
  const output = OUTPUTS[name]?.[0] ?? "";
  // Only daily indicators exist beyond the stream six, so "other" moves the interval to 1day.
  const interval = name === OTHER_INDICATOR ? "1day" : o.interval;
  return { ...o, name, output, interval, params: { ...(PARAMS[name] ?? OTHER_PARAMS) } };
}

export class DraftError extends Error {}

const sides = { left: "left side", right: "right side" } as const;

function toOperand(o: OperandDraft, where: string): Operand {
  switch (o.kind) {
    case "price":
      return { price: {} };
    case "value": {
      const n = Number(o.value.trim().replaceAll(",", ""));
      if (o.value.trim() === "" || !Number.isFinite(n)) throw new DraftError(`${where}: enter a number.`);
      return { value: n };
    }
    case "field": {
      const path = o.field.trim();
      if (!path) throw new DraftError(`${where}: enter a fundamentals path, like earnings.earnings.0.surprise_prc.`);
      return { field: path };
    }
    case "indicator": {
      const name = (o.name === OTHER_INDICATOR ? o.customName : o.name).trim().toLowerCase();
      if (!name) throw new DraftError(`${where}: enter the indicator's Twelve Data name, like adx or obv.`);
      const indicator: Record<string, unknown> = { name, interval: o.interval };
      for (const [key, raw] of Object.entries(o.params)) {
        const text = raw.trim();
        if (text === "") continue; // the API's default
        const n = Number(text);
        if (!Number.isFinite(n)) throw new DraftError(`${where}: ${key.replaceAll("_", " ")} must be a number.`);
        indicator[key] = n;
      }
      if (OUTPUTS[name] && o.output) indicator.output = o.output;
      return { indicator };
    }
  }
}

function rowsCondition(draft: RuleDraft): Condition {
  const many = draft.rows.length > 1;
  const comparisons = draft.rows.map((r, i): Condition => {
    const at = (side: keyof typeof sides) => (many ? `Row ${i + 1}, ${sides[side]}` : `The ${sides[side]}`);
    return { left: toOperand(r.left, at("left")), op: r.op, right: toOperand(r.right, at("right")) };
  });
  if (comparisons.length === 0) throw new DraftError("Add at least one comparison.");
  if (comparisons.length === 1) return comparisons[0]!;
  return draft.match === "all" ? { all: comparisons } : { any: comparisons };
}

function jsonCondition(text: string): Condition {
  let parsed: unknown;
  try {
    parsed = JSON.parse(text);
  } catch (e) {
    throw new DraftError(`The condition isn't valid JSON: ${(e as Error).message}`);
  }
  checkShape(parsed, "condition");
  return parsed as Condition;
}

const isObject = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);

/** Just enough structure to show the condition in words; the engine checks the rest and says what to fix. */
function checkShape(c: unknown, path: string): void {
  if (!isObject(c)) throw new DraftError(`${path}: expected an object with "all", "any", "news" or "left", "op", "right".`);
  for (const key of ["all", "any"] as const) {
    if (key in c) {
      const list = c[key];
      if (!Array.isArray(list) || list.length === 0) throw new DraftError(`${path}.${key}: expected a non-empty list of conditions.`);
      list.forEach((item, i) => checkShape(item, `${path}.${key}[${i}]`));
      return;
    }
  }
  if ("news" in c) return;
  if (!isObject(c.left) || !isObject(c.right) || typeof c.op !== "string") {
    throw new DraftError(`${path}: a comparison needs "left" and "right" operands and an "op".`);
  }
}

/** The condition the form describes. Throws DraftError with a reason fit to show next to the form. */
export function draftCondition(draft: RuleDraft): Condition {
  if (draft.type === "news") return { news: {} };
  return draft.json !== null ? jsonCondition(draft.json) : rowsCondition(draft);
}

/** A name in words for a rule left unnamed, e.g. "price crosses above 1.085". */
export function autoName(condition: Condition): string {
  if ("news" in condition) return "News";
  if ("left" in condition) {
    return `${describeOperand(condition.left)} ${describeOperator(condition.op)} ${describeOperand(condition.right)}`;
  }
  const [word, list] = "all" in condition ? [" and ", condition.all] : [" or ", condition.any];
  return list.map(autoName).join(word);
}

const MAX_NAME = 200;

/** The request body for POST /users/{user_id}/rules. */
export function draftRequest(draft: RuleDraft, pendingSymbol = ""): NewRule {
  const symbols = addSymbols(draft.symbols, pendingSymbol);
  if (symbols.length === 0) throw new DraftError("Add at least one symbol, like BTC/USD or AAPL.");
  const condition = draftCondition(draft);
  let name = draft.name.trim();
  if (!name) {
    try {
      name = autoName(condition);
    } catch {
      name = ""; // a hand-written condition the words don't cover; the engine names it
    }
  }
  if (name.length > MAX_NAME) name = `${name.slice(0, MAX_NAME - 1)}…`;
  return name ? { name, symbols, condition } : { symbols, condition };
}

/** "btc/usd, aapl" → ["BTC/USD", "AAPL"], added to `current` without duplicates. EVAL: names keep their case. */
export function addSymbols(current: string[], text: string): string[] {
  const out = [...current];
  for (const part of text.split(/[\s,;]+/)) {
    if (!part) continue;
    const symbol = /^eval:/i.test(part) ? `EVAL:${part.slice(5)}` : part.toUpperCase();
    if (!out.includes(symbol)) out.push(symbol);
  }
  return out;
}

export type DraftKind = "stream" | "daily" | "mixed" | "news";

/** How the engine will evaluate the rows: on the stream, once a day, or rejected as a mix. */
export function draftKind(draft: RuleDraft): DraftKind {
  if (draft.type === "news") return "news";
  let daily = false;
  let intraday = false;
  for (const r of draft.rows) {
    for (const o of [r.left, r.right]) {
      if (o.kind === "field" || (o.kind === "indicator" && o.interval === "1day")) daily = true;
      if (o.kind === "indicator" && o.interval !== "1day") intraday = true;
    }
  }
  if (daily && intraday) return "mixed";
  return daily ? "daily" : "stream";
}

/** Rows for a condition the builder can show (one comparison, or one flat all/any of them), else null. */
export function conditionRows(c: Condition): Pick<RuleDraft, "match" | "rows"> | null {
  const list = "all" in c ? c.all : "any" in c ? c.any : "left" in c ? [c] : null;
  if (!list || list.length === 0) return null;
  const rows: RowDraft[] = [];
  for (const item of list) {
    if (!("left" in item) || !OPERATORS.includes(item.op as (typeof OPERATORS)[number])) return null;
    const left = operandDraft(item.left);
    const right = operandDraft(item.right);
    if (!left || !right) return null;
    rows.push(row({ left, op: item.op, right }));
  }
  return { match: "any" in c ? "any" : "all", rows };
}

const INTERVAL_SET = new Set(["1min", "5min", "1h", "1day"]);

function operandDraft(o: Operand): OperandDraft | null {
  const keys = Object.keys(o);
  if (keys.length !== 1) return null;
  if ("price" in o) return operand("price");
  if ("value" in o && typeof o.value === "number") return operand("value", { value: String(o.value) });
  if ("field" in o && typeof o.field === "string") return operand("field", { field: o.field });
  if ("indicator" in o && typeof o.indicator === "object" && o.indicator !== null) {
    const { name, interval, output, ...rest } = o.indicator as Record<string, unknown>;
    if (typeof name !== "string" || typeof interval !== "string" || !INTERVAL_SET.has(interval)) return null;
    const known = (STREAM_INDICATORS as readonly string[]).includes(name);
    const base = withIndicator(operand("indicator", { interval: interval as Interval }), known ? name : OTHER_INDICATOR);
    const params = { ...base.params };
    for (const [k, v] of Object.entries(rest)) {
      if (typeof v !== "number") return null;
      params[k] = String(v);
    }
    // A parameter the JSON leaves out takes the API's default, so blank it rather than show ours.
    for (const k of Object.keys(params)) if (!(k in rest)) params[k] = "";
    return {
      ...base,
      interval: interval as Interval,
      customName: known ? "" : name,
      params,
      output: typeof output === "string" ? output : base.output,
    };
  }
  return null;
}
