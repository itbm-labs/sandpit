// The Network tab: the last network decisions of the sandbox, then each
// new decision as it comes. The button of a row adds a network rule for the
// exact host and port of the row, or for its address and port when the row
// has no host name. It never makes a wildcard rule. A row has only the button
// that changes something: Allow for a host that Sandpit denies now, and Deny
// for a host that it allows now. When a rule changed the host after the
// connection, the row tells that too. A host with a deny rule has no button,
// because a deny rule always wins.
//
// A row of an MCP call shows the server and the tool. A network rule does
// not change an MCP call, so the row has no rule button. A connection of
// the MCP gateway to a remote server shows its host with an MCP badge, and
// it has the rule button: a rule for its host changes the connections of
// the gateway.
//
// The hosts, paths, servers, tools and reasons come from the guest and the
// daemon, so they show only through <Untrusted>.

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { href, pathFor } from "../../lib/router.ts";
import { type api, NetworkService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import { ApprovalsOffer, useApprovalSettings } from "../approvals/ApprovalsOff.tsx";
import {
  isMcpCall,
  isMcpRecord,
  isOfSandbox,
  LogLimit,
  MaxRows,
  mcpCallText,
  newestFirst,
  prependRecord,
  recordFromEvent,
  recordRule,
  ruleNow,
  ruleProblem,
  type RuleScope,
  ruleTarget,
} from "./model.ts";
import { useRules } from "./useRules.ts";

export interface NetworkTabProps {
  sandbox: api.Sandbox;
}

/** DenyWins tells why an allow rule has no effect. */
export const DenyWins = "A deny rule always wins. Remove the rule on the Network policy screen or on the Settings tab first.";

type Filter = "all" | "allow" | "deny" | "mcp";

function recordKey(r: api.NetworkRecord): string {
  const mcp = [r.mcp_server ?? "", r.mcp_tool ?? "", r.mcp_method ?? ""];
  return [r.time, r.host, r.ip ?? "", r.port, r.decision, r.rule_id, r.method ?? "", r.path ?? "", ...mcp, r.count ?? ""].join("\u0000");
}

function timeText(iso: string): string {
  const t = Date.parse(iso);
  if (!Number.isFinite(t)) {
    return "";
  }
  return new Date(t).toLocaleTimeString("en-GB", { hour: "2-digit", minute: "2-digit", second: "2-digit" });
}

function details(r: api.NetworkRecord): string {
  const parts: string[] = [];
  const call = isMcpRecord(r) ? mcpCallText(r) : "";
  if (call) {
    parts.push(call);
  } else if (r.method || r.path) {
    parts.push([r.method ?? "", r.path ?? ""].filter(Boolean).join(" "));
  }
  if (r.status) {
    parts.push(String(r.status));
  }
  if (r.reason) {
    parts.push(r.reason);
  }
  return parts.join(" · ");
}

export function NetworkTab({ sandbox }: NetworkTabProps) {
  const [rows, setRows] = useState<api.NetworkRecord[] | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [filter, setFilter] = useState<Filter>("all");
  const [scope, setScope] = useState<RuleScope>("sandbox");
  const [busy, setBusy] = useState("");
  const [made, setMade] = useState<{ decision: string; hosts: string[]; scope: RuleScope } | null>(null);
  const [failure, setFailure] = useState<AppError | null>(null);
  const live = useRef<api.NetworkRecord[]>([]);
  const rules = useRules(sandbox);
  const approvals = useApprovalSettings();
  const sandboxID = sandbox.id;

  const load = useCallback(async () => {
    live.current = [];
    const r = await attempt(NetworkService.Log({ sandbox: sandboxID, limit: LogLimit }));
    if (r.error) {
      setError(r.error);
      return;
    }
    // Keep the live rows that came while the log loaded.
    const seen = new Set<string>();
    const all = [...live.current, ...(r.value ?? [])].filter((x) => {
      const k = recordKey(x);
      if (seen.has(k)) {
        return false;
      }
      seen.add(k);
      return true;
    });
    setRows(newestFirst(all));
    setError(null);
  }, [sandboxID]);

  useEffect(() => {
    void load();
  }, [load]);

  useEvents(
    { types: [EventTypes.networkDecision] },
    (ev) => {
      if (!isOfSandbox(ev, sandbox)) {
        return;
      }
      const rec = recordFromEvent(ev);
      if (!rec) {
        return;
      }
      live.current = [rec, ...live.current].slice(0, MaxRows);
      setRows((rs) => prependRecord(rs ?? [], rec));
    },
    () => void load(),
  );

  const shown = useMemo(
    () => (rows ?? []).filter((r) => filter === "all" || (filter === "mcp" ? isMcpRecord(r) : r.decision === filter)),
    [rows, filter],
  );

  const makeRule = async (r: api.NetworkRecord, decision: "allow" | "deny", key: string) => {
    setBusy(key);
    setFailure(null);
    setMade(null);
    const res = await attempt(NetworkService.RuleForRecord(recordRule(sandbox, r, decision, scope)));
    setBusy("");
    if (res.error) {
      setFailure(res.error);
      return;
    }
    setMade({ decision, hosts: res.value?.hosts ?? [], scope });
    rules.reload();
  };
  const refresh = () => {
    void load();
    rules.reload();
  };
  // With approvals on, Sandpit asks the user about these rows.
  const unknown = shown.some((r) => r.decision === "deny" && ruleProblem(r) === "" && ruleNow(rules.list, sandbox, r) === "");

  return (
    <div className="network-tab" data-testid="network-tab">
      <div className="tab-toolbar">
        <label className="row">
          <span className="label">Show</span>
          <select className="input" value={filter} onChange={(e) => setFilter(e.target.value as Filter)} data-testid="network-filter">
            <option value="all">All decisions</option>
            <option value="allow">Allowed</option>
            <option value="deny">Denied</option>
            <option value="mcp">MCP gateway</option>
          </select>
        </label>
        <label className="row">
          <span className="label">New rules apply to</span>
          <select className="input" value={scope} onChange={(e) => setScope(e.target.value === "global" ? "global" : "sandbox")} data-testid="rule-scope">
            <option value="sandbox">This sandbox</option>
            <option value="global">All sandboxes</option>
          </select>
        </label>
        <button type="button" className="btn small" onClick={refresh}>
          Refresh
        </button>
        <span className="muted">
          The list shows the last {LogLimit} decisions, then new ones as they come. The rules of this sandbox are on its{" "}
          <a href={href(pathFor("/sandboxes/:id/:tab", { id: sandboxID, tab: "settings" }))}>Settings</a> tab. The rules for all sandboxes are on the <a href={href("/policy")}>Network policy</a>{" "}
          screen.
        </span>
      </div>
      {error ? <ErrorNote error={error} title="Cannot load the network decisions" /> : null}
      {failure ? <ErrorNote error={failure} title="Cannot add the rule" onDismiss={() => setFailure(null)} /> : null}
      {made ? (
        <div className="note info" role="status" data-testid="rule-made">
          <p>
            Sandpit added a rule that {made.decision === "allow" ? "allows" : "denies"}{" "}
            <Untrusted value={made.hosts.join(", ")} max={Limits.path} className="mono" /> for{" "}
            {made.scope === "sandbox" ? "this sandbox" : "all sandboxes"}.
          </p>
          <button type="button" className="btn small" onClick={() => setMade(null)} aria-label="Close the note">
            Close
          </button>
        </div>
      ) : null}
      {unknown ? <ApprovalsOffer settings={approvals} /> : null}
      <div className="table-wrap">
        <table className="table" data-low="5" data-mid="4" data-testid="network-table">
          <thead>
            <tr>
              <th scope="col">Time</th>
              <th scope="col">Destination</th>
              <th scope="col">Decision</th>
              <th scope="col">Path</th>
              <th scope="col">Rule</th>
              <th scope="col">Details</th>
              <th scope="col" className="num actions-cell">
                <span className="muted">Actions</span>
              </th>
            </tr>
          </thead>
          <tbody>
            {shown.map((r, i) => {
              const key = `${recordKey(r)}\u0000${i}`;
              const mcp = isMcpRecord(r);
              const call = isMcpCall(r);
              const target = call ? "" : ruleTarget(r);
              const label = cleanText(target, 120);
              const noRule = ruleProblem(r);
              const rule = noRule ? "" : ruleNow(rules.list, sandbox, r);
              // allowed tells what Sandpit does with a new connection.
              const allowed = (rule || r.decision) === "allow";
              const text = details(r);
              return (
                <tr key={key} data-testid="network-row" data-decision={r.decision} data-kind={mcp ? "mcp" : undefined}>
                  <td className="nowrap">{timeText(r.time)}</td>
                  <td>
                    {call ? (
                      <span className="cell-clip" data-testid="network-mcp">
                        <span className="badge info">MCP</span>{" "}
                        <Untrusted value={r.mcp_server || r.host || ""} max={Limits.short} className="mono" />
                        {r.mcp_tool ? (
                          <>
                            {" "}
                            <span className="muted">tool</span> <Untrusted value={r.mcp_tool} max={Limits.short} className="mono" />
                          </>
                        ) : null}
                      </span>
                    ) : (
                      <span className="cell-wrap host mono">
                        {mcp ? (
                          <>
                            <span className="badge info" title="A connection of the MCP gateway to a remote server">
                              MCP
                            </span>{" "}
                          </>
                        ) : null}
                        <Untrusted value={r.host || r.ip || ""} max={Limits.short} />
                        {r.port ? `:${r.port}` : ""}
                      </span>
                    )}
                  </td>
                  <td className="nowrap">
                    <span className={`badge ${r.decision === "allow" ? "ok" : "bad"}`}>{r.decision === "allow" ? "Allowed" : "Denied"}</span>
                    {rule && rule !== r.decision ? (
                      <span
                        className={`badge ${allowed ? "ok" : "bad"} now`}
                        title={`A rule ${allowed ? "allows" : "denies"} this host now. The rule applies to new connections.`}
                        data-testid="network-now"
                      >
                        {allowed ? "Allowed now" : "Denied now"}
                      </span>
                    ) : null}
                  </td>
                  <td className="nowrap">
                    <span className="cell-clip narrow">
                      <Untrusted value={r.path_type} max={20} />
                    </span>
                  </td>
                  <td>
                    <span className="cell-clip mono">
                      <Untrusted value={r.rule_id} max={Limits.short} />
                    </span>
                  </td>
                  <td>
                    <span className="cell-wrap" title={cleanText(text, Limits.message)}>
                      <Untrusted value={text} max={Limits.message} />
                    </span>
                  </td>
                  <td className="actions-cell">
                    <div className="actions">
                      {noRule ? (
                        <span className="muted nowrap" title={noRule}>
                          No rule
                        </span>
                      ) : rule === "deny" ? (
                        <span className="muted nowrap" title={DenyWins}>
                          Denied by a rule
                        </span>
                      ) : (
                        <button
                          type="button"
                          className={allowed ? "btn small danger" : "btn small"}
                          disabled={busy !== ""}
                          onClick={() => void makeRule(r, allowed ? "deny" : "allow", key)}
                          aria-label={`${allowed ? "Deny" : "Allow"} ${label}`}
                          title={`Add a rule that ${allowed ? "denies" : "allows"} ${label}`}
                        >
                          {allowed ? "Deny" : "Allow"}
                        </button>
                      )}
                    </div>
                  </td>
                </tr>
              );
            })}
            {shown.length === 0 ? (
              <tr>
                <td colSpan={7} className="empty" data-testid="network-empty">
                  {rows === null ? "Loading…" : "The sandbox has no network decisions in the log."}
                </td>
              </tr>
            ) : null}
          </tbody>
        </table>
      </div>
    </div>
  );
}
