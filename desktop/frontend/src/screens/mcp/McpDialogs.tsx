// The dialogs of the MCP servers screen:
//
//   - <AddMcpDialog> adds a remote server: a name, a scope, the https
//     address, and the authentication. The value of a secret does not go
//     here: the definition names a secret of the Secrets screen.
//   - <McpDefinitionDialog> shows a definition as the daemon has it now,
//     and approves it. A definition from an environment file comes from a
//     project, so each field shows only as escaped text.

import { type FormEvent, type ReactNode, useId, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Modal } from "../../components/Modal.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt, useCall } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { formatTime } from "../../lib/format.ts";
import { McpService, type McpServer } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { scopeLabel } from "../secrets/model.ts";
import { emptyMcpForm, mcpAuthText, mcpBadges, type McpForm, mcpFormProblem, mcpRequest, transportText } from "./model.ts";

/** MaxItems is the most entries of each list of a definition. */
const MaxItems = 128;

/**
 * MaxArg is the longest item of the program of a stdio server, as in the
 * daemon. The dialog shows each item in full before an approval.
 */
const MaxArg = 4096;

/** MaxURL is the longest server address and client ID, as in the daemon. */
const MaxURL = 2048;

export interface AddMcpDialogProps {
  scopes: readonly string[];
  onClose: () => void;
  /** onDone runs with the new definition. */
  onDone: (m: McpServer) => void;
}

export function AddMcpDialog({ scopes, onClose, onDone }: AddMcpDialogProps) {
  const ids = useId();
  const [form, setForm] = useState<McpForm>(emptyMcpForm);
  const [touched, setTouched] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);
  const problem = mcpFormProblem(form);
  const set =
    <K extends keyof McpForm>(k: K) =>
    (e: { target: { value: string } }) => {
      setTouched(true);
      setForm((f) => ({ ...f, [k]: e.target.value as McpForm[K] }));
    };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setTouched(true);
    if (saving || problem) {
      return;
    }
    setSaving(true);
    setError(null);
    const r = await attempt(McpService.AddRemote(mcpRequest(form)));
    setSaving(false);
    if (r.error || !r.value) {
      setError(r.error ?? { code: "internal", message: "The daemon did not add the server.", hint: "" });
      return;
    }
    onDone(r.value);
  };

  return (
    <Modal
      title="Add a remote MCP server"
      onClose={onClose}
      testId="mcp-add-dialog"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            Cancel
          </button>
          <button type="submit" form={`${ids}-form`} className="btn primary" disabled={saving || (touched && !!problem)}>
            {saving ? "Adding…" : "Add"}
          </button>
        </>
      }
    >
      <form id={`${ids}-form`} className="secrets-form" onSubmit={(e) => void submit(e)}>
        <p className="muted">
          The gateway of each sandbox connects to the server for the agents. Only the host connects to the server, and only with
          https.
        </p>
        <div className="field">
          <label htmlFor={`${ids}-name`}>Name</label>
          <input
            id={`${ids}-name`}
            className="input"
            value={form.name}
            onChange={set("name")}
            placeholder="linear"
            autoComplete="off"
            spellCheck={false}
            maxLength={32}
            data-autofocus
            data-testid="mcp-add-name"
          />
          <span className="help">
            1 to 32 lower-case letters, digits and &apos;-&apos;. When two servers have a tool with the same name, the agents see these
            tools as name__tool.
          </span>
        </div>
        <div className="field">
          <label htmlFor={`${ids}-scope`}>Scope</label>
          <select id={`${ids}-scope`} className="input" value={form.scope} onChange={set("scope")} data-testid="mcp-add-scope">
            {scopes.map((s) => (
              <option key={s} value={s}>
                {scopeLabel(s)}
              </option>
            ))}
          </select>
        </div>
        <div className="field">
          <label htmlFor={`${ids}-url`}>Address</label>
          <input
            id={`${ids}-url`}
            className="input mono"
            value={form.url}
            onChange={set("url")}
            placeholder="https://mcp.example.com/mcp"
            autoComplete="off"
            spellCheck={false}
            maxLength={2048}
            data-testid="mcp-add-url"
          />
        </div>
        <div className="field">
          <label htmlFor={`${ids}-transport`}>Transport</label>
          <select id={`${ids}-transport`} className="input" value={form.transport} onChange={set("transport")}>
            <option value="http">Streamable HTTP</option>
            <option value="sse">SSE (older servers)</option>
          </select>
        </div>
        <div className="field">
          <label htmlFor={`${ids}-auth`}>Authentication</label>
          <select id={`${ids}-auth`} className="input" value={form.auth} onChange={set("auth")} data-testid="mcp-add-auth">
            <option value="none">None</option>
            <option value="secret">A secret from the Secrets screen</option>
            <option value="oauth">OAuth login</option>
          </select>
        </div>
        {form.auth === "secret" ? (
          <>
            <div className="field">
              <label htmlFor={`${ids}-secret`}>Secret</label>
              <input
                id={`${ids}-secret`}
                className="input mono"
                value={form.secret}
                onChange={set("secret")}
                placeholder="github"
                autoComplete="off"
                spellCheck={false}
                maxLength={128}
                data-testid="mcp-add-secret"
              />
              <span className="help">The name of a secret. Set its value on the Secrets screen. The value never goes into a sandbox.</span>
            </div>
            <div className="field">
              <label htmlFor={`${ids}-kind`}>Sent as</label>
              <select id={`${ids}-kind`} className="input" value={form.kind} onChange={set("kind")}>
                <option value="bearer">Bearer token</option>
                <option value="header">A header</option>
                <option value="basic-password">Basic password</option>
              </select>
            </div>
            {form.kind === "header" ? (
              <div className="field">
                <label htmlFor={`${ids}-header`}>Header</label>
                <input
                  id={`${ids}-header`}
                  className="input mono"
                  value={form.header}
                  onChange={set("header")}
                  placeholder="X-Api-Key"
                  autoComplete="off"
                  spellCheck={false}
                  maxLength={128}
                />
              </div>
            ) : null}
          </>
        ) : null}
        {form.auth === "oauth" ? (
          <>
            <div className="field">
              <label htmlFor={`${ids}-client`}>Client ID</label>
              <input
                id={`${ids}-client`}
                className="input mono"
                value={form.clientID}
                onChange={set("clientID")}
                autoComplete="off"
                spellCheck={false}
                maxLength={2048}
              />
              <span className="help">Optional. Give it only for a server that does not register clients.</span>
            </div>
            <div className="field">
              <label htmlFor={`${ids}-scopes`}>OAuth scopes</label>
              <input
                id={`${ids}-scopes`}
                className="input mono"
                value={form.scopes}
                onChange={set("scopes")}
                autoComplete="off"
                spellCheck={false}
              />
              <span className="help">Optional. Separate the scopes with commas or spaces. Sign in after you add the server.</span>
            </div>
          </>
        ) : null}
        {touched && problem ? (
          <p className="secrets-problem" role="alert">
            {problem}
          </p>
        ) : null}
        <ErrorNote error={error} title="Cannot add the server" />
      </form>
    </Modal>
  );
}

export interface McpDefinitionDialogProps {
  server: McpServer;
  /** approve shows the Approve button for a definition that waits. */
  approve: boolean;
  onClose: () => void;
  /** onApproved runs after the approval. */
  onApproved: (m: McpServer) => void;
}

export function McpDefinitionDialog({ server, approve, onClose, onApproved }: McpDefinitionDialogProps) {
  // The dialog reads the definition again, so the approval is for the
  // definition that the user sees now.
  const def = useCall(() => McpService.Get(server.scope, server.name), [server.scope, server.name]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const m = def.data ?? null;
  const waits = !!m && !m.approved;

  const doApprove = async () => {
    if (!m || busy) {
      return;
    }
    setBusy(true);
    setError(null);
    const r = await attempt(McpService.Approve(m.scope, m.name));
    setBusy(false);
    if (r.error || !r.value) {
      setError(r.error ?? { code: "internal", message: "The daemon did not approve the server.", hint: "" });
      return;
    }
    onApproved(r.value);
  };

  return (
    <Modal
      title={approve && waits ? "Check and approve the MCP server" : "MCP server"}
      onClose={onClose}
      testId="mcp-definition"
      footer={
        <>
          <button type="button" className="btn" onClick={onClose}>
            {approve && waits ? "Cancel" : "Close"}
          </button>
          {approve && waits ? (
            <button type="button" className="btn primary" onClick={() => void doApprove()} disabled={busy} data-testid="mcp-approve">
              {busy ? "Approving…" : "Approve"}
            </button>
          ) : null}
        </>
      }
    >
      <div className="secrets-form">
        {def.loading && !m ? <p className="muted">Loading the definition…</p> : null}
        <ErrorNote error={def.error} title="Cannot load the definition" />
        {m ? <Definition m={m} /> : null}
        {approve && m && m.approved ? <p className="muted">The server is approved.</p> : null}
        <ErrorNote error={error} title="Cannot approve the server" />
      </div>
    </Modal>
  );
}

function Row({ label, children, testId }: { label: string; children: ReactNode; testId?: string }) {
  return (
    <>
      <dt>{label}</dt>
      <dd data-testid={testId}>{children}</dd>
    </>
  );
}

/** List shows a list of names, one for each line, or a dash. max is the longest item in characters. */
function List({ items, mono, max = Limits.path }: { items: readonly string[] | null; mono?: boolean; max?: number }) {
  const list = (items ?? []).slice(0, MaxItems);
  if (list.length === 0) {
    return <span className="muted">-</span>;
  }
  return (
    <ul className={mono ? "plain-list mono" : "plain-list"}>
      {list.map((x, i) => (
        <li key={i}>
          <Untrusted value={x} max={max} />
        </li>
      ))}
    </ul>
  );
}

/** Definition shows each field of a definition as escaped text. */
function Definition({ m }: { m: McpServer }) {
  const env = m.source === "env";
  const stdio = m.transport === "stdio";
  return (
    <>
      {env && !m.approved ? (
        <div className="note mcp-warning" role="note" data-testid="mcp-env-warning">
          <p>
            This definition comes from an environment file of a project. Check the address, the program and the hosts before you
            approve it. An approved server gets the secrets that the definition names.
          </p>
        </div>
      ) : null}
      {stdio ? (
        <p className="muted">The program runs in a helper sandbox, not on this computer. The helper sandbox can connect only to the hosts below.</p>
      ) : null}
      <dl className="details mcp-definition" data-testid="mcp-definition-fields">
        <Row label="Name">
          <Untrusted value={m.name} max={64} />
        </Row>
        <Row label="Scope">
          <Untrusted value={scopeLabel(m.scope)} max={Limits.short} />
        </Row>
        <Row label="Source">{env ? "An environment file" : "You (the CLI, the API or the app)"}</Row>
        <Row label="State">
          <span className="mcp-states">
            {mcpBadges(m).map((b) => (
              <span key={b.text} className={`badge ${b.tone}`} title={b.title}>
                {b.text}
              </span>
            ))}
          </span>
        </Row>
        <Row label="Transport">
          <Untrusted value={transportText(m.transport)} max={64} />
        </Row>
        {stdio ? (
          <>
            <Row label="Program" testId="mcp-def-command">
              <List items={m.command} mono max={MaxArg} />
            </Row>
            <Row label="Helper template">
              <Untrusted value={m.image} max={Limits.path} className="mono" empty="The default template" />
            </Row>
            <Row label="Variables">
              <List items={m.env} mono />
            </Row>
            <Row label="Secrets" testId="mcp-def-secrets">
              <List items={m.secrets} mono />
            </Row>
            <Row label="Hosts of the helper" testId="mcp-def-hosts">
              <List items={m.network_allow} mono />
            </Row>
          </>
        ) : (
          <>
            <Row label="Address" testId="mcp-def-url">
              <Untrusted value={m.url} max={MaxURL} className="mono" />
            </Row>
            <Row label="Headers">
              <List items={m.headers} mono />
            </Row>
          </>
        )}
        <Row label="Authentication" testId="mcp-def-auth">
          <Untrusted value={mcpAuthText(m)} max={Limits.message} />
        </Row>
        {m.oauth ? (
          <>
            <Row label="Client ID">
              <Untrusted value={m.client_id} max={MaxURL} className="mono" empty="Registered by Sandpit" />
            </Row>
            <Row label="OAuth scopes">
              <List items={m.scopes} mono />
            </Row>
          </>
        ) : null}
        <Row label="Allowed tools">
          {(m.tools_allow ?? []).length > 0 ? <List items={m.tools_allow} mono /> : <span className="muted">All</span>}
        </Row>
        <Row label="Blocked tools">
          <List items={m.tools_deny} mono />
        </Row>
        {m.tool_prefix ? (
          <Row label="Tool prefix">
            <Untrusted value={m.tool_prefix} max={64} className="mono" />
          </Row>
        ) : null}
        {m.timeout_seconds > 0 ? <Row label="Time limit of a call">{`${m.timeout_seconds} s`}</Row> : null}
        <Row label="Agents">
          {(m.agents ?? []).length > 0 ? <List items={m.agents} /> : <span className="muted">All agents</span>}
        </Row>
        {(m.forward ?? []).length > 0 ? (
          <Row label="Requests to the agent">
            <List items={m.forward} />
          </Row>
        ) : null}
        {m.created_at ? <Row label="Added">{formatTime(m.created_at)}</Row> : null}
      </dl>
    </>
  );
}
