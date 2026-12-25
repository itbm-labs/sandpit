// The event store. The Go side reads the /v1/events stream of the daemon
// and sends the events to the front end in batches as the Wails event
// "sandpit:events". It sends the state of the daemon connection as
// "sandpit:daemon". Screens subscribe to the store by event type and
// sandbox, so that only one Wails listener exists for each event name.
//
// Event data comes from the daemon and from guests: treat every field as
// untrusted, and show it only through cleanText or <Untrusted>.

import { Events } from "@wailsio/runtime";
import { useEffect, useRef } from "react";
import { type AppError, logFailure, toAppError } from "./errors.ts";

/** Names of the Wails events of the app. */
export const EventNames = {
  /** A batch of daemon events. */
  events: "sandpit:events",
  /** The state of the daemon connection. */
  daemon: "sandpit:daemon",
  /** The state of a start of the daemon by the app. */
  daemonStart: "sandpit:daemon-start",
  /** The state of a job of the app (lib/jobs.ts). */
  job: "sandpit:job",
  /** The output of a template build. */
  build: "sandpit:build",
  /** The output of a kit build. */
  kitBuild: "sandpit:kit-build",
} as const;

/** Types of daemon events (internal/events). */
export const EventTypes = {
  sandboxState: "sandbox.state",
  networkDecision: "network.decision",
  approvalRequested: "approval.requested",
  approvalResolved: "approval.resolved",
  alert: "alert",
  operation: "operation",
  portState: "port.state",
  portListen: "port.listen",
  sshSignature: "ssh.signature",
  review: "review",
  oauthBrowser: "oauth.browser",
  oauthLogin: "oauth.login",
  oauthRefresh: "oauth.refresh",
  agentState: "agent.state",
  notification: "notification",
} as const;

/** MaxBatch is the largest number of events that the store takes from one batch. */
export const MaxBatch = 500;

/** DaemonEvent is one event of the daemon (the Event schema of the API). */
export interface DaemonEvent {
  seq: number;
  time: string;
  type: string;
  sandbox: string;
  data: Record<string, unknown>;
}

/** EventFilter selects events. An empty filter selects all events. */
export interface EventFilter {
  /** types selects events of these types. */
  types?: readonly string[];
  /** sandbox selects events of this sandbox ID. */
  sandbox?: string;
}

/** DaemonConnection is the state of the daemon connection (services.DaemonState). */
export interface DaemonConnection {
  connected: boolean;
  version?: string;
  pid?: number;
  socket?: string;
  error?: string;
}

/** DaemonStart is the state of a start of the daemon by the app (services.DaemonStart). */
export interface DaemonStart {
  running: boolean;
  error: AppError | null;
}

type EventListener = { filter: EventFilter; cb: (ev: DaemonEvent) => void };

function isRecord(v: unknown): v is Record<string, unknown> {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

function toEvent(v: unknown): DaemonEvent | null {
  if (!isRecord(v) || typeof v.type !== "string" || v.type === "") {
    return null;
  }
  return {
    seq: typeof v.seq === "number" && Number.isFinite(v.seq) ? v.seq : 0,
    time: typeof v.time === "string" ? v.time : "",
    type: v.type,
    sandbox: typeof v.sandbox === "string" ? v.sandbox : "",
    data: isRecord(v.data) ? v.data : {},
  };
}

/**
 * parseBatch reads the data of a "sandpit:events" event. The data is a
 * list of events, or an object with a list "events" and a number
 * "dropped" (the number of events that the Go side did not send). It keeps
 * at most MaxBatch events and skips items that are not events.
 */
export function parseBatch(data: unknown): { events: DaemonEvent[]; dropped: number } {
  let items: unknown[] = [];
  let dropped = 0;
  if (Array.isArray(data)) {
    items = data;
  } else if (isRecord(data)) {
    if (Array.isArray(data.events)) {
      items = data.events;
    }
    if (typeof data.dropped === "number" && Number.isFinite(data.dropped) && data.dropped > 0) {
      dropped = Math.floor(data.dropped);
    }
  }
  if (items.length > MaxBatch) {
    dropped += items.length - MaxBatch;
    items = items.slice(0, MaxBatch);
  }
  const events: DaemonEvent[] = [];
  for (const it of items) {
    const ev = toEvent(it);
    if (ev) {
      events.push(ev);
    }
  }
  return { events, dropped };
}

/** parseDaemon reads the data of a "sandpit:daemon" event. */
export function parseDaemon(data: unknown): DaemonConnection | null {
  if (!isRecord(data) || typeof data.connected !== "boolean") {
    return null;
  }
  return {
    connected: data.connected,
    version: typeof data.version === "string" ? data.version : undefined,
    pid: typeof data.pid === "number" ? data.pid : undefined,
    socket: typeof data.socket === "string" ? data.socket : undefined,
    error: typeof data.error === "string" ? data.error : undefined,
  };
}

/** parseDaemonStart reads the data of a "sandpit:daemon-start" event, or the field "start" of the daemon state. */
export function parseDaemonStart(data: unknown): DaemonStart | null {
  if (!isRecord(data) || typeof data.running !== "boolean") {
    return null;
  }
  return { running: data.running, error: isRecord(data.error) ? toAppError({ cause: data.error }) : null };
}

/** matches tells if an event passes a filter. */
export function matches(filter: EventFilter, ev: DaemonEvent): boolean {
  if (filter.types && filter.types.length > 0 && !filter.types.includes(ev.type)) {
    return false;
  }
  if (filter.sandbox !== undefined && filter.sandbox !== ev.sandbox) {
    return false;
  }
  return true;
}

const listeners = new Set<EventListener>();
const dropListeners = new Set<(n: number) => void>();
const daemonListeners = new Set<(st: DaemonConnection) => void>();
const daemonStartListeners = new Set<(st: DaemonStart) => void>();
let offs: Array<() => void> = [];

/** dispatchBatch gives the events of a batch to the listeners. */
export function dispatchBatch(data: unknown): void {
  const { events, dropped } = parseBatch(data);
  for (const ev of events) {
    for (const l of Array.from(listeners)) {
      if (matches(l.filter, ev)) {
        try {
          l.cb(ev);
        } catch (err) {
          logFailure("an event listener failed", err);
        }
      }
    }
  }
  if (dropped > 0) {
    for (const cb of Array.from(dropListeners)) {
      cb(dropped);
    }
  }
}

/** dispatchDaemon gives a daemon state to the listeners. */
export function dispatchDaemon(data: unknown): void {
  const st = parseDaemon(data);
  if (!st) {
    return;
  }
  for (const cb of Array.from(daemonListeners)) {
    cb(st);
  }
}

/** dispatchDaemonStart gives the state of a start of the daemon to the listeners. */
export function dispatchDaemonStart(data: unknown): void {
  const st = parseDaemonStart(data);
  if (!st) {
    return;
  }
  for (const cb of Array.from(daemonStartListeners)) {
    cb(st);
  }
}

/**
 * startEvents adds the Wails listeners of the store. A second call does
 * nothing.
 */
export function startEvents(): void {
  if (offs.length > 0) {
    return;
  }
  offs = [
    Events.On(EventNames.events, (ev) => dispatchBatch(ev.data)),
    Events.On(EventNames.daemon, (ev) => dispatchDaemon(ev.data)),
    Events.On(EventNames.daemonStart, (ev) => dispatchDaemonStart(ev.data)),
  ];
}

/** stopEvents removes the Wails listeners and all subscriptions. Tests use it. */
export function stopEvents(): void {
  for (const off of offs) {
    off();
  }
  offs = [];
  listeners.clear();
  dropListeners.clear();
  daemonListeners.clear();
  daemonStartListeners.clear();
}

/** subscribe calls cb for each event that passes the filter. */
export function subscribe(filter: EventFilter, cb: (ev: DaemonEvent) => void): () => void {
  const l: EventListener = { filter, cb };
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
}

/**
 * onDropped calls cb when the Go side dropped events. A screen that shows
 * a list from events must then load the list again.
 */
export function onDropped(cb: (n: number) => void): () => void {
  dropListeners.add(cb);
  return () => {
    dropListeners.delete(cb);
  };
}

/** onDaemonState calls cb when the state of the daemon connection changes. */
export function onDaemonState(cb: (st: DaemonConnection) => void): () => void {
  daemonListeners.add(cb);
  return () => {
    daemonListeners.delete(cb);
  };
}

/** onDaemonStart calls cb when the app starts the daemon, and when the start ends. */
export function onDaemonStart(cb: (st: DaemonStart) => void): () => void {
  daemonStartListeners.add(cb);
  return () => {
    daemonStartListeners.delete(cb);
  };
}

/**
 * useEvents calls cb for each event that passes the filter while the
 * component shows. With onDrop, it also calls onDrop when events were
 * dropped.
 */
export function useEvents(
  filter: EventFilter,
  cb: (ev: DaemonEvent) => void,
  onDrop?: (n: number) => void,
): void {
  const cbRef = useRef(cb);
  const dropRef = useRef(onDrop);
  useEffect(() => {
    cbRef.current = cb;
    dropRef.current = onDrop;
  });
  const types = (filter.types ?? []).join("\n");
  const sandbox = filter.sandbox;
  useEffect(() => {
    const f: EventFilter = { types: types ? types.split("\n") : undefined, sandbox };
    const off = subscribe(f, (ev) => cbRef.current(ev));
    const offDrop = onDropped((n) => dropRef.current?.(n));
    return () => {
      off();
      offDrop();
    };
  }, [types, sandbox]);
}
