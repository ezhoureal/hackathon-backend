import { useCallback, useEffect, useState } from "react";
import { INTERVALS, type Interval, type Rule } from "./api";

// The view lives in the query string of "/" (for example /?symbol=BTC%2FUSD&interval=1min&alert=a_1),
// so a reload, a shared link and back/forward all land on the same view. The engine serves the app
// for "/" whatever the query.

export type Route =
  | { view: "desk" }
  | { view: "symbol"; symbol: string; interval: Interval; alert: string | null };

const isInterval = (s: string | null): s is Interval => INTERVALS.includes(s as Interval);

export function parseRoute(search: string): Route {
  const q = new URLSearchParams(search);
  const symbol = q.get("symbol")?.trim();
  if (!symbol) return { view: "desk" };
  const interval = q.get("interval");
  return { view: "symbol", symbol, interval: isInterval(interval) ? interval : "1min", alert: q.get("alert") };
}

/** The symbol view for a chart link: daily candles for a daily rule, else 1min. EVAL: symbols have intraday candles only. */
export function symbolRoute(symbol: string, rule: Rule | undefined, alert: string | null): Route {
  const interval = rule?.kind === "daily" && !symbol.startsWith("EVAL:") ? "1day" : "1min";
  return { view: "symbol", symbol, interval, alert };
}

export function routeURL(route: Route): string {
  if (route.view === "desk") return location.pathname;
  const q = new URLSearchParams({ symbol: route.symbol, interval: route.interval });
  if (route.alert) q.set("alert", route.alert);
  return `${location.pathname}?${q}`;
}

/** Marks history entries this page pushed, so "back to the desk" can step back instead of adding one. */
const PUSHED = "alert-engine.pushed";

export function useRoute() {
  const [route, setRoute] = useState(() => parseRoute(location.search));

  useEffect(() => {
    const onPop = () => setRoute(parseRoute(location.search));
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  /** Opens a view. `replace` changes the current history entry, for adjustments like the interval. */
  const go = useCallback((next: Route, replace = false) => {
    if (replace) history.replaceState(history.state, "", routeURL(next));
    else history.pushState({ [PUSHED]: true }, "", routeURL(next));
    setRoute(next);
  }, []);

  const back = useCallback(() => {
    if ((history.state as Record<string, unknown> | null)?.[PUSHED]) history.back();
    else go({ view: "desk" });
  }, [go]);

  return { route, go, back };
}
