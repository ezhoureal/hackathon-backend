import { useEffect, useState } from "react";
import { fetchRules, fetchSignals, type Rule, type Signal } from "./api";

const SIGNALS_EVERY = 2_000;
const RULES_EVERY = 10_000;
// Re-read a little of the past on each poll, in case an alert is committed slightly out of order.
const OVERLAP = 5_000;

export interface SeenSignal extends Signal {
  /** When this page received the signal, or 0 if it was there on the first load. */
  arrivedAt: number;
}

export interface DeskState {
  rules: Rule[] | null; // null until the first load
  signals: SeenSignal[]; // newest first
  error: string | null;
}

const time = (s: Signal) => Date.parse(s.detected_at);

/** Adds unseen signals, newest first. Returns `current` itself when there is nothing new. */
export function merge(current: SeenSignal[], incoming: Signal[], arrivedAt: number): SeenSignal[] {
  const known = new Set(current.map((s) => s.alert_id));
  const fresh = incoming.filter((s) => !known.has(s.alert_id)).map((s) => ({ ...s, arrivedAt }));
  if (fresh.length === 0) return current;
  return [...fresh.reverse(), ...current].sort((a, b) => time(b) - time(a));
}

/** Loads a user's rules and signals and keeps them current. Remount it to change the arguments. */
export function useDesk(user: string, windowMs: number | null): DeskState {
  const [state, setState] = useState<DeskState>({ rules: null, signals: [], error: null });

  useEffect(() => {
    const abort = new AbortController();
    const start = windowMs === null ? null : new Date(Date.now() - windowMs).toISOString();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let running = false;
    let rules: Rule[] | null = null;
    let rulesAt = 0;
    let signals: SeenSignal[] = [];

    const load = async () => {
      const first = rules === null;
      const newest = signals[0];
      const since = newest ? new Date(time(newest) - OVERLAP).toISOString() : start;
      const next = merge(signals, await fetchSignals(user, since, abort.signal), first ? 0 : Date.now());

      // A signal from a rule we don't know usually means the rule was just created.
      const ids = new Set(rules?.map((r) => r.rule_id));
      const unknownRule = next.some((s) => s.arrivedAt > rulesAt && !ids.has(s.rule_id));
      if (first || unknownRule || Date.now() - rulesAt >= RULES_EVERY) {
        rules = await fetchRules(user, abort.signal);
        rulesAt = Date.now();
      }
      signals = next;
      setState({ rules, signals, error: null });
    };

    const poll = async () => {
      if (running) return;
      running = true;
      clearTimeout(timer);
      try {
        await load();
      } catch (e) {
        if (abort.signal.aborted) return;
        // fetch reports an unreachable server as a TypeError with a browser-specific message.
        const error = e instanceof TypeError ? "Can't reach the engine" : (e as Error).message;
        setState((s) => ({ ...s, error }));
      } finally {
        running = false;
      }
      if (!abort.signal.aborted) timer = setTimeout(poll, SIGNALS_EVERY);
    };

    // Browsers slow timers in background tabs, so catch up as soon as the tab is shown again.
    const onVisible = () => {
      if (!document.hidden) void poll();
    };
    document.addEventListener("visibilitychange", onVisible);
    void poll();
    return () => {
      abort.abort();
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [user, windowMs]);

  return state;
}
