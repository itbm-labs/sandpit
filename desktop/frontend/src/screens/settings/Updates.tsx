// The Updates part of the Settings screen: the state of the updater of the
// app. The app looks for a new version on the update channel of the App
// part. It installs a new version only after a click on Install and a
// confirmation in a native dialog, and only when it can replace its own
// files. The version, the release notes and the messages come from the
// update server or from the Go side: the part shows them only as text.

import { useCallback, useEffect, useId, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import type { AppError } from "../../lib/errors.ts";
import { formatBytes, formatTime } from "../../lib/format.ts";
import { usePoll } from "../../lib/poll.ts";
import { href } from "../../lib/router.ts";
import { AppService, type update, UpdateService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { UpdateChannels } from "./model.ts";
import { registerSection } from "./sections.ts";
import "./updates.css";

/** MaxVersion is the longest version that the part shows. */
const maxVersion = 64;

/** MaxNotes is the longest release notes text that the part shows. */
export const maxNotes = 8192;

/** The poll intervals: fast while a step runs, slow at other times. */
export const fastPoll = 750;
export const slowPoll = 5000;

/** busyStates are the states in which a step of the updater runs. */
const busyStates: readonly string[] = ["checking", "downloading", "verifying", "installing"];

/** releaseStates are the states in which the part shows the new version. */
const releaseStates: readonly string[] = ["available", "downloading", "verifying", "installing", "ready", "error"];

type Action = "" | "check" | "install" | "restart" | "open";

/** isBusy tells if a step of the updater runs. */
export function isBusy(s: update.Status | null): boolean {
  return s !== null && busyStates.includes(s.state);
}

/** channelLabel returns the name of a channel, or "" for an unknown one. */
export function channelLabel(channel: string): string {
  return UpdateChannels.find((c) => c.value === channel)?.label ?? "";
}

/** progressText returns, for example, "12.0 MiB of 48.0 MiB (25 %)". */
export function progressText(p: update.Progress | null | undefined): string {
  if (!p || !Number.isFinite(p.written) || p.written < 0) {
    return "";
  }
  if (!Number.isFinite(p.total) || p.total <= 0) {
    return formatBytes(p.written);
  }
  const written = Math.min(p.written, p.total);
  return `${formatBytes(written)} of ${formatBytes(p.total)} (${Math.floor((written / p.total) * 100)} %)`;
}

function Version({ value }: { value: unknown }) {
  return <Untrusted value={value} max={maxVersion} />;
}

function Channel({ value }: { value: string }) {
  const label = channelLabel(value);
  return label ? <>{label}</> : <Untrusted value={value} max={32} empty="none" />;
}

function StateText({ status }: { status: update.Status }) {
  const version = <Version value={status.release?.version} />;
  switch (status.state) {
    case "idle":
      return <>The app has not looked for updates yet.</>;
    case "checking":
      return <>The app looks for updates…</>;
    case "up-to-date":
      return (
        <>
          This is the newest version on the <Channel value={status.channel} /> channel.
        </>
      );
    case "available":
      return <>Sandpit {version} is available.</>;
    case "downloading":
      return <>The app downloads Sandpit {version}…</>;
    case "verifying":
      return <>The app checks the signature of Sandpit {version}…</>;
    case "installing":
      return <>The app installs Sandpit {version}…</>;
    case "ready":
      return <>Sandpit {version} is installed. Restart the app to use it. The sandboxes keep running.</>;
    case "error":
      return <>The last step failed.</>;
    default:
      return (
        <>
          The updater is in the state “<Untrusted value={status.state} max={32} />”.
        </>
      );
  }
}

export function UpdatesSection() {
  const ids = useId();
  const [status, setStatus] = useState<update.Status | null>(null);
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [failure, setFailure] = useState<{ title: string; error: AppError } | null>(null);
  const [action, setAction] = useState<Action>("");
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    const r = await attempt(UpdateService.State());
    if (!live.current) {
      return;
    }
    if (r.error || !r.value) {
      setLoadError(r.error ?? { code: "internal", message: "The app gave no state of the updater.", hint: "" });
      return;
    }
    setLoadError(null);
    setStatus(r.value);
  }, []);

  const busy = isBusy(status) || action !== "";
  const refresh = usePoll(load, busy ? fastPoll : slowPoll);

  const run = async (what: Action, title: string, call: () => Promise<{ value?: update.Status | boolean | void; error?: AppError }>) => {
    if (action !== "") {
      return;
    }
    setAction(what);
    setFailure(null);
    const r = await call();
    if (!live.current) {
      return;
    }
    setAction("");
    if (r.error) {
      setFailure({ title, error: r.error });
    } else if (r.value && typeof r.value === "object") {
      setStatus(r.value);
    }
    refresh();
  };

  const check = () => run("check", "Cannot check for updates", () => attempt(UpdateService.Check()));
  const install = () => run("install", "Cannot install the update", () => attempt(UpdateService.Install()));
  const restart = () => run("restart", "Cannot restart the app", () => attempt(UpdateService.Restart()));
  const openReleases = () => {
    const url = status?.releases_url ?? "";
    return run("open", "Cannot open the releases page", () => attempt(AppService.OpenURL(url)));
  };

  if (!status) {
    return (
      <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-updates">
        <h2 id={`${ids}-title`}>Updates</h2>
        {loadError ? <ErrorNote error={loadError} title="Cannot read the state of the updater" /> : <p className="muted">Loading the state of the updater…</p>}
      </section>
    );
  }

  const off = status.state === "off";
  const release = status.release && releaseStates.includes(status.state) ? status.release : null;
  const canCheck = status.enabled && !off && status.state !== "ready";
  const canInstall = status.can_install && release !== null && (status.state === "available" || status.state === "error");
  const manual = !status.enabled || (release !== null && !status.can_install);
  const progress = status.progress && isBusy(status) ? status.progress : null;

  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-updates" data-state={status.state}>
      <h2 id={`${ids}-title`}>Updates</h2>
      <p className="muted">
        The app looks for a new version once a day. It installs a new version only when you tell it to. To change the update channel, go
        to <a href={href("/settings/app")}>App</a>.
      </p>

      <dl className="settings-facts" data-testid="updates-facts">
        <dt>This version</dt>
        <dd data-testid="updates-current">
          <Version value={status.current} />
        </dd>
        <dt>Update channel</dt>
        <dd data-testid="updates-channel">
          <Channel value={status.channel} />
        </dd>
        {status.enabled ? (
          <>
            <dt>Last check</dt>
            <dd data-testid="updates-checked">{formatTime(status.checked_at) || "Not yet"}</dd>
          </>
        ) : null}
      </dl>

      {off ? (
        <div className="note info" data-testid="updates-off">
          <p>
            <Untrusted value={status.message} max={Limits.message} empty="The app does not look for updates." />
          </p>
        </div>
      ) : (
        <>
          <p role="status" data-testid="updates-state">
            <StateText status={status} />
          </p>
          {progress ? (
            <div className="row updates-progress" data-testid="updates-progress">
              <progress
                max={progress.total > 0 ? progress.total : undefined}
                value={progress.total > 0 ? Math.min(progress.written, progress.total) : undefined}
                aria-label="Progress of the download"
              />
              <span className="muted">{progressText(progress)}</span>
            </div>
          ) : null}
          {status.state === "error" && status.message ? (
            <div className="note error" data-testid="updates-error">
              <p>
                <Untrusted value={status.message} max={Limits.message} />
              </p>
            </div>
          ) : null}
        </>
      )}

      {release ? (
        <div data-testid="updates-release">
          <h3>
            Sandpit <Version value={release.version} />
          </h3>
          <dl className="settings-facts">
            {formatTime(release.published_at) ? (
              <>
                <dt>Published</dt>
                <dd>{formatTime(release.published_at)}</dd>
              </>
            ) : null}
            {formatBytes(release.size) ? (
              <>
                <dt>Download</dt>
                <dd>{formatBytes(release.size)}</dd>
              </>
            ) : null}
          </dl>
          {release.notes ? (
            <div className="updates-notes" data-testid="updates-notes">
              <Untrusted value={release.notes} max={maxNotes} multiline />
            </div>
          ) : (
            <p className="muted">The release has no release notes.</p>
          )}
        </div>
      ) : null}

      {release && !status.can_install ? (
        <div className="note warn" data-testid="updates-manual">
          <p>
            <Untrusted value={status.install_note} max={Limits.message} empty="The app cannot install this update itself." /> Download the new
            version from the releases page.
          </p>
        </div>
      ) : null}

      <ErrorNote error={failure?.error} title={failure?.title} />

      <div className="row settings-buttons">
        {canInstall ? (
          <button type="button" className="btn primary" onClick={() => void install()} disabled={busy} data-testid="updates-install">
            {action === "install" ? "Waiting for your answer…" : status.state === "error" ? "Try the install again" : "Install the update"}
          </button>
        ) : null}
        {status.state === "ready" ? (
          <button type="button" className="btn primary" onClick={() => void restart()} disabled={busy} data-testid="updates-restart">
            {action === "restart" ? "Restarting…" : "Restart the app"}
          </button>
        ) : null}
        {canCheck ? (
          <button type="button" className="btn" onClick={() => void check()} disabled={busy} data-testid="updates-check">
            {action === "check" || status.state === "checking" ? "Checking…" : "Check now"}
          </button>
        ) : null}
        {manual ? (
          <button type="button" className="btn" onClick={() => void openReleases()} disabled={busy} data-testid="updates-releases">
            Open the releases page…
          </button>
        ) : null}
      </div>
      {canInstall ? (
        <p className="help">The app asks you again before it installs the update. It checks the signature of the download before it installs it.</p>
      ) : null}
    </section>
  );
}

registerSection({ id: "updates", title: "Updates", order: 45, component: UpdatesSection });
