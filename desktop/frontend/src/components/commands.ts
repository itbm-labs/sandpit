// The entries of the command palette (Palette.tsx): the sandboxes with their
// actions, the screens, the parts of the settings, and the actions of the
// app. The texts of a sandbox come from the daemon, so they stay apart from
// the labels, and show through <Untrusted>.

import { attempt } from "../lib/call.ts";
import { askNewSandbox } from "../lib/newSandbox.ts";
import { navigate, pathFor } from "../lib/router.ts";
import { type api, SandboxService, type SandboxRow } from "../lib/services.ts";
import { cleanText } from "../lib/text.ts";
import { showError, showToast } from "../lib/toasts.ts";
import { navRoutes } from "../routes.tsx";
import { canDo, hostFolder } from "../screens/sandboxes/model.ts";

/** Command is one entry. */
export interface Command {
  id: string;
  /** label is the text of the app, for example "Stop". */
  label: string;
  /** name is the sandbox that the entry is about. It is untrusted. */
  name?: string;
  /** note is a detail at the right side. It is untrusted. */
  note?: string;
  /** words are more words that find the entry. */
  words?: string;
  /** more shows the entry only after the user typed something. */
  more?: boolean;
  run: () => void;
}

/** SettingsParts are the parts of the Settings screen (screens/settings). */
export const SettingsParts: ReadonlyArray<{ id: string; title: string }> = [
  { id: "daemon", title: "Daemon" },
  { id: "remote", title: "Remote access" },
  { id: "defaults", title: "Defaults" },
  { id: "plugins", title: "Plug-ins" },
  { id: "approvals", title: "Approvals" },
  { id: "app", title: "App" },
  { id: "updates", title: "Updates" },
  { id: "log", title: "Daemon log" },
  { id: "sinks", title: "Event sinks" },
  { id: "doctor", title: "Doctor" },
];

/** newSandbox opens the "New sandbox" dialog, or the page that starts the daemon. */
export function newSandbox(connected: boolean): void {
  if (connected) {
    askNewSandbox();
  }
  navigate("/sandboxes");
}

/** startOrStop starts or stops a sandbox, and tells the result in a message. */
async function startOrStop(action: "start" | "stop", sb: api.Sandbox): Promise<void> {
  const name = cleanText(sb.name, 64);
  const key = `sandbox:${sb.id}`;
  showToast({ kind: "info", key, title: `Sandpit ${action === "start" ? "starts" : "stops"} the sandbox ${name}.` });
  const op = await attempt(action === "start" ? SandboxService.Start(sb.id) : SandboxService.Stop(sb.id));
  const r = op.value?.id ? await attempt(SandboxService.Wait(op.value.id)) : op;
  if (r.error) {
    showToast({ kind: "error", key, title: `Cannot ${action} the sandbox ${name}`, message: r.error.message, hint: r.error.hint });
    return;
  }
  showToast({
    kind: "ok",
    key,
    title: action === "start" ? `The sandbox ${name} runs.` : `The sandbox ${name} stopped.`,
    action: action === "start" ? { label: "Open the terminal", run: () => navigate(tabPath(sb, "terminal")) } : undefined,
  });
}

function tabPath(sb: api.Sandbox, tab: string): string {
  return pathFor("/sandboxes/:id/:tab", { id: sb.id, tab });
}

function sandboxCommands({ sandbox: sb }: SandboxRow): Command[] {
  const about = [sb.agent, String(sb.state), hostFolder(sb)].filter(Boolean).join(" · ");
  const list: Command[] = [
    { id: `open:${sb.id}`, label: "Open", name: sb.name, note: about, words: "sandbox", run: () => navigate(pathFor("/sandboxes/:id", { id: sb.id })) },
  ];
  const more = (what: string, label: string, run: () => void) => {
    list.push({ id: `${what}:${sb.id}`, label, name: sb.name, note: about, words: "sandbox", more: true, run });
  };
  if (canDo("terminal", sb, false)) {
    more("terminal", "Open a terminal in", () => navigate(tabPath(sb, "terminal")));
  }
  if (canDo("start", sb, false)) {
    more("start", "Start", () => void startOrStop("start", sb));
  }
  if (canDo("stop", sb, false)) {
    more("stop", "Stop", () => void startOrStop("stop", sb));
  }
  more("network", "Show the network requests of", () => navigate(tabPath(sb, "network")));
  if (sb.mode === "review") {
    more("diff", "Show the changes of", () => navigate(tabPath(sb, "diff")));
  }
  more("settings", "Show the settings of", () => navigate(tabPath(sb, "settings")));
  return list;
}

/** CommandContext is what the entries need. */
export interface CommandContext {
  rows: readonly SandboxRow[];
  /** connected tells that the daemon answers. */
  connected: boolean;
  /** onHelp shows the list of the shortcuts. */
  onHelp: () => void;
}

/** commands returns all entries, in the order of an empty search. */
export function commands({ rows, connected, onHelp }: CommandContext): Command[] {
  return [
    ...rows.flatMap(sandboxCommands),
    { id: "new", label: "New sandbox", words: "create agent", run: () => newSandbox(connected) },
    ...navRoutes().map((r) => ({ id: `go:${r.screen}`, label: r.nav ?? r.title, note: "Screen", words: "go to open", run: () => navigate(r.pattern) })),
    { id: "go:mcp", label: "MCP servers", note: "Screen", words: "go to open secrets", more: true, run: () => navigate("/secrets/mcp") },
    { id: "go:kits", label: "Kits", note: "Screen", words: "go to open templates", more: true, run: () => navigate("/templates/kits") },
    ...SettingsParts.map((p) => ({
      id: `settings:${p.id}`,
      label: `Settings: ${p.title}`,
      note: "Screen",
      words: "go to open preferences",
      more: true,
      run: () => navigate(pathFor("/settings/:section", { section: p.id })),
    })),
    { id: "help", label: "Keyboard shortcuts", words: "keys help", run: onHelp },
  ];
}

/** MaxCommands is the most entries that the palette shows. */
export const MaxCommands = 50;

function rank(c: Command, query: string, words: readonly string[]): number {
  const label = c.label.toLowerCase();
  const name = c.name?.toLowerCase() ?? "";
  if (name === query || label === query) {
    return 0;
  }
  if (`${label} ${name}`.startsWith(query) || name.startsWith(query)) {
    return 1;
  }
  return words.every((w) => label.includes(w) || name.includes(w)) ? 2 : 3;
}

/**
 * findCommands returns the entries that have each word of the query. The
 * entries whose name starts with the query come first.
 */
export function findCommands(all: readonly Command[], text: string): Command[] {
  const query = text.trim().toLowerCase().replace(/\s+/g, " ");
  if (query === "") {
    return all.filter((c) => !c.more).slice(0, MaxCommands);
  }
  const words = query.split(" ");
  return all
    .filter((c) => {
      const s = [c.label, c.name, c.note, c.words].join("\n").toLowerCase();
      return words.every((w) => s.includes(w));
    })
    .map((c) => ({ c, r: rank(c, query, words) }))
    .sort((a, b) => a.r - b.r)
    .slice(0, MaxCommands)
    .map((x) => x.c);
}

/** runCommand runs an entry. An error of an entry shows as a message. */
export function runCommand(c: Command): void {
  try {
    c.run();
  } catch {
    showError("Cannot do this action", { code: "internal", message: "The app had an error.", hint: "Try again." });
  }
}
