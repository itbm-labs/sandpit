// The Sandbox detail screen: the header with the name and the state of one
// sandbox, and the tabs Terminal, Overview, Display, Network, Changes,
// Checkpoints, Logs and Settings.
// The Display tab shows only for a sandbox with a display. The Changes tab
// shows only for a sandbox in review mode. The screen loads the
// sandbox every 5 seconds while it shows, and at once after an event about
// the sandbox.
//
// While a job of the app makes the sandbox, the screen shows the progress of
// the job in place of the tabs. The terminal opens when the sandbox runs.
//
// The route gives the sandbox ID or its name. The links of the tabs always
// use the ID that the daemon gives back.

import { useCallback, useEffect, useRef, useState } from "react";
import { AgentBadge, agentText } from "../../components/AgentBadge.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { StateBadge } from "../../components/StateBadge.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { checkDaemon, useDaemon } from "../../lib/daemon.ts";
import { type AppError, Codes, toAppError } from "../../lib/errors.ts";
import { EventTypes, useEvents } from "../../lib/events.ts";
import { sandboxJob, useJobs } from "../../lib/jobs.ts";
import { usePoll } from "../../lib/poll.ts";
import { href, navigate, pathFor } from "../../lib/router.ts";
import { type api, SandboxService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import type { SandboxTab, ScreenProps } from "../../routes.tsx";
import { JobPanel } from "../job/JobPanel.tsx";
import { RemoveDialog, removeSandbox } from "../sandboxes/RemoveDialog.tsx";
import { CheckpointsTab } from "./CheckpointsTab.tsx";
import { DiffTab } from "./DiffTab.tsx";
import { DisplayTab } from "./DisplayTab.tsx";
import { canStart, hasDisplay, isOfSandbox, isReview, isRunning, isTab, PollInterval, tabLabels, visibleTabs } from "./model.ts";
import { LogsTab } from "./LogsTab.tsx";
import { NetworkTab } from "./NetworkTab.tsx";
import { OverviewTab } from "./OverviewTab.tsx";
import { PullRequestDialog } from "./PullRequestDialog.tsx";
import { SettingsTab } from "./SettingsTab.tsx";
import { TerminalTab } from "./TerminalTab.tsx";
import "./sandbox.css";

/** sandboxCrumbs is the way back from a sandbox to the list. */
/** taskLabel is the label of the sandbox of an attempt (internal/tasks). */
const taskLabel = "io.sandpit.task";

const sandboxCrumbs = [{ label: "Sandboxes", path: "/sandboxes" }] as const;

interface Failure {
  title: string;
  error: AppError;
}

const modeNames: Record<string, string> = {
  direct: "direct workspace",
  mountless: "no workspace",
  clone: "clone",
  review: "review mode",
};

function Subtitle({ sandbox: sb, busy }: { sandbox: api.Sandbox; busy: string }) {
  const mode = typeof sb.mode === "string" && Object.hasOwn(modeNames, sb.mode) ? modeNames[sb.mode] : "";
  return (
    <span className="sandbox-sub" data-testid="sandbox-subtitle">
      <StateBadge state={sb.state} detail={sb.error} /> <AgentBadge sandbox={sb} since />
      {agentText(sb) ? " · " : " "}
      <Untrusted value={sb.agent} max={64} />
      {mode ? ` · ${mode}` : ""} · <Untrusted value={sb.backend} max={64} />
      {busy ? <span className="muted"> · {busy}…</span> : null}
    </span>
  );
}

function SandboxDetail({ params }: ScreenProps) {
  const key = params.id ?? "";
  const tabParam = params.tab;
  const daemon = useDaemon();
  const [sb, setSb] = useState<api.Sandbox | null>(null);
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [gone, setGone] = useState(false);
  const [busy, setBusy] = useState("");
  const [failure, setFailure] = useState<Failure | null>(null);
  const [removing, setRemoving] = useState(false);
  const [pulling, setPulling] = useState(false);
  const [diffSupported, setDiffSupported] = useState(true);
  const [terminalSeen, setTerminalSeen] = useState(false);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(
    async (signal?: AbortSignal) => {
      if (key === "") {
        setGone(true);
        return;
      }
      try {
        const p = SandboxService.Get(key);
        const got = await (signal ? p.cancelOn(signal) : p);
        if (signal?.aborted) {
          return;
        }
        if (!got) {
          setGone(true);
          setSb(null);
          return;
        }
        setSb(got);
        setGone(false);
        setLoadError(null);
      } catch (err) {
        if (signal?.aborted) {
          return;
        }
        const e = toAppError(err);
        if (e.code === Codes.notFound) {
          setGone(true);
          setSb(null);
          return;
        }
        setLoadError(e);
        if (e.code === Codes.unavailable) {
          void checkDaemon();
        }
      }
    },
    [key],
  );

  const refresh = usePoll(load, PollInterval, !gone && (!daemon.known || daemon.connected));
  useEvents(
    { types: [EventTypes.sandboxState, EventTypes.agentState, EventTypes.operation, EventTypes.review] },
    (ev) => {
      const target = typeof ev.data.target === "string" ? ev.data.target : "";
      const mine = sb ? isOfSandbox(ev, sb) || target === sb.id || target === sb.name : ev.sandbox === key || target === key;
      if (mine) {
        refresh();
      }
    },
    refresh,
  );

  const tab: SandboxTab | null = tabParam === undefined ? "terminal" : isTab(tabParam) ? tabParam : null;
  useEffect(() => {
    if (tab === "terminal") {
      setTerminalSeen(true);
    }
  }, [tab]);

  // runOp runs an action that returns an operation and waits for its end.
  // It returns true when the operation succeeded.
  const runOp = async (label: string, title: string, call: () => PromiseLike<api.Operation | null>): Promise<boolean> => {
    setFailure(null);
    setBusy(label);
    try {
      const op = await call();
      refresh();
      if (op?.id) {
        await SandboxService.Wait(op.id);
      }
      return true;
    } catch (err) {
      if (live.current) {
        setFailure({ title, error: toAppError(err) });
      }
      return false;
    } finally {
      if (live.current) {
        setBusy("");
        refresh();
      }
    }
  };

  const start = () => {
    if (sb) {
      void runOp("Starting", "Cannot start the sandbox", () => SandboxService.Start(sb.id));
    }
  };
  const startToContinue = async () =>
    sb ? runOp("Starting", "Cannot start the sandbox", () => SandboxService.StartToContinue(sb.id)) : false;
  const stop = () => {
    if (sb) {
      void runOp("Stopping", "Cannot stop the sandbox", () => SandboxService.Stop(sb.id));
    }
  };
  const confirmRemove = async (worktree: boolean) => {
    const target = sb;
    setRemoving(false);
    if (!target) {
      return;
    }
    const ok = await runOp("Removing", "Cannot remove the sandbox", () => removeSandbox(target, worktree));
    if (ok && live.current) {
      navigate("/sandboxes");
    }
  };

  // Until the first answer of the daemon, the screen takes it as up.
  const connected = !daemon.known || daemon.connected;
  const actionBusy = busy !== "" || !connected;
  const title = sb ? cleanText(sb.name, 64) || "Sandbox" : "Sandbox";
  const tabs = visibleTabs(sb, diffSupported);
  // An old daemon gives only the number of all changes, with the folders.
  const changes = sb?.review?.files ?? sb?.review?.pending ?? 0;
  const job = sandboxJob(useJobs(), sb?.id ?? "");
  // The end of the job comes before the next load of the sandbox.
  const making = job !== null;
  useEffect(() => {
    if (!making) {
      refresh();
    }
  }, [making, refresh]);

  return (
    <Page
      title={title}
      testId="screen-sandbox"
      crumbs={sandboxCrumbs}
      fill={!job && (tab === "terminal" || (tab === "diff" && isReview(sb)))}
      subtitle={sb ? <Subtitle sandbox={sb} busy={busy} /> : gone ? "" : "Loading the sandbox…"}
      actions={
        <>
          {sb && !job && String(sb.mode) !== "mountless" ? (
            <button type="button" className="btn" onClick={() => setPulling(true)} disabled={actionBusy} data-testid="header-pull-request">
              Pull request…
            </button>
          ) : null}
          {sb && isRunning(sb) ? (
            <button type="button" className="btn" onClick={stop} disabled={actionBusy} data-testid="header-stop">
              Stop
            </button>
          ) : null}
          {sb && canStart(sb) ? (
            <button type="button" className="btn primary" onClick={start} disabled={actionBusy} data-testid="header-start">
              Start
            </button>
          ) : null}
        </>
      }
    >
      {gone ? (
        <div className="note info" role="status" data-testid="sandbox-gone">
          <div>
            <p>The sandbox is not there any more.</p>
            <p className="hint">
              It was removed, or the name or the ID is not known. Go back to <a href={href("/sandboxes")}>Sandboxes</a>.
            </p>
          </div>
        </div>
      ) : null}
      {loadError && connected ? <ErrorNote error={loadError} title="Cannot load the sandbox" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      {sb && !job && sb.state === ("error" as api.SandboxState) ? (
        <div className="note error" role="alert" data-testid="sandbox-failed">
          <div>
            <p>
              <strong>The sandbox does not work: </strong>
              <Untrusted value={sb.error} max={Limits.message} empty="the daemon gave no reason." multiline />
            </p>
            <p className="hint">
              Start the sandbox again. If the error comes back, look at the{" "}
              <a href={href(pathFor("/sandboxes/:id/:tab", { id: sb.id, tab: "logs" }))}>logs of the sandbox</a> and at the <a href={href("/settings/log")}>daemon log</a>, or run the{" "}
              <a href={href("/settings/doctor")}>doctor</a>.
            </p>
          </div>
        </div>
      ) : null}
      {sb && job ? <JobPanel job={job} onRetry={() => undefined} /> : null}
      {sb && !job ? (
        <>
          <nav className="tabs" aria-label="Sandbox views" data-testid="sandbox-tabs">
            {tabs.map((t) => (
              <a
                key={t}
                className="tab"
                href={href(pathFor("/sandboxes/:id/:tab", { id: sb.id, tab: t }))}
                aria-current={t === tab ? "page" : undefined}
                data-testid={`tab-${t}`}
              >
                {tabLabels[t]}
                {t === "diff" && changes > 0 ? <span className="count-badge">{changes}</span> : null}
              </a>
            ))}
          </nav>
          {tab === null ? (
            <div className="note info" data-testid="unknown-tab">
              <p>
                This view is not known. Open the <a href={href(pathFor("/sandboxes/:id/:tab", { id: sb.id, tab: "terminal" }))}>Terminal</a>.
              </p>
            </div>
          ) : null}
          {terminalSeen ? (
            <div hidden={tab !== "terminal"} className="tab-panel">
              <TerminalTab key={sb.id} sandbox={sb} busy={actionBusy} onStart={start} onStartToContinue={startToContinue} />
            </div>
          ) : null}
          {tab === "overview" ? <OverviewTab key={sb.id} sandbox={sb} /> : null}
          {tab === "display" && hasDisplay(sb) ? <DisplayTab key={sb.id} sandbox={sb} busy={actionBusy} onStart={start} /> : null}
          {tab === "display" && !hasDisplay(sb) ? (
            <div className="note info" data-testid="display-none">
              <p>This sandbox has no display. The display is fixed when you make a sandbox. Make a new sandbox with a display to see the screen of graphical programs.</p>
            </div>
          ) : null}
          {tab === "network" ? <NetworkTab key={sb.id} sandbox={sb} /> : null}
          {tab === "diff" && isReview(sb) && diffSupported ? <DiffTab key={sb.id} sandbox={sb} onUnsupported={() => setDiffSupported(false)} /> : null}
          {tab === "diff" && !isReview(sb) ? (
            <div className="note info" data-testid="diff-not-review">
              <p>
                The Changes view is only for a sandbox in review mode.{" "}
                {sb.clone ? (
                  <>
                    This sandbox works in a clone. To see its changes, run{" "}
                    <code>
                      sandpit diff <Untrusted value={sb.name} max={64} />
                    </code>{" "}
                    in a terminal.
                  </>
                ) : (
                  "This sandbox writes to the workspace directly."
                )}
              </p>
            </div>
          ) : null}
          {tab === "diff" && isReview(sb) && !diffSupported ? (
            <div className="note info" data-testid="diff-unsupported">
              <p>This version of the daemon cannot show the changes.</p>
            </div>
          ) : null}
          {tab === "checkpoints" ? <CheckpointsTab key={sb.id} sandbox={sb} busy={actionBusy} /> : null}
          {tab === "logs" ? <LogsTab key={sb.id} sandbox={sb} /> : null}
          {tab === "settings" ? (
            <SettingsTab key={sb.id} sandbox={sb} busy={actionBusy ? busy || "Waiting" : ""} onStart={start} onStop={stop} onRemove={() => setRemoving(true)} />
          ) : null}
        </>
      ) : null}
      {pulling && sb ? <PullRequestDialog sandbox={sb} saved={Object.hasOwn(sb.labels ?? {}, taskLabel)} onClose={() => setPulling(false)} /> : null}
      {removing && sb ? (
        <RemoveDialog sandboxes={[sb]} onConfirm={(worktree) => void confirmRemove(worktree)} onCancel={() => setRemoving(false)} />
      ) : null}
    </Page>
  );
}

export default function SandboxScreen(props: ScreenProps) {
  // A new sandbox in the route starts with a new state.
  return <SandboxDetail key={props.params.id ?? ""} {...props} />;
}
