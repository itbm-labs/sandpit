// useActions runs the buttons of the items of the approval queue: answer
// an approval (a kit approval with the types to turn off), dismiss an alert or a login prompt, open a login page,
// open the network tab of a sandbox, and stop a sandbox.

import { useCallback, useEffect, useRef, useState } from "react";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { ApprovalService, type ApprovalItem, SandboxService } from "../../lib/services.ts";
import { type Button, Kinds } from "./model.ts";

/** Failure is an action that failed. */
export interface Failure {
  title: string;
  error: AppError;
}

/** ActionOptions are the parts that differ between the two pages. */
export interface ActionOptions {
  /** networkTab opens the network tab of the sandbox of an item. */
  networkTab: (it: ApprovalItem) => PromiseLike<unknown>;
}

export interface Actions {
  run: (it: ApprovalItem, b: Button) => Promise<void>;
  /** busy is the ID of the item whose action has not ended. */
  busy: string | null;
  failure: Failure | null;
  clearFailure: () => void;
}

export function useActions(reload: () => void, opts: ActionOptions): Actions {
  const [busy, setBusy] = useState<string | null>(null);
  const [failure, setFailure] = useState<Failure | null>(null);
  const optsRef = useRef(opts);
  useEffect(() => {
    optsRef.current = opts;
  });
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  const running = useRef(false);

  const run = useCallback(
    async (it: ApprovalItem, b: Button) => {
      if (running.current) {
        return;
      }
      running.current = true;
      setFailure(null);
      setBusy(it.id);
      let title = "";
      let r: { error?: AppError } = {};
      switch (b.action) {
        case "answer":
          title = b.decision === "allow" ? "Cannot allow the request" : "Cannot deny the request";
          r =
            it.kind === Kinds.kit
              ? await attempt(ApprovalService.AnswerKit(it.id, b.decision ?? "deny", b.scope ?? "once", b.decision === "allow" ? (b.reject ?? []) : []))
              : await attempt(ApprovalService.Answer(it.id, b.decision ?? "deny", b.scope ?? "once"));
          break;
        case "dismiss":
          title = "Cannot dismiss the item";
          r = await attempt(ApprovalService.Dismiss(it.id));
          break;
        case "open-login":
          title = "Cannot open the login page";
          r = await attempt(ApprovalService.OpenLogin(it.id));
          break;
        case "network-tab":
          title = "Cannot open the network tab";
          r = await attempt(optsRef.current.networkTab(it));
          break;
        case "stop":
          title = "Cannot stop the sandbox";
          r = await attempt(SandboxService.Stop(it.sandbox));
          if (!r.error) {
            r = await attempt(ApprovalService.Dismiss(it.id));
          }
          break;
      }
      running.current = false;
      if (live.current) {
        setBusy(null);
        if (r.error) {
          setFailure({ title, error: r.error });
        }
      }
      reload();
    },
    [reload],
  );
  const clearFailure = useCallback(() => setFailure(null), []);
  return { run, busy, failure, clearFailure };
}
