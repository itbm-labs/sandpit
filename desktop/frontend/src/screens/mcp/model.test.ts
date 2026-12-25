// The rules of the MCP servers screen that do not need React.

import { describe, expect, it } from "vitest";
import type { McpServer } from "../../lib/services.ts";
import { mcpServer } from "../../mock/data.ts";
import {
  canSignIn,
  emptyMcpForm,
  hasLogin,
  mcpAuthText,
  mcpBadges,
  type McpForm,
  mcpFormProblem,
  mcpRequest,
  mcpStateBadge,
  mcpTarget,
  signedIn,
  sortMcp,
} from "./model.ts";

function form(over: Partial<McpForm>): McpForm {
  return { ...emptyMcpForm(), name: "linear", url: "https://mcp.linear.app/mcp", ...over };
}

function def(over: Partial<McpServer> & Pick<McpServer, "name">): McpServer {
  return mcpServer(0, over);
}

describe("mcpFormProblem", () => {
  it("takes a valid form", () => {
    expect(mcpFormProblem(form({}))).toBe("");
    expect(mcpFormProblem(form({ auth: "secret", secret: "linear-key", kind: "header", header: "X-Api-Key" }))).toBe("");
    expect(mcpFormProblem(form({ auth: "oauth", scopes: "read write" }))).toBe("");
  });

  it("refuses a bad name", () => {
    expect(mcpFormProblem(form({ name: "" }))).toBe("Type a name.");
    for (const n of ["Linear", "-x", "a_b", "a".repeat(33), "a b"]) {
      expect(mcpFormProblem(form({ name: n }))).toContain("lower-case letters");
    }
    expect(mcpFormProblem(form({ name: "a".repeat(32) }))).toBe("");
  });

  it("takes only an https address with no user", () => {
    expect(mcpFormProblem(form({ url: "" }))).toBe("Type the address of the server.");
    expect(mcpFormProblem(form({ url: "http://mcp.example.com/" }))).toBe("The address must start with https://.");
    expect(mcpFormProblem(form({ url: "mcp.example.com" }))).toBe("The address is not a valid URL.");
    expect(mcpFormProblem(form({ url: "https://user:pass@mcp.example.com/" }))).toContain("Use a secret");
    expect(mcpFormProblem(form({ url: "https://mcp.example.com/" + "a".repeat(2048) }))).toContain("at most 2048 bytes");
  });

  it("checks the secret, the header and the scopes", () => {
    expect(mcpFormProblem(form({ auth: "secret" }))).toBe("Type the name of the secret.");
    expect(mcpFormProblem(form({ auth: "secret", secret: "a b" }))).toContain("The secret name");
    expect(mcpFormProblem(form({ auth: "secret", secret: "k", kind: "header", header: "" }))).toBe("Type the name of the header that gets the secret.");
    expect(mcpFormProblem(form({ auth: "secret", secret: "k", kind: "header", header: "Bad Header" }))).toBe("Type the name of the header that gets the secret.");
    const scopes = Array.from({ length: 33 }, (_, i) => `s${i}`).join(" ");
    expect(mcpFormProblem(form({ auth: "oauth", scopes }))).toBe("Give at most 32 OAuth scopes.");
  });
});

describe("mcpRequest", () => {
  it("sends only the fields of the chosen authentication", () => {
    const f = form({ name: " linear ", url: " https://mcp.linear.app/mcp ", secret: "left", clientID: "c", scopes: "read" });
    expect(mcpRequest(f)).toEqual({
      name: "linear",
      scope: "global",
      transport: "http",
      url: "https://mcp.linear.app/mcp",
      auth: "none",
      secret: "",
      kind: "",
      header: "",
      client_id: "",
      scopes: [],
    });
    expect(mcpRequest({ ...f, auth: "secret", kind: "bearer", header: "X-Left" })).toMatchObject({ secret: "left", kind: "bearer", header: "", client_id: "" });
    expect(mcpRequest({ ...f, auth: "oauth", scopes: "read, write" })).toMatchObject({ secret: "", kind: "", client_id: "c", scopes: ["read", "write"] });
  });
});

describe("definitions", () => {
  it("sorts the global scope first", () => {
    const list = sortMcp([def({ name: "b", scope: "web" }), def({ name: "z" }), def({ name: "a", scope: "api" }), def({ name: "a" })]);
    expect(list.map((m) => `${m.scope}/${m.name}`)).toEqual(["global/a", "global/z", "api/a", "web/b"]);
  });

  it("shows the address or the command", () => {
    expect(mcpTarget(def({ name: "a", url: "https://x.example/mcp" }))).toBe("https://x.example/mcp");
    expect(mcpTarget(def({ name: "a", transport: "stdio", command: ["npx", "-y", "srv"] }))).toBe("npx -y srv");
    expect(mcpTarget(def({ name: "a", transport: "stdio", command: null }))).toBe("");
  });

  it("names the authentication", () => {
    expect(mcpAuthText(def({ name: "a" }))).toBe("None");
    expect(mcpAuthText(def({ name: "a", oauth: true }))).toBe("OAuth login");
    expect(mcpAuthText(def({ name: "a", auth_secret: "k", auth_kind: "header", auth_header: "X-Key" }))).toBe("Secret k (header X-Key)");
    expect(mcpAuthText(def({ name: "a", auth_secret: "k", auth_kind: "basic-password" }))).toBe("Secret k (basic password)");
    expect(mcpAuthText(def({ name: "a", secrets: ["TOKEN=k"] }))).toBe("Secrets: TOKEN=k");
  });

  it("gives the state badges", () => {
    const text = (m: McpServer) => mcpBadges(m).map((b) => `${b.tone}:${b.text}`);
    expect(text(def({ name: "a" }))).toEqual(["ok:On"]);
    expect(text(def({ name: "a", approved: false }))).toEqual(["warn:Waits for approval"]);
    expect(text(def({ name: "a", enabled: false, auth_state: "missing", auth_secret: "k" }))).toEqual(["info:Off", "bad:Secret missing"]);
    expect(text(def({ name: "a", oauth: true, auth_state: "login_expired" }))).toEqual(["ok:On", "warn:Sign in again"]);
    expect(text(def({ name: "a", oauth: true, auth_state: "oauth" }))).toEqual(["ok:On", "ok:Signed in"]);
  });

  it("offers the sign-in only for an approved OAuth server", () => {
    expect(canSignIn(def({ name: "a", oauth: true }))).toBe(true);
    expect(canSignIn(def({ name: "a", oauth: true, approved: false }))).toBe(false);
    expect(canSignIn(def({ name: "a" }))).toBe(false);
    expect(signedIn(def({ name: "a", oauth: true, auth_state: "oauth" }))).toBe(true);
    expect(signedIn(def({ name: "a", oauth: true, auth_state: "login_needed" }))).toBe(false);
    expect(signedIn(def({ name: "a", oauth: true, auth_state: "login_expired" }))).toBe(false);
  });

  it("offers the sign-out while the host keeps tokens", () => {
    expect(hasLogin(def({ name: "a", oauth: true, auth_state: "oauth" }))).toBe(true);
    expect(hasLogin(def({ name: "a", oauth: true, auth_state: "login_expired" }))).toBe(true);
    expect(hasLogin(def({ name: "a", oauth: true, auth_state: "login_needed" }))).toBe(false);
    expect(hasLogin(def({ name: "a", auth_state: "secret" }))).toBe(false);
  });

  it("knows the states of a server in a sandbox", () => {
    expect(mcpStateBadge("ready")).toEqual({ text: "Ready", tone: "ok" });
    expect(mcpStateBadge("needs_login")?.text).toBe("Sign-in needed");
    expect(mcpStateBadge("toString")).toBeUndefined();
    expect(mcpStateBadge("<img>")).toBeUndefined();
  });
});
