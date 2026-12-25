// The Daemon part of the Settings screen: the state of the daemon, Start,
// Stop and Restart, the per-user service that starts the daemon at login,
// and the disk use. Stop and Restart leave the sandboxes running.

import { Fragment, useCallback, useEffect, useRef, useState } from "react";
import { ConfirmDialog } from "../../components/ConfirmDialog.tsx";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { checkDaemon, startDaemon, useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { formatBytes } from "../../lib/format.ts";
import { href } from "../../lib/router.ts";
import { type api, type DaemonState, HistoryService, type ServiceStatus, SystemService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { ServiceKindText } from "./model.ts";
import { CachesDialog } from "./CachesDialog.tsx";
import { registerSection } from "./sections.ts";

/** StopWait is how long the part waits for a stopped daemon to go. */
const stopTries = 10;
const stopStep = 1000;

type Confirm = "stop" | "uninstall" | null;

function sleep(ms: number): Promise<void> {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

export function DaemonSection() {
  const daemon = useDaemon();
  const [state, setState] = useState<DaemonState | null>(null);
  const [info, setInfo] = useState<api.SystemInfo | null>(null);
  const [disk, setDisk] = useState<api.DiskUsage | null>(null);
  const [history, setHistory] = useState<number | null>(null);
  const [service, setService] = useState<ServiceStatus | null>(null);
  const [serviceError, setServiceError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const [busy, setBusy] = useState("");
  const [confirm, setConfirm] = useState<Confirm>(null);
  const [caches, setCaches] = useState(false);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    const [st, svc] = await Promise.all([attempt(SystemService.State()), attempt(SystemService.ServiceStatus())]);
    if (!live.current) {
      return;
    }
    setState(st.value ?? null);
    setService(svc.value ?? null);
    setServiceError(svc.error ?? null);
    if (st.value?.connected) {
      const [i, d, h] = await Promise.all([attempt(SystemService.Info()), attempt(SystemService.DiskUsage()), attempt(HistoryService.List())]);
      if (!live.current) {
        return;
      }
      setInfo(i.value ?? null);
      setDisk(d.value ?? null);
      // An old daemon has no history.
      setHistory(h.error ? null : (h.value ?? []).reduce((n, e) => n + e.size_bytes, 0));
    } else {
      setInfo(null);
      setDisk(null);
    }
  }, []);

  useEffect(() => {
    void load();
  }, [load, daemon.connected]);

  const run = async (what: string, title: string, fn: () => Promise<AppError | null>) => {
    setBusy(what);
    setFailure(null);
    const err = await fn();
    if (!live.current) {
      return;
    }
    if (err) {
      setFailure({ title, error: err });
    }
    await checkDaemon();
    await load();
    if (live.current) {
      setBusy("");
    }
  };

  const start = () =>
    run("start", "Cannot start the daemon", startDaemon);

  const stop = () => {
    setConfirm(null);
    return run("stop", "Cannot stop the daemon", async () => {
      const r = await attempt(SystemService.StopDaemon());
      if (r.error) {
        return r.error;
      }
      // With no CLI, the stop returns when the daemon has the request:
      // wait until it goes.
      for (let i = 0; i < stopTries && live.current; i++) {
        const st = await attempt(SystemService.State());
        if (!st.value?.connected) {
          return null;
        }
        await sleep(stopStep);
      }
      return { code: "unavailable", message: "The daemon still runs.", hint: "Look at the daemon log in Settings." };
    });
  };

  const restart = () =>
    run("restart", "Cannot restart the daemon", async () => {
      const r = await attempt(SystemService.RestartDaemon());
      if (r.error) {
        return r.error;
      }
      return r.value && !r.value.connected
        ? { code: "unavailable", message: r.value.error || "The daemon did not start again.", hint: "" }
        : null;
    });

  const install = () =>
    run("install", "Cannot install the service", async () => {
      const r = await attempt(SystemService.InstallService());
      return r.error ?? null;
    });

  const uninstall = () => {
    setConfirm(null);
    return run("uninstall", "Cannot remove the service", async () => {
      const r = await attempt(SystemService.UninstallService());
      return r.error ?? null;
    });
  };

  const connected = state?.connected ?? daemon.connected;
  const volumeTotal = (disk?.volumes ?? []).reduce((n, v) => n + (v.bytes ?? 0), 0);
  const sandboxTotal = (disk?.sandboxes ?? []).reduce((n, s) => n + (s.bytes ?? 0), 0);
  const checkpointTotal = (disk?.sandboxes ?? []).reduce((n, s) => n + (s.checkpoint_bytes ?? 0), 0);
  // The parts of the total that have no action here. A part with no files has no row.
  const diskParts: [string, number][] = [
    ["Tasks", disk?.task_bytes ?? 0],
    ["Build cache", disk?.build_cache_bytes ?? 0],
    ["Mirror", disk?.mirror_bytes ?? 0],
  ];

  return (
    <section className="settings-part" aria-labelledby="settings-daemon-title" data-testid="settings-daemon">
      <h2 id="settings-daemon-title">Daemon</h2>
      <p className="muted">The daemon runs the sandboxes. When you stop it, the sandboxes keep running.</p>
      {failure ? <ErrorNote error={failure.error} title={failure.title} onDismiss={() => setFailure(null)} /> : null}

      <dl className="settings-facts">
        <dt>State</dt>
        <dd data-testid="daemon-state" data-connected={connected ? "yes" : "no"}>
          {connected ? <span className="badge ok">Runs</span> : <span className="badge bad">Does not run</span>}
          {!connected && (state?.error || daemon.error) ? (
            <span className="muted">
              {" "}
              <Untrusted value={state?.error || daemon.error} max={Limits.message} />
            </span>
          ) : null}
        </dd>
        {connected ? (
          <>
            <dt>Version</dt>
            <dd>
              <Untrusted value={info?.version || state?.version} max={128} empty="-" />
              {info?.commit ? (
                <span className="muted">
                  {" "}
                  (<Untrusted value={info.commit} max={64} />)
                </span>
              ) : null}
            </dd>
            <dt>Process ID</dt>
            <dd>{state?.pid || info?.pid || <span className="muted">-</span>}</dd>
            <dt>Sandboxes</dt>
            <dd>{info ? `${info.sandboxes_running} of ${info.sandboxes_total} run` : "-"}</dd>
            <dt>Default backend</dt>
            <dd>
              <Untrusted value={info?.default_backend} max={64} empty="-" />
            </dd>
            <dt>Secret store</dt>
            <dd>
              <Untrusted value={info?.secret_store} max={128} empty="-" />
            </dd>
          </>
        ) : null}
        <dt>API socket</dt>
        <dd className="mono">
          <Untrusted value={state?.socket} max={Limits.path} empty="-" />
        </dd>
        {info?.paths?.daemon_log ? (
          <>
            <dt>Log file</dt>
            <dd className="mono">
              <Untrusted value={info.paths.daemon_log} max={Limits.path} />
            </dd>
          </>
        ) : null}
      </dl>

      <div className="row settings-buttons">
        {connected ? (
          <>
            <button type="button" className="btn" onClick={() => void restart()} disabled={busy !== ""}>
              {busy === "restart" ? "Restarting…" : "Restart"}
            </button>
            <button type="button" className="btn danger" onClick={() => setConfirm("stop")} disabled={busy !== ""}>
              {busy === "stop" ? "Stopping…" : "Stop"}
            </button>
          </>
        ) : (
          <button type="button" className="btn primary" onClick={() => void start()} disabled={busy !== "" || daemon.starting}>
            {busy === "start" || daemon.starting ? "Starting…" : "Start"}
          </button>
        )}
      </div>

      <h3>Start at login</h3>
      <ErrorNote error={serviceError} title="Cannot read the service" />
      {service ? (
        <div data-testid="daemon-service" data-kind={service.kind} data-installed={service.installed ? "yes" : "no"}>
          {service.kind === "process" ? (
            <div className="note info">
              <p>
                This computer has no per-user service manager. The app starts the daemon as a process, and the daemon does not start at
                login.
                {service.detail ? (
                  <>
                    {" "}
                    <Untrusted value={service.detail} max={Limits.message} />
                  </>
                ) : null}
              </p>
            </div>
          ) : (
            <>
              <dl className="settings-facts">
                <dt>Service</dt>
                <dd>
                  <Untrusted value={ServiceKindText[service.kind] ?? service.kind} max={64} />
                </dd>
                <dt>State</dt>
                <dd>
                  {service.installed ? (
                    <span className="badge ok">{service.enabled ? "Starts at login" : "Installed, not enabled"}</span>
                  ) : (
                    <span className="badge">Not installed</span>
                  )}
                </dd>
                {service.path ? (
                  <>
                    <dt>File</dt>
                    <dd className="mono">
                      <Untrusted value={service.path} max={Limits.path} />
                    </dd>
                  </>
                ) : null}
                {service.detail ? (
                  <>
                    <dt>Note</dt>
                    <dd>
                      <Untrusted value={service.detail} max={Limits.message} />
                    </dd>
                  </>
                ) : null}
              </dl>
              <div className="row settings-buttons">
                {service.installed ? (
                  <button type="button" className="btn" onClick={() => setConfirm("uninstall")} disabled={busy !== ""}>
                    {busy === "uninstall" ? "Removing…" : "Remove the service"}
                  </button>
                ) : (
                  <button type="button" className="btn primary" onClick={() => void install()} disabled={busy !== ""}>
                    {busy === "install" ? "Installing…" : "Install the service"}
                  </button>
                )}
              </div>
              <p className="help">The service starts the daemon when you log in.</p>
            </>
          )}
        </div>
      ) : null}

      {disk ? (
        <>
          <h3>Disk use</h3>
          <dl className="settings-facts" data-testid="daemon-disk">
            <dt>Templates</dt>
            <dd>{formatBytes(disk.templates_bytes)}</dd>
            <dt>Sandboxes</dt>
            <dd>{formatBytes(sandboxTotal)}</dd>
            {checkpointTotal > 0 ? (
              <>
                <dt>Checkpoints</dt>
                <dd>{formatBytes(checkpointTotal)}</dd>
              </>
            ) : null}
            {disk.package_cache_bytes ? (
              <>
                <dt>Package caches</dt>
                <dd data-testid="disk-caches">
                  {formatBytes(disk.package_cache_bytes)}{" "}
                  <button type="button" className="link-btn" onClick={() => setCaches(true)}>
                    Clean up…
                  </button>
                </dd>
              </>
            ) : null}
            {volumeTotal > 0 ? (
              <>
                <dt>Kit volumes</dt>
                <dd>
                  {formatBytes(volumeTotal)} <a href={href("/kits")}>Show</a>
                </dd>
              </>
            ) : null}
            {diskParts.map(([label, bytes]) =>
              bytes > 0 ? (
                <Fragment key={label}>
                  <dt>{label}</dt>
                  <dd>{formatBytes(bytes)}</dd>
                </Fragment>
              ) : null,
            )}
            <dt>Total</dt>
            <dd>{formatBytes(disk.total_bytes)}</dd>
            {history !== null ? (
              <>
                <dt>History</dt>
                <dd>
                  {formatBytes(history)} <span className="muted">(not in the total)</span> <a href={href("/history")}>Show</a>
                </dd>
              </>
            ) : null}
          </dl>
        </>
      ) : null}

      {caches ? (
        <CachesDialog
          onClose={() => {
            setCaches(false);
            void load();
          }}
        />
      ) : null}
      {confirm === "stop" ? (
        <ConfirmDialog title="Stop the daemon" confirmLabel="Stop" danger onConfirm={() => void stop()} onCancel={() => setConfirm(null)}>
          <p>Stop the daemon? The sandboxes keep running, but the app cannot control them until the daemon runs again.</p>
        </ConfirmDialog>
      ) : null}
      {confirm === "uninstall" ? (
        <ConfirmDialog title="Remove the service" confirmLabel="Remove" danger onConfirm={() => void uninstall()} onCancel={() => setConfirm(null)}>
          <p>Remove the service? The daemon then does not start at login. On some computers, this also stops the daemon.</p>
        </ConfirmDialog>
      ) : null}
    </section>
  );
}

registerSection({ id: "daemon", title: "Daemon", order: 10, component: DaemonSection });
