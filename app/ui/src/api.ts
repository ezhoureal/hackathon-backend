// Typed client for the engine's API. Shapes follow GET /openapi.json.

export type Operand = Record<string, unknown>;

export type Condition =
  | { all: Condition[] }
  | { any: Condition[] }
  | { news: object }
  | { left: Operand; op: string; right: Operand };

export interface Rule {
  rule_id: string;
  name: string;
  symbols: string[];
  kind?: string; // "stream", "daily" or "news"
  condition: Condition;
  created_at: string;
}

/** A signal is one firing of a rule; the API calls it an alert. */
export interface Signal {
  alert_id: string;
  rule_id: string;
  symbol: string;
  triggered_at: string;
  detected_at: string;
  values: Record<string, unknown> | null;
}

// The engine's maximum. One daily run can write thousands of alerts with the same detected_at,
// and paging by time cannot step past a full page of those, so ask for as many as allowed.
const PAGE = 10_000;

/** A failed request. `message` is the engine's own reason when it gave one. */
export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message);
  }
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers: Record<string, string> = { Accept: "application/json" };
  if (init.body !== undefined) headers["Content-Type"] = "application/json";
  const res = await fetch(path, { ...init, headers });
  if (!res.ok) {
    const body = (await res.json().catch(() => null)) as { error?: string } | null;
    throw new ApiError(body?.error ?? `The engine answered ${res.status}`, res.status);
  }
  return (await res.json()) as T;
}

const get = <T>(path: string, abort: AbortSignal) => request<T>(path, { signal: abort });

/** fetch reports an unreachable server as a TypeError with a browser-specific message. */
export const errorText = (e: unknown) =>
  e instanceof TypeError ? "Can't reach the engine" : e instanceof Error ? e.message : String(e);

const userPath = (user: string) => `/users/${encodeURIComponent(user)}`;

export async function fetchRules(user: string, abort: AbortSignal): Promise<Rule[]> {
  return (await get<{ rules: Rule[] }>(`${userPath(user)}/rules`, abort)).rules;
}

/** Every signal detected at or after `since` (all of them if null), oldest first. */
export async function fetchSignals(
  user: string,
  since: string | null,
  abort: AbortSignal,
): Promise<Signal[]> {
  const found = new Map<string, Signal>();
  for (let cursor = since; ; ) {
    const query = new URLSearchParams({ limit: String(PAGE) });
    if (cursor) query.set("since", cursor);
    const { alerts } = await get<{ alerts: Signal[] }>(`${userPath(user)}/alerts?${query}`, abort);
    const before = found.size;
    for (const a of alerts) found.set(a.alert_id, a);
    const last = alerts.at(-1);
    if (!last || alerts.length < PAGE || found.size === before) return [...found.values()];
    cursor = last.detected_at;
  }
}

export interface NewRule {
  name?: string;
  symbols: string[];
  condition: Condition;
}

/** Creates a rule. A 400 carries the engine's reason, which names the JSON path and the fix. */
export const createRule = (user: string, rule: NewRule) =>
  request<Rule>(`${userPath(user)}/rules`, { method: "POST", body: JSON.stringify(rule) });

export async function deleteRule(user: string, ruleId: string): Promise<void> {
  try {
    await request(`${userPath(user)}/rules/${encodeURIComponent(ruleId)}`, { method: "DELETE" });
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return; // already gone, which is what we wanted
    throw e;
  }
}

export const INTERVALS = ["1min", "5min", "1h", "1day"] as const;
export type Interval = (typeof INTERVALS)[number];

export interface Candle {
  time: string;
  open: number;
  high: number;
  low: number;
  close: number;
  volume: number;
}

/** OHLC candles, oldest first. The engine caches each symbol/interval/size for 30 s; uncached loads cost API credits. */
export async function fetchCandles(
  symbol: string,
  interval: Interval,
  abort: AbortSignal,
  outputsize = 300,
): Promise<Candle[]> {
  const query = new URLSearchParams({ symbol, interval, outputsize: String(outputsize) });
  return (await get<{ candles: Candle[] }>(`/candles?${query}`, abort)).candles;
}
