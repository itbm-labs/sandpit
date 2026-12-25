// <BudgetBar> shows the limits of a budget, with a bar for the used part of
// each one.

import { ProgressBar } from "../../components/ProgressBar.tsx";
import type { api } from "../../lib/services.ts";
import { budgetLimits } from "../../lib/usage.ts";
import "./usage.css";

export function BudgetBar({ budget }: { budget: api.BudgetStatus }) {
  return (
    <div className="budget-limits">
      {budgetLimits(budget).map((l, i) => (
        <div key={i} className={l.percent >= 100 ? "budget-limit full" : l.percent >= 80 ? "budget-limit high" : "budget-limit"}>
          <span>
            {l.text} <span className="muted">({l.percent >= 1000 ? "over 999" : Math.floor(l.percent)} %)</span>
          </span>
          <ProgressBar percent={l.percent} label="Used part of the budget" text={l.text} />
        </div>
      ))}
    </div>
  );
}
