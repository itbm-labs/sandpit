// The Approvals view tells when approvals are off, because then no
// question ever comes. <ApprovalsOff> says what the daemon does in place of
// a question, and turns the approvals on. An organisation policy can turn
// the approvals off for all users: then the button is not there. The
// screens of a sandbox use <ApprovalsOffer> beside the denied hosts.

import { useCallback, useEffect, useRef, useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { attempt } from "../../lib/call.ts";
import { useDaemon } from "../../lib/daemon.ts";
import type { AppError } from "../../lib/errors.ts";
import { usePoll } from "../../lib/poll.ts";
import { href } from "../../lib/router.ts";
import { type api, NetworkService } from "../../lib/services.ts";
import { showToast } from "../../lib/toasts.ts";

/** SettingsPoll is the time between two loads of the settings in milliseconds. The CLI can change them. */
export const SettingsPoll = 15000;

/** DefaultTimeout is the time to answer in seconds when the settings have none. */
const DefaultTimeout = 30;

/** ApprovalState is the state of the approval settings in the page. */
export interface ApprovalState {
  /** current is null until the first answer. */
  current: api.ApprovalSettings | null;
  /** locked tells that the organisation policy turns the approvals off. */
  locked: boolean;
  /** turnOn turns the approvals on. It returns the error, or null. */
  turnOn: () => Promise<AppError | null>;
}

/** useApprovalSettings loads the approval settings while the page shows. */
export function useApprovalSettings(): ApprovalState {
  const daemon = useDaemon();
  const [current, setCurrent] = useState<api.ApprovalSettings | null>(null);
  const [locked, setLocked] = useState(false);
  const live = useRef(true);
  useEffect(() => {
    live.current = true;
    return () => {
      live.current = false;
    };
  }, []);
  const load = useCallback(async (signal: AbortSignal) => {
    // An old daemon has no organisation policy: the error means "not locked".
    const [policy, org] = await Promise.all([attempt(NetworkService.Policy()), attempt(NetworkService.OrgPolicy())]);
    if (signal.aborted || !policy.value) {
      return;
    }
    const off = (org.value?.approvals as string | null | undefined) === "off";
    setLocked(off);
    setCurrent(off ? { ...policy.value.approvals, enabled: false } : policy.value.approvals);
  }, []);
  usePoll(load, SettingsPoll, !daemon.known || daemon.connected);
  const timeout = current?.timeout_seconds ?? 0;
  const turnOn = useCallback(async () => {
    const r = await attempt(NetworkService.SetApprovals(true, timeout > 0 ? timeout : DefaultTimeout));
    if (r.value && live.current) {
      setCurrent(r.value.approvals);
    }
    return r.error ?? null;
  }, [timeout]);
  return { current, locked, turnOn };
}

/** useTurnOn runs settings.turnOn for a button, and tells the result. */
function useTurnOn(settings: ApprovalState) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const turnOn = async () => {
    setBusy(true);
    setError(null);
    const err = await settings.turnOn();
    setBusy(false);
    setError(err);
    if (!err) {
      showToast({ kind: "ok", title: "Approvals are on.", message: "Sandpit asks you when a sandbox connects to a host that no rule allows." });
    }
  };
  return { busy, error, turnOn };
}

/**
 * <ApprovalsOffer> offers to turn the approvals on beside the hosts that
 * Sandpit denied with no question. It shows nothing when the approvals are
 * on, or when the user cannot turn them on.
 */
export function ApprovalsOffer({ settings }: { settings: ApprovalState }) {
  const { busy, error, turnOn } = useTurnOn(settings);
  if (!settings.current || settings.current.enabled || settings.locked) {
    return null;
  }
  return (
    <div className="note info" data-testid="approvals-offer">
      <div>
        <p>Approvals are off. Sandpit denied these connections and did not ask you. With approvals on, Sandpit asks you first.</p>
        <ErrorNote error={error} title="Cannot turn on the approvals" />
      </div>
      <button type="button" className="btn small" onClick={() => void turnOn()} disabled={busy}>
        {busy ? "Saving…" : "Turn on approvals"}
      </button>
    </div>
  );
}

export function ApprovalsOff({ settings }: { settings: ApprovalState }) {
  const { busy, error, turnOn } = useTurnOn(settings);
  return (
    <section className="note warn approvals-off" aria-labelledby="approvals-off-title" data-testid="approvals-off">
      <div>
        <h2 id="approvals-off-title">Approvals are off</h2>
        <p>Sandpit denies each connection to a host that no rule allows, and it does not ask you.</p>
        {settings.locked ? (
          <p className="hint">
            The organisation policy turns the approvals off. See <a href={href("/policy")}>Network policy</a>.
          </p>
        ) : (
          <p className="hint">
            With approvals on, the connection waits until you answer. You can change the time to answer in{" "}
            <a href={href("/settings/approvals")}>Settings</a>.
          </p>
        )}
        <ErrorNote error={error} title="Cannot turn on the approvals" />
      </div>
      {settings.locked ? null : (
        <button type="button" className="btn primary" onClick={() => void turnOn()} disabled={busy}>
          {busy ? "Saving…" : "Turn on approvals"}
        </button>
      )}
    </section>
  );
}
