// The mock of HistoryService: saved conversations of the demo sandboxes, and
// of sandboxes that do not exist now.

import type { api, Job, TranscriptItem } from "../lib/services.ts";
import { probes, probeText } from "./probes.ts";
import { MockError } from "./runtime.ts";

const Minute = 60_000;
const Hour = 60 * Minute;

function entry(now: number, id: string, hours: number, size: number, h: Pick<api.HistoryEntry, "agent" | "sandbox" | "sandbox_id"> & Partial<api.HistoryEntry>): api.HistoryEntry {
  const at = now - hours * Hour;
  return {
    id,
    session: `0b6ec1d2-9a47-4f0e-8d1c-${id}`,
    started_at: new Date(at - 70 * Minute).toISOString(),
    updated_at: new Date(at).toISOString(),
    saved_at: new Date(at + 4 * Minute).toISOString(),
    size_bytes: size,
    can_continue: true,
    transcript: h.agent === "claude" || h.agent === "codex",
    ...h,
  };
}

/** demoHistory returns the saved conversations of the demo. */
export function demoHistory(now: number): api.HistoryEntry[] {
  return [
    entry(now, "3f9a2c41d0be", 2, 486_000, { agent: "claude", sandbox: "claude-sandpit", sandbox_id: "sb-7f3a9c", workspace: "/home/dev/src/sandpit", title: "Fix the failing test of the policy log", messages: 24 }),
    entry(now, "a81c07be5520", 20, 1_920_000, { agent: "codex", sandbox: "codex-webapp", sandbox_id: "sb-2b81d0", workspace: "/home/dev/src/webapp", title: "Add a filter to the list of the orders", messages: 61 }),
    entry(now, "5d20e4f7a913", 29, 122_000, { agent: "gemini", sandbox: "gemini-docs", sandbox_id: "sb-c4e512", workspace: "/home/dev/src/docs", title: "Write the page about the installation" }),
    entry(now, "c07713aa9e64", 52, 2_740_000, { agent: "claude", sandbox: "claude-api", sandbox_id: "sb-31ce07", workspace: "/home/dev/src/api", title: "Move the users table to the new schema and keep the old column until the next release", messages: 118 }),
    entry(now, "e2b9550cd178", 75, 64_000, { agent: "claude", sandbox: "claude-api", sandbox_id: "sb-31ce07", workspace: "/home/dev/src/api", title: "Explain the retry logic of the client", messages: 8 }),
    entry(now, "90fe6b3c1da2", 190, 310_000, { agent: "copilot", sandbox: "copilot-tools", sandbox_id: "sb-77d1f0", workspace: "/home/dev/src/tools", title: "Port the build script to Go" }),
    entry(now, "17ab8841f03c", 310, 38_000, { agent: "codex", sandbox: "codex-scratch", sandbox_id: "sb-0aa3c2", title: "Compare two date libraries", messages: 6, can_continue: false }),
  ];
}

/** xssHistory returns conversations with the probes in each text. */
export function xssHistory(now: number): api.HistoryEntry[] {
  return demoHistory(now).map((h, i) => {
    const list = Object.values(probes);
    return { ...h, title: probeText, sandbox: list[i % list.length], workspace: "/home/dev/" + list[(i + 1) % list.length], agent: i === 0 ? "claude" : list[(i + 2) % list.length], transcript: true };
  });
}

const testRun = [
  "=== RUN   TestLogFilter",
  '    log_test.go:88: Filter("deny") returned 3 records, want 2',
  "--- FAIL: TestLogFilter (0.01s)",
  ...Array.from({ length: 60 }, (_, i) => `=== RUN   TestLogFilter/case_${i + 1}\n--- PASS: TestLogFilter/case_${i + 1} (0.00s)`),
  "FAIL",
  "exit status 1",
].join("\n");

/** demoTranscript returns the parts of a conversation of the demo. */
export function demoTranscript(now: number): TranscriptItem[] {
  let t = now - 3 * Hour;
  const at = (minutes: number) => new Date((t += minutes * Minute)).toISOString();
  return [
    { kind: "user", time: at(0), text: "The test TestLogFilter fails since this morning. Find the reason and fix it. Do not change the test." },
    { kind: "agent", time: at(0.2), text: "I run the test first to see the error." },
    { kind: "tool", time: at(0.1), tool: "Bash", text: "go test ./internal/policy -run TestLogFilter" },
    { kind: "result", time: at(0.4), text: testRun, failed: true },
    { kind: "tool", time: at(0.3), tool: "Read", text: "internal/policy/log.go" },
    { kind: "result", time: at(0.1), text: "func (l *Log) Filter(d Decision) []Record {\n\tvar out []Record\n\tfor _, r := range l.records {\n\t\tif r.Decision == d || r.Decision == \"\" {\n\t\t\tout = append(out, r)\n\t\t}\n\t}\n\treturn out\n}" },
    {
      kind: "agent",
      time: at(0.6),
      text: "The filter also returns the records with no decision. These are the connections that did not end.\n\nI remove the second part of the condition. The list of the open connections has its own function, so nothing else uses it.",
    },
    { kind: "tool", time: at(0.2), tool: "Edit", text: "internal/policy/log.go" },
    { kind: "result", time: at(0.1), text: "The file internal/policy/log.go has been updated." },
    { kind: "tool", time: at(0.1), tool: "Bash", text: "go test ./internal/policy" },
    { kind: "result", time: at(0.5), text: "ok  \tgithub.com/acme/sandpit/internal/policy\t0.412s" },
    { kind: "agent", time: at(0.3), text: "The test passes now, and the other tests of the package too. I changed one line in internal/policy/log.go." },
    { kind: "user", time: at(6), text: "Good. Also add a line to the changelog." },
    { kind: "note", time: at(0.1), text: "The user stopped the agent." },
  ];
}

/** HistoryHost is the part of the mock that the history needs. */
export interface HistoryHost {
  state: () => { history: api.HistoryEntry[]; transcripts: Record<string, TranscriptItem[]>; sandboxes: api.Sandbox[]; saveFolder: string; historyOld: boolean };
  needDaemon: () => void;
  findSandbox: (key: string) => api.Sandbox;
  startSandbox: (sb: api.Sandbox) => void;
  /** createSandbox is JobService.CreateSandbox. */
  createSandbox: (req: api.SandboxCreate, network: string) => Job;
}

/** historyService returns the methods of HistoryService. */
export function historyService(h: HistoryHost): Record<string, (...args: never[]) => unknown> {
  const need = () => {
    h.needDaemon();
    if (h.state().historyOld) {
      throw new MockError("not_implemented", "this version of the daemon keeps no history", "Update the daemon, and start it again.");
    }
  };
  const find = (id: string): api.HistoryEntry => {
    need();
    const e = h.state().history.find((x) => x.id === id);
    if (!e) {
      throw new MockError("not_found", `the history has no conversation "${id}"`);
    }
    return e;
  };
  const items = (id: string): TranscriptItem[] => {
    const e = find(id);
    if (!e.transcript) {
      throw new MockError("not_implemented", `Sandpit cannot show the conversations of ${e.agent}`, "Export the files of the conversation.");
    }
    return h.state().transcripts[id] ?? [{ kind: "user", text: e.title ?? "" }, { kind: "agent", text: "I look at it." }];
  };
  return {
    List: () => {
      need();
      return h.state().history;
    },
    Transcript: (id: string) => ({ items: items(id), earlier: 0 }),
    Copy: (id: string) => {
      items(id);
    },
    Export: (id: string, format: string) => {
      find(id);
      const { saveFolder } = h.state();
      return saveFolder ? `${saveFolder}/conversation-${id}.${format === "files" ? "tar" : "md"}` : "";
    },
    Remove: (ids: string[]) => {
      need();
      h.state().history = h.state().history.filter((e) => !ids.includes(e.id));
    },
    ContinueIn: (id: string, sandbox: string) => {
      const e = find(id);
      const sb = h.findSandbox(sandbox);
      if (sb.agent !== e.agent) {
        throw new MockError("conflict", `the sandbox "${sb.name}" has the agent ${sb.agent}, and the conversation is of ${e.agent}`);
      }
      const runs = sb.state === "running";
      if (!runs) {
        h.startSandbox(sb);
      }
      const had = e.sandbox_id === sb.id;
      const later = had && h.state().history.some((x) => x.sandbox_id === sb.id && x.can_continue && x.updated_at > e.updated_at);
      return { sandbox: sb.id, had, opens: !runs && e.can_continue && !later };
    },
    ContinueInNew: (id: string, name: string) => {
      const e = find(id);
      if (!name && h.state().sandboxes.some((sb) => sb.agent === e.agent && sb.workspace === e.workspace && String(sb.mode) === "direct")) {
        throw new MockError("conflict", "you have a sandbox for this agent and this folder already", "Give the new sandbox a name, or copy the conversation to the sandbox that exists.");
      }
      const job = h.createSandbox({ agent: e.agent, workspace: e.workspace, name: name || undefined, start: true } as api.SandboxCreate, "");
      job.continue = !job.reused;
      return job;
    },
  };
}
