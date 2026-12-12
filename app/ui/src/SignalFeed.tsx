import { useState } from "react";
import type { Rule } from "./api";
import { describeLabel, formatNumber } from "./describe";
import { formatCandleDate, formatTime, isMidnightUTC } from "./time";
import type { SeenSignal } from "./useDesk";

const PAGE = 200;
const HIGHLIGHT_MS = 4_000;

interface Props {
  signals: SeenSignal[];
  rules: Map<string, Rule>;
  filtered: boolean;
  live: boolean;
  selectedRule: Rule | undefined;
  onClearRule: () => void;
  onOpenSymbol: (signal: SeenSignal) => void;
}

export function SignalFeed({ signals, rules, filtered, live, selectedRule, onClearRule, onOpenSymbol }: Props) {
  const [limit, setLimit] = useState(PAGE);
  return (
    <section aria-labelledby="signals-title" className="signals">
      <div className="section-head">
        <h2 id="signals-title">
          Signals <span className="count">{signals.length.toLocaleString("en-US")}</span>
        </h2>
        {selectedRule && (
          <button type="button" className="chip" onClick={onClearRule}>
            {selectedRule.name} <span aria-hidden="true">×</span>
            <span className="sr-only">Show signals from all rules</span>
          </button>
        )}
        <span className={live ? "live" : "live off"}>{live ? "Live" : "Reconnecting"}</span>
      </div>
      {signals.length === 0 ? (
        <p className="empty">
          {filtered
            ? "No signals match this filter in the chosen period."
            : "No signals in the chosen period. New ones appear here as rules fire."}
        </p>
      ) : (
        <div className="table-scroll">
          <table>
            <thead>
              <tr>
                <th scope="col">Fired</th>
                <th scope="col">Symbol</th>
                <th scope="col">Rule</th>
                <th scope="col">Values when it fired</th>
              </tr>
            </thead>
            <tbody>
              {signals.slice(0, limit).map((s) => (
                <SignalRow key={s.alert_id} signal={s} rule={rules.get(s.rule_id)} onOpen={() => onOpenSymbol(s)} />
              ))}
            </tbody>
          </table>
        </div>
      )}
      {signals.length > limit && (
        <button type="button" className="more" onClick={() => setLimit(limit + PAGE)}>
          Show {Math.min(PAGE, signals.length - limit)} older signals
        </button>
      )}
    </section>
  );
}

interface RowProps {
  signal: SeenSignal;
  rule: Rule | undefined;
  onOpen: () => void;
}

function SignalRow({ signal, rule, onOpen }: RowProps) {
  const isNew = Date.now() - signal.arrivedAt < HIGHLIGHT_MS;
  return (
    <tr className={isNew ? "new" : undefined}>
      <td className="time">
        <time dateTime={signal.triggered_at} title={`Fired ${signal.triggered_at}\nDetected ${signal.detected_at}`}>
          {firedAt(signal, rule)}
        </time>
      </td>
      <th scope="row">
        <button type="button" className="symbol-link" title={`Open the ${signal.symbol} chart at this signal`} onClick={onOpen}>
          {signal.symbol}
        </button>
      </th>
      <td className={rule ? undefined : "muted"}>{rule?.name ?? "Deleted rule"}</td>
      <td>
        <Values values={signal.values ?? {}} />
      </td>
    </tr>
  );
}

export function firedAt(signal: SeenSignal, rule: Rule | undefined): string {
  // Without the rule, a time of exactly midnight UTC is the only sign of a daily candle.
  const daily = rule?.kind ? rule.kind === "daily" : isMidnightUTC(signal.triggered_at);
  return daily ? formatCandleDate(signal.triggered_at) : formatTime(signal.triggered_at);
}

function Values({ values }: { values: Record<string, unknown> }) {
  if (typeof values.title === "string") return <>{values.title}</>; // a news item
  return (
    <dl className="values">
      {Object.entries(values).map(([label, v]) => (
        <div key={label}>
          <dt>{describeLabel(label)}</dt>
          <dd>{typeof v === "number" ? formatNumber(v) : String(v)}</dd>
        </div>
      ))}
    </dl>
  );
}
