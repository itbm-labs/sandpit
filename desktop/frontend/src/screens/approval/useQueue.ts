// useQueue keeps the approval queue of the Go side up to date in a page.
// It loads the queue when the page shows, takes each "sandpit:approvals"
// event, loads the queue again after a daemon event that can change it
// (or after dropped events), and loads it every few seconds as a fall
// back.

import { Events } from "@wailsio/runtime";
import { useCallback, useEffect, useRef, useState } from "react";
import { type AppError, toAppError } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { usePoll } from "../../lib/poll.ts";
import { ApprovalService, type ApprovalQueue } from "../../lib/services.ts";
import { ApprovalsEvent, emptyQueue, parseQueue, PollInterval } from "./model.ts";

/** QueueState is the state of the queue in a page. */
export interface QueueState {
  queue: ApprovalQueue;
  /** loaded is false until the first answer. */
  loaded: boolean;
  error: AppError | null;
  /** reload loads the queue now. */
  reload: () => void;
}

/** queueEvents are the daemon events that can change the queue. */
export const queueEvents = [
  EventTypes.approvalRequested,
  EventTypes.approvalResolved,
  EventTypes.alert,
  EventTypes.oauthBrowser,
  EventTypes.oauthLogin,
] as const;

export function useQueue(): QueueState {
  const [queue, setQueue] = useState<ApprovalQueue>(emptyQueue);
  const [loaded, setLoaded] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const apply = useCallback((v: unknown) => {
    const q = parseQueue(v);
    if (q && live.current) {
      setQueue(q);
      setLoaded(true);
      setError(null);
    }
  }, []);

  const load = useCallback(
    async (signal?: AbortSignal) => {
      try {
        const p = ApprovalService.Queue();
        const v = await (signal ? p.cancelOn(signal) : p);
        if (!signal?.aborted) {
          apply(v);
        }
      } catch (err) {
        if (!signal?.aborted && live.current) {
          setError(toAppError(err));
          setLoaded(true);
        }
      }
    },
    [apply],
  );

  const reload = usePoll(load, PollInterval);
  useEvents({ types: queueEvents }, () => reload(), () => reload());
  useEffect(() => Events.On(ApprovalsEvent, (ev) => apply(ev.data)), [apply]);
  return { queue, loaded, error, reload };
}
