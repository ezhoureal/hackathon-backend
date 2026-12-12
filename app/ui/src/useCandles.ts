import { useEffect, useState } from "react";
import { ApiError, errorText, fetchCandles, type Candle, type Interval } from "./api";

/**
 * The engine caches candles for 30 s and every uncached load costs API credits, so never ask more
 * often than that, even across interval switches: answers are kept here for the same 30 s.
 */
export const REFRESH_MS = 30_000;

const cache = new Map<string, Candle[]>(); // the last answer for each symbol and interval
const asked = new Map<string, number>(); // when each was last asked for

/** Forgets cached candles (tests). */
export function clearCandleCache() {
  cache.clear();
  asked.clear();
}

export interface CandleState {
  candles: Candle[] | null; // null until the first answer for this symbol and interval
  error: string | null;
  loading: boolean;
}

function explain(e: unknown, symbol: string, interval: Interval): string {
  if (e instanceof ApiError && e.status === 404) return `No ${interval} candles for ${symbol}.`;
  if (e instanceof ApiError && e.status === 503) return "Market data is unavailable right now. Trying again in 30 s.";
  return errorText(e);
}

export function useCandles(symbol: string, interval: Interval): CandleState {
  const key = `${symbol}|${interval}`;
  const [state, setState] = useState<CandleState & { key: string }>(() => initial(key));

  useEffect(() => {
    const abort = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let inFlight = false;
    setState((s) => (s.key === key ? s : initial(key)));

    const load = async () => {
      clearTimeout(timer);
      if (!document.hidden && Date.now() - (asked.get(key) ?? 0) >= REFRESH_MS) {
        asked.set(key, Date.now());
        inFlight = true;
        setState((s) => ({ ...s, loading: true }));
        try {
          const candles = await fetchCandles(symbol, interval, abort.signal);
          cache.set(key, candles);
          setState({ key, candles, error: null, loading: false });
        } catch (e) {
          if (abort.signal.aborted) return;
          // Keeps the last candles; a failure waits the full period too, so errors can't poll fast.
          setState((s) => ({ ...s, error: explain(e, symbol, interval), loading: false }));
        } finally {
          inFlight = false;
        }
      }
      const wait = REFRESH_MS - (Date.now() - (asked.get(key) ?? 0));
      timer = setTimeout(load, Math.max(1_000, wait));
    };

    // Background tabs skip loads; catch up when shown again, if the data is old enough.
    const onVisible = () => {
      if (!document.hidden) void load();
    };
    document.addEventListener("visibilitychange", onVisible);
    void load();
    return () => {
      if (inFlight) asked.delete(key); // left unanswered, so the next view of it may ask again
      abort.abort();
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", onVisible);
    };
  }, [key, symbol, interval]);

  return state.key === key ? state : initial(key);
}

function initial(key: string): CandleState & { key: string } {
  const candles = cache.get(key) ?? null;
  return { key, candles, error: null, loading: candles === null };
}
