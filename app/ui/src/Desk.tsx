import { useMemo, useState } from "react";
import type { Rule } from "./api";
import { RuleList, type Activity } from "./RuleList";
import { SignalFeed } from "./SignalFeed";
import { useDesk } from "./useDesk";

const HOUR = 3_600_000;
const WINDOWS = [
  { label: "24 hours", ms: 24 * HOUR },
  { label: "7 days", ms: 7 * 24 * HOUR },
  { label: "All", ms: null },
];

export function Desk({ user, onSwitchUser }: { user: string; onSwitchUser: () => void }) {
  const [windowMs, setWindowMs] = useState<number | null>(24 * HOUR);
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<string | null>(null); // rule ID
  return (
    <div className="desk">
      <header>
        <h1>Alert engine</h1>
        <input
          type="search"
          aria-label="Filter by symbol or rule name"
          placeholder="Filter by symbol or rule name"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
        />
        <fieldset className="windows">
          <legend className="sr-only">Signals from</legend>
          {WINDOWS.map((w) => (
            <label key={w.label}>
              <input type="radio" name="window" checked={w.ms === windowMs} onChange={() => setWindowMs(w.ms)} />
              {w.label}
            </label>
          ))}
        </fieldset>
        <div className="user">
          <span title={user}>{user}</span>
          <button type="button" className="quiet" onClick={onSwitchUser}>
            Switch user
          </button>
        </div>
      </header>
      <Board
        key={String(windowMs)}
        user={user}
        windowMs={windowMs}
        filter={filter.trim().toLowerCase()}
        selected={selected}
        onSelect={setSelected}
      />
    </div>
  );
}

const ruleMatches = (rule: Rule, filter: string) =>
  rule.name.toLowerCase().includes(filter) || rule.symbols.some((s) => s.toLowerCase().includes(filter));

interface BoardProps {
  user: string;
  windowMs: number | null;
  filter: string;
  selected: string | null;
  onSelect: (ruleId: string | null) => void;
}

function Board({ user, windowMs, filter, selected, onSelect }: BoardProps) {
  const { rules, signals, error } = useDesk(user, windowMs);

  const byId = useMemo(() => new Map(rules?.map((r) => [r.rule_id, r])), [rules]);
  const activity = useMemo(() => {
    const out = new Map<string, Activity>();
    for (const s of signals) {
      const a = out.get(s.rule_id);
      if (a) a.count++;
      else out.set(s.rule_id, { count: 1, last: s }); // newest first, so the first one is the last firing
    }
    return out;
  }, [signals]);

  if (rules === null) {
    return <p className="notice" role="status">{error ? `${error}. Retrying…` : "Loading rules and signals…"}</p>;
  }

  // A selected rule can be deleted elsewhere; its filter goes with it.
  const selectedRule = selected === null ? undefined : byId.get(selected);
  const shownRules = rules.filter((r) => ruleMatches(r, filter));
  const shownSignals = signals.filter(
    (s) =>
      (!selectedRule || s.rule_id === selectedRule.rule_id) &&
      (s.symbol.toLowerCase().includes(filter) ||
        (byId.get(s.rule_id)?.name.toLowerCase().includes(filter) ?? false)),
  );

  return (
    <>
      {error && <p className="notice error" role="alert">{error}. Showing the last data received; retrying…</p>}
      <main className="board">
        <SignalFeed
          signals={shownSignals}
          rules={byId}
          filtered={filter !== "" || selectedRule !== undefined}
          live={error === null}
          selectedRule={selectedRule}
          onClearRule={() => onSelect(null)}
        />
        <RuleList
          rules={shownRules}
          total={rules.length}
          activity={activity}
          selected={selectedRule?.rule_id ?? null}
          onSelect={(id) => onSelect(id === selected ? null : id)}
        />
      </main>
    </>
  );
}
