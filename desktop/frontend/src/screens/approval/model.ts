// The model of the approval queue, for the approval window and the
// Approvals view of the main window. The Go side keeps the queue
// (ApprovalService.Queue): the approvals that wait (network, ssh-sign,
// browser and kit), the credential-misuse alerts, the other alerts and the
// login pages that the daemon could not open. Each text in an item comes
// from the daemon, a guest or a kit: show it only through <Untrusted>.

import type { ApprovalItem, ApprovalQueue } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";

/** ArmDelay is the time in milliseconds after the window shows, or after its top item changes, in which the buttons stay disabled. */
export const ArmDelay = 750;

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
export const emptyQueue: ApprovalQueue = { items: [], tray: true, notifications: false, shown: 0 };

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

/** titleFor returns the heading of an item. */
export function titleFor(it: ApprovalItem): string {
  switch (it.kind) {
    case Kinds.network:
      return "A sandbox asks for a connection";
    case Kinds.sshSign:
      return "A sandbox asks for an SSH signature";
    case Kinds.browser:
      return "A sandbox asks to open a web page";
    case Kinds.kit:
      return "Kits ask for new permissions";
    case Kinds.credentialMisuse:
      return "Sandpit blocked a credential";
    case Kinds.login:
      return "A sandbox asks you to log in";
    default:
      return "Alert";
  }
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
}

/** MaxKitRefsShown is the most kit references that the details of a kit approval show. */
export const MaxKitRefsShown = 32;

function add(out: Detail[], label: string, value: unknown, max: number = Limits.short, mono = false): void {
  if (typeof value === "string" && value !== "") {
    out.push({ label, value, max, mono });
  } else if (typeof value === "number" && Number.isFinite(value)) {
    out.push({ label, value: String(value), max, mono });
  }
}

// addProcess adds the guest process that made a request: its command,
// its process ID and its user.
function addProcess(out: Detail[], a: ApprovalItem["approval"]): void {
  const p = a?.process;
  if (p) {
    add(out, "Process", p.command ?? "", 200, true);
    add(out, "Process ID", p.pid ?? undefined);
    add(out, "User", p.user ?? "", 64);
  }
}

/**
 * detailsFor returns the details of an item, in the order of the window.
 * An approval shows the guest process that made the request. A browser
 * request also shows its full URL.
 */
export function detailsFor(it: ApprovalItem): Detail[] {
  const out: Detail[] = [];
  add(out, "Sandbox", it.sandbox, 64);
  const a = it.approval;
  switch (it.kind) {
    case Kinds.network:
      if (a) {
        add(out, "Host", a.host || a.ip || "", 253, true);
        add(out, "Port", a.port > 0 ? a.port : undefined);
        add(out, "Path type", a.path_type ?? "");
        addProcess(out, a);
      }
      break;
    case Kinds.sshSign:
      if (a?.ssh) {
        const s = a.ssh;
        add(out, "Key", s.key_comment ?? "", 128);
        add(out, "Fingerprint", s.key_fingerprint ?? "", 128, true);
        add(out, "Key type", s.key_type ?? "", 64);
        add(out, "Purpose", s.purpose ?? "", 128);
        add(out, "User", s.user ?? "", 64);
        add(out, "Namespace", s.namespace ?? "", 128);
        add(out, "Server host key", s.server_host_key ?? "", 128, true);
      }
      addProcess(out, a);
      break;
    case Kinds.browser:
      if (a?.browser) {
        add(out, "Host", a.browser.host, 253, true);
        add(out, "Path", a.browser.path, 200, true);
        if (typeof a.browser.url === "string" && a.browser.url !== "") {
          out.push({ label: "URL", value: a.browser.url, max: MaxURL, mono: true, block: true });
        }
      }
      addProcess(out, a);
      break;
    case Kinds.kit:
      if (a?.kit) {
        add(out, "Kits", a.kit.display_name ?? "", Limits.short);
        const refs = (a.kit.refs ?? []).filter((r) => typeof r === "string" && r !== "");
        if (refs.length > 0) {
          out.push({ label: "References", value: refs.slice(0, MaxKitRefsShown).join("\n"), max: Limits.message, mono: true, block: true, multiline: true });
        }
        add(out, "Identity", a.kit.identity, Limits.short, true);
      }
      break;
    case Kinds.credentialMisuse:
      add(out, "Service", it.alert?.service ?? "", 64);
      add(out, "Host", it.alert?.host ?? "", 253, true);
      add(out, "Where", it.alert?.where ?? "", 64);
      break;
    case Kinds.login:
      add(out, "Host", it.login?.host ?? "", 253, true);
      add(out, "Path", it.login?.path ?? "", 200, true);
      break;
    default:
      add(out, "Kind", it.alert?.kind ?? "", 64);
      add(out, "Message", it.alert?.message ?? "", Limits.message);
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

/** warningOf returns the warning of the daemon for an approval, or an empty text. */
export function warningOf(it: ApprovalItem): string {
  return it.approval?.warning ?? "";
}

/** messageOf returns the message of an alert, or an empty text. */
export function messageOf(it: ApprovalItem): string {
  return it.kind === Kinds.credentialMisuse ? (it.alert?.message ?? "") : "";
}

/** listKey returns a key that changes when the IDs or the order of the items change. */
export function listKey(items: readonly ApprovalItem[]): string {
  return items.map((it) => it.id).join("\n");
}
