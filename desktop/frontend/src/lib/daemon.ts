// The state of the daemon connection. The store asks SystemService.State
// at the start, takes each "sandpit:daemon" event, and asks again every
// few seconds while the daemon does not answer. The app starts the daemon
// when it starts (Settings > App), and "sandpit:daemon-start" tells about
// this start. While the daemon is down, the shell shows a page
// (NoDaemon.tsx) or a banner (DaemonBanner.tsx) with a Start button.

import { useSyncExternalStore } from "react";
import { type AppError, Codes, toAppError } from "./errors.ts";
import { type DaemonConnection, type DaemonStart, onDaemonStart, onDaemonState, parseDaemonStart } from "./events.ts";
import { SystemService } from "./services.ts";

/** DaemonView is the state that the shell shows. */
export interface DaemonView {
  /** known is false until the first answer. */
  known: boolean;
  connected: boolean;
  version: string;
  error: string;
  /** starting tells that a start of the daemon has not ended. */
  starting: boolean;
  /** startError is the error of the last start, or null. */
  startError: AppError | null;
}

/** Intervals of the state check in milliseconds. */
export const DaemonPoll = {
  down: 5000,
  up: 30000,
  /** starting is for a start that has not ended. Its last event can get lost. */
  starting: 1000,
} as const;

const unknown: DaemonView = { known: false, connected: false, version: "", error: "", starting: false, startError: null };

let view: DaemonView = unknown;
const subs = new Set<() => void>();
let timer: ReturnType<typeof setTimeout> | null = null;
let offEvents: (() => void) | null = null;
let offStart: (() => void) | null = null;
let checking = false;
// startCount counts the events about a start of the daemon.
let startCount = 0;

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
    // The error of an old start is not the cause of a later stop.
    startError: st.connected ? null : view.startError,
  });
  schedule();
}

function applyStart(st: DaemonStart): void {
  startCount++;
  const ended = view.starting && !st.running;
  set({ starting: st.running, startError: view.connected ? null : st.error });
  if (ended && !st.error && !view.connected) {
    void checkDaemon();
  } else {
    schedule();
  }
}

function schedule(): void {
  if (timer !== null) {
    clearTimeout(timer);
  }
  timer = setTimeout(() => {
    timer = null;
    void checkDaemon();
  }, view.starting ? DaemonPoll.starting : view.connected ? DaemonPoll.up : DaemonPoll.down);
}

/** checkDaemon asks the Go side for the state of the daemon now. */
export async function checkDaemon(): Promise<void> {
  if (checking) {
    return;
  }
  checking = true;
  const events = startCount;
  try {
    const st = await SystemService.State();
    const start = parseDaemonStart(st.start);
    // An event that came after the question is newer than the answer.
    if (start && events === startCount) {
      set({ starting: start.running, startError: start.error });
    }
    apply(st);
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
  offStart = onDaemonStart(applyStart);
  void checkDaemon();
}

/** stopDaemonWatch stops the checks and resets the state. Tests use it. */
export function stopDaemonWatch(): void {
  offEvents?.();
  offEvents = null;
  offStart?.();
  offStart = null;
  if (timer !== null) {
    clearTimeout(timer);
    timer = null;
  }
  view = unknown;
  checking = false;
}

/**
 * startDaemon starts the daemon with SystemService.StartDaemon. It returns
 * the error when the start fails, else null. The error is also in the
 * state (startError).
 */
export async function startDaemon(): Promise<AppError | null> {
  set({ starting: true, startError: null });
  let error: AppError | null = null;
  try {
    const st = await SystemService.StartDaemon();
    if (st) {
      apply(st);
    }
    if (st && !st.connected) {
      error = {
        code: Codes.unavailable,
        message: st.error || "The daemon did not start.",
        hint: "Look at the daemon log in Settings.",
      };
    }
  } catch (err) {
    error = toAppError(err);
  }
  set({ starting: false, startError: error });
  return error;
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
