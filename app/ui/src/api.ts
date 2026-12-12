// Typed client for the engine's read endpoints. Shapes follow GET /openapi.json.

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

async function get<T>(path: string, abort: AbortSignal): Promise<T> {
  const res = await fetch(path, { signal: abort, headers: { Accept: "application/json" } });
  if (!res.ok) {
    const body = (await res.json().catch(() => null)) as { error?: string } | null;
    throw new Error(body?.error ?? `The engine answered ${res.status}`);
  }
  return (await res.json()) as T;
}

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
