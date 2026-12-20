// @vitest-environment node
// The model of the approval queue: the buttons of each kind, the Escape
// action, the details, the countdown and the parse of the queue.

import { describe, expect, it } from "vitest";
import type { api, ApprovalItem } from "../../lib/services.ts";
import {
  buttonsFor,
  countdown,
  countApprovals,
  detailsFor,
  escapeButton,
  expiresAt,
  Kinds,
  listKey,
  MaxItems,
  parseQueue,
  secondsLeft,
  titleFor,
  windowItems,
} from "./model.ts";

function approval(kind: string, a: Partial<api.Approval> = {}): ApprovalItem {
  return {
    id: "ap-" + kind,
    kind,
    sandbox: "web",
    time: "2026-12-01T10:00:00Z",
    window: true,
    approval: {
      id: "ap-" + kind,
      kind: kind as api.ApprovalKind,
      sandbox: "web",
      host: "example.com",
      port: 443,
      state: "pending" as api.ApprovalState,
      created_at: "2026-12-01T10:00:00Z",
      expires_at: "2026-12-01T10:01:00Z",
      ...a,
    },
  };
}

function item(kind: string, extra: Partial<ApprovalItem> = {}): ApprovalItem {
  return { id: kind + "-1", kind, sandbox: "web", time: "2026-12-01T10:00:00Z", window: kind !== Kinds.alert, ...extra };
}

describe("buttons", () => {
  it("offers once, sandbox, always and deny for a network approval, with once first", () => {
    const b = buttonsFor(approval(Kinds.network));
    expect(b.map((x) => [x.decision, x.scope])).toEqual([
      ["allow", "once"],
      ["allow", "sandbox"],
      ["allow", "always"],
      ["deny", "once"],
    ]);
    expect(b[0].primary).toBe(true);
    expect(b.filter((x) => x.primary).length).toBe(1);
    expect(b[2].note).toContain("all sandboxes");
  });

  it("offers no always for an SSH signature or a browser request", () => {
    for (const kind of [Kinds.sshSign, Kinds.browser]) {
      const b = buttonsFor(approval(kind));
      expect(b.some((x) => x.scope === "always")).toBe(false);
      expect(b[0]).toMatchObject({ decision: "allow", scope: "once", primary: true });
      expect(b[b.length - 1]).toMatchObject({ decision: "deny", scope: "once" });
    }
    expect(buttonsFor(approval(Kinds.sshSign))[1].label).toBe("Allow until the sandbox stops");
  });

  it("gives a deny only the scope once", () => {
    for (const kind of [Kinds.network, Kinds.sshSign, Kinds.browser]) {
      for (const b of buttonsFor(approval(kind))) {
        if (b.decision === "deny") {
          expect(b.scope).toBe("once");
        }
      }
    }
  });

  it("offers the alert and login actions", () => {
    expect(buttonsFor(item(Kinds.credentialMisuse)).map((b) => b.action)).toEqual(["network-tab", "stop", "dismiss"]);
    expect(buttonsFor(item(Kinds.login)).map((b) => b.action)).toEqual(["open-login", "dismiss"]);
    expect(buttonsFor(item(Kinds.alert)).map((b) => b.action)).toEqual(["dismiss"]);
  });

  it("denies an approval with Escape, and dismisses another item", () => {
    expect(escapeButton(approval(Kinds.network))).toMatchObject({ action: "answer", decision: "deny", scope: "once" });
    expect(escapeButton(approval(Kinds.browser))).toMatchObject({ decision: "deny" });
    expect(escapeButton(item(Kinds.login)).action).toBe("dismiss");
    expect(escapeButton(item(Kinds.credentialMisuse)).action).toBe("dismiss");
  });
});

describe("details", () => {
  it("shows the sandbox, host, port and process of a network approval", () => {
    const d = detailsFor(approval(Kinds.network, { path_type: "transparent" as api.PathType, process: { pid: 42, command: "curl x", user: "agent" } }));
    expect(d.map((x) => [x.label, x.value])).toEqual([
      ["Sandbox", "web"],
      ["Host", "example.com"],
      ["Port", "443"],
      ["Path type", "transparent"],
      ["Process", "curl x"],
      ["Process ID", "42"],
      ["User", "agent"],
    ]);
  });

  it("shows the IP address when the host is empty", () => {
    const d = detailsFor(approval(Kinds.network, { host: "", ip: "203.0.113.7" }));
    expect(d.find((x) => x.label === "Host")?.value).toBe("203.0.113.7");
  });

  it("shows the key of an SSH signature and the page of a browser request", () => {
    const ssh = detailsFor(approval(Kinds.sshSign, { ssh: { key_comment: "me@laptop", key_fingerprint: "SHA256:abc", purpose: "git" } }));
    expect(ssh.map((x) => x.label)).toEqual(["Sandbox", "Key", "Fingerprint", "Purpose"]);
    const br = detailsFor(approval(Kinds.browser, { browser: { host: "example.com", path: "/a", login: false, url: "" } }));
    expect(br.map((x) => [x.label, x.value])).toEqual([
      ["Sandbox", "web"],
      ["Host", "example.com"],
      ["Path", "/a"],
    ]);
  });

  it("shows the full URL of a browser request, because the daemon opens exactly this URL", () => {
    const url = "https://example.com/a?" + "q=1&".repeat(1500) + "end=1";
    const br = detailsFor(approval(Kinds.browser, { browser: { host: "example.com", path: "/a", login: false, url } }));
    const row = br.find((x) => x.label === "URL");
    expect(row).toMatchObject({ value: url, mono: true, block: true });
    expect(row && row.max >= url.length).toBe(true);
  });

  it("shows the guest process of each kind of approval", () => {
    const process = { pid: 7, command: "git push", user: "agent" };
    for (const kind of [Kinds.network, Kinds.sshSign, Kinds.browser]) {
      const d = detailsFor(approval(kind, { process, browser: { host: "example.com", path: "/", login: false, url: "https://example.com/" } }));
      expect(d.filter((x) => x.label.startsWith("Process") || x.label === "User").map((x) => x.value)).toEqual(["git push", "7", "agent"]);
    }
  });

  it("shows the service, host and place of a credential-misuse alert", () => {
    const d = detailsFor(item(Kinds.credentialMisuse, { alert: { kind: "credential-misuse", message: "m", host: "evil.example", service: "github", where: "header" } }));
    expect(d.map((x) => [x.label, x.value])).toEqual([
      ["Sandbox", "web"],
      ["Service", "github"],
      ["Host", "evil.example"],
      ["Where", "header"],
    ]);
  });
});

describe("time", () => {
  it("counts the seconds that are left", () => {
    const now = Date.parse("2026-12-01T10:00:15Z");
    expect(secondsLeft("2026-12-01T10:01:00Z", now)).toBe(45);
    expect(secondsLeft("2026-12-01T09:00:00Z", now)).toBe(0);
    expect(secondsLeft("not a time", now)).toBeNull();
    expect(secondsLeft(null, now)).toBeNull();
    expect(countdown(45)).toBe("45 s");
    expect(countdown(120)).toBe("2 min");
    expect(countdown(125)).toBe("2 min 5 s");
  });

  it("finds the end of an approval and of a login prompt", () => {
    expect(expiresAt(approval(Kinds.network))).toBe("2026-12-01T10:01:00Z");
    expect(expiresAt(item(Kinds.login, { login: { host: "h", path: "/", expires_at: "2026-12-01T10:10:00Z" } }))).toBe("2026-12-01T10:10:00Z");
    expect(expiresAt(item(Kinds.credentialMisuse))).toBeNull();
  });
});

describe("parseQueue", () => {
  it("reads a queue and skips the bad items", () => {
    const q = parseQueue({
      items: [approval(Kinds.network), null, "x", { id: 7, kind: "network" }, { id: "", kind: "alert" }, item(Kinds.alert)],
      tray: false,
      notifications: true,
      shown: 3,
    });
    expect(q?.items?.map((i) => i.id)).toEqual(["ap-network", "alert-1"]);
    expect(q).toMatchObject({ tray: false, notifications: true, shown: 3 });
    expect(countApprovals(q!)).toBe(1);
    expect(windowItems(q!).map((i) => i.id)).toEqual(["ap-network"]);
    expect(listKey(q!.items!)).toBe("ap-network\nalert-1");
  });

  it("refuses a value that is not a queue, and keeps at most MaxItems", () => {
    expect(parseQueue(null)).toBeNull();
    expect(parseQueue([1, 2])).toBeNull();
    expect(parseQueue({ items: "x", shown: "y" })).toEqual({ items: [], tray: true, notifications: false, shown: 0 });
    const many = Array.from({ length: MaxItems + 10 }, (_, i) => item(Kinds.alert, { id: `a${i}` }));
    expect(parseQueue({ items: many })?.items?.length).toBe(MaxItems);
  });
});

describe("kit approvals", () => {
  const kit: api.KitApproval = {
    identity: "sha256:9c1e",
    display_name: "Node tools",
    refs: ["ghcr.io/acme/kits/node:1", "ghcr.io/acme/kits/docker:2"],
    widenings: [{ kind: "storage", type: "volume@1", detail: "/data" }],
  };

  it("has Deny first with the focus, then once and always, and no scope for the sandbox", () => {
    const b = buttonsFor(approval(Kinds.kit, { kit }));
    expect(b.map((x) => [x.label, x.decision, x.scope])).toEqual([
      ["Deny", "deny", "once"],
      ["Allow once", "allow", "once"],
      ["Always for these kits", "allow", "always"],
    ]);
    expect(b[0].focus).toBe(true);
    expect(b.filter((x) => x.focus).length).toBe(1);
    expect(b.some((x) => x.primary)).toBe(false);
    expect(b[2].note).toContain("stores a grant");
  });

  it("is an approval: Escape denies it, and it counts", () => {
    const ap = approval(Kinds.kit, { kit });
    expect(escapeButton(ap)).toMatchObject({ decision: "deny", scope: "once" });
    expect(countApprovals({ items: [ap, item(Kinds.alert)], tray: true, notifications: false, shown: 0 })).toBe(1);
    expect(expiresAt(ap)).toBe("2026-12-01T10:01:00Z");
  });

  it("has a title and shows the kits, the references and the identity", () => {
    const ap = approval(Kinds.kit, { kit, host: "" });
    expect(titleFor(ap)).toBe("Kits ask for new permissions");
    const d = detailsFor(ap);
    expect(d.map((x) => x.label)).toEqual(["Sandbox", "Kits", "References", "Identity"]);
    expect(d[2]).toMatchObject({ value: "ghcr.io/acme/kits/node:1\nghcr.io/acme/kits/docker:2", multiline: true, block: true });
    expect(d[3]).toMatchObject({ value: "sha256:9c1e", mono: true });
  });

  it("keeps kit_more from the queue, and only as a count", () => {
    const q = parseQueue({
      items: [
        { id: "ap-1", kind: "kit", kit_more: 7, approval: { kit } },
        { id: "ap-2", kind: "kit", kit_more: "7" },
        { id: "ap-3", kind: "kit", kit_more: -1 },
        { id: "ap-4", kind: "kit", kit_more: Number.NaN },
      ],
    });
    expect(q?.items?.map((x) => x.kit_more)).toEqual([7, undefined, undefined, undefined]);
  });
});
