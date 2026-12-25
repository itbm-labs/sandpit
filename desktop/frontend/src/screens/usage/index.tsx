// The Usage screen (/usage): the tokens and the estimated cost of the
// agents, and the budgets of the sandboxes. /usage/:sandbox shows only one
// sandbox.
//
// One report with a line for each day gives the numbers of the periods and
// the chart. A second report gives the table. The daemon counts in the
// gateway, so the numbers of a removed sandbox stay.
//
// The names of the models come from the answers of the providers, and the
// names of the sandboxes from the daemon: they show only through <Untrusted>.

import { useCallback, useEffect, useRef, useState } from "react";
import { CopyButton } from "../../components/CopyButton.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt, eachAtOnce, MaxAtOnce } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { plural } from "../../lib/format.ts";
import { usePoll } from "../../lib/poll.ts";
import { href, navigate, pathFor } from "../../lib/router.ts";
import { type api, SandboxService, type UsageData, UsageService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { budgetAgain, budgetState, costText, formatDay, formatTokens, lastDays, periodNames, sumItems } from "../../lib/usage.ts";
import type { ScreenProps } from "../../routes.tsx";
import { SparkBars } from "../sandbox/Sparkline.tsx";
import { BudgetBar } from "./BudgetBar.tsx";
import { BudgetDialog } from "./BudgetDialog.tsx";
import { ChartDays, chartTop, daysOf, type Group, Groups, inPeriod, itemKey, itemName, type Period, Periods, sinceOf } from "./model.ts";
import "../sandbox/sandbox.css";
import "./usage.css";

/** UsageInterval is the time between two loads of the reports. */
export const UsageInterval = 30_000;

/** MaxRows is the most lines of the table. */
const MaxRows = 500;

/** Budgeted is a sandbox with its budget. */
interface Budgeted {
  sandbox: api.Sandbox;
  budget: api.BudgetStatus;
}

function Chart({ items, now, period }: { items: readonly api.UsageItem[]; now: number; period: Period }) {
  const days = lastDays(items, now, ChartDays);
  const values = days.map((d) => d.item?.tokens.total ?? 0);
  const top = chartTop(values);
  const n = daysOf(period) || ChartDays;
  const most = values.indexOf(Math.max(...values));
  const label =
    values[most] > 0
      ? `Tokens of each day in the last ${ChartDays} days: ${formatTokens(values.reduce((a, b) => a + b, 0))} in total, the most on ${formatDay(days[most].day)} with ${formatTokens(values[most])}. The table with a line for each day has all numbers.`
      : `Tokens of each day in the last ${ChartDays} days: none.`;
  return (
    <section className="overview-section" aria-labelledby="usage-days">
      <h2 id="usage-days">
        Tokens of each day <span className="muted">in the last {ChartDays} days</span>
      </h2>
      <div className="usage-chart">
        <div className="usage-axis muted" aria-hidden="true">
          <span>{values[most] > 0 ? formatTokens(top) : ""}</span>
        </div>
        <SparkBars
          label={label}
          values={values}
          max={top}
          faint={(i) => i < ChartDays - n}
          text={(i) => {
            const item = days[i].item;
            const cost = item && typeof item.cost_usd === "number" ? `, ${costText(item)}` : "";
            return `${formatDay(days[i].day)}: ${item ? `${formatTokens(item.tokens.total)} tokens${cost}` : "no tokens"}`;
          }}
        />
        <div className="usage-axis muted" aria-hidden="true">
          <span>{formatDay(days[0].day, false)}</span>
          <span>Today</span>
        </div>
      </div>
    </section>
  );
}

function Name({ item, group }: { item: api.UsageItem; group: Group }) {
  const name = <Untrusted value={itemName(item, group)} max={96} empty="-" />;
  if (group === "sandbox") {
    return (
      <>
        <span className="cell-wrap">
          {item.sandbox_id && !item.removed ? <a href={href(pathFor("/sandboxes/:id/:tab", { id: item.sandbox_id, tab: "overview" }))}>{name}</a> : name}
        </span>
        <span className="cell-wrap sub">
          <Untrusted value={item.agent} max={64} />
          {item.removed ? " · removed" : ""}
        </span>
      </>
    );
  }
  return (
    <>
      <span className="cell-wrap">{name}</span>
      {group === "model" && item.provider ? (
        <span className="cell-wrap sub">
          <Untrusted value={item.provider} max={64} />
        </span>
      ) : null}
    </>
  );
}

function Numbers({ item: i }: { item: api.UsageItem }) {
  return (
    <>
      <td className="num">{i.requests.toLocaleString("en-GB")}</td>
      <td className="num">{formatTokens(i.tokens.input)}</td>
      <td className="num">{formatTokens(i.tokens.output)}</td>
      <td className="num">{formatTokens(i.tokens.cache_read)}</td>
      <td className="num">{formatTokens(i.tokens.cache_write)}</td>
      <td className="num">{formatTokens(i.tokens.total)}</td>
      <td className="num">{costText(i)}</td>
    </>
  );
}

function UsageTable({ report, group }: { report: api.UsageReport; group: Group }) {
  // The last day comes first.
  const items = group === "day" ? [...(report.items ?? [])].reverse() : (report.items ?? []);
  return (
    <div className="table-wrap">
      <table className="table" data-low="2" data-mid="3 4" data-testid="usage-table">
        <thead>
          <tr>
            <th scope="col">{Groups.find((g) => g.value === group)?.label}</th>
            <th scope="col" className="num">
              Requests
            </th>
            <th scope="col" className="num">
              Input
            </th>
            <th scope="col" className="num">
              Output
            </th>
            <th scope="col" className="num">
              Cache read
            </th>
            <th scope="col" className="num">
              Cache write
            </th>
            <th scope="col" className="num">
              Total
            </th>
            <th scope="col" className="num">
              Cost
            </th>
          </tr>
        </thead>
        <tbody>
          {items.slice(0, MaxRows).map((i) => (
            <tr key={itemKey(i)} data-testid="usage-row">
              <td>
                <Name item={i} group={group} />
              </td>
              <Numbers item={i} />
            </tr>
          ))}
        </tbody>
        <tfoot>
          <tr data-testid="usage-total">
            <td>Total</td>
            <Numbers item={report.total} />
          </tr>
        </tfoot>
      </table>
    </div>
  );
}

/** EditSettings is the command that opens settings.yaml. */
const EditSettings = "sandpit settings edit";

function Notes({ data }: { data: UsageData }) {
  const notes = data.notes ?? [];
  const unpriced = (data.report?.total.unpriced_models ?? []).length > 0;
  if (notes.length === 0) {
    return null;
  }
  return (
    <ul className="usage-notes" data-testid="usage-notes">
      {notes.slice(0, 20).map((n, i) => (
        <li key={i}>
          <Untrusted value={n} max={Limits.message} />
        </li>
      ))}
      {unpriced ? (
        <li data-testid="usage-prices">
          Sandpit has no built-in prices. To open settings.yaml, run <code>{EditSettings}</code> <CopyButton text={EditSettings} label="the command" /> in a terminal. Give the prices in US
          dollars for one million tokens.
        </li>
      ) : null}
    </ul>
  );
}

function Budgets({ list, onEdit }: { list: readonly Budgeted[]; onEdit: (b: Budgeted) => void }) {
  return (
    <section className="overview-section" aria-labelledby="usage-budgets">
      <h2 id="usage-budgets">Budgets</h2>
      <p className="muted">A budget is a limit for the tokens or for the estimated cost of a sandbox.</p>
      <div className="table-wrap">
        <table className="table" data-low="4" data-testid="budget-table">
          <thead>
            <tr>
              <th scope="col">Sandbox</th>
              <th scope="col">Used</th>
              <th scope="col">Period</th>
              <th scope="col">At the limit</th>
              <th scope="col">State</th>
              <th scope="col" className="num actions-cell">
                <span className="muted">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {list.map((b) => {
              const { sandbox: sb, budget: st } = b;
              const name = cleanText(sb.name, 64);
              const state = budgetState(st);
              const period = String(st.budget.period || "total");
              return (
                <tr key={sb.id} data-testid="budget-row" data-name={name}>
                  <td>
                    <span className="cell-wrap">
                      <a href={href(pathFor("/sandboxes/:id/:tab", { id: sb.id, tab: "overview" }))}>
                        <Untrusted value={sb.name} max={96} />
                      </a>
                    </span>
                  </td>
                  <td>{st.limited ? <BudgetBar budget={st} /> : <span className="muted">No budget</span>}</td>
                  <td title={budgetAgain(st) || undefined}>{st.limited ? (periodNames[period] ?? cleanText(period, 16)) : <span className="muted">-</span>}</td>
                  <td>{st.limited ? st.budget.action === ("block" as api.BudgetAction) ? "Refuse requests" : "Tell me" : <span className="muted">-</span>}</td>
                  <td>
                    {st.limited ? <span className={`badge ${state.tone}`}>{state.text}</span> : <span className="muted">-</span>}
                    {st.limited && st.source === ("settings" as api.BudgetStatusSource) ? <span className="cell-wrap sub">From the settings</span> : null}
                  </td>
                  <td className="actions-cell">
                    <div className="actions">
                      <button type="button" className="btn small" onClick={() => onEdit(b)} aria-label={st.limited ? `Change the budget of ${name}` : `Set a budget for ${name}`}>
                        {st.limited ? "Change" : "Set a budget"}
                      </button>
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </section>
  );
}

function UsageView({ only }: { only: string }) {
  const daemon = useDaemon();
  const offline = daemon.known && !daemon.connected;
  const [period, setPeriod] = useState<Period>("month");
  const [group, setGroup] = useState<Group>("sandbox");
  const [days, setDays] = useState<{ items: api.UsageItem[]; now: number } | null>(null);
  const [table, setTable] = useState<{ data: UsageData; group: Group } | null>(null);
  const [sandboxes, setSandboxes] = useState<api.Sandbox[]>([]);
  const [budgets, setBudgets] = useState<Budgeted[]>([]);
  const [error, setError] = useState<AppError | null>(null);
  const [edit, setEdit] = useState<Budgeted | null>(null);

  const load = useCallback(
    async (signal: AbortSignal) => {
      const now = Date.now();
      const sandbox = only || undefined;
      const [byDay, lines, list] = await Promise.all([
        attempt(UsageService.Report({ by: "day" as api.UsageGroup, sandbox })),
        attempt(UsageService.Report({ by: group as api.UsageGroup, since: sinceOf(period, now), sandbox })),
        attempt(SandboxService.List()),
      ]);
      if (signal.aborted) {
        return;
      }
      setError(byDay.error ?? lines.error ?? null);
      if (byDay.value?.report) {
        setDays({ items: byDay.value.report.items ?? [], now });
      }
      if (lines.value?.report) {
        setTable({ data: lines.value, group });
      }
      if (!list.value || byDay.error) {
        return;
      }
      const all = list.value.map((r) => r.sandbox);
      setSandboxes(all);
      const found = new Map<string, api.BudgetStatus>();
      await eachAtOnce(
        all.filter((sb) => !only || sb.id === only || sb.name === only),
        MaxAtOnce,
        async (sb) => {
          const r = await attempt(UsageService.Budget(sb.id));
          if (r.value) {
            found.set(sb.id, r.value);
          }
        },
      );
      if (!signal.aborted) {
        setBudgets(all.flatMap((sandbox) => (found.has(sandbox.id) ? [{ sandbox, budget: found.get(sandbox.id) as api.BudgetStatus }] : [])));
      }
    },
    [only, group, period],
  );
  const refresh = usePoll(load, UsageInterval, !offline);
  // A change of the period or of the group loads the reports at once.
  const loaded = useRef(load);
  useEffect(() => {
    if (loaded.current !== load) {
      loaded.current = load;
      refresh();
    }
  }, [load, refresh]);

  const items = days?.items ?? [];
  const empty = days !== null && items.length === 0;
  const known = !only || sandboxes.some((sb) => sb.id === only);
  return (
    <Page
      title="Usage"
      testId="screen-usage"
      subtitle="The tokens and the estimated cost of the agents"
      actions={
        <>
          <label htmlFor="usage-sandbox" className="sr-only">
            Sandbox
          </label>
          <select
            id="usage-sandbox"
            className="input usage-select"
            value={only}
            onChange={(e) => navigate(e.target.value ? pathFor("/usage/:sandbox", { sandbox: e.target.value }) : "/usage")}
            data-testid="usage-sandbox"
          >
            <option value="">All sandboxes</option>
            {known ? null : <option value={only}>{cleanText(table?.data.report?.items?.[0]?.sandbox, 64) || cleanText(only, 64)}</option>}
            {sandboxes.map((sb) => (
              <option key={sb.id} value={sb.id}>
                {cleanText(sb.name, 64)}
              </option>
            ))}
          </select>
        </>
      }
    >
      {error && !offline ? <ErrorNote error={error} title="Cannot load the usage" /> : null}
      {days === null && !error ? <p className="muted">{offline ? "The daemon does not run." : "Loading the usage…"}</p> : null}
      <div className="usage">
        {empty ? (
          <div className="empty" data-testid="usage-empty">
            <p>
              <strong>{only ? "This sandbox used no tokens." : "No tokens yet."}</strong>
            </p>
            <p>Sandpit counts the tokens of an agent when its requests go through the gateway with a credential that Sandpit holds.</p>
          </div>
        ) : null}
        {days && !empty ? (
          <>
            <div className="tiles" role="group" aria-label="Period">
              {Periods.map((p) => {
                const t = sumItems(inPeriod(items, p.value, days.now));
                return (
                  <button
                    key={p.value}
                    type="button"
                    className="tile"
                    aria-pressed={period === p.value}
                    onClick={() => setPeriod(p.value)}
                    data-testid={`usage-${p.value}`}
                  >
                    <span className="tile-title">{p.label}</span>
                    <span className="tile-value">
                      {formatTokens(t.tokens)}
                      <span className="tile-unit"> tokens</span>
                    </span>
                    <span className="tile-note muted">
                      {costText(t) === "-" ? "" : `${costText(t)} · `}
                      {plural(t.requests, "request", "requests")}
                    </span>
                  </button>
                );
              })}
            </div>
            <Chart items={items} now={days.now} period={period} />
            <section className="overview-section" aria-labelledby="usage-lines">
              <div className="section-head">
                <h2 id="usage-lines">
                  Details <span className="muted">{Periods.find((p) => p.value === period)?.label.toLowerCase()}</span>
                </h2>
                <div className="segments" role="group" aria-label="One line for each">
                  {Groups.map((g) => (
                    <button key={g.value} type="button" aria-pressed={group === g.value} onClick={() => setGroup(g.value)} data-testid={`usage-by-${g.value}`}>
                      {g.label}
                    </button>
                  ))}
                </div>
              </div>
              {table?.data.report ? <UsageTable report={table.data.report} group={table.group} /> : null}
              {table ? <Notes data={table.data} /> : null}
            </section>
          </>
        ) : null}
        {budgets.length > 0 ? <Budgets list={budgets} onEdit={setEdit} /> : null}
      </div>
      {edit ? (
        <BudgetDialog
          sandbox={edit.sandbox}
          budget={edit.budget}
          onClose={() => setEdit(null)}
          onDone={(budget) => {
            setBudgets((old) => old.map((b) => (b.sandbox.id === edit.sandbox.id ? { ...b, budget } : b)));
            setEdit(null);
          }}
        />
      ) : null}
    </Page>
  );
}

export default function UsageScreen({ params }: ScreenProps) {
  const only = params.sandbox ?? "";
  return <UsageView key={only} only={only} />;
}
