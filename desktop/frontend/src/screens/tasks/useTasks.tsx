// The data and the actions of the Tasks screen: the list and the details of
// a task, and the dialogs that start, pick and remove one.

import { useCallback, useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { attempt as call } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import { type AppError, Codes } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { plural } from "../../lib/format.ts";
import { usePoll } from "../../lib/poll.ts";
import { navigate, pathFor } from "../../lib/router.ts";
import { type api, TaskService, UsageService } from "../../lib/services.ts";
import { cleanText } from "../../lib/text.ts";
import { showError, showToast } from "../../lib/toasts.ts";
import { PullRequestDialog } from "../sandbox/PullRequestDialog.tsx";
import { NewTaskDialog } from "./NewTaskDialog.tsx";
import { PickDialog } from "./PickDialog.tsx";

/** ActiveInterval and IdleInterval are the times between two loads while an attempt runs, and after the end of all. */
const ActiveInterval = 2000;
const IdleInterval = 15_000;

/** useOffline tells that the daemon does not run. */
export function useOffline(): boolean {
  const daemon = useDaemon();
  return daemon.known && !daemon.connected;
}

/** useTaskList loads the tasks, the newest first. The list is null until the first answer. */
export function useTaskList(): { list: api.Task[] | null; error: AppError | null; offline: boolean; reload: () => void } {
  const offline = useOffline();
  const [data, setData] = useState<{ list: api.Task[] | null; error: AppError | null }>({ list: null, error: null });
  const load = useCallback(async (signal: AbortSignal) => {
    const r = await call(TaskService.List());
    if (!signal.aborted) {
      setData((old) => ({ list: r.error ? old.list : (r.value ?? []), error: r.error ?? null }));
    }
  }, []);
  const reload = usePoll(load, data.list?.some((t) => t.active) ? ActiveInterval : IdleInterval, !offline);
  useEvents({ types: [EventTypes.sandboxState] }, reload, reload);
  return { ...data, offline, reload };
}

/** TaskData is a task, and the tokens of its sandboxes by sandbox ID. */
export interface TaskData {
  task: api.Task | null;
  tokens: ReadonlyMap<string, number>;
  /** at is the time of the last load. */
  at: number;
  error: AppError | null;
  /** gone tells that the daemon does not have the task. */
  gone: boolean;
  offline: boolean;
  reload: () => void;
}

/** useTask loads one task. */
export function useTask(id: string): TaskData {
  const offline = useOffline();
  const [data, setData] = useState<Omit<TaskData, "offline" | "reload">>({ task: null, tokens: new Map(), at: 0, error: null, gone: false });
  const load = useCallback(
    async (signal: AbortSignal) => {
      const r = await call(TaskService.Get(id));
      // The numbers are only a help: an old daemon has none.
      const usage = r.value ? await call(UsageService.Report({ by: "sandbox" as api.UsageGroup, since: r.value.created_at })) : null;
      if (signal.aborted) {
        return;
      }
      setData((old) => ({
        task: r.value ?? (r.error?.code === Codes.notFound ? null : old.task),
        tokens: usage?.value ? new Map((usage.value.report?.items ?? []).flatMap((i) => (i.sandbox_id && i.tokens.total > 0 ? [[i.sandbox_id, i.tokens.total] as const] : []))) : old.tokens,
        at: Date.now(),
        error: r.error?.code === Codes.notFound ? null : (r.error ?? null),
        gone: r.error?.code === Codes.notFound,
      }));
    },
    [id],
  );
  const reload = usePoll(load, data.task?.active === false ? IdleInterval : ActiveInterval, !offline && !data.gone);
  useEvents({ types: [EventTypes.sandboxState] }, reload, reload);
  return { ...data, offline, reload };
}

/** taskPath returns the page of a task. */
export const taskPath = (t: Pick<api.Task, "id">) => pathFor("/tasks/:id", { id: t.id });

type Open = { what: "new"; from: api.Task | null } | { what: "remove"; task: api.Task } | { what: "pick" | "pull"; task: api.Task; attempt: api.TaskAttempt };

/** useTaskActions returns the actions and their dialogs. onChange loads the data again, and onRemoved gets the control after a task is gone. */
export function useTaskActions(onChange: () => void, onRemoved: () => void = onChange) {
  const [open, setOpen] = useState<Open | null>(null);
  const [busy, setBusy] = useState(false);
  const close = () => setOpen(null);

  const stop = async (t: api.Task, a?: api.TaskAttempt) => {
    setBusy(true);
    const r = await call(TaskService.Stop(t.id, a?.number ?? 0));
    setBusy(false);
    if (r.error) {
      showError(a ? `Cannot stop the attempt ${a.number}` : "Cannot stop the task", r.error);
    }
    onChange();
  };
  const remove = async (t: api.Task) => {
    setBusy(true);
    const r = await call(TaskService.Remove(t.id, t.active));
    setBusy(false);
    close();
    if (r.error) {
      showError("Cannot remove the task", r.error);
      onChange();
      return;
    }
    showToast({ kind: "ok", title: `The task ${cleanText(t.name, 64)} is gone.` });
    onRemoved();
  };

  const dialogs =
    open?.what === "new" ? (
      <NewTaskDialog
        from={open.from}
        onClose={close}
        onCreated={(t) => {
          close();
          navigate(taskPath(t));
        }}
      />
    ) : open?.what === "pick" ? (
      <PickDialog
        task={open.task}
        attempt={open.attempt}
        onClose={() => {
          close();
          onChange();
        }}
      />
    ) : open?.what === "pull" ? (
      <PullRequestDialog
        sandbox={{ id: open.attempt.sandbox_id ?? "", name: open.attempt.sandbox }}
        saved
        onClose={() => {
          close();
          onChange();
        }}
      />
    ) : open?.what === "remove" ? (
      <ConfirmDialog title={`Remove the task ${cleanText(open.task.name, 64)}?`} confirmLabel={open.task.active ? "Stop and remove" : "Remove"} danger busy={busy} onConfirm={() => void remove(open.task)} onCancel={close}>
        <p>
          Sandpit deletes the task, its outputs, its results, and {plural(open.task.attempts?.length ?? 0, "sandbox", "sandboxes")}. You cannot undo this. The branches in your repository stay.
        </p>
        {open.task.active ? <p>Some attempts did not end. Sandpit stops them first.</p> : null}
      </ConfirmDialog>
    ) : null;

  return {
    busy,
    dialogs,
    start: () => setOpen({ what: "new", from: null }),
    again: (t: api.Task) => setOpen({ what: "new", from: t }),
    remove: (t: api.Task) => setOpen({ what: "remove", task: t }),
    pick: (t: api.Task, a: api.TaskAttempt) => setOpen({ what: "pick", task: t, attempt: a }),
    pull: (t: api.Task, a: api.TaskAttempt) => setOpen({ what: "pull", task: t, attempt: a }),
    stop: (t: api.Task, a?: api.TaskAttempt) => void stop(t, a),
  };
}

export type TaskActions = ReturnType<typeof useTaskActions>;
