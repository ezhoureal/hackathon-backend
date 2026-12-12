import { useState } from "react";
import type { Condition, Rule } from "./api";
import { describeOperand, describeOperator } from "./describe";
import { firedAt } from "./SignalFeed";
import type { SeenSignal } from "./useDesk";

const MAX_SYMBOLS = 8; // a rule can have thousands

export interface Activity {
  count: number;
  last: SeenSignal;
}

interface Props {
  rules: Rule[];
  total: number;
  activity: Map<string, Activity>;
  selected: string | null;
  fresh: string | null; // a rule just created on this page, highlighted once
  deleteError: string | null;
  onSelect: (ruleId: string) => void;
  onDelete: (rule: Rule) => void;
  onOpenSymbol: (rule: Rule, symbol: string) => void;
  onNewRule: () => void;
}

export function RuleList(props: Props) {
  const { rules, total, activity, selected, fresh, deleteError, onSelect, onDelete, onOpenSymbol, onNewRule } = props;
  return (
    <section aria-labelledby="rules-title" className="rules">
      <div className="section-head">
        <h2 id="rules-title">
          Active rules <span className="count">{rules.length.toLocaleString("en-US")}</span>
        </h2>
        <button type="button" id="new-rule-button" className="primary small" onClick={onNewRule} aria-keyshortcuts="N">
          New rule
        </button>
      </div>
      {deleteError && (
        <p className="notice error" role="alert">
          {deleteError}
        </p>
      )}
      {rules.length === 0 && (
        <p className="empty">
          {total === 0 ? (
            <>
              No rules yet.{" "}
              <button type="button" className="quiet" onClick={onNewRule}>
                Create your first rule
              </button>
            </>
          ) : (
            "No rules match this filter."
          )}
        </p>
      )}
      <ul>
        {rules.map((r) => (
          <RuleItem
            key={r.rule_id}
            rule={r}
            activity={activity.get(r.rule_id)}
            selected={r.rule_id === selected}
            fresh={r.rule_id === fresh}
            onSelect={() => onSelect(r.rule_id)}
            onDelete={() => onDelete(r)}
            onOpenSymbol={(symbol) => onOpenSymbol(r, symbol)}
          />
        ))}
      </ul>
    </section>
  );
}

interface ItemProps {
  rule: Rule;
  activity: Activity | undefined;
  selected: boolean;
  fresh: boolean;
  onSelect: () => void;
  onDelete: () => void;
  onOpenSymbol: (symbol: string) => void;
}

function RuleItem({ rule, activity, selected, fresh, onSelect, onDelete, onOpenSymbol }: ItemProps) {
  const hidden = rule.symbols.length - MAX_SYMBOLS;
  const className = ["rule", selected && "selected", fresh && "fresh"].filter(Boolean).join(" ");
  return (
    <li className={className}>
      <div className="rule-head">
        <h3>
          <button type="button" aria-pressed={selected} title="Show only this rule's signals" onClick={onSelect}>
            {rule.name}
          </button>
        </h3>
        {rule.kind && <span className="kind">{rule.kind}</span>}
        <DeleteButton name={rule.name} onDelete={onDelete} />
      </div>
      <p className="symbols">
        {rule.symbols.slice(0, MAX_SYMBOLS).map((s, i) => (
          <span key={s}>
            {i > 0 && ", "}
            <button type="button" className="symbol-link" title={`Open the ${s} chart`} onClick={() => onOpenSymbol(s)}>
              {s}
            </button>
          </span>
        ))}
        {hidden > 0 && ` and ${hidden.toLocaleString("en-US")} more`}
      </p>
      <ConditionView condition={rule.condition} />
      <p className="activity">
        {activity ? `Fired ${activity.count}×, last ${firedAt(activity.last, rule)}` : "Not fired in this period"}
      </p>
    </li>
  );
}

/** Delete, then an inline "Delete? Yes / No" so a stray click can't remove a rule. */
function DeleteButton({ name, onDelete }: { name: string; onDelete: () => void }) {
  const [asking, setAsking] = useState(false);
  if (!asking) {
    return (
      <button type="button" className="delete" aria-label={`Delete ${name}`} onClick={() => setAsking(true)}>
        Delete
      </button>
    );
  }
  return (
    <span
      className="confirm"
      role="group"
      aria-label={`Delete ${name}?`}
      onKeyDown={(e) => e.key === "Escape" && (e.stopPropagation(), setAsking(false))}
    >
      Delete?
      <button type="button" className="danger" autoFocus onClick={onDelete}>
        Yes
      </button>
      <button type="button" onClick={() => setAsking(false)}>
        No
      </button>
    </span>
  );
}

export function ConditionView({ condition }: { condition: Condition }) {
  if ("news" in condition) return <p className="comparison">Any new press release</p>;
  if ("left" in condition) {
    return (
      <p className="comparison">
        {describeOperand(condition.left)} <b>{describeOperator(condition.op)}</b> {describeOperand(condition.right)}
      </p>
    );
  }
  const [title, children] = "all" in condition ? ["All of", condition.all] : ["Any of", condition.any];
  if (children.length === 1) return <ConditionView condition={children[0]!} />;
  return (
    <div className="group">
      <p>{title}</p>
      <ul>
        {children.map((c, i) => (
          <li key={i}>
            <ConditionView condition={c} />
          </li>
        ))}
      </ul>
    </div>
  );
}
