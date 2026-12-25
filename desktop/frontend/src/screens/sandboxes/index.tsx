// The Sandboxes screen: the list of the sandboxes with their agent,
// workspace, backend, state, CPU and memory, and the actions: open a
// terminal, start or stop, remove, open the folder and open in an editor.
// With the preference "Open VS Code and Cursor in the sandbox", the Go side
// opens the editor over SSH and returns notes, which show in a note above
// the table.
// It lists the sandboxes every 3 seconds while it shows, and at once after
// a change of a sandbox state, or when an operation starts or ends.
//
// "New sandbox" starts a job of the app (lib/jobs.ts) and opens the page of
// the job. The table also shows the jobs that run and that failed. With no
// sandbox and no job, the screen shows a guide to the first sandbox
// (Setup.tsx).

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { jobPath } from "../../components/JobWatch.tsx";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { checkDaemon, useDaemon } from "../../lib/daemon.ts";
import { type AppError, Codes, toAppError } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { dismissJob, type JobItem, onJobEnd, retryJob, useJobs, useJobsLoaded } from "../../lib/jobs.ts";
import { usePoll } from "../../lib/poll.ts";
import { navigate, pathFor } from "../../lib/router.ts";
import { type api, type EditorResult, JobService, PrefsService, SandboxService, type SandboxRow } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import type { ScreenProps } from "../../routes.tsx";
import { NewSandboxDialog } from "./NewSandboxDialog.tsx";
import { type Action, isRunning, listChanges, PollInterval, sortRows, summary } from "./model.ts";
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

export default function SandboxesScreen(_props: ScreenProps) {
  const daemon = useDaemon();
  const [rows, setRows] = useState<SandboxRow[] | null>(null);
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<Failure | null>(null);
  const [busy, setBusy] = useState<Record<string, string>>({});
  const [removing, setRemoving] = useState<api.Sandbox | null>(null);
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
  const refresh = usePoll(load, PollInterval, !daemon.known || daemon.connected);
  useEvents(
    { types: [EventTypes.sandboxState, EventTypes.operation] },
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
  // lists the sandboxes again.
  const runOp = async (sb: api.Sandbox, label: string, title: string, call: () => PromiseLike<api.Operation | null>) => {
    setFailure(null);
    setBusyFor(sb.id, label);
    try {
      const op = await call();
      refresh();
      if (op?.id) {
        await SandboxService.Wait(op.id);
      }
    } catch (err) {
      if (live.current) {
        setFailure({ title, error: toAppError(err) });
      }
    } finally {
      setBusyFor(sb.id, null);
      refresh();
    }
  };

  const onAction = async (action: Action, sb: api.Sandbox) => {
    switch (action) {
      case "terminal":
        navigate(pathFor("/sandboxes/:id/:tab", { id: sb.id, tab: "terminal" }));
        return;
      case "stop":
        await runOp(sb, "Stopping", "Cannot stop the sandbox", () => SandboxService.Stop(sb.id));
        return;
      case "start":
        await runOp(sb, "Starting", "Cannot start the sandbox", () => SandboxService.Start(sb.id));
        return;
      case "remove":
        setRemoving(sb);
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

  const confirmRemove = () => {
    const sb = removing;
    if (!sb) {
      return;
    }
    setRemoving(null);
    void runOp(sb, "Removing", "Cannot remove the sandbox", () => SandboxService.Remove(sb.id, isRunning(sb) || sb.state === "starting"));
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

  // A job that ended can have made or removed a sandbox.
  useEffect(() => onJobEnd(() => refresh()), [refresh]);

  const jobs = useJobs();
  const jobsLoaded = useJobsLoaded();
  const making = useMemo(() => jobs.filter((j) => j.kind === "sandbox" && (j.state === "running" || j.state === "failed")), [jobs]);
  const sorted = useMemo(() => rows ?? [], [rows]);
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
          <button type="button" className="btn primary" onClick={() => setCreating(true)} disabled={!daemon.connected}>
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
        <SandboxTable
          rows={sorted}
          jobs={making}
          onJob={(a, j) => void onJob(a, j)}
          loaded={rows !== null}
          busy={busy}
          onAction={(a, sb) => void onAction(a, sb)}
          ssh={ssh}
        />
      )}
      {removing ? (
        <ConfirmDialog
          title="Remove the sandbox?"
          confirmLabel="Remove"
          danger
          onConfirm={confirmRemove}
          onCancel={() => setRemoving(null)}
        >
          <p>
            Sandpit removes the sandbox <strong><Untrusted value={removing.name} max={64} /></strong> and its disk.
            {isRunning(removing) ? " The sandbox runs now. Sandpit stops it first." : ""}
          </p>
          {removing.mode === "review" ? (
            <p className="muted">The changes that you did not apply go away with the sandbox.</p>
          ) : null}
          {removing.mode === "direct" ? (
            <p className="muted">The files in the workspace folder on the host stay.</p>
          ) : null}
        </ConfirmDialog>
      ) : null}
      {creating ? <NewSandboxDialog onClose={() => setCreating(false)} onCreated={onCreated} /> : null}
    </Page>
  );
}
