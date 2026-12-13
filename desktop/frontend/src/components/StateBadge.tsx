// <StateBadge> shows the state of a sandbox. A state that the app does not
// know shows as cleaned text with no colour.

import { cleanText } from "../lib/text.ts";

const styles: Record<string, string> = {
  running: "ok",
  starting: "info",
  creating: "info",
  stopping: "warn",
  removing: "warn",
  stopped: "",
  error: "bad",
};

const labels: Record<string, string> = {
  running: "Running",
  starting: "Starting",
  creating: "Creating",
  stopping: "Stopping",
  removing: "Removing",
  stopped: "Stopped",
  error: "Error",
};

export interface StateBadgeProps {
  state: unknown;
  /** detail is an error text to show in the title. */
  detail?: unknown;
}

export function StateBadge({ state, detail }: StateBadgeProps) {
  const s = typeof state === "string" ? state : "";
  const known = Object.hasOwn(labels, s);
  const label = known ? labels[s] : cleanText(s, 20) || "Unknown";
  const title = detail ? cleanText(detail, 2000) : undefined;
  return (
    <span className={`badge untrusted ${known ? styles[s] : ""}`} title={title} data-state={known ? s : "unknown"}>
      {label}
    </span>
  );
}
