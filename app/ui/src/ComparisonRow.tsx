import type { ReactNode } from "react";
import { INTERVALS, type Interval } from "./api";
import { describeOperator } from "./describe";
import {
  OPERATORS,
  OTHER_INDICATOR,
  OUTPUTS,
  STREAM_INDICATORS,
  operand,
  withIndicator,
  type OperandDraft,
  type OperandKind,
  type RowDraft,
} from "./ruleDraft";

const KINDS: [OperandKind, string][] = [
  ["price", "Price"],
  ["indicator", "Indicator"],
  ["value", "Number"],
  ["field", "Fundamentals"],
];

const OPERATOR_HINTS: Record<string, string> = {
  gt: "> greater than",
  gte: "≥ at least",
  lt: "< less than",
  lte: "≤ at most",
};

const INDICATOR_LABELS: Record<string, string> = {
  sma: "SMA",
  ema: "EMA",
  rsi: "RSI",
  macd: "MACD",
  bbands: "Bollinger Bands",
  roc: "ROC (% change)",
};

const PARAM_LABELS: Record<string, string> = {
  time_period: "Period",
  fast_period: "Fast",
  slow_period: "Slow",
  signal_period: "Signal",
  sd: "Std dev",
};

const OUTPUT_LABELS: Record<string, string> = {
  macd: "MACD line",
  macd_signal: "Signal line",
  macd_hist: "Histogram",
  upper_band: "Upper band",
  middle_band: "Middle band",
  lower_band: "Lower band",
};

interface RowProps {
  row: RowDraft;
  index: number;
  count: number;
  onChange: (row: RowDraft) => void;
  onRemove: () => void;
}

/** One comparison: left operand, operator, right operand. */
export function ComparisonRow({ row, index, count, onChange, onRemove }: RowProps) {
  const label = `Comparison ${index + 1}`;
  return (
    <fieldset className="comparison-row" aria-label={label}>
      <OperandFields side="Left side" value={row.left} onChange={(left) => onChange({ ...row, left })} />
      <Field label="Operator">
        <select value={row.op} onChange={(e) => onChange({ ...row, op: e.target.value })}>
          {OPERATORS.map((op) => (
            <option key={op} value={op}>
              {OPERATOR_HINTS[op] ?? describeOperator(op)}
            </option>
          ))}
        </select>
      </Field>
      <OperandFields side="Right side" value={row.right} onChange={(right) => onChange({ ...row, right })} />
      {count > 1 && (
        <button type="button" className="remove-row" aria-label={`Remove comparison ${index + 1}`} onClick={onRemove}>
          ×
        </button>
      )}
    </fieldset>
  );
}

function Field({ label, children, wide }: { label: string; children: ReactNode; wide?: boolean }) {
  return (
    <label className={wide ? "field wide" : "field"}>
      <span>{label}</span>
      {children}
    </label>
  );
}

interface OperandProps {
  side: string;
  value: OperandDraft;
  onChange: (o: OperandDraft) => void;
}

function OperandFields({ side, value: o, onChange }: OperandProps) {
  const setKind = (kind: OperandKind) => {
    if (kind !== o.kind) onChange(kind === "indicator" ? operand("indicator") : { ...o, kind });
  };
  return (
    <div className="operand" role="group" aria-label={side}>
      <Field label={side === "Left side" ? "Left" : "Right"}>
        <select aria-label="Kind" value={o.kind} onChange={(e) => setKind(e.target.value as OperandKind)}>
          {KINDS.map(([k, text]) => (
            <option key={k} value={k}>
              {text}
            </option>
          ))}
        </select>
      </Field>
      {o.kind === "value" && (
        <Field label="Number">
          <input
            className="number"
            inputMode="decimal"
            placeholder="e.g. 1.085"
            value={o.value}
            onChange={(e) => onChange({ ...o, value: e.target.value })}
          />
        </Field>
      )}
      {o.kind === "field" && (
        <Field label="Path" wide>
          <input
            placeholder="earnings.earnings.0.surprise_prc"
            spellCheck={false}
            value={o.field}
            onChange={(e) => onChange({ ...o, field: e.target.value })}
          />
        </Field>
      )}
      {o.kind === "indicator" && <IndicatorFields value={o} onChange={onChange} />}
    </div>
  );
}

function IndicatorFields({ value: o, onChange }: { value: OperandDraft; onChange: (o: OperandDraft) => void }) {
  const other = o.name === OTHER_INDICATOR;
  const outputs = OUTPUTS[o.name];
  return (
    <>
      <Field label="Indicator">
        <select value={o.name} onChange={(e) => onChange(withIndicator(o, e.target.value))}>
          {STREAM_INDICATORS.map((n) => (
            <option key={n} value={n}>
              {INDICATOR_LABELS[n]}
            </option>
          ))}
          <option value={OTHER_INDICATOR}>Other (daily)…</option>
        </select>
      </Field>
      {other && (
        <Field label="Twelve Data name">
          <input
            className="short"
            placeholder="adx"
            spellCheck={false}
            value={o.customName}
            onChange={(e) => onChange({ ...o, customName: e.target.value })}
          />
        </Field>
      )}
      <Field label="Interval">
        <select value={o.interval} onChange={(e) => onChange({ ...o, interval: e.target.value as Interval })}>
          {(other ? (["1day"] as const) : INTERVALS).map((i) => (
            <option key={i} value={i}>
              {i}
            </option>
          ))}
        </select>
      </Field>
      {Object.entries(o.params).map(([key, v]) => (
        <Field key={key} label={PARAM_LABELS[key] ?? key}>
          <input
            className="param"
            inputMode="numeric"
            placeholder="default"
            value={v}
            onChange={(e) => onChange({ ...o, params: { ...o.params, [key]: e.target.value } })}
          />
        </Field>
      ))}
      {outputs && (
        <Field label="Output">
          <select value={o.output} onChange={(e) => onChange({ ...o, output: e.target.value })}>
            {outputs.map((out) => (
              <option key={out} value={out}>
                {OUTPUT_LABELS[out] ?? out}
              </option>
            ))}
          </select>
        </Field>
      )}
    </>
  );
}
