// usePoll runs a load function at once and then at a fixed interval, but
// only while the component shows and the window is visible. A run starts
// only when the last run has ended, so slow calls never pile up.

import { useCallback, useEffect, useRef } from "react";
import { logFailure } from "./errors.ts";

/** isVisible tells if the page is visible. */
export function isVisible(): boolean {
  return typeof document === "undefined" || document.visibilityState !== "hidden";
}

/**
 * Poller runs a function at an interval while the page is visible. The
 * signal of each run aborts when the poller stops. Each run gets a new
 * signal, so that the listeners that a run adds to its signal (for
 * example with CancellablePromise.cancelOn) go away with the run.
 */
export class Poller {
  private timer: ReturnType<typeof setTimeout> | null = null;
  private running = false;
  private again = false;
  private stopped = true;
  /** current aborts the run that has not ended. */
  private current: AbortController | null = null;
  private readonly onVisible = () => {
    if (isVisible() && !this.running && this.timer === null && !this.stopped) {
      void this.run();
    }
  };

  constructor(
    private readonly fn: (signal: AbortSignal) => Promise<unknown> | unknown,
    private readonly intervalMs: number,
  ) {}

  /** start runs the function at once and then at the interval. */
  start(): void {
    if (!this.stopped) {
      return;
    }
    this.stopped = false;
    document.addEventListener("visibilitychange", this.onVisible);
    void this.run();
  }

  /** stop ends the runs and aborts the signal of a run that has not ended. */
  stop(): void {
    this.stopped = true;
    this.current?.abort();
    this.current = null;
    document.removeEventListener("visibilitychange", this.onVisible);
    if (this.timer !== null) {
      clearTimeout(this.timer);
      this.timer = null;
    }
  }

  /**
   * refresh runs the function now. When a run has not ended, the next run
   * starts as soon as it ends.
   */
  refresh(): void {
    if (this.stopped) {
      return;
    }
    if (this.running) {
      this.again = true;
      return;
    }
    if (this.timer !== null) {
      clearTimeout(this.timer);
      this.timer = null;
    }
    void this.run();
  }

  private async run(): Promise<void> {
    if (this.stopped) {
      return;
    }
    if (!isVisible()) {
      // onVisible starts the next run when the page shows again.
      return;
    }
    this.running = true;
    this.again = false;
    const ac = new AbortController();
    this.current = ac;
    try {
      await this.fn(ac.signal);
    } catch (err) {
      if (!ac.signal.aborted) {
        logFailure("a poll failed", err);
      }
    } finally {
      this.running = false;
      if (this.current === ac) {
        this.current = null;
      }
    }
    if (this.stopped) {
      return;
    }
    if (this.again) {
      void this.run();
      return;
    }
    this.timer = setTimeout(() => {
      this.timer = null;
      void this.run();
    }, this.intervalMs);
  }
}

/**
 * usePoll runs fn at once and then every intervalMs while the component
 * shows, enabled is true and the page is visible. It returns a function
 * that runs fn now. fn can change between renders: each run uses the last
 * fn.
 */
export function usePoll(
  fn: (signal: AbortSignal) => Promise<unknown> | unknown,
  intervalMs: number,
  enabled = true,
): () => void {
  const fnRef = useRef(fn);
  useEffect(() => {
    fnRef.current = fn;
  });
  const poller = useRef<Poller | null>(null);
  useEffect(() => {
    if (!enabled) {
      return;
    }
    const p = new Poller((signal) => fnRef.current(signal), intervalMs);
    poller.current = p;
    p.start();
    return () => {
      p.stop();
      if (poller.current === p) {
        poller.current = null;
      }
    };
  }, [intervalMs, enabled]);
  return useCallback(() => poller.current?.refresh(), []);
}
