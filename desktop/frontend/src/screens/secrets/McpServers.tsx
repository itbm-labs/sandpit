// The MCP servers tab of the Secrets screen (/secrets/mcp): the MCP server
// definitions of the daemon, for all sandboxes and for single sandboxes.
// Add a remote server, Check and approve, Sign in, Sign out, Turn on, Turn
// off and Remove.
//
// The gateway of each sandbox connects to the servers for the agents. The
// keys and the OAuth tokens of a server stay on the host. The app never
// gets a token, and the definitions have the names of the headers and the
// variables, not their values. A definition from an environment file comes
// from a project, so every text shows only through <Untrusted>.

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { checkDaemon, useDaemon } from "../../lib/daemon.ts";
import { type AppError, Codes, toAppError } from "../../lib/errors.ts";
import { plural } from "../../lib/format.ts";
import { McpService, type McpServer, SandboxService, SystemService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { AddMcpDialog, McpDefinitionDialog } from "./McpDialogs.tsx";
import { McpLoginDialog } from "./McpLoginDialog.tsx";
import { canSignIn, hasLogin, mcpAuthText, mcpBadges, mcpID, mcpTarget, signedIn, sortMcp, transportText } from "./mcp.ts";
import { scopeLabel, scopeOptions } from "./model.ts";
import { SecretsTabs } from "./Tabs.tsx";
import "./secrets.css";

/** Dialog is the dialog that shows. */
type Dialog =
  | { kind: "add" }
  | { kind: "show"; server: McpServer; approve: boolean }
  | { kind: "login"; server: McpServer }
  | { kind: "logout"; server: McpServer }
  | { kind: "remove"; server: McpServer };

interface Data {
  items: McpServer[];
  more: number;
}

/** summaryText returns the line under the title. */
function summaryText(d: Data): string {
  const waiting = d.items.filter((m) => !m.approved).length;
  const s = plural(d.items.length + d.more, "MCP server", "MCP servers");
  return waiting > 0 ? `${s}, ${waiting} ${waiting === 1 ? "waits" : "wait"} for approval` : s;
}

export function McpServersTab() {
  const daemon = useDaemon();
  // offline tells that the daemon does not answer. Until the first answer,
  // the screen assumes that it answers.
  const offline = daemon.known && !daemon.connected;
  const [data, setData] = useState<Data | null>(null);
  const [gateway, setGateway] = useState<boolean | null>(null);
  const [sandboxes, setSandboxes] = useState<string[]>([]);
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [busy, setBusy] = useState("");
  const [note, setNote] = useState("");
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    try {
      const list = await McpService.List("");
      if (!live.current) {
        return;
      }
      setData({ items: list?.items ?? [], more: list?.more ?? 0 });
      setLoadError(null);
    } catch (err) {
      if (!live.current) {
        return;
      }
      const e = toAppError(err);
      setLoadError(e);
      if (e.code === Codes.unavailable) {
        void checkDaemon();
      }
      return;
    }
    // The gateway state and the sandbox names only add to the tab: a
    // failure leaves them out.
    const [info, rows] = await Promise.all([attempt(SystemService.Info()), attempt(SandboxService.List())]);
    if (!live.current) {
      return;
    }
    const g = info.value?.mcp?.gateway;
    setGateway(typeof g === "boolean" ? g : null);
    setSandboxes((rows.value ?? []).map((row) => row.sandbox.name));
  }, []);

  useEffect(() => {
    if (!offline) {
      void load();
    }
  }, [load, offline]);

  const servers = useMemo(() => sortMcp(data?.items ?? []), [data]);
  const scopes = useMemo(() => scopeOptions(sandboxes), [sandboxes]);

  const done = (text: string) => {
    setDialog(null);
    setNote(text);
    void load();
  };

  // run runs an action of a row, and shows its error or its note.
  const run = async (m: McpServer, title: string, call: () => Promise<string>) => {
    setBusy(mcpID(m));
    setFailure(null);
    try {
      const text = await call();
      if (live.current) {
        setNote(text);
      }
    } catch (err) {
      if (live.current) {
        setFailure({ title, error: toAppError(err) });
      }
    }
    if (live.current) {
      setBusy("");
      void load();
    }
  };

  const toggle = (m: McpServer) =>
    run(m, m.enabled ? "Cannot turn off the server" : "Cannot turn on the server", async () => {
      const r = await McpService.SetEnabled(m.scope, m.name, !m.enabled);
      const base = `Turned ${m.enabled ? "off" : "on"} the MCP server ${m.name} (${scopeLabel(m.scope)}).`;
      return r?.note ? `${base} ${r.note}` : base;
    });

  const logout = (m: McpServer) => {
    setDialog(null);
    void run(m, "Cannot sign out", async () => {
      await McpService.Logout(m.scope, m.name);
      return `Signed out of the MCP server ${m.name} (${scopeLabel(m.scope)}).`;
    });
  };

  const remove = (m: McpServer) => {
    setDialog(null);
    void run(m, "Cannot remove the server", async () => {
      await McpService.Remove(m.scope, m.name);
      return `Removed the MCP server ${m.name} (${scopeLabel(m.scope)}).`;
    });
  };

  return (
    <Page
      title="Secrets"
      testId="screen-mcp"
      subtitle={data ? summaryText(data) : "Loading the MCP servers…"}
      actions={
        <>
          <button type="button" className="btn" onClick={() => void load()} disabled={offline}>
            Refresh
          </button>
          <button type="button" className="btn primary" onClick={() => setDialog({ kind: "add" })} disabled={offline} data-testid="mcp-add">
            Add a remote server
          </button>
        </>
      }
    >
      <SecretsTabs current="mcp" />
      {loadError && !offline ? <ErrorNote error={loadError} title="Cannot list the MCP servers" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      {note ? (
        <div className="note info" role="status" data-testid="mcp-note">
          <p>
            <Untrusted value={note} max={Limits.message} />
          </p>
          <button type="button" className="btn small" onClick={() => setNote("")} aria-label="Close the message">
            Close
          </button>
        </div>
      ) : null}
      {gateway === false ? (
        <div className="note info" role="note" data-testid="mcp-gateway-off">
          <p>
            The MCP gateway is off. A sandbox that starts now does not get the MCP servers. To turn the gateway on, set mcp.gateway
            in the configuration of the daemon.
          </p>
        </div>
      ) : null}

      <section className="secrets-section" aria-labelledby="mcp-servers">
        <h2 id="mcp-servers">MCP servers</h2>
        <p className="muted">
          The gateway of each sandbox connects to these servers for the agents. The keys and the logins stay on this computer. A
          server from an environment file waits for your approval.
        </p>
        <div className="table-wrap">
          <table className="table" data-testid="mcp-table">
            <thead>
              <tr>
                <th scope="col">Name and scope</th>
                <th scope="col">Server and authentication</th>
                <th scope="col">State</th>
                <th scope="col" className="num">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {servers.map((m) => (
                <McpRow
                  key={mcpID(m)}
                  m={m}
                  disabled={offline || busy !== ""}
                  onShow={(approve) => setDialog({ kind: "show", server: m, approve })}
                  onLogin={() => setDialog({ kind: "login", server: m })}
                  onLogout={() => setDialog({ kind: "logout", server: m })}
                  onToggle={() => void toggle(m)}
                  onRemove={() => setDialog({ kind: "remove", server: m })}
                />
              ))}
              {servers.length === 0 ? (
                <tr>
                  <td colSpan={4} className="empty" data-testid="mcp-empty">
                    {data ? (
                      <>
                        You have no MCP servers. Select <strong>Add a remote server</strong> to add one.
                      </>
                    ) : (
                      "Loading…"
                    )}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
        {data && data.more > 0 ? (
          <p className="muted" data-testid="mcp-more">
            The list does not show {plural(data.more, "more definition", "more definitions")}. Use sandpit mcp ls to see all.
          </p>
        ) : null}
        <p className="muted">
          A stdio server runs its program in a helper sandbox. Add it with the command sandpit mcp add, or in an environment file.
        </p>
      </section>

      {dialog?.kind === "add" ? (
        <AddMcpDialog
          scopes={scopes}
          onClose={() => setDialog(null)}
          onDone={(m) =>
            done(m.oauth ? `Added the MCP server ${m.name}. Select Sign in to log in to it.` : `Added the MCP server ${m.name}.`)
          }
        />
      ) : null}
      {dialog?.kind === "show" ? (
        <McpDefinitionDialog
          server={dialog.server}
          approve={dialog.approve}
          onClose={() => setDialog(null)}
          onApproved={(m) => done(`Approved the MCP server ${m.name} (${scopeLabel(m.scope)}).`)}
        />
      ) : null}
      {dialog?.kind === "login" ? (
        <McpLoginDialog server={dialog.server} onClose={() => setDialog(null)} onDone={() => void load()} />
      ) : null}
      {dialog?.kind === "logout" ? (
        <ConfirmDialog title="Sign out of the server?" confirmLabel="Sign out" danger onConfirm={() => logout(dialog.server)} onCancel={() => setDialog(null)}>
          <p>
            Sandpit removes the login of the MCP server <strong><Untrusted value={dialog.server.name} max={64} /></strong> (
            <Untrusted value={scopeLabel(dialog.server.scope)} max={Limits.short} />) from this computer.
          </p>
          <p className="muted">The agents cannot use the server until you sign in again.</p>
        </ConfirmDialog>
      ) : null}
      {dialog?.kind === "remove" ? (
        <ConfirmDialog title="Remove the server?" confirmLabel="Remove" danger onConfirm={() => remove(dialog.server)} onCancel={() => setDialog(null)}>
          <p>
            Sandpit removes the definition of the MCP server <strong><Untrusted value={dialog.server.name} max={64} /></strong> (
            <Untrusted value={scopeLabel(dialog.server.scope)} max={Limits.short} />
            ).
          </p>
          <p className="muted">The agents in the sandboxes cannot use the server any more. The secrets stay on the Secrets tab.</p>
        </ConfirmDialog>
      ) : null}
    </Page>
  );
}

interface McpRowProps {
  m: McpServer;
  disabled: boolean;
  onShow: (approve: boolean) => void;
  onLogin: () => void;
  onLogout: () => void;
  onToggle: () => void;
  onRemove: () => void;
}

function McpRow({ m, disabled, onShow, onLogin, onLogout, onToggle, onRemove }: McpRowProps) {
  const fromEnv = m.source === "env";
  return (
    <tr data-testid="mcp-row" data-name={m.name} data-scope={m.scope} data-approved={m.approved ? "true" : "false"}>
      <td className="nowrap">
        <strong>
          <Untrusted value={m.name} max={64} />
        </strong>
        <span className="mcp-sub muted">
          <span className="cell-clip narrow">
            <Untrusted value={scopeLabel(m.scope)} max={Limits.short} />
          </span>
          {fromEnv ? " (environment file)" : null}
        </span>
      </td>
      <td>
        <span className="cell-clip mono mcp-target" title={transportText(m.transport)}>
          <Untrusted value={mcpTarget(m)} max={Limits.path} />
        </span>
        <span className="mcp-sub muted">
          <span className="cell-clip mcp-target">
            <Untrusted value={mcpAuthText(m)} max={Limits.path} />
          </span>
        </span>
      </td>
      <td data-testid="mcp-state">
        <span className="mcp-states">
          {mcpBadges(m).map((b) => (
            <span key={b.text} className={`badge ${b.tone}`} title={b.title}>
              {b.text}
            </span>
          ))}
        </span>
      </td>
      <td>
        <div className="actions">
          {!m.approved ? (
            <button type="button" className="btn small primary" disabled={disabled} onClick={() => onShow(true)} aria-label={`Check and approve ${m.name}`}>
              Check and approve
            </button>
          ) : (
            <button type="button" className="btn small" disabled={disabled} onClick={() => onShow(false)} aria-label={`Show the definition of ${m.name}`}>
              Details
            </button>
          )}
          {canSignIn(m) && !signedIn(m) ? (
            <button type="button" className="btn small" disabled={disabled} onClick={onLogin} aria-label={`Sign in to ${m.name}`}>
              Sign in
            </button>
          ) : null}
          {hasLogin(m) ? (
            <button type="button" className="btn small" disabled={disabled} onClick={onLogout} aria-label={`Sign out of ${m.name}`}>
              Sign out
            </button>
          ) : null}
          <button
            type="button"
            className="btn small"
            disabled={disabled || !m.approved}
            title={m.approved ? undefined : "Approve the server first."}
            onClick={onToggle}
            aria-label={`${m.enabled ? "Turn off" : "Turn on"} ${m.name}`}
          >
            {m.enabled ? "Turn off" : "Turn on"}
          </button>
          <button type="button" className="btn small danger" disabled={disabled} onClick={onRemove} aria-label={`Remove ${m.name}`}>
            Remove
          </button>
        </div>
      </td>
    </tr>
  );
}
