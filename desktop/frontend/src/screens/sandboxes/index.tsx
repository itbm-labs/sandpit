// The Sandboxes screen: the list of the sandboxes with their agent,
// workspace, backend, state, CPU and memory, and the actions: open a
// terminal, start or stop, remove, open the folder and open in an editor.
// With the preference "Open VS Code and Cursor in the sandbox", the Go side
// opens the editor over SSH and returns notes, which show in a note above
// the table.
// The bar over the table filters the list and works on the selected
// sandboxes (ListBar.tsx, list.ts).
// It lists the sandboxes every 3 seconds while it shows, and at once after
// a change of a sandbox state, or when an operation starts or ends.
//
// "New sandbox" starts a job of the app (lib/jobs.ts) and opens the page of
// the job. The table also shows the jobs that run and that failed. With no
// sandbox and no job, the screen shows a guide to the first sandbox
// (Setup.tsx).

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { jobPath } from "../../components/JobWatch.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt, eachAtOnce, MaxAtOnce } from "../../lib/call.ts";
import { checkDaemon, useDaemon } from "../../lib/daemon.ts";
import { type AppError, Codes, toAppError } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { dismissJob, type JobItem, onJobEnd, retryJob, useJobs, useJobsLoaded } from "../../lib/jobs.ts";
import { onNewSandbox } from "../../lib/newSandbox.ts";
import { usePoll } from "../../lib/poll.ts";
import { navigate, pathFor } from "../../lib/router.ts";
import { ariaMod, keyText, modKey } from "../../lib/shortcuts.ts";
import { type api, type EditorResult, JobService, PrefsService, SandboxService, type SandboxRow } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import type { ScreenProps } from "../../routes.tsx";
import { NewSandboxDialog } from "./NewSandboxDialog.tsx";
import { ListBar } from "./ListBar.tsx";
import { applyView, type BulkAction, defaultView, isFiltered, jobMatches, setListView, toggleRange, useListView } from "./list.ts";
import { type Action, listChanges, PollInterval, sortRows, summary } from "./model.ts";
import { RemoveDialog, removeSandbox } from "./RemoveDialog.tsx";
import { type JobAction, SandboxTable } from "./SandboxTable.tsx";
import { Setup } from "./Setup.tsx";

interface Failure {
  title: string;
  error: AppError;
}

/** EditorNote is the result of "Open in an editor" over SSH. */
interface EditorNote {
  sandbox: string;
  result: EditorResult;
}

/** MaxEditorNotes is the most notes of an editor result that the screen shows. */
const MaxEditorNotes = 8;

interface Op {
  /** label shows in the row while the action runs. */
  label: string;
  /** verb is the action in the title of an error. */
  verb: string;
  /** worktree is only for remove: it removes the Git worktree too. */
  call: (sb: api.Sandbox, worktree: boolean) => PromiseLike<api.Operation | null>;
}

const ops: Record<BulkAction, Op> = {
  start: { label: "Starting", verb: "start", call: (sb) => SandboxService.Start(sb.id) },
  stop: { label: "Stopping", verb: "stop", call: (sb) => SandboxService.Stop(sb.id) },
  remove: { label: "Removing", verb: "remove", call: removeSandbox },
};

/** MaxFailures is the most errors of one action that the screen shows. */
const MaxFailures = 5;

/** failureOf returns the note about the sandboxes of an action that failed. */
function failureOf(action: BulkAction, total: number, failed: ReadonlyArray<{ name: string; error: AppError }>): Failure {
  const { verb } = ops[action];
  const [first] = failed;
  if (total === 1) {
    return { title: `Cannot ${verb} the sandbox`, error: first.error };
  }
  const list = failed.slice(0, MaxFailures).map((f) => `${f.name}: ${f.error.message.replace(/[.\s]+$/, "")}.`);
  if (failed.length > MaxFailures) {
    list.push(`And ${failed.length - MaxFailures} more.`);
  }
  // One hint helps only when each error has the same one.
  const hint = failed.every((f) => f.error.hint === first.error.hint) ? first.error.hint : "";
  return {
    title: `Cannot ${verb} ${failed.length} of ${total} sandboxes`,
    error: { code: first.error.code, message: list.join(" "), hint },
  };
}

export default function SandboxesScreen(_props: ScreenProps) {
  const daemon = useDaemon();
  const offline = daemon.known && !daemon.connected;
  const [rows, setRows] = useState<SandboxRow[] | null>(null);
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<Failure | null>(null);
  const [busy, setBusy] = useState<Record<string, string>>({});
  const [removing, setRemoving] = useState<api.Sandbox[] | null>(null);
  const [picked, setPicked] = useState<ReadonlySet<string>>(new Set());
  // lastPick is the row of the last click on a box, for a range.
  const lastPick = useRef<string | null>(null);
  const view = useListView();
  const [creating, setCreating] = useState(false);
  const [ssh, setSSH] = useState(false);
  const [editorNote, setEditorNote] = useState<EditorNote | null>(null);
  // opening holds the IDs of the sandboxes that open in an editor now, so
  // that a second click does not open the editor again.
  const opening = useRef(new Set<string>());
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  // An action that found no daemon tells nothing new after the daemon
  // answers again: the list then shows the state of each sandbox.
  useEffect(() => {
    if (daemon.connected) {
      setFailure((f) => (f?.error.code === Codes.unavailable ? null : f));
    }
  }, [daemon.connected]);

  // The preference "Open VS Code and Cursor in the sandbox" lets a sandbox
  // with no host folder open in an editor. The Go side decides again.
  useEffect(() => {
    void attempt(PrefsService.Get()).then((r) => {
      if (live.current) {
        setSSH(!!r.value?.prefs.editor_remote);
      }
    });
  }, []);

  const load = useCallback(async (signal?: AbortSignal) => {
    try {
      const p = SandboxService.List();
      const list = await (signal ? p.cancelOn(signal) : p);
      if (signal?.aborted) {
        return;
      }
      setRows(sortRows(list ?? []));
      setLoadError(null);
    } catch (err) {
      if (signal?.aborted) {
        return;
      }
      const e = toAppError(err);
      setLoadError(e);
      if (e.code === Codes.unavailable) {
        void checkDaemon();
      }
    }
  }, []);

  // While the daemon is down, the list waits: the banner shows, and the
  // poll starts again when the daemon answers.
  const refresh = usePoll(load, PollInterval, !offline);
  useEvents(
    { types: [EventTypes.sandboxState, EventTypes.agentState, EventTypes.operation] },
    (ev) => {
      if (listChanges(ev)) {
        refresh();
      }
    },
    refresh,
  );

  const setBusyFor = (id: string, label: string | null) => {
    setBusy((b) => {
      const next = { ...b };
      if (label) {
        next[id] = label;
      } else {
        delete next[id];
      }
      return next;
    });
  };

  // runOp runs an action that returns an operation, waits for its end, and
  // lists the sandboxes again. It returns the error of the action, or null.
  const runOp = async (action: BulkAction, sb: api.Sandbox, worktree: boolean): Promise<AppError | null> => {
    const op = ops[action];
    setBusyFor(sb.id, op.label);
    try {
      const started = await op.call(sb, worktree);
      refresh();
      if (started?.id) {
        await SandboxService.Wait(started.id);
      }
      return null;
    } catch (err) {
      const e = toAppError(err);
      if (e.code === Codes.unavailable) {
        void checkDaemon();
      }
      return e;
    } finally {
      setBusyFor(sb.id, null);
      refresh();
    }
  };

  // run runs an action on one or more sandboxes. An error of one sandbox
  // does not stop the action on the others.
  const run = async (action: BulkAction, targets: readonly api.Sandbox[], worktree = false) => {
    setFailure(null);
    const failed: Array<{ name: string; error: AppError }> = [];
    await eachAtOnce(targets, MaxAtOnce, async (sb) => {
      const error = await runOp(action, sb, worktree);
      if (error) {
        failed.push({ name: cleanText(sb.name, 64), error });
      }
    });
    if (failed.length > 0 && live.current) {
      setFailure(failureOf(action, targets.length, failed));
    }
  };

  const onAction = async (action: Action, sb: api.Sandbox) => {
    switch (action) {
      case "terminal":
        navigate(pathFor("/sandboxes/:id/:tab", { id: sb.id, tab: "terminal" }));
        return;
      case "stop":
      case "start":
        await run(action, [sb]);
        return;
      case "remove":
        setRemoving([sb]);
        return;
      case "folder": {
        setFailure(null);
        const r = await attempt(SandboxService.OpenFolder(sb.id));
        if (r.error) {
          setFailure({ title: "Cannot open the folder", error: r.error });
        }
        return;
      }
      case "editor": {
        if (opening.current.has(sb.id)) {
          return;
        }
        opening.current.add(sb.id);
        setFailure(null);
        setEditorNote(null);
        setBusyFor(sb.id, "Opening");
        const r = await attempt(SandboxService.OpenEditor(sb.id));
        opening.current.delete(sb.id);
        if (!live.current) {
          return;
        }
        setBusyFor(sb.id, null);
        if (r.error) {
          setFailure({ title: "Cannot open the editor", error: r.error });
        } else if (r.value?.ssh) {
          setEditorNote({ sandbox: sb.name, result: r.value });
        }
        refresh();
        return;
      }
    }
  };

  const onBulk = (action: BulkAction, targets: api.Sandbox[]) => {
    if (action === "remove") {
      setRemoving(targets);
    } else {
      void run(action, targets);
    }
  };

  const confirmRemove = (worktree: boolean) => {
    if (!removing) {
      return;
    }
    // A sandbox can start or stop while the question shows.
    const now = removing.map((sb) => rows?.find((r) => r.sandbox.id === sb.id)?.sandbox ?? sb);
    setRemoving(null);
    void run("remove", now, worktree);
  };

  const onCreated = (job: JobItem) => {
    setCreating(false);
    navigate(jobPath(job));
  };

  const onJob = async (action: JobAction, job: JobItem) => {
    if (action === "dismiss") {
      dismissJob(job.id);
      return;
    }
    setFailure(null);
    if (action === "cancel") {
      const r = await attempt(JobService.Cancel(job.id));
      if (r.error && live.current) {
        setFailure({ title: "Cannot cancel the new sandbox", error: r.error });
      }
      return;
    }
    const r = await attempt(retryJob(job.id));
    if (r.error && live.current) {
      setFailure({ title: "Cannot create the sandbox", error: r.error });
    } else if (r.value && live.current) {
      navigate(jobPath(r.value));
    }
  };

  // The shortcut and the command palette open the dialog from each screen.
  useEffect(() => onNewSandbox(() => setCreating(true)), []);

  // A job that ended can have made or removed a sandbox.
  useEffect(() => onJobEnd(() => refresh()), [refresh]);

  const jobs = useJobs();
  const jobsLoaded = useJobsLoaded();
  const making = useMemo(() => jobs.filter((j) => j.kind === "sandbox" && (j.state === "running" || j.state === "failed")), [jobs]);
  const shown = useMemo(() => applyView(rows ?? [], view), [rows, view]);
  const shownJobs = useMemo(() => making.filter((j) => jobMatches(j, view)), [making, view]);
  // An action works only on the selected sandboxes that show.
  const selected = useMemo(() => shown.map((r) => r.sandbox).filter((sb) => picked.has(sb.id)), [shown, picked]);
  const onSelect = (id: string, on: boolean, range: boolean) => {
    setPicked(toggleRange(picked, shown.map((r) => r.sandbox.id), id, on, range ? lastPick.current : null));
    lastPick.current = id;
  };
  const onSelectAll = (on: boolean) => {
    const next = new Set(picked);
    for (const r of shown) {
      if (on) {
        next.add(r.sandbox.id);
      } else {
        next.delete(r.sandbox.id);
      }
    }
    setPicked(next);
    lastPick.current = null;
  };
  const first = jobsLoaded && rows !== null && rows.length === 0 && making.length === 0;

  return (
    <Page
      title="Sandboxes"
      testId="screen-sandboxes"
      subtitle={rows ? summary(rows) : "Loading the sandboxes…"}
      actions={
        <>
          <button type="button" className="btn" onClick={() => refresh()} disabled={!daemon.connected}>
            Refresh
          </button>
          <button
            type="button"
            className="btn primary"
            onClick={() => setCreating(true)}
            disabled={!daemon.connected}
            title={keyText([modKey(), "N"])}
            aria-keyshortcuts={`${ariaMod()}+N`}
          >
            New sandbox
          </button>
        </>
      }
    >
      {loadError && daemon.connected ? <ErrorNote error={loadError} title="Cannot list the sandboxes" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      {editorNote ? (
        <div className="note info" role="status" data-testid="editor-note">
          <div>
            <p>
              <Untrusted value={editorNote.result.editor} max={64} empty="The editor" /> opens the sandbox{" "}
              <strong>
                <Untrusted value={editorNote.sandbox} max={64} />
              </strong>{" "}
              over SSH, with the host name{" "}
              <span className="mono">
                <Untrusted value={editorNote.result.alias} max={Limits.short} />
              </span>
              .
            </p>
            {(editorNote.result.notes ?? []).slice(0, MaxEditorNotes).map((n, i) => (
              <p key={i} className="hint" data-testid="editor-note-line">
                <Untrusted value={n} max={Limits.message} />
              </p>
            ))}
          </div>
          <button type="button" className="btn small" onClick={() => setEditorNote(null)} aria-label="Close the editor message">
            Close
          </button>
        </div>
      ) : null}
      {first ? (
        <Setup onCreated={onCreated} />
      ) : (
        <>
          {rows && rows.length > 0 ? (
            <ListBar rows={rows} view={view} selected={selected} busy={busy} onBulk={onBulk} onClear={() => setPicked(new Set())} offline={offline} />
          ) : null}
          <SandboxTable
            rows={shown}
            jobs={shownJobs}
            onJob={(a, j) => void onJob(a, j)}
            loaded={rows !== null}
            busy={busy}
            onAction={(a, sb) => void onAction(a, sb)}
            view={view}
            filtered={isFiltered(view) && (rows ?? []).length > 0}
            onClearFilter={() => setListView({ query: defaultView.query, state: defaultView.state })}
            selected={picked}
            onSelect={onSelect}
            onSelectAll={onSelectAll}
            ssh={ssh}
            offline={offline}
          />
        </>
      )}
      {removing ? <RemoveDialog sandboxes={removing} onConfirm={confirmRemove} onCancel={() => setRemoving(null)} /> : null}
      {creating ? <NewSandboxDialog onClose={() => setCreating(false)} onCreated={onCreated} /> : null}
    </Page>
  );
}
