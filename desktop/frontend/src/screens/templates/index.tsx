// The Templates screen: the pulled templates, the saved templates, the
// pulls and saves that run, and the template builds with their output.
//
//   - Pull and Save start an operation on the daemon. The screen shows its
//     progress from the operation events and waits for its end with
//     SandboxService.Wait. A save can be cancelled.
//   - Build runs "sandpit template build" on the host. The output comes as
//     "sandpit:build" events, and BuildLog gives the output so far. The
//     line indexes of both join them with no line twice.
//
// Template data and build output come from registries, from the daemon and
// from builder sandboxes: the screen shows them only as text.

import { Events } from "@wailsio/runtime";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Page } from "../../components/Page.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { checkDaemon, useDaemon } from "../../lib/daemon.ts";
import { type AppError, Codes, isCode, toAppError } from "../../lib/errors.ts";
import { EventNames, EventTypes, useEvents } from "../../lib/events.ts";
import { formatAge, formatBytes, formatTime, plural } from "../../lib/format.ts";
import { type api, type BuildInfo, type BuildRequest, SandboxService, TemplateService } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";
import type { ScreenProps } from "../../routes.tsx";
import { BuildDialog } from "./BuildDialog.tsx";
import {
  baseOf,
  type BuildEventData,
  buildState,
  BuildStateText,
  buildTitle,
  joinLines,
  logFrom,
  type LogView,
  MaxBuildLines,
  type OpView,
  parseBuildEvent,
  progressOf,
  saveWarnings,
  shortDigest,
  splitTemplates,
} from "./model.ts";
import { PullDialog } from "./PullDialog.tsx";
import { SaveDialog } from "./SaveDialog.tsx";
import "./templates.css";

/** Dialog is the dialog that shows. */
type Dialog = { kind: "pull" } | { kind: "build" } | { kind: "save"; sandboxes: api.Sandbox[] } | { kind: "remove"; template: api.Template };

/** maxBuildLine is the longest output line that the screen shows. */
const maxBuildLine = 4096;

const stateBadge: Record<string, string> = {
  running: "info",
  succeeded: "ok",
  failed: "bad",
  cancelled: "warn",
};

/** LogTarget is the build whose output shows, and the events that came while its log loads. */
interface LogTarget {
  id: string;
  loading: boolean;
  buffer: BuildEventData[];
}

export default function TemplatesScreen(_props: ScreenProps) {
  const daemon = useDaemon();
  // offline tells that the daemon does not answer. Until the first answer,
  // the screen assumes that it answers.
  const offline = daemon.known && !daemon.connected;
  const [templates, setTemplates] = useState<api.Template[] | null>(null);
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const [note, setNote] = useState("");
  const [warnings, setWarnings] = useState<string[]>([]);
  const [dialog, setDialog] = useState<Dialog | null>(null);
  const [ops, setOps] = useState<OpView[]>([]);
  const [builds, setBuilds] = useState<BuildInfo[]>([]);
  const [log, setLog] = useState<LogView | null>(null);
  const [logError, setLogError] = useState<AppError | null>(null);
  const [selected, setSelected] = useState("");
  const target = useRef<LogTarget | null>(null);
  const opsRef = useRef<OpView[]>([]);
  const buildsRef = useRef<BuildInfo[]>([]);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  useEffect(() => {
    opsRef.current = ops;
  }, [ops]);
  useEffect(() => {
    buildsRef.current = builds;
  }, [builds]);

  const load = useCallback(async () => {
    const r = await attempt(TemplateService.List());
    if (!live.current) {
      return;
    }
    if (r.error) {
      setLoadError(r.error);
      if (r.error.code === Codes.unavailable) {
        void checkDaemon();
      }
      return;
    }
    setTemplates(r.value ?? []);
    setLoadError(null);
  }, []);

  const loadBuilds = useCallback(async () => {
    const r = await attempt(TemplateService.Builds());
    if (live.current && r.value) {
      const fresh = r.value;
      // An answer can come after the event of the end of a build: a build
      // that ended stays ended.
      setBuilds((list) =>
        fresh.map((b) => {
          const old = list.find((x) => x.id === b.id);
          return old?.done && !b.done ? { ...b, done: true, exit_code: old.exit_code, error: old.error, cancelled: old.cancelled } : b;
        }),
      );
    }
  }, []);

  useEffect(() => {
    if (!offline) {
      void load();
    }
  }, [load, offline]);

  useEffect(() => {
    void loadBuilds();
  }, [loadBuilds]);

  // The progress of a pull or a save comes in operation events.
  useEvents(
    { types: [EventTypes.operation] },
    (ev) => {
      const id = typeof ev.data.id === "string" ? ev.data.id : "";
      const progress = progressOf(ev.data);
      if (id && progress && opsRef.current.some((o) => o.id === id)) {
        setOps((list) => list.map((o) => (o.id === id ? { ...o, progress } : o)));
      }
    },
    () => void load(),
  );

  // The output of the builds comes in "sandpit:build" events.
  useEffect(() => {
    const off = Events.On(EventNames.build, (ev: { data: unknown }) => {
      const be = parseBuildEvent(ev.data);
      if (!be) {
        return;
      }
      if (be.done) {
        setBuilds((list) => list.map((b) => (b.id === be.id ? { ...b, done: true, exit_code: be.exitCode, error: be.error } : b)));
      }
      // Builds tells whether the build was cancelled, and knows the builds
      // that another window started.
      if (be.done || !buildsRef.current.some((b) => b.id === be.id)) {
        void loadBuilds();
      }
      const t = target.current;
      if (t && t.id === be.id) {
        if (t.loading) {
          t.buffer.push(be);
        } else {
          setLog((prev) => (prev && prev.id === be.id ? joinLines(prev, be) : prev));
        }
      }
      if (be.done && be.exitCode === 0 && !be.error) {
        void load();
      }
    });
    return () => {
      off();
    };
  }, [load, loadBuilds]);

  const showLog = useCallback(async (id: string) => {
    const t: LogTarget = { id, loading: true, buffer: [] };
    target.current = t;
    setSelected(id);
    setLog(null);
    setLogError(null);
    const r = await attempt(TemplateService.BuildLog(id));
    if (!live.current || target.current !== t) {
      return;
    }
    t.loading = false;
    if (r.error || !r.value) {
      setLogError(r.error ?? { code: "not_found", message: "The app has no output of this build.", hint: "" });
      return;
    }
    const info = r.value.info;
    setBuilds((list) => list.map((b) => (b.id === id ? { ...b, ...info, cancelled: b.cancelled || info.cancelled } : b)));
    let v = logFrom(id, r.value.lines, r.value.dropped);
    for (const ev of t.buffer) {
      v = joinLines(v, ev);
    }
    t.buffer = [];
    setLog(v);
  }, []);

  const hideLog = () => {
    target.current = null;
    setSelected("");
    setLog(null);
    setLogError(null);
  };

  // track waits for the end of a pull or a save.
  const track = async (view: OpView) => {
    setOps((list) => [...list.filter((o) => o.id !== view.id), view]);
    try {
      const done = await SandboxService.Wait(view.id);
      if (!live.current) {
        return;
      }
      setNote(view.kind === "pull" ? `Pulled ${view.ref}.` : `Saved the sandbox ${view.sandbox} as ${view.ref}.`);
      // A save tells in the warnings of its sandbox what the template
      // does not have, or that the sandbox did not start again.
      setWarnings(view.kind === "save" ? saveWarnings(done?.sandbox, view.known) : []);
    } catch (err) {
      if (!live.current) {
        return;
      }
      const e = toAppError(err);
      const cancelled = opsRef.current.find((o) => o.id === view.id)?.cancelling && isCode(e, Codes.conflict);
      if (cancelled) {
        setNote(`Cancelled the save of ${view.ref}.`);
      } else {
        setFailure({ title: view.kind === "pull" ? `Cannot pull ${cleanText(view.ref, 200)}` : `Cannot save ${cleanText(view.sandbox, 128)}`, error: e });
      }
    }
    setOps((list) => list.filter((o) => o.id !== view.id));
    void load();
  };

  const cancelSave = async (op: OpView) => {
    setOps((list) => list.map((o) => (o.id === op.id ? { ...o, cancelling: true } : o)));
    const r = await attempt(TemplateService.CancelSave(op.id));
    if (r.error && live.current) {
      setOps((list) => list.map((o) => (o.id === op.id ? { ...o, cancelling: false } : o)));
      setFailure({ title: "Cannot cancel the save", error: r.error });
    }
  };

  const cancelBuild = async (b: BuildInfo) => {
    setBuilds((list) => list.map((x) => (x.id === b.id ? { ...x, cancelled: true } : x)));
    const r = await attempt(TemplateService.CancelBuild(b.id));
    if (r.error && live.current) {
      setFailure({ title: "Cannot cancel the build", error: r.error });
      void loadBuilds();
    }
  };

  const openSave = async () => {
    setFailure(null);
    const r = await attempt(SandboxService.List());
    if (!live.current) {
      return;
    }
    if (r.error) {
      setFailure({ title: "Cannot list the sandboxes", error: r.error });
      return;
    }
    const list = (r.value ?? []).map((row) => row.sandbox).sort((a, b) => a.name.localeCompare(b.name, "en"));
    setDialog({ kind: "save", sandboxes: list });
  };

  const remove = async (t: api.Template) => {
    setDialog(null);
    setFailure(null);
    const r = await attempt(TemplateService.Remove(t.id));
    if (r.error) {
      setFailure({ title: "Cannot remove the template", error: r.error });
    } else {
      setNote(`Removed the template ${t.ref}.`);
    }
    void load();
  };

  const { pulled, saved } = useMemo(() => splitTemplates(templates ?? []), [templates]);
  const buildRows = useMemo(() => [...builds].sort((a, b) => b.started_at.localeCompare(a.started_at)), [builds]);
  const selectedBuild = builds.find((b) => b.id === selected) ?? null;

  const subtitle = templates
    ? `${plural(pulled.length, "template", "templates")}, ${plural(saved.length, "saved template", "saved templates")}`
    : "Loading the templates…";

  return (
    <Page
      title="Templates"
      testId="screen-templates"
      subtitle={subtitle}
      actions={
        <>
          <button type="button" className="btn" onClick={() => void load()} disabled={offline}>
            Refresh
          </button>
          <button type="button" className="btn" onClick={() => void openSave()} disabled={offline}>
            Save a sandbox
          </button>
          <button type="button" className="btn" onClick={() => setDialog({ kind: "build" })}>
            Build a template
          </button>
          <button type="button" className="btn primary" onClick={() => setDialog({ kind: "pull" })} disabled={offline}>
            Pull a template
          </button>
        </>
      }
    >
      {loadError && !offline ? <ErrorNote error={loadError} title="Cannot list the templates" /> : null}
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}
      {note ? (
        <div className="note info" role="status" data-testid="templates-note">
          <p>
            <Untrusted value={note} max={Limits.message} />
          </p>
          <button type="button" className="btn small" onClick={() => setNote("")} aria-label="Close the message">
            Close
          </button>
        </div>
      ) : null}
      {warnings.length > 0 ? (
        <div className="note warn tpl-warnings" role="status" data-testid="templates-warnings">
          <ul>
            {warnings.map((w, i) => (
              <li key={i}>
                <Untrusted value={w} max={Limits.message} />
              </li>
            ))}
          </ul>
          <button type="button" className="btn small" onClick={() => setWarnings([])} aria-label="Close the warnings">
            Close
          </button>
        </div>
      ) : null}

      {ops.length > 0 ? (
        <section className="tpl-section" aria-labelledby="tpl-ops-title">
          <h2 id="tpl-ops-title">Running</h2>
          <ul className="tpl-ops" data-testid="tpl-ops">
            {ops.map((op) => (
              <li key={op.id} className="tpl-op" data-testid="tpl-op" data-kind={op.kind}>
                <span className="badge info">{op.kind === "pull" ? "Pull" : "Save"}</span>
                <span className="tpl-op-text">
                  {op.kind === "pull" ? "Pulling " : "Saving the sandbox "}
                  {op.kind === "save" ? (
                    <>
                      <Untrusted value={op.sandbox} max={128} /> as{" "}
                    </>
                  ) : null}
                  <span className="mono">
                    <Untrusted value={op.ref} max={Limits.path} />
                  </span>
                </span>
                <span className="muted tpl-op-progress" data-testid="tpl-op-progress">
                  <Untrusted value={op.progress} max={Limits.message} empty="Waiting…" />
                </span>
                {op.kind === "save" ? (
                  <button
                    type="button"
                    className="btn small"
                    onClick={() => void cancelSave(op)}
                    disabled={op.cancelling}
                    aria-label={`Cancel the save of ${cleanText(op.ref, 200)}`}
                  >
                    {op.cancelling ? "Cancelling…" : "Cancel"}
                  </button>
                ) : null}
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      <section className="tpl-section" aria-labelledby="tpl-pulled-title">
        <h2 id="tpl-pulled-title">Templates</h2>
        <div className="table-wrap">
          <table className="table" data-testid="templates-table">
            <thead>
              <tr>
                <th scope="col">Template</th>
                <th scope="col">Agent</th>
                <th scope="col">Digest</th>
                <th scope="col" className="num">
                  Size
                </th>
                <th scope="col">Pulled</th>
                <th scope="col">Use</th>
                <th scope="col" className="num">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {pulled.map((t) => (
                <TemplateRow key={t.id} t={t} offline={offline} onRemove={() => setDialog({ kind: "remove", template: t })} />
              ))}
              {pulled.length === 0 ? (
                <tr>
                  <td colSpan={7} className="empty" data-testid="templates-empty">
                    {templates ? "There are no templates. Pull a template, or build one." : "Loading…"}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      </section>

      <section className="tpl-section" aria-labelledby="tpl-saved-title">
        <h2 id="tpl-saved-title">Saved templates</h2>
        <p className="muted">A saved template is a sandbox that you saved. Its base is the template of that sandbox.</p>
        <div className="table-wrap">
          <table className="table" data-testid="saved-table">
            <thead>
              <tr>
                <th scope="col">Template</th>
                <th scope="col">Base</th>
                <th scope="col" className="num">
                  Size
                </th>
                <th scope="col">Saved</th>
                <th scope="col">Use</th>
                <th scope="col" className="num">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {saved.map((t) => (
                <tr key={t.id} data-testid="saved-row" data-ref={cleanText(t.ref, Limits.path)}>
                  <td>
                    <span className="cell-clip mono">
                      <Untrusted value={t.ref} max={Limits.path} />
                    </span>
                  </td>
                  <td>
                    <span className="cell-clip mono" data-testid="saved-base">
                      <Untrusted value={baseOf(t)} max={Limits.path} />
                    </span>
                  </td>
                  <td className="num nowrap">{formatBytes(t.size_bytes)}</td>
                  <td className="nowrap" title={formatTime(t.pulled_at)}>
                    {formatAge(t.pulled_at) || <span className="muted">-</span>}
                  </td>
                  <td>{t.in_use ? <span className="badge ok">In use</span> : <span className="muted">Not used</span>}</td>
                  <td>
                    <div className="actions">
                      <RemoveButton t={t} offline={offline} onRemove={() => setDialog({ kind: "remove", template: t })} />
                    </div>
                  </td>
                </tr>
              ))}
              {saved.length === 0 ? (
                <tr>
                  <td colSpan={6} className="empty" data-testid="saved-empty">
                    {templates ? "There are no saved templates. Select “Save a sandbox” to make one." : "Loading…"}
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
      </section>

      <section className="tpl-section" aria-labelledby="tpl-builds-title">
        <h2 id="tpl-builds-title">Builds</h2>
        <p className="muted">A build runs “sandpit template build” on this computer. The app keeps the output of the last builds.</p>
        <div className="table-wrap">
          <table className="table" data-testid="builds-table">
            <thead>
              <tr>
                <th scope="col">Build</th>
                <th scope="col">Started</th>
                <th scope="col">State</th>
                <th scope="col" className="num">
                  <span className="muted">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {buildRows.map((b) => {
                const st = buildState(b);
                const name = cleanText(buildTitle(b.request), Limits.path);
                return (
                  <tr key={b.id} data-testid="build-row" data-id={cleanText(b.id, 64)} data-state={st} className={b.id === selected ? "tpl-selected" : undefined}>
                    <td>
                      <span className="cell-clip mono">{name}</span>
                    </td>
                    <td className="nowrap" title={formatTime(b.started_at)}>
                      {formatAge(b.started_at) || <span className="muted">-</span>}
                    </td>
                    <td>
                      <span className={`badge ${stateBadge[st]}`}>{BuildStateText[st]}</span>
                      {b.done && st === "failed" ? (
                        <span className="muted tpl-build-error">
                          {" "}
                          <Untrusted value={b.error || `exit code ${b.exit_code}`} max={300} />
                        </span>
                      ) : null}
                    </td>
                    <td>
                      <div className="actions">
                        <button type="button" className="btn small" onClick={() => void showLog(b.id)} aria-label={`Show the output of ${name}`}>
                          Output
                        </button>
                        {!b.done ? (
                          <button
                            type="button"
                            className="btn small danger"
                            onClick={() => void cancelBuild(b)}
                            disabled={b.cancelled}
                            aria-label={`Cancel the build of ${name}`}
                          >
                            {b.cancelled ? "Cancelling…" : "Cancel"}
                          </button>
                        ) : null}
                      </div>
                    </td>
                  </tr>
                );
              })}
              {buildRows.length === 0 ? (
                <tr>
                  <td colSpan={4} className="empty" data-testid="builds-empty">
                    There are no builds.
                  </td>
                </tr>
              ) : null}
            </tbody>
          </table>
        </div>
        {selected ? (
          <BuildOutput
            title={cleanText(buildTitle(selectedBuild?.request), Limits.path) || selected}
            info={selectedBuild}
            log={log}
            error={logError}
            onClose={hideLog}
          />
        ) : null}
      </section>

      {dialog?.kind === "pull" ? (
        <PullDialog
          onClose={() => setDialog(null)}
          onStarted={(op, ref) => {
            setDialog(null);
            void track({ id: op.id, kind: "pull", ref, sandbox: "", progress: op.progress ?? "", cancelling: false, known: [] });
          }}
        />
      ) : null}
      {dialog?.kind === "build" ? (
        <BuildDialog
          onClose={() => setDialog(null)}
          onStarted={(id: string, req: BuildRequest) => {
            setDialog(null);
            setBuilds((list) =>
              list.some((b) => b.id === id)
                ? list
                : [...list, { id, request: req, started_at: new Date().toISOString(), done: false, exit_code: 0, cancelled: false }],
            );
            void showLog(id);
          }}
        />
      ) : null}
      {dialog?.kind === "save" ? (
        <SaveDialog
          sandboxes={dialog.sandboxes}
          onClose={() => setDialog(null)}
          onStarted={(op, ref, sb) => {
            setDialog(null);
            void track({
              id: op.id,
              kind: "save",
              ref,
              sandbox: sb.name,
              progress: op.progress ?? "",
              cancelling: false,
              known: (sb.warnings ?? []).filter((w) => typeof w === "string"),
            });
          }}
        />
      ) : null}
      {dialog?.kind === "remove" ? (
        <ConfirmDialog
          title="Remove the template"
          confirmLabel="Remove"
          danger
          onConfirm={() => void remove(dialog.template)}
          onCancel={() => setDialog(null)}
        >
          <p>
            Remove the template{" "}
            <span className="mono">
              <Untrusted value={dialog.template.ref} max={Limits.path} />
            </span>{" "}
            from this computer? You can pull or build it again later.
          </p>
        </ConfirmDialog>
      ) : null}
    </Page>
  );
}

function RemoveButton({ t, offline, onRemove }: { t: api.Template; offline: boolean; onRemove: () => void }) {
  const ref = cleanText(t.ref, 200);
  return (
    <button
      type="button"
      className="btn small danger"
      onClick={onRemove}
      disabled={offline || t.in_use}
      title={t.in_use ? "A sandbox uses this template. Remove the sandbox first." : undefined}
      aria-label={`Remove ${ref}`}
    >
      Remove
    </button>
  );
}

function TemplateRow({ t, offline, onRemove }: { t: api.Template; offline: boolean; onRemove: () => void }) {
  return (
    <tr data-testid="template-row" data-ref={cleanText(t.ref, Limits.path)}>
      <td>
        <span className="cell-clip mono">
          <Untrusted value={t.ref} max={Limits.path} />
        </span>
      </td>
      <td>
        <Untrusted value={t.agent} max={64} empty="-" />
      </td>
      <td className="mono nowrap" title={cleanText(t.digest, 200)}>
        <Untrusted value={shortDigest(t.digest)} max={12} empty="-" />
      </td>
      <td className="num nowrap">{formatBytes(t.size_bytes)}</td>
      <td className="nowrap" title={formatTime(t.pulled_at)}>
        {formatAge(t.pulled_at) || <span className="muted">-</span>}
      </td>
      <td>{t.in_use ? <span className="badge ok">In use</span> : <span className="muted">Not used</span>}</td>
      <td>
        <div className="actions">
          <RemoveButton t={t} offline={offline} onRemove={onRemove} />
        </div>
      </td>
    </tr>
  );
}

interface BuildOutputProps {
  title: string;
  info: BuildInfo | null;
  log: LogView | null;
  error: AppError | null;
  onClose: () => void;
}

/** BuildOutput shows the output of a build as plain text, and follows new lines. */
function BuildOutput({ title, info, log, error, onClose }: BuildOutputProps) {
  const pre = useRef<HTMLPreElement>(null);
  const follow = useRef(true);
  const text = useMemo(() => (log ? log.lines.map((l) => cleanText(l, maxBuildLine)).join("\n") : ""), [log]);

  useEffect(() => {
    const el = pre.current;
    if (el && follow.current) {
      el.scrollTop = el.scrollHeight;
    }
  }, [text]);

  const onScroll = () => {
    const el = pre.current;
    if (el) {
      follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 24;
    }
  };

  const st = info ? buildState(info) : null;
  return (
    <div className="tpl-output" data-testid="build-log" aria-label={`Output of ${title}`} role="region">
      <div className="tpl-output-head">
        <h3>
          Output of <span className="mono">{title}</span>
        </h3>
        {st ? (
          <span className={`badge ${stateBadge[st]}`} data-testid="build-log-state">
            {BuildStateText[st]}
          </span>
        ) : null}
        <button type="button" className="btn small" onClick={onClose}>
          Close
        </button>
      </div>
      <ErrorNote error={error} title="Cannot show the output" />
      {log && log.first > 0 ? (
        <p className="help">
          The app keeps the last {MaxBuildLines.toLocaleString("en-GB")} lines. {plural(log.first, "earlier line is", "earlier lines are")} not
          shown.
        </p>
      ) : null}
      {log?.gap ? <p className="help">Some lines are missing.</p> : null}
      {!log && !error ? <p className="muted">Loading the output…</p> : null}
      {log ? (
        <pre className="tpl-log" ref={pre} onScroll={onScroll} data-testid="build-log-text" tabIndex={0}>
          {text || "No output yet."}
        </pre>
      ) : null}
    </div>
  );
}
