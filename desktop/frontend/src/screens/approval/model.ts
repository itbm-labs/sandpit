// The model of the approval queue, for the approval window and the
// Approvals view of the main window. The Go side keeps the queue
// (ApprovalService.Queue): the approvals that wait (network, ssh-sign,
// browser and kit), the credential-misuse alerts, the other alerts and the
// login pages that the daemon could not open. Each text in an item comes
// from the daemon, a guest or a kit: show it only through <Untrusted>.

import type { ApprovalItem, ApprovalQueue } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";

/** ArmDelay is the time in milliseconds after a card shows or moves in which its buttons stay disabled. */
export const ArmDelay = 750;

/** SoonSeconds is the time that is left when the countdown gets a strong colour. */
export const SoonSeconds = 10;

/** PollInterval is the time in milliseconds between two loads of the queue when no event comes. */
export const PollInterval = 5000;

/** ApprovalsEvent is the Wails event with the state of the queue. */
export const ApprovalsEvent = "sandpit:approvals";

/** Kinds of the items of the queue (the Item constants of the Go side). */
export const Kinds = {
  network: "network",
  sshSign: "ssh-sign",
  browser: "browser",
  kit: "kit",
  credentialMisuse: "credential-misuse",
  login: "login",
  alert: "alert",
} as const;

/** MaxItems is the largest number of items that the page takes from the queue. */
export const MaxItems = 400;

/**
 * MaxURL is the longest URL of a browser request (guestproto.MaxBrowserURL
 * of the daemon). The page shows the full URL, because the daemon opens
 * exactly this URL after an allow.
 */
export const MaxURL = 8192;

/** emptyQueue is the queue before the first load. */
export const emptyQueue: ApprovalQueue = { items: [], tray: true, notifications: false, shown: 0, limit: 0 };

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

/**
 * parseQueue reads a queue from the Go side: the value of
 * ApprovalService.Queue or the data of the event "sandpit:approvals". It
 * keeps only the items with a string ID and kind, and at most MaxItems.
 * It returns null when the value is not a queue.
 */
export function parseQueue(v: unknown): ApprovalQueue | null {
  if (!isRecord(v)) {
    return null;
  }
  const raw = Array.isArray(v.items) ? v.items.slice(0, MaxItems) : [];
  const items: ApprovalItem[] = [];
  for (const it of raw) {
    if (isRecord(it) && typeof it.id === "string" && it.id !== "" && typeof it.kind === "string") {
      items.push({
        id: it.id,
        kind: it.kind,
        sandbox: typeof it.sandbox === "string" ? it.sandbox : "",
        time: typeof it.time === "string" ? it.time : "",
        window: it.window === true,
        kit_more: typeof it.kit_more === "number" && Number.isFinite(it.kit_more) && it.kit_more > 0 ? it.kit_more : undefined,
        approval: isRecord(it.approval) ? (it.approval as unknown as ApprovalItem["approval"]) : undefined,
        alert: isRecord(it.alert) ? (it.alert as unknown as ApprovalItem["alert"]) : undefined,
        login: isRecord(it.login) ? (it.login as unknown as ApprovalItem["login"]) : undefined,
      });
    }
  }
  return {
    items,
    tray: v.tray !== false,
    notifications: v.notifications === true,
    shown: typeof v.shown === "number" && Number.isFinite(v.shown) ? v.shown : 0,
    limit: typeof v.limit === "number" && Number.isFinite(v.limit) && v.limit > 0 ? v.limit : 0,
  };
}

/** isApproval tells if an item is an approval that needs an answer. */
export function isApproval(it: ApprovalItem): boolean {
  return it.kind === Kinds.network || it.kind === Kinds.sshSign || it.kind === Kinds.browser || it.kind === Kinds.kit;
}

/** windowItems returns the items that the approval window shows, oldest first. */
export function windowItems(q: ApprovalQueue): ApprovalItem[] {
  return (q.items ?? []).filter((it) => it.window);
}

/** countApprovals returns the number of approvals that wait. */
export function countApprovals(q: ApprovalQueue): number {
  return (q.items ?? []).filter(isApproval).length;
}

/** Button is one action of an item. */
export interface Button {
  /** id names the action, for tests and keys. */
  id: string;
  label: string;
  /** action is what the button does. */
  action: "answer" | "dismiss" | "open-login" | "network-tab" | "stop";
  decision?: "allow" | "deny";
  scope?: "once" | "sandbox" | "always";
  primary?: boolean;
  danger?: boolean;
  /** note is a warning that shows under the buttons. */
  note?: string;
  /** focus gives the button the focus when the buttons of the approval window arm. */
  focus?: boolean;
  /** reject are the optional capability types of a kit approval to turn off (ApprovalService.AnswerKit). */
  reject?: string[];
}

const deny: Button = { id: "deny", label: "Deny", action: "answer", decision: "deny", scope: "once", danger: true };
const dismiss: Button = { id: "dismiss", label: "Dismiss", action: "dismiss" };

/**
 * buttonsFor returns the buttons of an item. "Allow once" is the default
 * scope. A browser request has no "Allow always", and an SSH signature
 * has no global scope. A deny blocks only this request. No answer makes a
 * rule with a wildcard: a rule that an answer adds has the exact host and
 * port of the request. A kit approval has Deny first, with the focus, and
 * no scope for the sandbox: "Always for these kits" stores a kit grant.
 */
export function buttonsFor(it: ApprovalItem): Button[] {
  switch (it.kind) {
    case Kinds.network:
      return [
        { id: "allow-once", label: "Allow once", action: "answer", decision: "allow", scope: "once", primary: true },
        { id: "allow-sandbox", label: "Allow for this sandbox", action: "answer", decision: "allow", scope: "sandbox" },
        {
          id: "allow-always",
          label: "Allow always",
          action: "answer",
          decision: "allow",
          scope: "always",
          note: "Allow always adds a rule for all sandboxes.",
        },
        deny,
      ];
    case Kinds.sshSign:
      return [
        { id: "allow-once", label: "Allow once", action: "answer", decision: "allow", scope: "once", primary: true },
        { id: "allow-sandbox", label: "Allow until the sandbox stops", action: "answer", decision: "allow", scope: "sandbox" },
        deny,
      ];
    case Kinds.browser:
      return [
        { id: "allow-once", label: "Allow once", action: "answer", decision: "allow", scope: "once", primary: true },
        { id: "allow-sandbox", label: "Allow for this sandbox", action: "answer", decision: "allow", scope: "sandbox" },
        deny,
      ];
    case Kinds.kit:
      return [
        { ...deny, focus: true },
        { id: "allow-once", label: "Allow once", action: "answer", decision: "allow", scope: "once" },
        {
          id: "allow-always",
          label: "Always for these kits",
          action: "answer",
          decision: "allow",
          scope: "always",
          note: "Always for these kits stores a grant. Sandboxes with the same kits and arguments then get these permissions and do not ask again.",
        },
      ];
    case Kinds.credentialMisuse:
      return [
        { id: "network-tab", label: "Open network tab", action: "network-tab" },
        { id: "stop", label: "Stop sandbox", action: "stop", danger: true },
        dismiss,
      ];
    case Kinds.login:
      return [{ id: "open-login", label: "Open login page", action: "open-login", primary: true }, dismiss];
    default:
      return [dismiss];
  }
}

/** escapeButton returns the action of the Escape key: deny an approval, or dismiss another item. */
export function escapeButton(it: ApprovalItem): Button {
  return isApproval(it) ? deny : dismiss;
}

/** Name is an untrusted text in a headline: a sandbox, a host or a key. */
export interface Name {
  value: string;
  max: number;
}

/** hostPort returns a host and a port as one text, for example "[::1]:443". */
export function hostPort(host: string, port: number): string {
  const h = host.includes(":") ? `[${host}]` : host;
  return port > 0 ? `${h}:${port}` : h;
}

/**
 * headlineOf returns the headline of an item: who asks, and for what. The
 * parts that are a Name are untrusted; the other parts are text of the app.
 */
export function headlineOf(it: ApprovalItem): Array<string | Name> {
  const sandbox: string | Name = it.sandbox === "" ? "A sandbox" : { value: it.sandbox, max: 64 };
  const host = (value: string): Name => ({ value, max: 260 });
  const a = it.approval;
  switch (it.kind) {
    case Kinds.network:
      return [sandbox, " wants to connect to ", host(hostPort(a?.host || a?.ip || "", a?.port ?? 0))];
    case Kinds.sshSign: {
      const key = a?.ssh?.key_comment || a?.ssh?.key_fingerprint || "";
      return key === "" ? [sandbox, " wants to sign with your SSH key"] : [sandbox, " wants to sign with your SSH key ", { value: key, max: 128 }];
    }
    case Kinds.browser:
      return [sandbox, " wants to open a web page on ", host(a?.browser?.host ?? "")];
    case Kinds.kit:
      return it.sandbox === "" ? ["Kits ask for new permissions"] : ["The kits of ", sandbox, " ask for new permissions"];
    case Kinds.credentialMisuse:
      return ["Sandpit blocked a credential that ", it.sandbox === "" ? "a sandbox" : sandbox, " sent to ", host(it.alert?.host ?? "")];
    case Kinds.login:
      return [sandbox, " asks you to log in on ", host(it.login?.host ?? "")];
    default:
      return it.sandbox === "" ? ["Alert"] : ["Alert about ", sandbox];
  }
}

/** headlineText returns the headline as one clean text, for the name of a card. */
export function headlineText(it: ApprovalItem): string {
  return headlineOf(it)
    .map((p) => (typeof p === "string" ? p : cleanText(p.value, p.max)))
    .join("");
}

/** Detail is one row of the details of an item. The value is untrusted. */
export interface Detail {
  label: string;
  value: string;
  max: number;
  mono?: boolean;
  /** block shows a long value in a box that scrolls, for example a URL. */
  block?: boolean;
  /** multiline keeps the line feeds of the value. */
  multiline?: boolean;
  /**
   * fold puts the detail into the part that the user opens. The headline has
   * it already, or few users need it for an answer.
   */
  fold?: boolean;
}

/** MaxKitRefsShown is the most kit references that the details of a kit approval show. */
export const MaxKitRefsShown = 32;

interface AddOptions {
  max?: number;
  mono?: boolean;
  fold?: boolean;
}

function add(out: Detail[], label: string, value: unknown, { max = Limits.short, mono = false, fold = false }: AddOptions = {}): void {
  if (typeof value === "string" && value !== "") {
    out.push({ label, value, max, mono, fold });
  } else if (typeof value === "number" && Number.isFinite(value)) {
    out.push({ label, value: String(value), max, mono, fold });
  }
}

// addProcess adds the guest process that made a request: its command,
// its process ID and its user.
function addProcess(out: Detail[], a: ApprovalItem["approval"]): void {
  const p = a?.process;
  if (p) {
    add(out, "Process", p.command ?? "", { max: 200, mono: true });
    add(out, "Process ID", p.pid ?? undefined, { fold: true });
    add(out, "Process user", p.user ?? "", { max: 64, fold: true });
  }
}

/**
 * detailsFor returns the details of an item. The ones that the user needs for
 * an answer always show, for example the process, the full URL of a browser
 * request and the purpose of a signature. The others have fold.
 */
export function detailsFor(it: ApprovalItem): Detail[] {
  const out: Detail[] = [];
  const a = it.approval;
  switch (it.kind) {
    case Kinds.network:
      if (a) {
        addProcess(out, a);
        add(out, "Host", a.host, { max: 253, mono: true, fold: true });
        add(out, "IP address", a.ip ?? "", { max: 64, mono: true, fold: true });
        add(out, "Port", a.port > 0 ? a.port : undefined, { fold: true });
        add(out, "Path type", a.path_type ?? "", { fold: true });
      }
      break;
    case Kinds.sshSign:
      if (a?.ssh) {
        const s = a.ssh;
        add(out, "Purpose", s.purpose ?? "", { max: 128 });
        add(out, "User", s.user ?? "", { max: 64 });
        add(out, "Namespace", s.namespace ?? "", { max: 128 });
        add(out, "Fingerprint", s.key_fingerprint ?? "", { max: 128, mono: true });
        add(out, "Server host key", s.server_host_key ?? "", { max: 128, mono: true });
        add(out, "Key", s.key_comment ?? "", { max: 128, fold: true });
        add(out, "Key type", s.key_type ?? "", { max: 64, fold: true });
      }
      addProcess(out, a);
      break;
    case Kinds.browser:
      if (a?.browser) {
        if (typeof a.browser.url === "string" && a.browser.url !== "") {
          out.push({ label: "URL", value: a.browser.url, max: MaxURL, mono: true, block: true });
        }
        add(out, "Host", a.browser.host, { max: 253, mono: true, fold: true });
        add(out, "Path", a.browser.path, { max: 200, mono: true, fold: true });
      }
      addProcess(out, a);
      break;
    case Kinds.kit:
      if (a?.kit) {
        add(out, "Kits", a.kit.display_name ?? "");
        const refs = (a.kit.refs ?? []).filter((r) => typeof r === "string" && r !== "");
        if (refs.length > 0) {
          out.push({ label: "References", value: refs.slice(0, MaxKitRefsShown).join("\n"), max: Limits.message, mono: true, block: true, multiline: true });
        }
        add(out, "Identity", a.kit.identity, { mono: true, fold: true });
      }
      break;
    case Kinds.credentialMisuse:
      add(out, "Service", it.alert?.service ?? "", { max: 64 });
      add(out, "Host", it.alert?.host ?? "", { max: 253, mono: true });
      add(out, "Where", it.alert?.where ?? "", { max: 64 });
      break;
    case Kinds.login:
      add(out, "Host", it.login?.host ?? "", { max: 253, mono: true });
      add(out, "Path", it.login?.path ?? "", { max: 200, mono: true });
      break;
    default:
      add(out, "Kind", it.alert?.kind ?? "", { max: 64 });
      add(out, "Message", it.alert?.message ?? "", { max: Limits.message });
  }
  return out;
}

/** expiresAt returns the time when an item goes away, or null. */
export function expiresAt(it: ApprovalItem): string | null {
  if (isApproval(it)) {
    return it.approval?.expires_at ?? null;
  }
  if (it.kind === Kinds.login) {
    return it.login?.expires_at ?? null;
  }
  return null;
}

/** secondsLeft returns the whole seconds from now to a time, at least 0, or null for no valid time. */
export function secondsLeft(at: string | null, now: number): number | null {
  if (!at) {
    return null;
  }
  const t = Date.parse(at);
  if (!Number.isFinite(t)) {
    return null;
  }
  return Math.max(0, Math.ceil((t - now) / 1000));
}

/** countdown returns the text of the time that is left, for example "45 s" or "2 min 5 s". */
export function countdown(seconds: number): string {
  if (seconds < 60) {
    return `${seconds} s`;
  }
  const m = Math.floor(seconds / 60);
  const s = seconds % 60;
  return s === 0 ? `${m} min` : `${m} min ${s} s`;
}

// The daemon puts the scope of an answer into the field "warning". It is a
// warning only when the host is not known, because a rule then allows an
// address and not a name.
function isScope(it: ApprovalItem): boolean {
  return it.kind === Kinds.network && !!it.approval?.host;
}

/** warningOf returns the warning of the daemon for an approval, or an empty text. */
export function warningOf(it: ApprovalItem): string {
  return isScope(it) ? "" : (it.approval?.warning ?? "");
}

/** scopeOf returns the text of the daemon about what an answer allows, or an empty text. */
export function scopeOf(it: ApprovalItem): string {
  return isScope(it) ? (it.approval?.warning ?? "") : "";
}

/** messageOf returns the message of an alert, or an empty text. */
export function messageOf(it: ApprovalItem): string {
  return it.kind === Kinds.credentialMisuse ? (it.alert?.message ?? "") : "";
}

/** Group has the items of one sandbox. */
export interface Group {
  /** sandbox is the name of the sandbox, or "" for items of no sandbox. */
  sandbox: string;
  items: ApprovalItem[];
}

/**
 * groupItems puts the items of a sandbox together, in the order of the oldest
 * item of each sandbox. A new item goes to the end of its group. before has
 * the sandboxes in the order that shows now: they keep their places, so that
 * an answer does not move the other groups around.
 */
export function groupItems(items: readonly ApprovalItem[], before: readonly string[] = []): Group[] {
  const groups = new Map<string, Group>();
  const has = new Set(items.map((it) => it.sandbox));
  for (const sandbox of before) {
    if (has.has(sandbox)) {
      groups.set(sandbox, { sandbox, items: [] });
    }
  }
  for (const it of items) {
    const g = groups.get(it.sandbox);
    if (g) {
      g.items.push(it);
    } else {
      groups.set(it.sandbox, { sandbox: it.sandbox, items: [it] });
    }
  }
  return [...groups.values()];
}

/** denyTogether returns the items that "Deny all" answers: each approval. It is empty for fewer than two. */
export function denyTogether(items: readonly ApprovalItem[]): ApprovalItem[] {
  const list = items.filter(isApproval);
  return list.length > 1 ? list : [];
}

/**
 * allowTogether returns the items that "Allow all for this sandbox" answers.
 * These are only the network approvals: a signature, a web page and the
 * permissions of a kit each need their own look. It is empty for fewer than
 * two.
 */
export function allowTogether(items: readonly ApprovalItem[]): ApprovalItem[] {
  const list = items.filter((it) => it.kind === Kinds.network);
  return list.length > 1 ? list : [];
}

/**
 * atLimit tells if a sandbox has as many approvals as the daemon keeps. The
 * daemon then denies each new request of the sandbox with no question.
 */
export function atLimit(items: readonly ApprovalItem[], limit: number): boolean {
  return limit > 0 && items.filter(isApproval).length >= limit;
}
