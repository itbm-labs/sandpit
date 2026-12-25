// useActions runs the buttons of the items of the approval queue: answer
// an approval (a kit approval with the types to turn off), dismiss an
// alert or a login prompt, open a login page, open the network tab of a
// sandbox, and stop a sandbox. answerAll gives one answer to more than one
// approval.

import { useCallback, useEffect, useRef, useState } from "react";
import { attempt, eachAtOnce, MaxAtOnce } from "../../lib/call.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { plural } from "../../lib/format.ts";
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
  /** answerAll answers each item with the same decision and scope. */
  answerAll: (items: readonly ApprovalItem[], decision: "allow" | "deny") => Promise<void>;
  /** busy has the IDs of the items whose action has not ended. */
  busy: ReadonlySet<string>;
  failure: Failure | null;
  clearFailure: () => void;
}

function answer(it: ApprovalItem, decision: string, scope: string, reject: string[]): PromiseLike<unknown> {
  return it.kind === Kinds.kit
    ? ApprovalService.AnswerKit(it.id, decision, scope, decision === "allow" ? reject : [])
    : ApprovalService.Answer(it.id, decision, scope);
}

export function useActions(reload: () => void, opts: ActionOptions): Actions {
  const [busy, setBusy] = useState<ReadonlySet<string>>(new Set());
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
  // running has the IDs of busy. It changes at once, so that a second click
  // before the next render does not answer again.
  const running = useRef(new Set<string>());

  const mark = useCallback((it: ApprovalItem, on: boolean) => {
    if (on) {
      running.current.add(it.id);
    } else {
      running.current.delete(it.id);
    }
    if (live.current) {
      setBusy(new Set(running.current));
    }
  }, []);

  const run = useCallback(
    async (it: ApprovalItem, b: Button) => {
      if (running.current.has(it.id)) {
        return;
      }
      setFailure(null);
      mark(it, true);
      let title = "";
      let r: { error?: AppError } = {};
      switch (b.action) {
        case "answer":
          title = b.decision === "allow" ? "Cannot allow the request" : "Cannot deny the request";
          r = await attempt(answer(it, b.decision ?? "deny", b.scope ?? "once", b.reject ?? []));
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
      mark(it, false);
      if (r.error && live.current) {
        setFailure({ title, error: r.error });
      }
      reload();
    },
    [reload, mark],
  );

  const answerAll = useCallback(
    async (items: readonly ApprovalItem[], decision: "allow" | "deny") => {
      const todo = items.filter((it) => !running.current.has(it.id));
      if (todo.length === 0) {
        return;
      }
      setFailure(null);
      for (const it of todo) {
        mark(it, true);
      }
      const errors: AppError[] = [];
      await eachAtOnce(todo, MaxAtOnce, async (it) => {
        const { error } = await attempt(answer(it, decision, decision === "allow" ? "sandbox" : "once", []));
        mark(it, false);
        // A request that ended before a deny is denied already.
        if (error && !(decision === "deny" && error.code === Codes.notFound)) {
          errors.push(error);
        }
      });
      if (errors.length > 0 && live.current) {
        setFailure({ title: `Cannot ${decision} ${errors.length} of ${plural(todo.length, "request", "requests")}`, error: errors[0] });
      }
      reload();
    },
    [reload, mark],
  );
  const clearFailure = useCallback(() => setFailure(null), []);
  return { run, answerAll, busy, failure, clearFailure };
}
