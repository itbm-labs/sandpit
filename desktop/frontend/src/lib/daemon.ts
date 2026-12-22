// The state of the daemon connection. The store asks SystemService.State
// at the start, takes each "sandpit:daemon" event, and asks again every
// few seconds while the daemon does not answer. The shell shows a banner
// with a Start button while the daemon is down.

import { useSyncExternalStore } from "react";
import { type DaemonConnection, onDaemonState } from "./events.ts";
import { SystemService } from "./services.ts";
import { toAppError } from "./errors.ts";

/** DaemonView is the state that the shell shows. */
export interface DaemonView {
  /** known is false until the first answer. */
  known: boolean;
  connected: boolean;
  version: string;
  error: string;
  /** starting tells that a start of the daemon has not ended. */
  starting: boolean;
}

/** Intervals of the state check in milliseconds. */
export const DaemonPoll = {
  down: 5000,
  up: 30000,
} as const;

let view: DaemonView = { known: false, connected: false, version: "", error: "", starting: false };
const subs = new Set<() => void>();
let timer: ReturnType<typeof setTimeout> | null = null;
let offEvents: (() => void) | null = null;
let checking = false;

function set(next: Partial<DaemonView>): void {
  view = { ...view, ...next };
  for (const cb of Array.from(subs)) {
    cb();
  }
}

function apply(st: DaemonConnection): void {
  set({
    known: true,
    connected: st.connected,
    version: st.version ?? "",
    error: st.connected ? "" : (st.error ?? ""),
  });
  schedule();
}

function schedule(): void {
  if (timer !== null) {
    clearTimeout(timer);
  }
  timer = setTimeout(() => {
    timer = null;
    void checkDaemon();
  }, view.connected ? DaemonPoll.up : DaemonPoll.down);
}

/** checkDaemon asks the Go side for the state of the daemon now. */
export async function checkDaemon(): Promise<void> {
  if (checking) {
    return;
  }
  checking = true;
  try {
    apply(await SystemService.State());
  } catch (err) {
    apply({ connected: false, error: toAppError(err).message });
  } finally {
    checking = false;
  }
}

/** startDaemonWatch starts the checks. A second call does nothing. */
export function startDaemonWatch(): void {
  if (offEvents) {
    return;
  }
  offEvents = onDaemonState(apply);
  void checkDaemon();
}

/** stopDaemonWatch stops the checks and resets the state. Tests use it. */
export function stopDaemonWatch(): void {
  offEvents?.();
  offEvents = null;
  if (timer !== null) {
    clearTimeout(timer);
    timer = null;
  }
  view = { known: false, connected: false, version: "", error: "", starting: false };
  checking = false;
}

/**
 * startDaemon starts the daemon with SystemService.StartDaemon. It returns
 * the error text when the start fails, else "".
 */
export async function startDaemon(): Promise<string> {
  set({ starting: true });
  try {
    const st = await SystemService.StartDaemon();
    if (st) {
      apply(st);
    }
    if (st && !st.connected) {
      return st.error || "The daemon did not start.";
    }
    return "";
  } catch (err) {
    return toAppError(err).message;
  } finally {
    set({ starting: false });
  }
}

function subscribe(cb: () => void): () => void {
  subs.add(cb);
  return () => {
    subs.delete(cb);
  };
}

function snapshot(): DaemonView {
  return view;
}

/** useDaemon returns the state of the daemon connection. */
export function useDaemon(): DaemonView {
  return useSyncExternalStore(subscribe, snapshot, snapshot);
}
