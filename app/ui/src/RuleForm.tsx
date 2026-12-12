import { useEffect, useRef, useState, type FormEvent } from "react";
import { createRule, errorText, type Condition, type Rule } from "./api";
import { ComparisonRow } from "./ComparisonRow";
import { ConditionView } from "./RuleList";
import {
  DraftError,
  conditionRows,
  draftCondition,
  draftKind,
  draftRequest,
  emptyDraft,
  operand,
  row,
  type RuleDraft,
} from "./ruleDraft";
import { SymbolInput } from "./SymbolInput";

const COMMON_SYMBOLS = ["BTC/USD", "ETH/USD", "EUR/USD", "GBP/USD", "USD/JPY", "AAPL", "MSFT", "NVDA", "TSLA"];

const KIND_HINTS = {
  stream: "Checked on every tick.",
  daily: "Checked once a day, after the daily candle closes. EVAL: symbols can't have daily rules.",
  mixed:
    "Daily operands (1day indicators, fundamentals) can't be combined with 1min, 5min or 1h indicators in one rule. Split it into two rules.",
  news: "Fires once for each new press release about these symbols. EVAL: symbols can't have news rules.",
};

interface Props {
  user: string;
  draft: RuleDraft;
  knownSymbols: string[];
  onDraft: (draft: RuleDraft) => void;
  onCreated: (rule: Rule) => void;
  onClose: () => void;
}

/** The "New rule" drawer. The draft lives with the caller, so closing the drawer doesn't lose it. */
export function RuleForm({ user, draft, knownSymbols, onDraft, onCreated, onClose }: Props) {
  const [symbolText, setSymbolText] = useState("");
  const [error, setError] = useState<string | null>(null);
  const [jsonNote, setJsonNote] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const errorRef = useRef<HTMLParagraphElement>(null);

  useEffect(() => document.getElementById("rule-symbols")?.focus(), []);
  useEffect(() => {
    if (error) errorRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [error]);

  const set = (patch: Partial<RuleDraft>) => {
    setError(null);
    onDraft({ ...draft, ...patch });
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (saving) return;
    let body;
    try {
      body = draftRequest(draft, symbolText);
    } catch (err) {
      setError(err instanceof DraftError ? err.message : String(err));
      return;
    }
    setSaving(true);
    setError(null);
    try {
      const rule = await createRule(user, body);
      setSymbolText("");
      onCreated(rule);
    } catch (err) {
      setError(errorText(err));
    } finally {
      setSaving(false);
    }
  };

  const toggleJSON = (on: boolean) => {
    setJsonNote(null);
    if (on) {
      let condition: Condition;
      try {
        condition = draftCondition({ ...draft, type: "market", json: null });
      } catch {
        condition = { all: [{ left: { price: {} }, op: "crosses_above", right: { value: 0 } }] };
      }
      set({ json: JSON.stringify(condition, null, 2) });
      return;
    }
    let parsed: Condition;
    try {
      parsed = draftCondition(draft);
    } catch (err) {
      setJsonNote(`${(err as Error).message} Fix it, or discard the JSON to go back to the builder.`);
      return;
    }
    if ("news" in parsed) return set({ json: null, type: "news" });
    const rows = conditionRows(parsed);
    if (!rows) {
      setJsonNote("The builder can't show this condition (it is nested or uses other operands). Keep editing it as JSON, or discard it.");
      return;
    }
    set({ json: null, ...rows });
  };

  const kind = draftKind(draft);
  const jsonMode = draft.type === "market" && draft.json !== null;

  return (
    <aside className="drawer" role="dialog" aria-labelledby="new-rule-title" aria-modal="false">
      <form onSubmit={submit} noValidate>
        <div className="drawer-head">
          <h2 id="new-rule-title">New rule</h2>
          <button type="button" className="quiet" onClick={onClose} aria-keyshortcuts="Escape">
            Close
          </button>
        </div>

        <div className="form-body">
          <label className="field wide" htmlFor="rule-symbols">
            <span>Symbols</span>
          </label>
          <SymbolInput
            id="rule-symbols"
            symbols={draft.symbols}
            text={symbolText}
            suggestions={[...new Set([...knownSymbols, ...COMMON_SYMBOLS])]}
            onSymbols={(symbols) => set({ symbols })}
            onText={setSymbolText}
          />

          <fieldset className="segmented" aria-label="Rule type">
            <legend>Watch for</legend>
            {(
              [
                ["market", "Price & indicators"],
                ["news", "News"],
              ] as const
            ).map(([type, text]) => (
              <label key={type}>
                <input type="radio" name="rule-type" checked={draft.type === type} onChange={() => set({ type })} />
                {text}
              </label>
            ))}
          </fieldset>

          {draft.type === "market" && (
            <div className="conditions">
              <div className="conditions-head">
                {!jsonMode && draft.rows.length > 1 ? (
                  <fieldset className="segmented small" aria-label="Match">
                    <legend className="sr-only">Fire when</legend>
                    {(
                      [
                        ["all", "All match"],
                        ["any", "Any matches"],
                      ] as const
                    ).map(([match, text]) => (
                      <label key={match}>
                        <input type="radio" name="match" checked={draft.match === match} onChange={() => set({ match })} />
                        {text}
                      </label>
                    ))}
                  </fieldset>
                ) : (
                  <span className="muted">{jsonMode ? "Condition as JSON" : "Fire when"}</span>
                )}
                <label className="toggle">
                  <input type="checkbox" checked={jsonMode} onChange={(e) => toggleJSON(e.target.checked)} />
                  Edit as JSON
                </label>
              </div>

              {jsonMode ? (
                <>
                  <textarea
                    aria-label="Condition JSON"
                    className="json"
                    spellCheck={false}
                    rows={14}
                    value={draft.json ?? ""}
                    onChange={(e) => set({ json: e.target.value })}
                  />
                  {jsonNote && (
                    <p className="form-note">
                      {jsonNote}{" "}
                      <button type="button" className="quiet" onClick={() => (setJsonNote(null), set({ json: null }))}>
                        Discard JSON
                      </button>
                    </p>
                  )}
                </>
              ) : (
                <>
                  {draft.rows.map((r, i) => (
                    <ComparisonRow
                      key={r.id}
                      row={r}
                      index={i}
                      count={draft.rows.length}
                      onChange={(next) => set({ rows: draft.rows.map((x) => (x.id === r.id ? next : x)) })}
                      onRemove={() => set({ rows: draft.rows.filter((x) => x.id !== r.id) })}
                    />
                  ))}
                  <button
                    type="button"
                    className="add-row"
                    onClick={() =>
                      set({ rows: [...draft.rows, row({ left: operand("indicator"), op: "lt", right: operand("value") })] })
                    }
                  >
                    + Add comparison
                  </button>
                </>
              )}
            </div>
          )}

          <label className="field wide">
            <span>Name (optional)</span>
            <input
              value={draft.name}
              maxLength={200}
              placeholder="Named after the condition if left blank"
              onChange={(e) => set({ name: e.target.value })}
            />
          </label>

          <Preview draft={draft} symbols={draft.symbols} />
          {!jsonMode && <p className={kind === "mixed" ? "form-note warn" : "form-note"}>{KIND_HINTS[kind]}</p>}
        </div>

        <div className="drawer-foot">
          {error && (
            <p className="form-error" role="alert" ref={errorRef}>
              {error}
            </p>
          )}
          <div className="actions">
            <button type="submit" className="primary" disabled={saving}>
              {saving ? "Creating…" : "Create rule"}
            </button>
            <button
              type="button"
              className="quiet"
              onClick={() => {
                setSymbolText("");
                setError(null);
                setJsonNote(null);
                onDraft(emptyDraft());
              }}
            >
              Reset
            </button>
          </div>
        </div>
      </form>
    </aside>
  );
}

function Preview({ draft, symbols }: { draft: RuleDraft; symbols: string[] }) {
  let condition: Condition | null = null;
  try {
    condition = draftCondition(draft);
  } catch {
    condition = null;
  }
  return (
    <section className="preview" aria-label="Preview">
      <h3>Preview</h3>
      {condition ? (
        <ConditionView condition={condition} />
      ) : (
        <p className="muted">Fill in the fields to see the rule in words.</p>
      )}
      <p className="muted">{symbols.length > 0 ? `On ${symbols.join(", ")}` : "No symbols yet"}</p>
    </section>
  );
}
