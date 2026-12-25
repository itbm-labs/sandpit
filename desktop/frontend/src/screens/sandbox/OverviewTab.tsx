// The Overview tab: what the sandbox uses, the tokens and the budget of its
// agent, the hosts that Sandpit denied, and the published ports. The Go side keeps the samples of the last minutes
// (SandboxService.Usage), so the charts also show the time before the user
// opened the tab. The network chart comes from the log of the connections.
//
// The hosts come from the guest and the names from the daemon, so they show
// only through <Untrusted>. The browser gets no URL from this page: the Go
// side makes the URL of a port from its number (SandboxService.OpenPort).

import { type ReactNode, useCallback, useState } from "react";
import { Ago } from "../../components/Ago.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { RefName } from "../../components/RefName.tsx";
import { StateBadge } from "../../components/StateBadge.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt, useCall } from "../../lib/call.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { formatBytes, formatPercent, plural } from "../../lib/format.ts";
import { usePoll } from "../../lib/poll.ts";
import { href, pathFor } from "../../lib/router.ts";
import { type api, NetworkService, SandboxService, type UsagePoint, UsageService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { budgetState, costText, dayKey, formatTokens, sumItems, type Total } from "../../lib/usage.ts";
import { ApprovalsOffer, useApprovalSettings } from "../approvals/ApprovalsOff.tsx";
import { BudgetBar } from "../usage/BudgetBar.tsx";
import { BudgetDialog } from "../usage/BudgetDialog.tsx";
import { DefaultHostIP, isLoopback, isOfSandbox, isRunning, PollInterval, recordFromEvent, recordRule, ruleNow } from "./model.ts";
import {
  barSpan,
  chartSpan,
  type DeniedHost,
  DeniedLimit,
  deniedHosts,
  niceMax,
  type Point,
  type Span,
  totalTraffic,
  trafficBars,
  TrafficLimit,
  usagePoints,
} from "./overview.ts";
import { DenyWins } from "./NetworkTab.tsx";
import { PortState } from "./PortState.tsx";
import { clock, SparkBars, Sparkline } from "./Sparkline.tsx";
import { useRules } from "./useRules.ts";

/** LogInterval is the time between two loads of the network log. */
const LogInterval = 15_000;

/** TokensInterval is the time between two loads of the tokens. */
const TokensInterval = 30_000;

export interface OverviewTabProps {
  sandbox: api.Sandbox;
}

/** minutes returns the length of the charts as a text. */
function minutes(span: Span): string {
  return `${Math.max(1, Math.round((span.to - span.from) / 60_000))} min`;
}

interface TileProps {
  title: string;
  value: string;
  /** note is a text under the value, for example the limit. */
  note?: string;
  testId: string;
  children?: ReactNode;
}

function Tile({ title, value, note, testId, children }: TileProps) {
  return (
    <div className="tile" data-testid={testId}>
      <h3>{title}</h3>
      <p className="tile-value">{value || <span className="muted">-</span>}</p>
      <p className="tile-note muted">{note}</p>
      {children}
    </div>
  );
}

/** MeasureTile shows the last value of a measure and its line. */
function MeasureTile({ title, points, span, max, format, note, testId }: { title: string; points: Point[]; span: Span; max: number; format: (v: number) => string; note?: string; testId: string }) {
  const last = points.at(-1);
  const values = points.map((p) => p.v);
  const label = last
    ? `${title} in the last ${minutes(span)}: now ${format(last.v)}, lowest ${format(Math.min(...values))}, highest ${format(Math.max(...values))}`
    : `${title}: no values yet`;
  return (
    <Tile title={title} value={last ? format(last.v) : ""} note={note} testId={testId}>
      <Sparkline label={label} points={points} span={span} max={max} format={format} />
    </Tile>
  );
}

function Usage({ sandbox }: { sandbox: api.Sandbox }) {
  const id = sandbox.id;
  const [data, setData] = useState<{ points: UsagePoint[]; now: number } | null>(null);
  const [records, setRecords] = useState<api.NetworkRecord[]>([]);
  const [error, setError] = useState<AppError | null>(null);
  const loadUsage = useCallback(async () => {
    const r = await attempt(SandboxService.Usage(id));
    setError(r.error ?? null);
    if (r.value) {
      setData({ points: r.value, now: Date.now() });
    }
  }, [id]);
  usePoll(loadUsage, PollInterval);
  const points = data?.points ?? [];
  const span = chartSpan(points, data?.now ?? 0);
  const from = span.from;
  const loadLog = async () => {
    const start = from > 0 ? from : Date.now() - 30 * 60_000;
    const r = await attempt(NetworkService.Log({ sandbox: id, since: new Date(start).toISOString(), limit: TrafficLimit }));
    if (r.value) {
      setRecords(r.value);
    }
  };
  usePoll(loadLog, LogInterval);

  const cpu = usagePoints(points, "cpu_percent", span);
  const memory = usagePoints(points, "memory_bytes", span);
  const disk = usagePoints(points, "disk_bytes", span);
  const bars = trafficBars(records, span);
  const total = totalTraffic(bars);
  const sums = bars.map((b) => b.sent + b.received);
  const limits = sandbox.resources;
  const top = (list: Point[]) => niceMax(list.map((p) => p.v));
  return (
    <section className="overview-section" aria-labelledby="usage-title">
      <h2 id="usage-title">
        Use <span className="muted">in the last {minutes(span)}</span>
      </h2>
      <ErrorNote error={error} title="Cannot load the resource use of the sandbox" />
      <div className="tiles">
        <MeasureTile
          title="CPU"
          testId="tile-cpu"
          points={cpu}
          span={span}
          max={100}
          format={formatPercent}
          note={limits?.cpus ? `of ${limits.cpus} ${limits.cpus === 1 ? "CPU" : "CPUs"}` : "of all CPUs"}
        />
        <MeasureTile
          title="Memory"
          testId="tile-memory"
          points={memory}
          span={span}
          max={limits?.memory_bytes ? limits.memory_bytes : top(memory)}
          format={formatBytes}
          note={limits?.memory_bytes ? `of ${formatBytes(limits.memory_bytes)}` : "no limit"}
        />
        <MeasureTile
          title="Disk"
          testId="tile-disk"
          points={disk}
          span={span}
          max={limits?.disk_bytes ? limits.disk_bytes : top(disk)}
          format={formatBytes}
          note={limits?.disk_bytes ? `of ${formatBytes(limits.disk_bytes)}` : "on this computer"}
        />
        <Tile
          title="Network"
          testId="tile-network"
          value={formatBytes(total.sent + total.received)}
          note={`${formatBytes(total.sent)} sent, ${formatBytes(total.received)} received`}
        >
          <SparkBars
            label={`Network in the last ${minutes(span)}: ${formatBytes(total.sent)} sent, ${formatBytes(total.received)} received`}
            values={sums}
            max={niceMax(sums)}
            text={(i) => `${clock(barSpan(span, i).from)}: ${formatBytes(bars[i].sent)} sent, ${formatBytes(bars[i].received)} received`}
          />
        </Tile>
      </div>
      <p className="hint muted">Sandpit counts the bytes of a connection when the connection ends.</p>
    </section>
  );
}

function Denied({ sandbox }: { sandbox: api.Sandbox }) {
  const id = sandbox.id;
  const [records, setRecords] = useState<api.NetworkRecord[] | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<AppError | null>(null);
  const [busy, setBusy] = useState("");
  const rules = useRules(sandbox);
  const approvals = useApprovalSettings();
  const load = async () => {
    const r = await attempt(NetworkService.Log({ sandbox: id, decision: "deny" as api.GetPolicyLogParamsDecision, limit: DeniedLimit }));
    setError(r.error ?? null);
    if (r.value) {
      setRecords(r.value);
    }
  };
  const refresh = usePoll(load, LogInterval);
  useEvents(
    { types: [EventTypes.networkDecision] },
    (ev) => {
      if (isOfSandbox(ev, sandbox) && recordFromEvent(ev)?.decision === "deny") {
        refresh();
      }
    },
    refresh,
  );
  const hosts = deniedHosts(records ?? []);
  const waits = hosts.some((h) => ruleNow(rules.list, sandbox, h.last) === "");
  const allow = async (h: DeniedHost) => {
    setBusy(h.target);
    setFailure(null);
    const r = await attempt(NetworkService.RuleForRecord(recordRule(sandbox, h.last, "allow", "sandbox")));
    setBusy("");
    if (r.error) {
      setFailure(r.error);
      return;
    }
    rules.reload();
  };
  return (
    <section className="overview-section" aria-labelledby="denied-title" data-testid="overview-denied">
      <div className="section-head">
        <h2 id="denied-title">Denied hosts</h2>
        <a href={href(pathFor("/sandboxes/:id/:tab", { id, tab: "network" }))}>All connections</a>
      </div>
      <ErrorNote error={error} title="Cannot load the denied hosts" />
      {failure ? <ErrorNote error={failure} title="Cannot add the rule" onDismiss={() => setFailure(null)} /> : null}
      {waits ? <ApprovalsOffer settings={approvals} /> : null}
      {hosts.length === 0 ? (
        <p className="muted" data-testid="denied-empty">
          {records === null && !error ? "Loading…" : "Sandpit denied no host in the last connections."}
        </p>
      ) : (
        <div className="table-wrap">
          <table className="table" data-testid="denied-table">
            <thead>
              <tr>
                <th scope="col">Host</th>
                <th scope="col" className="num">
                  Times
                </th>
                <th scope="col">
                  Last
                </th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {hosts.map((h) => {
                const rule = ruleNow(rules.list, sandbox, h.last);
                const label = cleanText(h.target, 120);
                return (
                  <tr key={h.target} data-testid="denied-row">
                    <td>
                      <span className="cell-wrap host mono">
                        <Untrusted value={h.target} max={Limits.short} />
                      </span>
                    </td>
                    <td className="num">{h.count}</td>
                    <td>
                      <Ago value={h.last.time} />
                    </td>
                    <td className="actions-cell">
                      <div className="actions">
                        {rule === "allow" ? (
                          <span className="badge ok">Allowed now</span>
                        ) : rule === "deny" ? (
                          <span className="muted" title={DenyWins}>
                            Denied by a rule
                          </span>
                        ) : (
                          <button
                            type="button"
                            className="btn small"
                            disabled={busy !== ""}
                            onClick={() => void allow(h)}
                            aria-label={`Allow ${label}`}
                            title={`Add a rule that allows ${label} for this sandbox`}
                          >
                            Allow
                          </button>
                        )}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

function Ports({ sandbox }: { sandbox: api.Sandbox }) {
  const id = sandbox.id;
  const ports = useCall(() => SandboxService.Ports(id), [id, sandbox.state]);
  const [failure, setFailure] = useState<AppError | null>(null);
  useEvents(
    { types: [EventTypes.portState] },
    (ev) => {
      if (isOfSandbox(ev, sandbox)) {
        ports.reload();
      }
    },
    ports.reload,
  );
  const open = async (p: api.Port) => {
    setFailure(null);
    const r = await attempt(SandboxService.OpenPort(id, p.host_ip ?? "", p.host_port));
    setFailure(r.error ?? null);
  };
  const list = ports.data ?? [];
  return (
    <section className="overview-section" aria-labelledby="overview-ports-title" data-testid="overview-ports">
      <div className="section-head">
        <h2 id="overview-ports-title">Published ports</h2>
        <a href={href(pathFor("/sandboxes/:id/:tab", { id, tab: "settings" }))}>Publish a port</a>
      </div>
      <ErrorNote error={ports.error} title="Cannot list the ports" />
      {failure ? <ErrorNote error={failure} title="Cannot open the port" onDismiss={() => setFailure(null)} /> : null}
      {list.length === 0 ? (
        <p className="muted" data-testid="ports-empty">
          {ports.loading && !ports.data ? "Loading…" : "The sandbox has no published ports."}
        </p>
      ) : (
        <div className="table-wrap">
          <table className="table">
            <thead>
              <tr>
                <th scope="col">Host address</th>
                <th scope="col" className="num">
                  Guest port
                </th>
                <th scope="col">State</th>
                <th scope="col" className="num actions-cell">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {list.map((p) => {
                const listens = p.state === undefined || p.state === null || p.state === ("listening" as api.PortState);
                return (
                  <tr key={`${p.host_ip ?? ""}|${p.host_port}`} data-testid="overview-port">
                    <td>
                      <span className="mono">
                        <Untrusted value={p.host_ip || DefaultHostIP} max={64} />:{p.host_port}
                      </span>{" "}
                      {!isLoopback(p.host_ip ?? "") ? <span className="badge warn">Open to the network</span> : null}
                    </td>
                    <td className="num mono">{p.guest_port}</td>
                    <td>
                      <PortState state={p.state} />
                    </td>
                    <td className="actions-cell">
                      <div className="actions">
                        <button
                          type="button"
                          className="btn small"
                          disabled={!listens}
                          onClick={() => void open(p)}
                          aria-label={`Open port ${p.host_port} in the browser`}
                          title={listens ? "Open the port in your browser" : "The port is not open. Start the sandbox first."}
                        >
                          Open
                        </button>
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </section>
  );
}

/** Tokens shows the tokens, the estimated cost and the budget of the agent. An old daemon counts none: the part does not show. */
function Tokens({ sandbox }: { sandbox: api.Sandbox }) {
  const id = sandbox.id;
  const [data, setData] = useState<{ all: Total; today: Total; budget: api.BudgetStatus | null } | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [edit, setEdit] = useState(false);
  usePoll(async (signal) => {
    const [report, budget] = await Promise.all([attempt(UsageService.Report({ by: "day" as api.UsageGroup, sandbox: id })), attempt(UsageService.Budget(id))]);
    if (signal.aborted) {
      return;
    }
    setError(report.error ?? budget.error ?? null);
    if (report.value?.report) {
      const items = report.value.report.items ?? [];
      const today = dayKey(Date.now());
      setData({ all: sumItems(items), today: sumItems(items.filter((i) => i.day === today)), budget: budget.value ?? null });
    }
  }, TokensInterval);
  if (error?.code === Codes.notImplemented) {
    return null;
  }
  const b = data?.budget;
  return (
    <section className="overview-section" aria-labelledby="tokens-title" data-testid="overview-tokens">
      <div className="section-head">
        <h2 id="tokens-title">Tokens and cost</h2>
        <a href={href(pathFor("/usage/:sandbox", { sandbox: id }))}>All numbers</a>
      </div>
      <ErrorNote error={error} title="Cannot load the tokens of the sandbox" />
      {data ? (
        <dl className="details boxed">
          <dt>Tokens</dt>
          <dd>
            {formatTokens(data.all.tokens)} <span className="muted">in total, {formatTokens(data.today.tokens)} today</span>
          </dd>
          <dt>Estimated cost</dt>
          <dd>
            {costText(data.all)}
            {typeof data.today.cost_usd === "number" ? <span className="muted"> in total, {costText(data.today)} today</span> : null}
          </dd>
          <dt>Budget</dt>
          <dd className="budget-cell">
            {b?.limited ? <BudgetBar budget={b} /> : <span className="muted">No budget</span>}
            {b?.limited && b.exceeded ? <span className={`badge ${budgetState(b).tone}`}>{budgetState(b).text}</span> : null}
            {b ? (
              <button type="button" className="btn small" onClick={() => setEdit(true)}>
                {b.limited ? "Change the budget" : "Set a budget"}
              </button>
            ) : null}
          </dd>
        </dl>
      ) : error ? null : (
        <p className="muted">Loading…</p>
      )}
      {edit && b ? (
        <BudgetDialog
          sandbox={sandbox}
          budget={b}
          onClose={() => setEdit(false)}
          onDone={(budget) => {
            setData((old) => (old ? { ...old, budget } : old));
            setEdit(false);
          }}
        />
      ) : null}
    </section>
  );
}

export function OverviewTab({ sandbox: sb }: OverviewTabProps) {
  const running = isRunning(sb);
  return (
    <div className="overview" data-testid="overview-tab">
      {running ? (
        <Usage sandbox={sb} />
      ) : (
        <p className="note info" data-testid="overview-stopped">
          The sandbox does not run. Start it to see its CPU, memory, disk and network use.
          {typeof sb.disk_usage_bytes === "number" ? ` Its disk has ${formatBytes(sb.disk_usage_bytes)} on this computer.` : ""}
        </p>
      )}
      <Tokens sandbox={sb} />
      <div className="overview-columns">
        <Denied sandbox={sb} />
        <Ports sandbox={sb} />
      </div>
      <section className="overview-section" aria-labelledby="about-title">
        <div className="section-head">
          <h2 id="about-title">About</h2>
          <a href={href(pathFor("/sandboxes/:id/:tab", { id: sb.id, tab: "settings" }))}>All settings</a>
        </div>
        <dl className="details boxed" data-testid="overview-about">
          <dt>State</dt>
          <dd>
            <StateBadge state={sb.state} detail={sb.error} />{" "}
            {running && sb.started_at ? (
              <>
                Started <Ago value={sb.started_at} />
              </>
            ) : null}
          </dd>
          <dt>Template</dt>
          <dd>
            <RefName value={sb.template?.ref} />
          </dd>
          <dt>Workspace</dt>
          <dd>
            <Untrusted value={sb.workspace ?? sb.clone?.source} max={Limits.path} className="mono" empty="None" />
          </dd>
          {sb.checkpoints ? (
            <>
              <dt>Checkpoints</dt>
              <dd>
                {sb.checkpoints} <a href={href(pathFor("/sandboxes/:id/:tab", { id: sb.id, tab: "checkpoints" }))}>Show</a>
              </dd>
            </>
          ) : null}
          {(sb.services ?? []).length > 0 ? (
            <>
              <dt>Credentials</dt>
              <dd>
                <Untrusted value={(sb.services ?? []).join(", ")} max={Limits.message} />
              </dd>
            </>
          ) : null}
          {(sb.kit?.refs ?? []).length > 0 ? (
            <>
              <dt>Kits</dt>
              <dd>{plural((sb.kit?.refs ?? []).length, "kit", "kits")}</dd>
            </>
          ) : null}
        </dl>
      </section>
    </div>
  );
}
