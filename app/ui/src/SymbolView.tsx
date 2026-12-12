import { useMemo } from "react";
import { INTERVALS, type Interval, type Rule } from "./api";
import { CandleChart, type ChartMarker } from "./CandleChart";
import { INTERVAL_SECONDS, placeSignal, toSeconds, type Placement } from "./markers";
import { firedAt } from "./SignalFeed";
import { formatTime } from "./time";
import { useCandles } from "./useCandles";
import type { SeenSignal } from "./useDesk";

const MAX_MARKERS = 500;

const PLACED_NOTES: Record<Exclude<Placement["where"], "bar">, (interval: Interval) => string> = {
  late: (i) =>
    `in a ${i} candle Twelve Data hasn't published yet. It's marked on the latest bar for now; the chart catches up on the next refresh (within 30 s).`,
  before: (i) => `before the first loaded ${i} candle; try a longer interval.`,
  after: (i) => `after the last loaded ${i} candle; the chart catches up on the next refresh (within 30 s).`,
};

interface Props {
  symbol: string;
  interval: Interval;
  alertId: string | null;
  signals: SeenSignal[]; // all loaded signals, newest first
  rules: Map<string, Rule>;
  onInterval: (interval: Interval) => void;
  onSignal: (signal: SeenSignal) => void;
  onBack: () => void;
}

/** One symbol's candles with this user's signals on it. */
export function SymbolView({ symbol, interval, alertId, signals, rules, onInterval, onSignal, onBack }: Props) {
  const { candles, error, loading } = useCandles(symbol, interval);
  const intervals = symbol.startsWith("EVAL:") ? INTERVALS.filter((i) => i !== "1day") : INTERVALS;

  const mine = useMemo(() => signals.filter((s) => s.symbol === symbol), [signals, symbol]);
  const focusedSignal = alertId === null ? undefined : mine.find((s) => s.alert_id === alertId);

  const { markers, focus, placed } = useMemo(() => {
    const bars = (candles ?? []).map((k) => toSeconds(k.time));
    const out: ChartMarker[] = [];
    let focus: number | null = null;
    let placed: Placement["where"] | null = null; // where the focused signal went
    for (const s of mine.slice(0, MAX_MARKERS)) {
      const at = placeSignal(bars, toSeconds(s.triggered_at), INTERVAL_SECONDS[interval]);
      const focused = s.alert_id === alertId;
      if (focused) placed = at.where;
      if (at.time === null) continue;
      if (focused) focus = at.time;
      const name = rules.get(s.rule_id)?.name ?? "Deleted rule";
      out.push({ time: at.time, text: at.where === "late" ? `${name} (fired after this bar)` : name, focused });
    }
    return { markers: out, focus, placed };
  }, [candles, mine, interval, alertId, rules]);

  let status: string | null = null;
  if (error) status = error;
  else if (candles === null) status = `Loading ${interval} candles…`;
  else if (candles.length === 0) status = `No ${interval} candles for ${symbol} yet.`;

  return (
    <main className="symbol-view">
      <div className="section-head">
        <button type="button" className="back" onClick={onBack} aria-keyshortcuts="Escape">
          ← Desk
        </button>
        <h2>{symbol}</h2>
        <fieldset className="windows" aria-label="Candle interval">
          {intervals.map((i) => (
            <label key={i}>
              <input type="radio" name="interval" checked={i === interval} onChange={() => onInterval(i)} />
              {i}
            </label>
          ))}
        </fieldset>
        <span className="muted chart-meta" aria-live="polite">
          {loading && candles !== null ? "Updating…" : interval === "1day" ? "Daily candles by UTC date · refreshes every 30 s" : "Local time · refreshes every 30 s"}
        </span>
      </div>

      {focusedSignal && (
        <p className="focus-line">
          <b>{rules.get(focusedSignal.rule_id)?.name ?? "Deleted rule"}</b> fired {firedAt(focusedSignal, rules.get(focusedSignal.rule_id))}
          {candles && candles.length > 0 && placed && placed !== "bar" && (
            <span className="muted"> — {PLACED_NOTES[placed](interval)}</span>
          )}
        </p>
      )}

      <div className="chart-frame">
        <CandleChart
          candles={candles ?? []}
          interval={interval}
          markers={markers}
          focus={focus}
          label={`${symbol} ${interval} candlestick chart with ${markers.length} signal markers`}
        />
        {status && (
          <p className={error ? "chart-status error" : "chart-status"} role={error ? "alert" : "status"}>
            {status}
          </p>
        )}
      </div>

      <SignalList signals={mine} rules={rules} alertId={alertId} onSignal={onSignal} />
    </main>
  );
}

interface ListProps {
  signals: SeenSignal[];
  rules: Map<string, Rule>;
  alertId: string | null;
  onSignal: (s: SeenSignal) => void;
}

function SignalList({ signals, rules, alertId, onSignal }: ListProps) {
  return (
    <section aria-labelledby="symbol-signals" className="symbol-signals">
      <h3 id="symbol-signals">
        Signals on this symbol <span className="count">{signals.length.toLocaleString("en-US")}</span>
      </h3>
      {signals.length === 0 ? (
        <p className="empty">No signals for this symbol in the chosen period.</p>
      ) : (
        <ul>
          {signals.slice(0, 50).map((s) => (
            <li key={s.alert_id}>
              <button
                type="button"
                aria-current={s.alert_id === alertId ? "true" : undefined}
                onClick={() => onSignal(s)}
                title={`Fired ${formatTime(s.triggered_at)}`}
              >
                <span className="time">{firedAt(s, rules.get(s.rule_id))}</span>
                <span>{rules.get(s.rule_id)?.name ?? "Deleted rule"}</span>
              </button>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
