// Helpers for the calls of the bound Go methods.

import { useCallback, useEffect, useRef, useState } from "react";
import { type AppError, toAppError } from "./errors.ts";

/** Cancellable is a promise that a bound method returns. */
export interface Cancellable<T> extends PromiseLike<T> {
  cancel?: (cause?: unknown) => unknown;
}

/**
 * attempt awaits a call and returns its value or its error as an
 * AppError. It never throws.
 */
export async function attempt<T>(p: PromiseLike<T>): Promise<{ value?: T; error?: AppError }> {
  try {
    return { value: await p };
  } catch (err) {
    return { error: toAppError(err) };
  }
}

/** CallState is the state of a load with useCall. */
export interface CallState<T> {
  data: T | undefined;
  error: AppError | null;
  loading: boolean;
  /** reload runs the call again. */
  reload: () => void;
}

/**
 * useCall runs a call when the component shows, and again when a value of
 * deps changes or reload is called. It cancels a call that has not ended
 * when the component goes away or a new call starts.
 */
export function useCall<T>(fn: () => Cancellable<T>, deps: readonly unknown[]): CallState<T> {
  const [data, setData] = useState<T | undefined>(undefined);
  const [error, setError] = useState<AppError | null>(null);
  const [loading, setLoading] = useState(true);
  const [tick, setTick] = useState(0);
  const fnRef = useRef(fn);
  useEffect(() => {
    fnRef.current = fn;
  });
  const key = JSON.stringify(deps);
  useEffect(() => {
    let live = true;
    setLoading(true);
    const p = fnRef.current();
    Promise.resolve(p).then(
      (v) => {
        if (live) {
          setData(v);
          setError(null);
          setLoading(false);
        }
      },
      (err: unknown) => {
        if (live) {
          setError(toAppError(err));
          setLoading(false);
        }
      },
    );
    return () => {
      live = false;
      try {
        p.cancel?.();
      } catch {
        // A call that has ended cannot be cancelled.
      }
    };
  }, [key, tick]);
  const reload = useCallback(() => setTick((t) => t + 1), []);
  return { data, error, loading, reload };
}
