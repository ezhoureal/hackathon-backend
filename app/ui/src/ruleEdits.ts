import { useCallback, useState } from "react";
import type { Rule } from "./api";

/**
 * Rules created or deleted on this page that the last poll may not reflect yet. They are laid over
 * the polled list so a change shows at once instead of after the next 10 s rules poll.
 */
export interface RuleEdits {
  added: Rule[];
  removed: ReadonlySet<string>; // rule IDs
}

export const NO_EDITS: RuleEdits = { added: [], removed: new Set() };

/** The polled rules with this page's edits applied, oldest first like the API. */
export function applyEdits(rules: Rule[], edits: RuleEdits): Rule[] {
  const known = new Set(rules.map((r) => r.rule_id));
  const added = edits.added.filter((r) => !known.has(r.rule_id));
  const all = added.length > 0 ? [...rules, ...added] : rules;
  return edits.removed.size > 0 ? all.filter((r) => !edits.removed.has(r.rule_id)) : all;
}

/** Drops edits the polled list already shows. Returns `edits` itself when nothing changes. */
export function pruneEdits(rules: Rule[], edits: RuleEdits): RuleEdits {
  const known = new Set(rules.map((r) => r.rule_id));
  const added = edits.added.filter((r) => !known.has(r.rule_id));
  const removed = new Set([...edits.removed].filter((id) => known.has(id)));
  if (added.length === edits.added.length && removed.size === edits.removed.size) return edits;
  return { added, removed };
}

export function useRuleEdits() {
  const [edits, setEdits] = useState<RuleEdits>(NO_EDITS);
  const added = useCallback((rule: Rule) => setEdits((e) => ({ ...e, added: [...e.added, rule] })), []);
  const removing = useCallback(
    (id: string) => setEdits((e) => ({ ...e, removed: new Set(e.removed).add(id) })),
    [],
  );
  const restore = useCallback(
    (id: string) =>
      setEdits((e) => {
        const removed = new Set(e.removed);
        removed.delete(id);
        return { ...e, removed };
      }),
    [],
  );
  const prune = useCallback((rules: Rule[]) => setEdits((e) => pruneEdits(rules, e)), []);
  return { edits, added, removing, restore, prune };
}
