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
  onSelect: (ruleId: string) => void;
}

export function RuleList({ rules, total, activity, selected, onSelect }: Props) {
  return (
    <section aria-labelledby="rules-title" className="rules">
      <div className="section-head">
        <h2 id="rules-title">
          Active rules <span className="count">{rules.length.toLocaleString("en-US")}</span>
        </h2>
      </div>
      {rules.length === 0 && (
        <p className="empty">
          {total === 0 ? "No rules yet. Rules created through the API appear here." : "No rules match this filter."}
        </p>
      )}
      <ul>
        {rules.map((r) => (
          <RuleItem
            key={r.rule_id}
            rule={r}
            activity={activity.get(r.rule_id)}
            selected={r.rule_id === selected}
            onSelect={() => onSelect(r.rule_id)}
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
  onSelect: () => void;
}

function RuleItem({ rule, activity, selected, onSelect }: ItemProps) {
  const hidden = rule.symbols.length - MAX_SYMBOLS;
  return (
    <li className={selected ? "rule selected" : "rule"}>
      <div className="rule-head">
        <h3>
          <button type="button" aria-pressed={selected} title="Show only this rule's signals" onClick={onSelect}>
            {rule.name}
          </button>
        </h3>
        {rule.kind && <span className="kind">{rule.kind}</span>}
      </div>
      <p className="symbols">
        {rule.symbols.slice(0, MAX_SYMBOLS).join(", ")}
        {hidden > 0 && ` and ${hidden.toLocaleString("en-US")} more`}
      </p>
      <ConditionView condition={rule.condition} />
      <p className="activity">
        {activity ? `Fired ${activity.count}×, last ${firedAt(activity.last, rule)}` : "Not fired in this period"}
      </p>
    </li>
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
