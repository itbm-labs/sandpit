// Rules of the MCP servers screen that do not need React. The Go side and the
// daemon check every value again; these checks give a quick answer in the
// dialogs. The texts come from the daemon or from an environment file, so
// the screens show them only through <Untrusted>.

import type { McpRemoteRequest, McpServer, McpStatus } from "../../lib/services.ts";
import { GlobalScope, splitList } from "../secrets/model.ts";

/** McpNamePattern is the form of an MCP server name, as in the API. */
export const McpNamePattern = /^[a-z0-9][a-z0-9-]{0,31}$/;

/** MaxMcpURL is the longest server URL in bytes, as in the daemon. */
export const MaxMcpURL = 2048;

/** MaxMcpScopes is the largest number of OAuth scopes. */
export const MaxMcpScopes = 32;

const secretPattern = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/;
const headerPattern = /^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,128}$/;

/** McpForm is the form of the "Add a remote server" dialog. */
export interface McpForm {
  name: string;
  scope: string;
  transport: "http" | "sse";
  url: string;
  auth: "none" | "secret" | "oauth";
  secret: string;
  kind: "bearer" | "header" | "basic-password";
  header: string;
  clientID: string;
  scopes: string;
}

/** emptyMcpForm returns the form of a new remote server. */
export function emptyMcpForm(): McpForm {
  return {
    name: "",
    scope: GlobalScope,
    transport: "http",
    url: "",
    auth: "none",
    secret: "",
    kind: "bearer",
    header: "",
    clientID: "",
    scopes: "",
  };
}

/** mcpFormProblem returns why the form is not valid, or "". */
export function mcpFormProblem(f: McpForm): string {
  const name = f.name.trim();
  if (name === "") {
    return "Type a name.";
  }
  if (!McpNamePattern.test(name)) {
    return "The name can have 1 to 32 lower-case letters, digits and '-'. It must start with a letter or a digit.";
  }
  const url = f.url.trim();
  if (url === "") {
    return "Type the address of the server.";
  }
  if (new TextEncoder().encode(url).length > MaxMcpURL) {
    return `The address can have at most ${MaxMcpURL} bytes.`;
  }
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    return "The address is not a valid URL.";
  }
  if (u.protocol !== "https:" || u.hostname === "") {
    return "The address must start with https://.";
  }
  if (u.username !== "" || u.password !== "") {
    return "Do not put a user name or a password in the address. Use a secret.";
  }
  if (f.auth === "secret") {
    const secret = f.secret.trim();
    if (secret === "") {
      return "Type the name of the secret.";
    }
    if (!secretPattern.test(secret)) {
      return "The secret name can have 1 to 128 letters, digits, '.', '_' and '-'.";
    }
    if (f.kind === "header" && !headerPattern.test(f.header.trim())) {
      return "Type the name of the header that gets the secret.";
    }
  }
  if (f.auth === "oauth" && splitList(f.scopes).length > MaxMcpScopes) {
    return `Give at most ${MaxMcpScopes} OAuth scopes.`;
  }
  return "";
}

/** mcpRequest returns the request of the Go side from the form. */
export function mcpRequest(f: McpForm): McpRemoteRequest {
  const secret = f.auth === "secret";
  const oauth = f.auth === "oauth";
  return {
    name: f.name.trim(),
    scope: f.scope,
    transport: f.transport,
    url: f.url.trim(),
    auth: f.auth,
    secret: secret ? f.secret.trim() : "",
    kind: secret ? f.kind : "",
    header: secret && f.kind === "header" ? f.header.trim() : "",
    client_id: oauth ? f.clientID.trim() : "",
    scopes: oauth ? splitList(f.scopes) : [],
  };
}

/** mcpID returns the key of a definition: its scope and its name. */
export function mcpID(m: { scope: string; name: string }): string {
  return `${m.scope}/${m.name}`;
}

/** sortMcp sorts definitions: the global scope first, then by scope and name. */
export function sortMcp(list: readonly McpServer[]): McpServer[] {
  return [...list].sort((a, b) => {
    if (a.scope !== b.scope) {
      if (a.scope === GlobalScope) {
        return -1;
      }
      if (b.scope === GlobalScope) {
        return 1;
      }
      return a.scope.localeCompare(b.scope, "en");
    }
    return a.name.localeCompare(b.name, "en");
  });
}

/** mcpTarget returns the address or the command of a server. */
export function mcpTarget(m: McpServer): string {
  if (m.transport === "stdio") {
    return (m.command ?? []).join(" ");
  }
  return m.url;
}

/** transportText returns the label of a transport. */
export function transportText(t: string): string {
  switch (t) {
    case "http":
      return "HTTP";
    case "sse":
      return "SSE";
    case "stdio":
      return "Program in a helper sandbox";
    default:
      return t;
  }
}

/** authKindText returns the label of the kind of an auth secret. */
function authKindText(kind: string, header: string): string {
  switch (kind) {
    case "header":
      return `header ${header}`;
    case "basic-password":
      return "basic password";
    default:
      return "bearer token";
  }
}

/** mcpAuthText returns the authentication of a server as text. */
export function mcpAuthText(m: McpServer): string {
  if (m.oauth) {
    return "OAuth login";
  }
  if (m.auth_secret) {
    return `Secret ${m.auth_secret} (${authKindText(m.auth_kind, m.auth_header)})`;
  }
  const secrets = m.secrets ?? [];
  if (secrets.length > 0) {
    return `Secrets: ${secrets.join(", ")}`;
  }
  return "None";
}

/** Badge is a state label with its colour class. */
export interface Badge {
  text: string;
  tone: "ok" | "warn" | "bad" | "info";
  title?: string;
}

/** mcpBadges returns the state of a definition: approval, on or off, and login. */
export function mcpBadges(m: McpServer): Badge[] {
  const out: Badge[] = [];
  if (!m.approved) {
    out.push({ text: "Waits for approval", tone: "warn", title: "The gateway does not use this server until you approve it." });
  } else if (!m.enabled) {
    out.push({ text: "Off", tone: "info" });
  } else {
    out.push({ text: "On", tone: "ok" });
  }
  switch (m.auth_state) {
    case "login_needed":
      out.push({ text: "Sign-in needed", tone: "warn" });
      break;
    case "login_expired":
      out.push({ text: "Sign in again", tone: "warn", title: "The tokens do not work any more." });
      break;
    case "oauth":
      out.push({ text: "Signed in", tone: "ok" });
      break;
    case "missing":
      out.push({ text: "Secret missing", tone: "bad", title: `Set the secret ${m.auth_secret} on the Secrets screen.` });
      break;
  }
  return out;
}

/** canSignIn tells if a definition can start an OAuth login now. */
export function canSignIn(m: McpServer): boolean {
  return m.oauth && m.approved;
}

/** signedIn tells if a definition has an OAuth login that works. */
export function signedIn(m: McpServer): boolean {
  return m.oauth && m.auth_state === "oauth";
}

/**
 * hasLogin tells if the host keeps OAuth tokens of a definition: a login
 * that works, or one whose tokens do not work any more. Sign out removes
 * them.
 */
export function hasLogin(m: McpServer): boolean {
  return m.oauth && (m.auth_state === "oauth" || m.auth_state === "login_expired");
}

/** McpStateText are the labels of the states of a server in a sandbox. */
const mcpStateText: Record<string, Badge> = {
  ready: { text: "Ready", tone: "ok" },
  starting: { text: "Starting", tone: "info" },
  stopped: { text: "Stopped", tone: "info" },
  failed: { text: "Failed", tone: "bad" },
  needs_approval: { text: "Waits for approval", tone: "warn" },
  needs_login: { text: "Sign-in needed", tone: "warn" },
  denied: { text: "Blocked by policy", tone: "bad" },
  disabled: { text: "Off", tone: "info" },
};

/**
 * mcpStateBadge returns the label of the state of a server in a sandbox,
 * or undefined for a state that the app does not know.
 */
export function mcpStateBadge(state: string): Badge | undefined {
  return Object.hasOwn(mcpStateText, state) ? mcpStateText[state] : undefined;
}

/** mcpStatusID returns the key of a server in a sandbox. */
export function mcpStatusID(s: McpStatus): string {
  return `${s.scope}/${s.name}`;
}
