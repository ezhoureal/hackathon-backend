import type { ClipboardEvent, KeyboardEvent } from "react";
import { addSymbols } from "./ruleDraft";

interface Props {
  id: string;
  symbols: string[];
  text: string; // typed but not yet added; the form adds it on submit too
  suggestions: string[];
  onSymbols: (symbols: string[]) => void;
  onText: (text: string) => void;
}

/** Symbols as chips: type one and press Enter (or comma); Backspace in an empty field removes the last. */
export function SymbolInput({ id, symbols, text, suggestions, onSymbols, onText }: Props) {
  const commit = (more: string) => {
    onSymbols(addSymbols(symbols, more));
    onText("");
  };

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if ((e.key === "Enter" || e.key === ",") && text.trim()) {
      e.preventDefault();
      commit(text);
    } else if (e.key === "Enter") {
      e.preventDefault(); // an empty Enter shouldn't submit a half-filled form
    } else if (e.key === "Backspace" && text === "" && symbols.length > 0) {
      onSymbols(symbols.slice(0, -1));
    }
  };

  const onPaste = (e: ClipboardEvent<HTMLInputElement>) => {
    const pasted = e.clipboardData.getData("text");
    if (/[\s,;]/.test(pasted.trim())) {
      e.preventDefault();
      commit(text + pasted);
    }
  };

  return (
    <div className="chips-input">
      {symbols.map((s) => (
        <span key={s} className="chip">
          {s}
          <button type="button" aria-label={`Remove ${s}`} onClick={() => onSymbols(symbols.filter((x) => x !== s))}>
            ×
          </button>
        </span>
      ))}
      <input
        id={id}
        value={text}
        list={`${id}-suggestions`}
        placeholder={symbols.length === 0 ? "BTC/USD, AAPL, EUR/USD…" : "Add another"}
        autoComplete="off"
        spellCheck={false}
        onChange={(e) => onText(e.target.value)}
        onKeyDown={onKeyDown}
        onPaste={onPaste}
        onBlur={() => text.trim() && commit(text)}
      />
      <datalist id={`${id}-suggestions`}>
        {suggestions
          .filter((s) => !symbols.includes(s))
          .map((s) => (
            <option key={s} value={s} />
          ))}
      </datalist>
    </div>
  );
}
