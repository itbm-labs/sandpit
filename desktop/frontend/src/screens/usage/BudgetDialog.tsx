// The dialog that sets the budget of a sandbox, or removes it. A sandbox
// with no budget of its own uses the budget of the settings.

import { useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Field } from "../../components/Field.tsx";
import { Modal } from "../../components/Modal.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { type api, UsageService } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { budgetLimits, formatTokens, MaxCost, parseTokens, periodNames, tokensInput } from "../../lib/usage.ts";

export interface BudgetDialogProps {
  sandbox: Pick<api.Sandbox, "id" | "name">;
  budget: api.BudgetStatus;
  onClose: () => void;
  /** onDone gets the new budget. */
  onDone: (b: api.BudgetStatus) => void;
}

/** parseCost reads an amount in US dollars. It returns null for another text. */
export function parseCost(text: string): number | null {
  const m = /^\$?\s*(\d+(?:\.\d{1,2})?)$/.exec(text.trim());
  const v = m ? Number(m[1]) : NaN;
  return v <= MaxCost ? v : null;
}

export function BudgetDialog({ sandbox, budget: st, onClose, onDone }: BudgetDialogProps) {
  const b = st.budget;
  const [tokens, setTokens] = useState(b.tokens ? tokensInput(b.tokens) : "");
  const [cost, setCost] = useState(b.cost_usd ? String(b.cost_usd) : "");
  const [period, setPeriod] = useState(String(b.period || "total"));
  const [action, setAction] = useState(String(b.action || "alert"));
  const [tried, setTried] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);

  const count = tokens.trim() === "" ? 0 : parseTokens(tokens);
  const dollars = cost.trim() === "" ? 0 : parseCost(cost);
  const tokensProblem = count === null ? "Write a number of tokens, for example 500k or 20M." : "";
  const costProblem = dollars === null ? "Write an amount in US dollars, for example 5 or 12.50." : "";
  const none = !count && !dollars;

  const run = async (call: PromiseLike<api.BudgetStatus | null>) => {
    setBusy(true);
    setError(null);
    const r = await attempt(call);
    setBusy(false);
    if (r.error || !r.value) {
      setError(r.error ?? null);
      return;
    }
    onDone(r.value);
  };
  const save = () => {
    setTried(true);
    if (count === null || dollars === null || none) {
      return;
    }
    void run(
      UsageService.SetBudget(sandbox.id, {
        tokens: count || undefined,
        cost_usd: dollars || undefined,
        period: period as api.BudgetPeriod,
        action: action as api.BudgetAction,
      }),
    );
  };
  const own = st.source === ("sandbox" as api.BudgetStatusSource);
  return (
    <Modal
      title={`Budget of ${cleanText(sandbox.name, 64)}`}
      onClose={onClose}
      testId="budget-dialog"
      footer={
        <>
          {own ? (
            <button type="button" className="btn" disabled={busy} onClick={() => void run(UsageService.ResetBudget(sandbox.id))} title="Remove the budget of this sandbox. The budget of the settings then applies.">
              Use the settings
            </button>
          ) : null}
          {st.limited ? (
            <button type="button" className="btn danger" disabled={busy} onClick={() => void run(UsageService.SetBudget(sandbox.id, {}))} title="The sandbox then has no limit, also when the settings have one.">
              No budget
            </button>
          ) : null}
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="button" className="btn primary" onClick={save} disabled={busy}>
            Save
          </button>
        </>
      }
    >
      <form
        className="form"
        onSubmit={(e) => {
          e.preventDefault();
          save();
        }}
      >
        <ErrorNote error={error} title="Cannot change the budget" />
        <p className="muted">
          {st.limited
            ? `Used now: ${budgetLimits(st)
                .map((l) => l.text)
                .join(", ")}.`
            : `The sandbox used ${formatTokens(st.used_tokens)} tokens and has no budget.`}
        </p>
        <Field
          id="budget-tokens"
          label="Tokens"
          problem={tokensProblem || (tried && none ? "Give a number of tokens or a cost." : "")}
          help="For example 500k or 20M. The tokens of the cache count too. Leave it empty for no limit."
        >
          {(c) => <input {...c} className="input" value={tokens} maxLength={32} onChange={(e) => setTokens(e.target.value)} placeholder="No limit" autoComplete="off" data-autofocus />}
        </Field>
        <Field
          id="budget-cost"
          label="Estimated cost in US dollars"
          problem={costProblem}
          help="Only requests with an API key and a known price count. For a subscription, set the tokens."
        >
          {(c) => <input {...c} className="input" value={cost} maxLength={32} onChange={(e) => setCost(e.target.value)} placeholder="No limit" autoComplete="off" inputMode="decimal" />}
        </Field>
        <Field id="budget-period" label="Period">
          {(c) => (
            <select {...c} className="input" value={period} onChange={(e) => setPeriod(e.target.value)}>
              {Object.entries(periodNames).map(([value, label]) => (
                <option key={value} value={value}>
                  {label}
                </option>
              ))}
            </select>
          )}
        </Field>
        <Field id="budget-action" label="When the budget is used up" help="In both cases, Sandpit tells you at 80 % and at 100 % of the budget.">
          {(c) => (
            <select {...c} className="input" value={action} onChange={(e) => setAction(e.target.value)}>
              <option value="alert">Only tell me</option>
              <option value="block">Refuse more requests to the model APIs</option>
            </select>
          )}
        </Field>
        {/* Enter in a field saves. */}
        <button type="submit" hidden />
      </form>
    </Modal>
  );
}
