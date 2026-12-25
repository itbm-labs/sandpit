// @vitest-environment node
// The model of the approval queue: the buttons of each kind, the Escape
// action, the details, the countdown and the parse of the queue.

import { describe, expect, it } from "vitest";
import type { api, ApprovalItem } from "../../lib/services.ts";
import {
  allowTogether,
  atLimit,
  buttonsFor,
  countdown,
  countApprovals,
  denyTogether,
  detailsFor,
  escapeButton,
  expiresAt,
  groupItems,
  headlineOf,
  headlineText,
  hostPort,
  Kinds,
  MaxItems,
  parseQueue,
  scopeOf,
  secondsLeft,
  warningOf,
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

describe("headline", () => {
  it("names the sandbox and the host of each kind", () => {
    expect(headlineText(approval(Kinds.network))).toBe("web wants to connect to example.com:443");
    expect(headlineText(approval(Kinds.network, { host: "", ip: "2001:db8::7" }))).toBe("web wants to connect to [2001:db8::7]:443");
    expect(headlineText(approval(Kinds.sshSign, { ssh: { key_comment: "me@laptop", key_fingerprint: "SHA256:abc" } }))).toBe(
      "web wants to sign with your SSH key me@laptop",
    );
    expect(headlineText(approval(Kinds.sshSign, { ssh: { key_fingerprint: "SHA256:abc" } }))).toBe("web wants to sign with your SSH key SHA256:abc");
    expect(headlineText(approval(Kinds.browser, { browser: { host: "example.com", path: "/a", login: false, url: "" } }))).toBe(
      "web wants to open a web page on example.com",
    );
    expect(headlineText(approval(Kinds.kit))).toBe("The kits of web ask for new permissions");
    expect(headlineText(item(Kinds.credentialMisuse, { alert: { kind: "credential-misuse", message: "m", host: "evil.example" } }))).toBe(
      "Sandpit blocked a credential that web sent to evil.example",
    );
    expect(headlineText(item(Kinds.login, { login: { host: "claude.com", path: "/", expires_at: "" } }))).toBe("web asks you to log in on claude.com");
    expect(headlineText(item(Kinds.alert))).toBe("Alert about web");
  });

  it("is a full sentence for an item with no sandbox", () => {
    const none = { sandbox: "" };
    expect(headlineText({ ...approval(Kinds.network), ...none })).toBe("A sandbox wants to connect to example.com:443");
    expect(headlineText({ ...approval(Kinds.kit), ...none })).toBe("Kits ask for new permissions");
    expect(headlineText(item(Kinds.alert, none))).toBe("Alert");
  });

  it("marks the names as untrusted, and cleans them in the text", () => {
    const it0 = { ...approval(Kinds.network, { host: "a\u202eb.example\n" }), sandbox: "w\u0007eb" };
    expect(headlineOf(it0)).toEqual([{ value: "w\u0007eb", max: 64 }, " wants to connect to ", { value: "a\u202eb.example\n:443", max: 260 }]);
    // eslint-disable-next-line no-control-regex
    expect(headlineText(it0)).not.toMatch(/[\u0000-\u001f\u202e]/);
  });

  it("writes a host and a port", () => {
    expect(hostPort("example.com", 443)).toBe("example.com:443");
    expect(hostPort("::1", 80)).toBe("[::1]:80");
    expect(hostPort("example.com", 0)).toBe("example.com");
  });
});

describe("details", () => {
  const visible = (it0: ApprovalItem) => detailsFor(it0).filter((x) => !x.fold).map((x) => [x.label, x.value]);
  const folded = (it0: ApprovalItem) => detailsFor(it0).filter((x) => x.fold).map((x) => [x.label, x.value]);

  it("shows the command of a network approval, and folds the rest", () => {
    const ap = approval(Kinds.network, {
      ip: "192.0.2.9",
      path_type: "transparent" as api.PathType,
      process: { pid: 42, command: "curl x", user: "agent" },
    });
    expect(visible(ap)).toEqual([["Process", "curl x"]]);
    expect(folded(ap)).toEqual([
      ["Process ID", "42"],
      ["Process user", "agent"],
      ["Host", "example.com"],
      ["IP address", "192.0.2.9"],
      ["Port", "443"],
      ["Path type", "transparent"],
    ]);
  });

  it("shows the IP address when the host is empty", () => {
    const d = detailsFor(approval(Kinds.network, { host: "", ip: "203.0.113.7" }));
    expect(d.find((x) => x.label === "IP address")?.value).toBe("203.0.113.7");
    expect(d.some((x) => x.label === "Host")).toBe(false);
  });

  it("shows the purpose and the key of an SSH signature, and the page of a browser request", () => {
    const ssh = approval(Kinds.sshSign, { ssh: { key_comment: "me@laptop", key_fingerprint: "SHA256:abc", purpose: "git" } });
    expect(visible(ssh)).toEqual([
      ["Purpose", "git"],
      ["Fingerprint", "SHA256:abc"],
    ]);
    expect(folded(ssh)).toEqual([["Key", "me@laptop"]]);
    const br = approval(Kinds.browser, { browser: { host: "example.com", path: "/a", login: false, url: "https://example.com/a" } });
    expect(visible(br)).toEqual([["URL", "https://example.com/a"]]);
    expect(folded(br)).toEqual([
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
      expect(d.filter((x) => x.label.startsWith("Process")).map((x) => x.value)).toEqual(["git push", "7", "agent"]);
      expect(d.find((x) => x.label === "Process")?.fold).toBe(false);
    }
  });

  it("shows the service, host and place of a credential-misuse alert", () => {
    const d = visible(item(Kinds.credentialMisuse, { alert: { kind: "credential-misuse", message: "m", host: "evil.example", service: "github", where: "header" } }));
    expect(d).toEqual([
      ["Service", "github"],
      ["Host", "evil.example"],
      ["Where", "header"],
    ]);
  });
});

describe("the text of the daemon", () => {
  it("is the scope of the answer for a host with a name, and a warning for an address", () => {
    const named = approval(Kinds.network, { warning: "The allow is for example.com and port 443." });
    expect(scopeOf(named)).toBe("The allow is for example.com and port 443.");
    expect(warningOf(named)).toBe("");
    const address = approval(Kinds.network, { host: "", ip: "203.0.113.7", warning: "Sandpit does not know the name of the host." });
    expect(warningOf(address)).toBe("Sandpit does not know the name of the host.");
    expect(scopeOf(address)).toBe("");
    expect(warningOf(approval(Kinds.sshSign, { warning: "w" }))).toBe("w");
  });
});

describe("groups", () => {
  const net = (id: string, sandbox: string): ApprovalItem => ({ ...approval(Kinds.network), id, sandbox });
  const ids = (list: readonly ApprovalItem[]) => list.map((x) => x.id);

  it("puts the items of a sandbox together, in the order of the oldest item", () => {
    const g = groupItems([net("1", "a"), net("2", "b"), net("3", "a"), item(Kinds.alert, { id: "4", sandbox: "" })]);
    expect(g.map((x) => [x.sandbox, ids(x.items)])).toEqual([
      ["a", ["1", "3"]],
      ["b", ["2"]],
      ["", ["4"]],
    ]);
  });

  it("keeps the places of the groups that show, and drops an empty group", () => {
    const g = groupItems([net("2", "b"), net("3", "a"), net("5", "d")], ["a", "c", "b"]);
    expect(g.map((x) => x.sandbox)).toEqual(["a", "b", "d"]);
  });

  it("denies all approvals together, but allows only the connections together", () => {
    const list = [net("1", "a"), { ...approval(Kinds.sshSign), id: "2" }, net("3", "a"), item(Kinds.credentialMisuse, { id: "4" })];
    expect(ids(denyTogether(list))).toEqual(["1", "2", "3"]);
    expect(ids(allowTogether(list))).toEqual(["1", "3"]);
    // One item has its own buttons.
    expect(denyTogether(list.slice(0, 1))).toEqual([]);
    expect(allowTogether(list.slice(0, 2))).toEqual([]);
  });

  it("knows when the daemon keeps no more approvals of a sandbox", () => {
    const list = [net("1", "a"), net("2", "a"), item(Kinds.alert, { id: "3" })];
    expect(atLimit(list, 2)).toBe(true);
    expect(atLimit(list, 3)).toBe(false);
    // The app does not know the limit.
    expect(atLimit(list, 0)).toBe(false);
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
      limit: 5,
    });
    expect(q?.items?.map((i) => i.id)).toEqual(["ap-network", "alert-1"]);
    expect(q).toMatchObject({ tray: false, notifications: true, shown: 3, limit: 5 });
    expect(countApprovals(q!)).toBe(1);
    expect(windowItems(q!).map((i) => i.id)).toEqual(["ap-network"]);
  });

  it("refuses a value that is not a queue, and keeps at most MaxItems", () => {
    expect(parseQueue(null)).toBeNull();
    expect(parseQueue([1, 2])).toBeNull();
    expect(parseQueue({ items: "x", shown: "y", limit: -1 })).toEqual({ items: [], tray: true, notifications: false, shown: 0, limit: 0 });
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
    expect(countApprovals({ items: [ap, item(Kinds.alert)], tray: true, notifications: false, shown: 0, limit: 5 })).toBe(1);
    expect(expiresAt(ap)).toBe("2026-12-01T10:01:00Z");
  });

  it("has a headline and shows the kits and the references, with the identity folded", () => {
    const ap = approval(Kinds.kit, { kit, host: "" });
    expect(headlineText(ap)).toBe("The kits of web ask for new permissions");
    const d = detailsFor(ap);
    expect(d.map((x) => x.label)).toEqual(["Kits", "References", "Identity"]);
    expect(d[1]).toMatchObject({ value: "ghcr.io/acme/kits/node:1\nghcr.io/acme/kits/docker:2", multiline: true, block: true });
    expect(d[2]).toMatchObject({ value: "sha256:9c1e", mono: true, fold: true });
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
