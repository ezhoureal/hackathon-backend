import { useCallback, useEffect, useMemo, useState, type ReactNode } from "react";
import { deleteRule, errorText, type Interval, type Rule } from "./api";
import { RuleForm } from "./RuleForm";
import { applyEdits, useRuleEdits, type RuleEdits } from "./ruleEdits";
import { emptyDraft, type RuleDraft } from "./ruleDraft";
import { RuleList, type Activity } from "./RuleList";
import { symbolRoute as routeFor, useRoute, type Route } from "./route";
import { SignalFeed } from "./SignalFeed";
import { SymbolView } from "./SymbolView";
import { useDesk, type SeenSignal } from "./useDesk";

const HOUR = 3_600_000;
const WINDOWS = [
  { label: "24 hours", ms: 24 * HOUR },
  { label: "7 days", ms: 7 * 24 * HOUR },
  { label: "All", ms: null },
];

const typing = (t: EventTarget | null) =>
  t instanceof HTMLElement && (t.isContentEditable || ["INPUT", "TEXTAREA", "SELECT"].includes(t.tagName));

export function Desk({ user, onSwitchUser }: { user: string; onSwitchUser: () => void }) {
  const [windowMs, setWindowMs] = useState<number | null>(24 * HOUR);
  const [filter, setFilter] = useState("");
  const [selected, setSelected] = useState<string | null>(null); // rule ID
  const { route, go, back } = useRoute();
  const [drawer, setDrawer] = useState(false);
  const [draft, setDraft] = useState<RuleDraft>(emptyDraft);
  const [fresh, setFresh] = useState<string | null>(null);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const { edits, added, removing, restore, prune } = useRuleEdits();

  const closeDrawer = useCallback(() => {
    setDrawer(false);
    requestAnimationFrame(() => document.getElementById("new-rule-button")?.focus());
  }, []);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey) return;
      if (e.key === "Escape") {
        if (drawer) closeDrawer();
        else if (route.view === "symbol") back();
      } else if ((e.key === "n" || e.key === "N") && !typing(e.target) && !drawer && route.view === "desk") {
        e.preventDefault();
        setDrawer(true);
      }
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [drawer, route.view, back, closeDrawer]);

  const onCreated = (rule: Rule) => {
    added(rule);
    setFresh(rule.rule_id);
    setDraft(emptyDraft());
    setFilter(""); // so the new rule is in view
    closeDrawer();
  };

  const onDelete = async (rule: Rule) => {
    setDeleteError(null);
    removing(rule.rule_id);
    try {
      await deleteRule(user, rule.rule_id);
    } catch (e) {
      restore(rule.rule_id);
      setDeleteError(`Couldn't delete “${rule.name}”: ${errorText(e)}`);
    }
  };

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
        route={route}
        go={go}
        back={back}
        edits={edits}
        prune={prune}
        fresh={fresh}
        deleteError={deleteError}
        onDelete={onDelete}
        onNewRule={() => setDrawer(true)}
        drawer={(knownSymbols) =>
          drawer && (
            <RuleForm
              user={user}
              draft={draft}
              knownSymbols={knownSymbols}
              onDraft={setDraft}
              onCreated={onCreated}
              onClose={closeDrawer}
            />
          )
        }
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
  route: Route;
  go: (route: Route, replace?: boolean) => void;
  back: () => void;
  edits: RuleEdits;
  prune: (rules: Rule[]) => void;
  fresh: string | null;
  deleteError: string | null;
  onDelete: (rule: Rule) => void;
  onNewRule: () => void;
  drawer: (knownSymbols: string[]) => ReactNode;
}

function Board(props: BoardProps) {
  const { user, windowMs, filter, selected, onSelect, route, go, back, edits, prune } = props;
  const { rules: polled, signals, error } = useDesk(user, windowMs);

  useEffect(() => {
    if (polled) prune(polled);
  }, [polled, prune]);

  const rules = useMemo(() => (polled ? applyEdits(polled, edits) : null), [polled, edits]);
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

  const knownSymbols = useMemo(() => [...new Set(rules?.flatMap((r) => r.symbols.slice(0, 20)))].slice(0, 200), [rules]);
  const drawer = props.drawer(knownSymbols);

  if (rules === null) {
    return (
      <>
        <p className="notice" role="status">{error ? `${error}. Retrying…` : "Loading rules and signals…"}</p>
        {drawer}
      </>
    );
  }

  const openSignal = (s: SeenSignal, replace = false) => go(routeFor(s.symbol, byId.get(s.rule_id), s.alert_id), replace);
  const errorNotice = error && (
    <p className="notice error" role="alert">
      {error}. Showing the last data received; retrying…
    </p>
  );

  if (route.view === "symbol") {
    return (
      <>
        {errorNotice}
        <SymbolView
          symbol={route.symbol}
          interval={route.interval}
          alertId={route.alert}
          signals={signals}
          rules={byId}
          onInterval={(interval: Interval) => go({ ...route, interval }, true)}
          onSignal={(s) => go({ ...route, alert: s.alert_id }, true)}
          onBack={back}
        />
        {drawer}
      </>
    );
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
      {errorNotice}
      <main className="board">
        <SignalFeed
          signals={shownSignals}
          rules={byId}
          filtered={filter !== "" || selectedRule !== undefined}
          live={error === null}
          selectedRule={selectedRule}
          onClearRule={() => onSelect(null)}
          onOpenSymbol={(s) => openSignal(s)}
        />
        <RuleList
          rules={shownRules}
          total={rules.length}
          activity={activity}
          selected={selectedRule?.rule_id ?? null}
          fresh={props.fresh}
          deleteError={props.deleteError}
          onSelect={(id) => onSelect(id === selected ? null : id)}
          onDelete={props.onDelete}
          onOpenSymbol={(rule, symbol) => go(routeFor(symbol, rule, null))}
          onNewRule={props.onNewRule}
        />
      </main>
      {drawer}
    </>
  );
}
