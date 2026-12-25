// The checkpoint, the restore or the fork that runs for each sandbox. The app
// keeps it outside of the Checkpoints tab, so that the tab shows the progress
// again when the user comes back to it.

import { useSyncExternalStore } from "react";

/** Work is the operation that runs. */
export interface Work {
  op: string;
  label: string;
  progress: string;
  cancelling: boolean;
}

const works = new Map<string, Work>();
const subs = new Set<() => void>();

/** workOf returns the operation that runs for a sandbox, or null. */
export function workOf(sandbox: string): Work | null {
  return works.get(sandbox) ?? null;
}

function set(sandbox: string, w: Work | null): void {
  if (w) {
    works.set(sandbox, w);
  } else {
    works.delete(sandbox);
  }
  for (const cb of Array.from(subs)) {
    cb();
  }
}

/** startWork shows a new operation. */
export function startWork(sandbox: string, op: string, label: string): void {
  set(sandbox, { op, label, progress: "", cancelling: false });
}

/** changeWork changes the operation op. An operation that ended stays away. */
export function changeWork(sandbox: string, op: string, change: Partial<Pick<Work, "progress" | "cancelling">>): void {
  const w = workOf(sandbox);
  if (w?.op === op) {
    set(sandbox, { ...w, ...change });
  }
}

/** endWork removes the operation op. */
export function endWork(sandbox: string, op: string): void {
  if (workOf(sandbox)?.op === op) {
    set(sandbox, null);
  }
}

function subscribe(cb: () => void): () => void {
  subs.add(cb);
  return () => {
    subs.delete(cb);
  };
}

/** useWork is workOf for a component. */
export function useWork(sandbox: string): Work | null {
  return useSyncExternalStore(subscribe, () => workOf(sandbox));
}
