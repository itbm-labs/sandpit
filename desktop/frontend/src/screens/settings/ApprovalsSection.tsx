// The Approvals part of the Settings screen: whether a sandbox asks before
// it connects to a host that no rule allows, and how long it waits for an
// answer.

import { type FormEvent, useCallback, useEffect, useId, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { attempt } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { type api, NetworkService } from "../../lib/services.ts";
import { parseTimeout, TimeoutLimits } from "./model.ts";
import { registerSection } from "./sections.ts";

export function ApprovalsSection() {
  const ids = useId();
  const daemon = useDaemon();
  const offline = daemon.known && !daemon.connected;
  const [current, setCurrent] = useState<api.ApprovalSettings | null>(null);
  const [enabled, setEnabled] = useState(false);
  const [timeout, setTimeoutText] = useState("");
  const [loadError, setLoadError] = useState<AppError | null>(null);
  const [error, setError] = useState<AppError | null>(null);
  const [saving, setSaving] = useState(false);
  const [note, setNote] = useState("");
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);

  const load = useCallback(async () => {
    const r = await attempt(NetworkService.Policy());
    if (!live.current) {
      return;
    }
    if (r.error || !r.value) {
      setLoadError(r.error ?? null);
      return;
    }
    setLoadError(null);
    const a = r.value.approvals;
    setCurrent(a);
    setEnabled(a.enabled);
    setTimeoutText(String(a.timeout_seconds));
  }, []);

  useEffect(() => {
    if (!offline) {
      void load();
    }
  }, [load, offline]);

  if (offline) {
    return (
      <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-approvals">
        <h2 id={`${ids}-title`}>Approvals</h2>
        <p className="note warn">The daemon does not run. Start it in the Daemon part to change the approvals.</p>
      </section>
    );
  }

  const parsed = parseTimeout(timeout);
  const changed = current !== null && (enabled !== current.enabled || (parsed.problem === "" && parsed.seconds !== current.timeout_seconds));

  const save = async (e: FormEvent) => {
    e.preventDefault();
    if (parsed.problem || !changed || saving) {
      return;
    }
    setSaving(true);
    setError(null);
    setNote("");
    const r = await attempt(NetworkService.SetApprovals(enabled, parsed.seconds));
    if (!live.current) {
      return;
    }
    setSaving(false);
    if (r.error || !r.value) {
      setError(r.error ?? { code: "internal", message: "The daemon did not answer.", hint: "" });
      return;
    }
    const a = r.value.approvals;
    setCurrent(a);
    setEnabled(a.enabled);
    setTimeoutText(String(a.timeout_seconds));
    setNote("Saved the approval settings.");
  };

  return (
    <section className="settings-part" aria-labelledby={`${ids}-title`} data-testid="settings-approvals">
      <h2 id={`${ids}-title`}>Approvals</h2>
      <p className="muted">
        With approvals on, a sandbox asks you before it connects to a host that no rule allows. The connection waits for your answer. When
        the time ends, the daemon denies the connection.
      </p>
      <ErrorNote error={loadError} title="Cannot read the policy" />
      {current ? (
        <form className="settings-form" onSubmit={(e) => void save(e)}>
          <label className="settings-check">
            <input type="checkbox" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} data-testid="approvals-enabled" /> Ask
            before a sandbox connects to a host that no rule allows
          </label>
          <div className="field">
            <label htmlFor={`${ids}-timeout`}>Time to answer (seconds)</label>
            <input
              id={`${ids}-timeout`}
              className="input settings-short"
              inputMode="numeric"
              value={timeout}
              onChange={(e) => setTimeoutText(e.target.value)}
              data-testid="approvals-timeout"
            />
            <p className="help">
              From {TimeoutLimits.min} to {TimeoutLimits.max} seconds.
            </p>
          </div>
          {parsed.problem ? (
            <p className="settings-problem" role="alert">
              {parsed.problem}
            </p>
          ) : null}
          <ErrorNote error={error} title="Cannot save the approval settings" />
          {note ? (
            <p className="settings-saved" role="status" data-testid="approvals-note">
              {note}
            </p>
          ) : null}
          <div className="row settings-buttons">
            <button type="submit" className="btn primary" disabled={!changed || parsed.problem !== "" || saving}>
              {saving ? "Saving…" : "Save"}
            </button>
          </div>
        </form>
      ) : !loadError ? (
        <p className="muted">Loading the policy…</p>
      ) : null}
    </section>
  );
}

registerSection({ id: "approvals", title: "Approvals", order: 30, component: ApprovalsSection });
