// The messages of the app that show on top of each screen (toasts). A
// message with an error stays until the user closes it. Another message
// goes away after some seconds, but not while the pointer or the focus is
// on it (components/Toasts.tsx).

import { useSyncExternalStore } from "react";
import type { AppError } from "./errors.ts";

/** ToastAction is the button of a message. */
export interface ToastAction {
  label: string;
  run: () => void;
}

/** ToastInput is a new message. The texts can be untrusted. */
export interface ToastInput {
  kind: "ok" | "info" | "error";
  title: string;
  message?: string;
  hint?: string;
  action?: ToastAction;
  /** key replaces the message with the same key. */
  key?: string;
}

/** Toast is a message that shows. */
export interface Toast extends ToastInput {
  id: number;
}

/** MaxToasts is the largest number of messages that show at the same time. */
export const MaxToasts = 4;

/** ToastTime is the time in milliseconds that a message with no error shows. */
export const ToastTime = 10_000;

let toasts: readonly Toast[] = [];
let nextID = 0;
const subs = new Set<() => void>();

function set(next: readonly Toast[]): void {
  toasts = next;
  for (const cb of Array.from(subs)) {
    cb();
  }
}

/** showToast shows a message and returns its ID. */
export function showToast(t: ToastInput): number {
  const id = ++nextID;
  let next = [...toasts.filter((x) => !t.key || x.key !== t.key), { ...t, id }];
  while (next.length > MaxToasts) {
    // The oldest message with no error goes first.
    const drop = next.find((x) => x.kind !== "error" && x.id !== id) ?? next[0];
    next = next.filter((x) => x !== drop);
  }
  set(next);
  return id;
}

/** showError shows the error of an action. title tells what failed. */
export function showError(title: string, error: AppError, action?: ToastAction): number {
  return showToast({ kind: "error", title, message: error.message, hint: error.hint, action });
}

/** closeToast removes a message. */
export function closeToast(id: number): void {
  if (toasts.some((x) => x.id === id)) {
    set(toasts.filter((x) => x.id !== id));
  }
}

/** closeToastKey removes the message with a key. */
export function closeToastKey(key: string): void {
  if (toasts.some((x) => x.key === key)) {
    set(toasts.filter((x) => x.key !== key));
  }
}

/** clearToasts removes all messages. Tests use it. */
export function clearToasts(): void {
  set([]);
}

function subscribe(cb: () => void): () => void {
  subs.add(cb);
  return () => {
    subs.delete(cb);
  };
}

/** useToasts returns the messages that show, the oldest first. */
export function useToasts(): readonly Toast[] {
  return useSyncExternalStore(
    subscribe,
    () => toasts,
    () => toasts,
  );
}
