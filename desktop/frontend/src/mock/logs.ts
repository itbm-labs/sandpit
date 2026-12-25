// The output of the demo sandboxes: SandboxService.Logs and SaveLogs.

import type { api } from "../lib/services.ts";
import { probes } from "./probes.ts";

const agent = "agent" as api.SandboxLogSource;
const helper = "helper" as api.SandboxLogSource;

/** demoLogs returns the lines of the demo sandboxes, by sandbox ID. */
export function demoLogs(now: number): Record<string, api.SandboxLogEntry[]> {
  const at = (s: number) => new Date(now - s * 1000).toISOString();
  return {
    "sb-7f3a9c": [
      { source: helper, time: at(9100), message: 'level=INFO msg="the sandbox starts" backend=gvisor' },
      { source: helper, time: at(9098), message: 'level=INFO msg="the guest agent is ready" after=1.8s' },
      { source: agent, message: "> The test TestLogFilter fails since this morning. Find the reason and fix it." },
      { source: agent, message: "" },
      { source: agent, message: "I run the test first to see the error." },
      { source: agent, message: "" },
      { source: agent, message: "Bash(go test ./internal/policy -run TestLogFilter)" },
      { source: agent, message: '  log_test.go:88: Filter("deny") returned 3 records, want 2' },
      { source: agent, message: "  FAIL" },
      { source: agent, message: "" },
      { source: agent, message: "The filter also returns the records with no decision." },
      { source: agent, message: "I remove the second part of the condition." },
      { source: agent, message: "" },
      { source: agent, message: "Do you want to run this command?" },
      { source: agent, message: "  go test ./internal/policy" },
      { source: agent, message: "  1. Yes" },
      { source: agent, message: "  2. No" },
    ],
    "sb-09aa41": [
      { source: helper, time: at(7300), message: 'level=INFO msg="the sandbox starts" backend=libkrun' },
      { source: helper, time: at(7299), message: 'level=INFO msg="start the virtual machine" cpus=2 memory=2GiB' },
      { source: helper, time: at(7284), message: 'level=WARN msg="the guest agent does not answer" after=15s' },
      { source: helper, time: at(7269), message: 'level=ERROR msg="the guest agent did not answer within 30s"' },
      { source: helper, time: at(7268), message: 'level=INFO msg="the virtual machine ended" code=1' },
    ],
  };
}

/** xssLogs returns lines with the probes. */
export function xssLogs(now: number): Record<string, api.SandboxLogEntry[]> {
  const lines = Object.values(probes).map((message, i) => ({ source: i % 2 ? agent : helper, time: new Date(now).toISOString(), message }));
  return { "sb-7f3a9c": lines, "sb-2b81d0": lines, "sb-c4e512": lines, "sb-09aa41": lines };
}

/** logsOf returns the last lines of each source, as SandboxService.Logs does. */
export function logsOf(all: readonly api.SandboxLogEntry[], source: string, tail: number): { lines: api.SandboxLogEntry[]; cut: boolean } {
  const lines = all.filter((l) => !source || l.source === source);
  const left: Record<string, number> = {};
  for (const l of lines) {
    left[l.source] = (left[l.source] ?? 0) + 1;
  }
  const kept = lines.filter((l) => left[l.source]-- <= tail);
  return { lines: kept, cut: kept.length < lines.length };
}
