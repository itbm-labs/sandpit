// The Settings tab: the details of the sandbox, its published ports, its
// network rules and its secrets, and the actions "Save as template", Stop
// or Start, and Remove. The screen runs Start, Stop and Remove, because the
// header and the Terminal tab use them too.
//
// The names, paths, hosts and labels come from the daemon or the guest, so
// they show only through <Untrusted>. The app never gets the value of a
// secret: the list has only the names.

import { type FormEvent, type ReactNode, useCallback, useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { StateBadge } from "../../components/StateBadge.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt, useCall } from "../../lib/call.ts";
import { type AppError, toAppError } from "../../lib/errors.ts";
import { formatBytes, formatTime } from "../../lib/format.ts";
import { href } from "../../lib/router.ts";
import { type api, NetworkService, SandboxService, SecretService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { removeBlock, ruleHosts, ruleRequests, sourceLabel } from "../policy/model.ts";
import { canSaveWorkspace, canStart, DefaultHostIP, hostIPProblem, isLoopback, isRunning, parsePort, sandboxRules, sandboxSecrets } from "./model.ts";
import { KitSection } from "./KitSection.tsx";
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
    <dl className="details" data-testid="sandbox-details">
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
        <Untrusted value={sb.template?.ref} max={Limits.path} className="mono" />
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
      {sb.workdir ? (
        <Detail label="Start folder">
          <Untrusted value={sb.workdir} max={Limits.path} className="mono" />
        </Detail>
      ) : null}
      {sb.review ? (
        <Detail label="Changes to review">
          {sb.review.pending ?? 0}
          {sb.review.checked_at ? <span className="muted"> (checked {formatTime(sb.review.checked_at)})</span> : null}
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
        <Detail label="Works only partly">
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

/** portStates are the labels and badge styles of the states of a port. */
const portStates: Record<string, { label: string; style: string }> = {
  listening: { label: "Listening", style: "ok" },
  stopped: { label: "Stopped", style: "" },
  failed: { label: "Failed", style: "bad" },
};

function PortState({ state }: { state: unknown }) {
  const s = typeof state === "string" ? state : "";
  const known = Object.hasOwn(portStates, s) ? portStates[s] : null;
  return (
    <span className={`badge ${known ? known.style : ""}`} data-state={known ? s : "unknown"}>
      {known ? known.label : <Untrusted value={s} max={20} empty="Unknown" />}
    </span>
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
              <th scope="col" className="num">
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
                <td>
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
        <table className="table" data-testid="sandbox-rules">
          <thead>
            <tr>
              <th scope="col">Decision</th>
              <th scope="col">Hosts</th>
              <th scope="col">Requests</th>
              <th scope="col">Source</th>
              <th scope="col" className="num">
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
                    <span className="cell-clip wide mono">
                      <Untrusted value={ruleHosts(r)} max={Limits.message} />
                    </span>
                  </td>
                  <td>
                    <span className="cell-clip">
                      <Untrusted value={ruleRequests(r)} max={Limits.message} empty="All" />
                    </span>
                  </td>
                  <td>{sourceLabel(r.source)}</td>
                  <td>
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
      {saving ? <SaveTemplateDialog sandbox={sandbox} onClose={() => setSaving(false)} onStarted={(op, ref) => void onStarted(op, ref)} /> : null}
    </div>
  );
}
