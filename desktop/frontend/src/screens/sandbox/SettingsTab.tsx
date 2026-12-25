// The Settings tab: the details of the sandbox, its published ports, its
// network rules, its secrets and its MCP servers, and the actions "Save as
// template", Stop or Start, and Remove. The screen runs Start, Stop and Remove, because the
// header and the Terminal tab use them too.
//
// The names, paths, hosts and labels come from the daemon or the guest, so
// they show only through <Untrusted>. The app never gets the value of a
// secret: the list has only the names. The names, the errors and the tool
// descriptions of the MCP servers come from the servers: they show only
// as escaped text too.

import { type FormEvent, type ReactNode, useCallback, useEffect, useRef, useState } from "react";
import { Ago } from "../../components/Ago.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { RefName } from "../../components/RefName.tsx";
import { StateBadge } from "../../components/StateBadge.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { isForAll } from "../../lib/caches.ts";
import { attempt, useCall } from "../../lib/call.ts";
import { cloneWork } from "../../lib/clone.ts";
import { type AppError, toAppError } from "../../lib/errors.ts";
import { formatBytes, formatTime, plural } from "../../lib/format.ts";
import { href } from "../../lib/router.ts";
import { type api, type McpResult, McpService, type McpStatus, NetworkService, SandboxService, type SandboxMcp, SecretService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { removeBlock, ruleHosts, ruleRequests, sourceLabel } from "../policy/model.ts";
import { mcpStateBadge, mcpStatusID, transportText } from "../mcp/model.ts";
import { GlobalScope } from "../secrets/model.ts";
import { canSaveWorkspace, canStart, DefaultHostIP, hostIPProblem, isLoopback, isRunning, parsePort, sandboxRules, sandboxSecrets } from "./model.ts";
import { KitSection } from "./KitSection.tsx";
import { PortState } from "./PortState.tsx";
import { SaveTemplateDialog } from "./SaveTemplateDialog.tsx";

export interface SettingsTabProps {
  sandbox: api.Sandbox;
  /** busy is the label of the action that runs now, or "". */
  busy: string;
  onStart: () => void;
  onStop: () => void;
  onRemove: () => void;
}

/** modeLabels are the labels of the workspace modes. */
const modeLabels: Record<string, string> = {
  direct: "Direct",
  mountless: "No workspace",
  clone: "Clone",
  review: "Review",
};

function modeLabel(mode: unknown): ReactNode {
  const m = typeof mode === "string" ? mode : "";
  return Object.hasOwn(modeLabels, m) ? modeLabels[m] : <Untrusted value={m} max={20} />;
}

function Detail({ label, children, testId }: { label: string; children: ReactNode; testId?: string }) {
  return (
    <>
      <dt>{label}</dt>
      <dd data-testid={testId}>{children}</dd>
    </>
  );
}

function resourcesText(r: api.Resources | undefined): string {
  if (!r) {
    return "";
  }
  const parts: string[] = [];
  parts.push(r.cpus ? `${r.cpus} ${r.cpus === 1 ? "CPU" : "CPUs"}` : "Default CPUs");
  parts.push(r.memory_bytes ? `${formatBytes(r.memory_bytes)} memory` : "default memory");
  if (r.disk_bytes) {
    parts.push(`${formatBytes(r.disk_bytes)} disk`);
  }
  return parts.join(", ");
}

function Details({ sandbox: sb }: { sandbox: api.Sandbox }) {
  const labels = Object.entries(sb.labels ?? {}).filter((e): e is [string, string] => typeof e[1] === "string");
  return (
    <dl className="details boxed" data-testid="sandbox-details">
      <Detail label="Name">
        <Untrusted value={sb.name} max={Limits.short} />
      </Detail>
      <Detail label="ID">
        <Untrusted value={sb.id} max={Limits.short} className="mono" />
      </Detail>
      <Detail label="State">
        <StateBadge state={sb.state} detail={sb.error} />
      </Detail>
      <Detail label="Agent">
        <Untrusted value={sb.agent} max={Limits.short} />
      </Detail>
      <Detail label="Template">
        <RefName value={sb.template?.ref} />
      </Detail>
      <Detail label="Backend">
        <Untrusted value={sb.backend} max={Limits.short} />
      </Detail>
      <Detail label="Workspace mode">{modeLabel(sb.mode)}</Detail>
      <Detail label="Workspace">
        <Untrusted value={sb.workspace} max={Limits.path} className="mono" empty="None" />
      </Detail>
      {sb.clone?.source ? (
        <Detail label="Source repository">
          <Untrusted value={sb.clone.source} max={Limits.path} className="mono" />
        </Detail>
      ) : null}
      {sb.clone?.origin ? (
        <Detail label="Remote origin">
          <Untrusted value={sb.clone.origin} max={Limits.path} className="mono" />
        </Detail>
      ) : null}
      {sb.clone?.ready ? (
        <Detail label="Work in the clone" testId="sandbox-clone-work">
          {cloneWork(sb.clone) || "None"}
          {sb.clone.checked_at ? <span className="muted"> (checked {formatTime(sb.clone.checked_at)})</span> : <span className="muted"> (not checked)</span>}
        </Detail>
      ) : null}
      {sb.worktree ? (
        <Detail label="Git worktree">
          Branch <Untrusted value={sb.worktree.branch} max={Limits.short} className="mono" /> of{" "}
          <Untrusted value={sb.worktree.repository} max={Limits.path} className="mono" />
        </Detail>
      ) : null}
      {(sb.shared_with ?? []).length > 0 ? (
        <Detail label="Shared with" testId="sandbox-shared">
          <Untrusted value={(sb.shared_with ?? []).join(", ")} max={Limits.message} /> <span className="muted">(the same folder)</span>
        </Detail>
      ) : null}
      {(sb.guard?.open ?? 0) > 0 ? (
        <Detail label="Alerts" testId="sandbox-alerts">
          <ul className="plain-list">
            {(sb.guard?.alerts ?? []).slice(0, 5).map((a) => (
              <li key={a.id}>
                <Untrusted value={a.message} max={Limits.message} />
              </li>
            ))}
          </ul>
          <span className="muted">
            {sb.guard?.open} open. To see and undo the changes, run: <code>sandpit guard ls</code>
          </span>
        </Detail>
      ) : null}
      {sb.workdir ? (
        <Detail label="Start folder">
          <Untrusted value={sb.workdir} max={Limits.path} className="mono" />
        </Detail>
      ) : null}
      {sb.review ? (
        <Detail label="Changes to review">
          {sb.review.pending ?? 0}
          {sb.review.checked_at ? (
            <span className="muted">
              {" "}
              (checked {formatTime(sb.review.checked_at)}
              {sb.review.unchecked ? "; there can be more now" : ""})
            </span>
          ) : null}
        </Detail>
      ) : null}
      {sb.forked_from ? (
        <Detail label="Made from" testId="sandbox-source">
          The sandbox <Untrusted value={sb.forked_from.name} max={Limits.short} />
          {sb.forked_from.checkpoint ? (
            <>
              , checkpoint <Untrusted value={sb.forked_from.checkpoint} max={64} className="mono" />
            </>
          ) : null}
        </Detail>
      ) : null}
      {(sb.caches?.names ?? []).length > 0 ? (
        <Detail label="Package caches" testId="sandbox-caches">
          <Untrusted value={(sb.caches?.names ?? []).join(", ")} max={Limits.short} className="mono" />{" "}
          <span className="muted">({isForAll(sb.caches ?? {}) ? "shared with sandboxes of all projects" : "shared with the sandboxes of the project"})</span>
          {(sb.caches?.skipped ?? []).length > 0 ? (
            <ul className="plain-list">
              {(sb.caches?.skipped ?? []).slice(0, 10).map((s) => (
                <li key={s.name}>
                  Not in use now: <Untrusted value={`${s.name}: ${s.reason}`} max={Limits.message} />
                </li>
              ))}
            </ul>
          ) : null}
        </Detail>
      ) : null}
      <Detail label="Resources">{resourcesText(sb.resources)}</Detail>
      <Detail label="Created">{formatTime(sb.created_at)}</Detail>
      <Detail label="Started">{sb.started_at ? formatTime(sb.started_at) : <span className="muted">Not running</span>}</Detail>
      {labels.length > 0 ? (
        <Detail label="Labels">
          <ul className="plain-list">
            {labels.slice(0, 32).map(([k, v]) => (
              <li key={k} className="mono">
                <Untrusted value={k} max={128} />=<Untrusted value={v} max={512} />
              </li>
            ))}
          </ul>
        </Detail>
      ) : null}
      {(sb.limited ?? []).length > 0 ? (
        <Detail label="Works in part">
          <Untrusted value={(sb.limited ?? []).join(", ")} max={Limits.message} />
        </Detail>
      ) : null}
      {sb.error ? (
        <Detail label="Error" testId="sandbox-error">
          <Untrusted value={sb.error} max={Limits.message} />
        </Detail>
      ) : null}
    </dl>
  );
}

function Ports({ sandbox }: { sandbox: api.Sandbox }) {
  const sandboxID = sandbox.id;
  // Ask again when the state changes: a port starts or stops with the sandbox.
  const ports = useCall(() => SandboxService.Ports(sandboxID), [sandboxID, sandbox.state]);
  const [guest, setGuest] = useState("");
  const [host, setHost] = useState("");
  const [hostIP, setHostIP] = useState(DefaultHostIP);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const guestPort = parsePort(guest);
  const hostPort = host.trim() === "" ? 0 : parsePort(host);
  const ipProblem = hostIPProblem(hostIP);
  const problem =
    guest.trim() === "" ? "" : guestPort === null ? "The guest port must be from 1 to 65535." : hostPort === null ? "The host port must be from 1 to 65535." : ipProblem;
  const canPublish = guestPort !== null && hostPort !== null && ipProblem === "" && !busy;
  const open = !isLoopback(hostIP);

  const publish = async (e: FormEvent) => {
    e.preventDefault();
    if (!canPublish || guestPort === null || hostPort === null) {
      return;
    }
    setBusy(true);
    setFailure(null);
    const p: api.Port = { guest_port: guestPort, host_port: hostPort || guestPort, protocol: "tcp" as api.PortProtocol };
    if (hostIP.trim() !== "") {
      p.host_ip = hostIP.trim();
    }
    const r = await attempt(SandboxService.PublishPort(sandboxID, p));
    setBusy(false);
    if (r.error) {
      setFailure({ title: "Cannot publish the port", error: r.error });
      return;
    }
    setGuest("");
    setHost("");
    ports.reload();
  };

  const unpublish = async (p: api.Port) => {
    setBusy(true);
    setFailure(null);
    const r = await attempt(SandboxService.UnpublishPort(sandboxID, p.host_ip ?? "", p.host_port));
    setBusy(false);
    if (r.error) {
      setFailure({ title: "Cannot remove the port", error: r.error });
      return;
    }
    ports.reload();
  };

  const list = ports.data ?? [];
  return (
    <section className="settings-section" aria-labelledby="ports-title" data-testid="ports-section">
      <h2 id="ports-title">Published ports</h2>
      <p className="muted">A published port lets programs on the host connect to a port in the sandbox.</p>
      {ports.error ? <ErrorNote error={ports.error} title="Cannot list the ports" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      <div className="table-wrap">
        <table className="table" data-testid="ports-table">
          <thead>
            <tr>
              <th scope="col">Guest port</th>
              <th scope="col">Host address</th>
              <th scope="col">State</th>
              <th scope="col" className="num">
                Connections
              </th>
              <th scope="col" className="num actions-cell">
                <span className="muted">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {list.map((p) => (
              <tr key={`${p.host_ip ?? ""}|${p.host_port}`} data-testid="port-row">
                <td className="mono">{p.guest_port}</td>
                <td>
                  <span className="mono">
                    <Untrusted value={p.host_ip || DefaultHostIP} max={64} />:{p.host_port}
                  </span>
                  {!isLoopback(p.host_ip ?? "") ? <span className="badge warn">Open to the network</span> : null}
                </td>
                <td>
                  <PortState state={p.state} />
                  {p.error ? (
                    <div className="sub">
                      <Untrusted value={p.error} max={Limits.message} />
                    </div>
                  ) : null}
                </td>
                <td className="num">{p.connections ?? ""}</td>
                <td className="actions-cell">
                  <div className="actions">
                    <button type="button" className="btn small" disabled={busy} onClick={() => void unpublish(p)} aria-label={`Remove port ${p.host_port}`}>
                      Remove
                    </button>
                  </div>
                </td>
              </tr>
            ))}
            {list.length === 0 ? (
              <tr>
                <td colSpan={5} className="empty">
                  {ports.loading && !ports.data ? "Loading…" : "The sandbox has no published ports."}
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
      </div>
      <form className="inline-form" onSubmit={(e) => void publish(e)} aria-label="Publish a port" data-testid="publish-form">
        <div className="field">
          <label htmlFor="port-guest">Guest port</label>
          <input id="port-guest" className="input narrow" inputMode="numeric" value={guest} onChange={(e) => setGuest(e.target.value)} maxLength={5} />
        </div>
        <div className="field">
          <label htmlFor="port-host">Host port</label>
          <input
            id="port-host"
            className="input narrow"
            inputMode="numeric"
            value={host}
            placeholder="Same"
            onChange={(e) => setHost(e.target.value)}
            maxLength={5}
          />
        </div>
        <div className="field">
          <label htmlFor="port-ip">Host address</label>
          <input id="port-ip" className="input mono" value={hostIP} onChange={(e) => setHostIP(e.target.value)} maxLength={45} spellCheck={false} />
        </div>
        <button type="submit" className="btn" disabled={!canPublish}>
          Publish
        </button>
      </form>
      {problem ? <p className="field-error">{problem}</p> : null}
      {open && ipProblem === "" ? (
        <div className="note warn" role="note" data-testid="port-open-warning">
          <p>This address is not a loopback address. Other computers on your network can then connect to the port.</p>
        </div>
      ) : null}
    </section>
  );
}

function Rules({ sandbox }: { sandbox: api.Sandbox }) {
  const rules = useCall(() => NetworkService.Rules("", false), [sandbox.id]);
  const [busy, setBusy] = useState("");
  const [failure, setFailure] = useState<AppError | null>(null);
  const list = sandboxRules(rules.data ?? [], sandbox);

  const remove = async (r: api.PolicyRule) => {
    setBusy(r.id);
    setFailure(null);
    const res = await attempt(NetworkService.RemoveRule(r.id));
    setBusy("");
    if (res.error) {
      setFailure(res.error);
      return;
    }
    rules.reload();
  };

  return (
    <section className="settings-section" aria-labelledby="rules-title" data-testid="rules-section">
      <h2 id="rules-title">Network rules of this sandbox</h2>
      <p className="muted">
        These rules apply only to this sandbox. The global rules apply too. Manage all rules on the <a href={href("/policy")}>Network policy</a> screen, or
        add a rule from a row of the Network tab.
      </p>
      {rules.error ? <ErrorNote error={rules.error} title="Cannot list the rules" /> : null}
      {failure ? <ErrorNote error={failure} title="Cannot remove the rule" onDismiss={() => setFailure(null)} /> : null}
      <div className="table-wrap">
        <table className="table" data-mid="4" data-testid="sandbox-rules">
          <thead>
            <tr>
              <th scope="col">Decision</th>
              <th scope="col">Hosts</th>
              <th scope="col">Requests</th>
              <th scope="col">Source</th>
              <th scope="col" className="num actions-cell">
                <span className="muted">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {list.map((r) => {
              const block = removeBlock(r);
              return (
                <tr key={r.id} data-testid="sandbox-rule">
                  <td>
                    <span className={`badge ${r.decision === "allow" ? "ok" : "bad"}`}>{r.decision === "allow" ? "Allow" : "Deny"}</span>
                  </td>
                  <td>
                    <span className="cell-wrap mono" title={cleanText(ruleHosts(r), Limits.message)}>
                      <Untrusted value={ruleHosts(r)} max={Limits.message} />
                    </span>
                  </td>
                  <td>
                    <span className="cell-wrap" title={cleanText(ruleRequests(r), Limits.message)}>
                      <Untrusted value={ruleRequests(r)} max={Limits.message} empty="All" />
                    </span>
                  </td>
                  <td>{sourceLabel(r.source)}</td>
                  <td className="actions-cell">
                    <div className="actions">
                      <button
                        type="button"
                        className="btn small"
                        disabled={block !== "" || busy !== ""}
                        title={block || undefined}
                        onClick={() => void remove(r)}
                        aria-label={`Remove the rule ${r.id}`}
                      >
                        Remove
                      </button>
                    </div>
                  </td>
                </tr>
              );
            })}
            {list.length === 0 ? (
              <tr>
                <td colSpan={5} className="empty">
                  {rules.loading && !rules.data ? "Loading…" : "The sandbox has no rules of its own."}
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
      </div>
    </section>
  );
}

function Secrets({ sandbox }: { sandbox: api.Sandbox }) {
  const secrets = useCall(() => SecretService.List(), [sandbox.id]);
  const list = sandboxSecrets(secrets.data ?? [], sandbox);
  const services = sandbox.services ?? [];
  return (
    <section className="settings-section" aria-labelledby="secrets-title" data-testid="secrets-section">
      <h2 id="secrets-title">Secrets of this sandbox</h2>
      <p className="muted">
        The values stay on the host. The sandbox gets placeholders, and Sandpit puts the values into the requests to the allowed hosts. Manage the
        secrets on the <a href={href("/secrets")}>Secrets</a> screen.
      </p>
      {secrets.error ? <ErrorNote error={secrets.error} title="Cannot list the secrets" /> : null}
      {services.length > 0 ? (
        <p data-testid="sandbox-services">
          <span className="label">Credential services: </span>
          <Untrusted value={services.join(", ")} max={Limits.message} />
        </p>
      ) : null}
      <div className="table-wrap">
        <table className="table" data-testid="sandbox-secrets">
          <thead>
            <tr>
              <th scope="col">Name</th>
              <th scope="col">Kind</th>
              <th scope="col">Hosts</th>
              <th scope="col">Variables</th>
            </tr>
          </thead>
          <tbody>
            {list.map((s) => (
              <tr key={`${s.scope}/${s.name}`} data-testid="sandbox-secret">
                <td className="mono">
                  <Untrusted value={s.name} max={Limits.short} />
                </td>
                <td>{s.kind === "service" ? "Service" : "Custom"}</td>
                <td>
                  <span className="cell-clip mono">
                    <Untrusted value={(s.hosts ?? []).join(", ")} max={Limits.message} />
                  </span>
                </td>
                <td>
                  <span className="cell-clip mono">
                    <Untrusted value={(s.env ?? []).join(", ")} max={Limits.message} />
                  </span>
                </td>
              </tr>
            ))}
            {list.length === 0 ? (
              <tr>
                <td colSpan={4} className="empty">
                  {secrets.loading && !secrets.data ? "Loading…" : "The sandbox has no secrets of its own. It can use the global secrets."}
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
      </div>
    </section>
  );
}

/** MaxMcpRows is the most tools that the MCP section shows. */
const MaxMcpRows = 512;

/** McpStateCell shows the state of an MCP server in the sandbox. */
function McpStateCell({ state }: { state: string }) {
  const b = mcpStateBadge(state);
  if (!b) {
    return <Untrusted value={state} max={32} empty="Not known" />;
  }
  return <span className={`badge ${b.tone}`}>{b.text}</span>;
}

/** LastResult shows what the gateway knew of a server before it stopped. */
function LastResult({ result: r }: { result: McpResult }) {
  return (
    <span className="cell-wrap sub muted" data-testid="sandbox-mcp-last">
      Last result: {(mcpStateBadge(r.state)?.text ?? cleanText(r.state, 32)) || "not known"}
      {r.state === "ready" ? `, ${plural(r.tools, "tool", "tools")}` : ""}, <Ago value={r.at} />
      {r.error ? (
        <>
          . <Untrusted value={r.error} max={Limits.message} />
        </>
      ) : null}
    </span>
  );
}

/** needsTab tells if the MCP servers screen can fix the state of a server. */
function needsTab(s: McpStatus): boolean {
  return s.state === "needs_approval" || s.state === "needs_login" || (s.state === "disabled" && s.scope === GlobalScope);
}

function McpSection({ sandbox }: { sandbox: api.Sandbox }) {
  const running = isRunning(sandbox);
  const state = useCall(() => McpService.Sandbox(sandbox.id, false), [sandbox.id, sandbox.state]);
  const [tools, setTools] = useState<SandboxMcp | null>(null);
  const [toolsBusy, setToolsBusy] = useState(false);
  const [busy, setBusy] = useState("");
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const [note, setNote] = useState("");
  const data = state.data ?? null;
  const servers = data?.servers ?? [];

  // The tools of an earlier state of the sandbox do not apply any more.
  useEffect(() => {
    setTools(null);
  }, [sandbox.id, sandbox.state]);

  const loadTools = async () => {
    setToolsBusy(true);
    setFailure(null);
    const r = await attempt(McpService.Sandbox(sandbox.id, true));
    setToolsBusy(false);
    if (r.error) {
      setFailure({ title: "Cannot list the tools", error: r.error });
      return;
    }
    setTools(r.value ?? null);
  };

  const toggle = async (s: McpStatus, on: boolean) => {
    setBusy(mcpStatusID(s));
    setFailure(null);
    setNote("");
    const r = await attempt(McpService.SetEnabled(sandbox.name, s.name, on));
    setBusy("");
    if (r.error) {
      setFailure({ title: on ? "Cannot turn on the server" : "Cannot turn off the server", error: r.error });
    } else {
      const base = `Turned ${on ? "on" : "off"} the MCP server ${s.name} for this sandbox.`;
      setNote(r.value?.note ? `${base} ${r.value.note}` : base);
    }
    setTools(null);
    state.reload();
  };

  const toolList = (tools?.tools ?? []).slice(0, MaxMcpRows);
  return (
    <section className="settings-section" aria-labelledby="mcp-title" data-testid="mcp-section">
      <h2 id="mcp-title">MCP servers</h2>
      <p className="muted">
        The agents in this sandbox use these servers through the MCP gateway. The keys and the logins stay on the host. Manage the
        servers on the <a href={href("/mcp")}>MCP servers</a> screen.
      </p>
      {state.error ? <ErrorNote error={state.error} title="Cannot load the MCP state" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      {note ? (
        <div className="note info" role="status" data-testid="mcp-section-note">
          <p>
            <Untrusted value={note} max={Limits.message} />
          </p>
          <button type="button" className="btn small" onClick={() => setNote("")} aria-label="Close the message">
            Close
          </button>
        </div>
      ) : null}
      {data && !data.enabled ? (
        <p className="note info" data-testid="mcp-no-gateway">
          This sandbox has no MCP gateway. It was made with --no-mcp, or the setting mcp.gateway of the daemon is off. A change of
          the setting applies when the sandbox starts again.
        </p>
      ) : null}
      {data?.enabled && data.gateway_url ? (
        <dl className="details boxed">
          <dt>Gateway address</dt>
          <dd data-testid="mcp-gateway-url">
            <Untrusted value={data.gateway_url} max={Limits.path} className="mono" />
          </dd>
        </dl>
      ) : null}
      <div className="table-wrap">
        <table className="table" data-low="2 6" data-mid="3 5" data-testid="sandbox-mcp">
          <thead>
            <tr>
              <th scope="col">Server</th>
              <th scope="col">Scope</th>
              <th scope="col">Transport</th>
              <th scope="col">State</th>
              <th scope="col" className="num">
                Tools
              </th>
              <th scope="col">Last call</th>
              <th scope="col" className="num actions-cell">
                <span className="muted">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {servers.map((s) => (
              <tr key={mcpStatusID(s)} data-testid="sandbox-mcp-row" data-name={s.name} data-state={s.state}>
                <td>
                  <strong>
                    <Untrusted value={s.name} max={64} />
                  </strong>
                  {s.helper ? (
                    <span className="muted">
                      {" "}
                      (helper <Untrusted value={s.helper} max={Limits.short} className="mono" />)
                    </span>
                  ) : null}
                </td>
                <td>
                  <span className="cell-clip narrow">{s.scope === GlobalScope ? "All sandboxes" : "This sandbox"}</span>
                </td>
                <td>
                  <Untrusted value={transportText(s.transport)} max={64} />
                </td>
                <td>
                  <McpStateCell state={s.state} />
                  {s.error ? (
                    <span className="cell-wrap sub" title={cleanText(s.error, Limits.message)} data-testid="sandbox-mcp-error">
                      <Untrusted value={s.error} max={Limits.message} />
                    </span>
                  ) : null}
                  {s.last_result && s.state === "stopped" ? <LastResult result={s.last_result} /> : null}
                </td>
                <td className="num">{s.state === "ready" ? s.tools : <span className="muted">-</span>}</td>
                <td>
                  <Ago value={s.last_call_at} />
                </td>
                <td className="actions-cell">
                  <div className="actions">
                    {needsTab(s) ? (
                      <a className="btn small" href={href("/mcp")}>
                        {s.state === "needs_login" ? "Sign in" : s.state === "needs_approval" ? "Check and approve" : "Turn on"}
                      </a>
                    ) : s.state === "disabled" ? (
                      <button
                        type="button"
                        className="btn small"
                        disabled={busy !== ""}
                        onClick={() => void toggle(s, true)}
                        aria-label={`Turn on ${s.name} for this sandbox`}
                      >
                        Turn on
                      </button>
                    ) : s.state !== "denied" ? (
                      <button
                        type="button"
                        className="btn small"
                        disabled={busy !== ""}
                        onClick={() => void toggle(s, false)}
                        aria-label={`Turn off ${s.name} for this sandbox`}
                      >
                        Turn off
                      </button>
                    ) : null}
                  </div>
                </td>
              </tr>
            ))}
            {servers.length === 0 ? (
              <tr>
                <td colSpan={7} className="empty">
                  {state.loading && !data ? "Loading…" : "The sandbox has no MCP servers."}
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
      </div>
      {data && data.more_servers > 0 ? (
        <p className="muted">The list does not show {plural(data.more_servers, "more server", "more servers")}.</p>
      ) : null}
      {data?.enabled ? (
        <div className="toolbar">
          <button type="button" className="btn" disabled={toolsBusy || !running} onClick={() => void loadTools()} data-testid="mcp-show-tools">
            {toolsBusy ? "Loading the tools…" : tools ? "Load the tools again" : "Show the tools"}
          </button>
          {!running ? <span className="muted">Start the sandbox to list the tools.</span> : null}
        </div>
      ) : null}
      {tools ? (
        <div className="table-wrap">
          <table className="table" data-testid="sandbox-mcp-tools">
            <thead>
              <tr>
                <th scope="col">Tool</th>
                <th scope="col">Server</th>
                <th scope="col">Description</th>
                <th scope="col">Use</th>
              </tr>
            </thead>
            <tbody>
              {toolList.map((t, i) => (
                <tr key={`${t.server}/${t.name}/${i}`} data-testid="sandbox-mcp-tool" data-name={t.name}>
                  <td className="mono">
                    <Untrusted value={t.name} max={Limits.short} />
                  </td>
                  <td>
                    <Untrusted value={t.server} max={Limits.short} />
                  </td>
                  <td data-testid="sandbox-mcp-tool-description">
                    <Untrusted value={t.description} max={2048} multiline empty="-" />
                  </td>
                  <td>{t.allowed ? <span className="badge ok">Allowed</span> : <span className="badge bad">Blocked</span>}</td>
                </tr>
              ))}
              {toolList.length === 0 ? (
                <tr>
                  <td colSpan={4} className="empty">
                    No server that is ready has tools.
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      ) : null}
      {tools && (tools.more_tools > 0 || (tools.tools ?? []).length > MaxMcpRows) ? (
        <p className="muted">The list does not show all tools. Use sandpit mcp tools to see them.</p>
      ) : null}
    </section>
  );
}

export function SettingsTab({ sandbox, busy, onStart, onStop, onRemove }: SettingsTabProps) {
  const [saving, setSaving] = useState(false);
  const [saveState, setSaveState] = useState<{ ref: string; done: boolean; error: AppError | null } | null>(null);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  const running = isRunning(sandbox);
  const stopped = canStart(sandbox);

  const onStarted = useCallback(async (op: api.Operation, ref: string) => {
    setSaving(false);
    setSaveState({ ref, done: false, error: null });
    try {
      await SandboxService.Wait(op.id);
      if (live.current) {
        setSaveState({ ref, done: true, error: null });
      }
    } catch (err) {
      if (live.current) {
        setSaveState({ ref, done: true, error: toAppError(err) });
      }
    }
  }, []);

  return (
    <div className="sandbox-settings" data-testid="settings-tab">
      <section className="settings-section" aria-labelledby="details-title">
        <h2 id="details-title">Details</h2>
        <Details sandbox={sandbox} />
      </section>
      <section className="settings-section" aria-labelledby="actions-title" data-testid="actions-section">
        <h2 id="actions-title">Actions</h2>
        <div className="toolbar">
          {running ? (
            <button type="button" className="btn" disabled={busy !== ""} onClick={onStop} data-testid="settings-stop">
              Stop
            </button>
          ) : (
            <button type="button" className="btn" disabled={busy !== "" || !stopped} onClick={onStart} data-testid="settings-start">
              Start
            </button>
          )}
          <button
            type="button"
            className="btn"
            disabled={busy !== "" || saveState?.done === false}
            onClick={() => setSaving(true)}
            data-testid="save-template-button"
          >
            Save as template
          </button>
          <button type="button" className="btn danger" disabled={busy !== ""} onClick={onRemove} data-testid="settings-remove">
            Remove
          </button>
        </div>
        <p className="muted">
          Save as template makes a new template from the changes in this sandbox.
          {canSaveWorkspace(sandbox) ? " It can also keep the workspace." : ""}
        </p>
        {saveState && !saveState.done ? (
          <div className="note info" role="status" data-testid="save-progress">
            <p>
              Saving the template <Untrusted value={saveState.ref} max={Limits.short} className="mono" />…
            </p>
          </div>
        ) : null}
        {saveState?.done && !saveState.error ? (
          <div className="note info" role="status" data-testid="save-done">
            <p>
              Sandpit saved the template <Untrusted value={saveState.ref} max={Limits.short} className="mono" />. Find it on the{" "}
              <a href={href("/templates")}>Templates</a> screen.
            </p>
            <button type="button" className="btn small" onClick={() => setSaveState(null)}>
              Close
            </button>
          </div>
        ) : null}
        {saveState?.error ? <ErrorNote error={saveState.error} title="Cannot save the template" onDismiss={() => setSaveState(null)} /> : null}
      </section>
      <KitSection sandbox={sandbox} />
      <Ports sandbox={sandbox} />
      <Rules sandbox={sandbox} />
      <Secrets sandbox={sandbox} />
      <McpSection sandbox={sandbox} />
      {saving ? <SaveTemplateDialog sandbox={sandbox} onClose={() => setSaving(false)} onStarted={(op, ref) => void onStarted(op, ref)} /> : null}
    </div>
  );
}
