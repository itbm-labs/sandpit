// <OrgBanner> shows the organisation policy at the top of the Network
// policy screen. With no organisation policy, it shows nothing. With an
// active policy, it shows what the policy sets. With a policy that is not
// valid or that has expired, it tells the user that the daemon blocks the
// network, and it lets the user load the bundle again.
//
// The name, the key ID, the folder and the error come from the daemon, so
// they show only through <Untrusted>.

import { useState } from "react";
import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { attempt } from "../../lib/call.ts";
import { Codes, type AppError } from "../../lib/errors.ts";
import { formatTime, plural } from "../../lib/format.ts";
import { type api, NetworkService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";
import { isPreset, orgExpiresSoon, orgModeText, orgRuleCount, orgState, presetLabel } from "./model.ts";

export interface OrgBannerProps {
  /** org is the organisation policy (NetworkService.OrgPolicy). */
  org: api.OrgPolicy | undefined;
  /** error is the error of the call that loaded org. */
  error: AppError | null;
  /** onChanged gets the policy after the daemon loaded the bundle again. */
  onChanged: (p: api.OrgPolicy) => void;
  /** now is the time for the expiry warning. The default is the current time. */
  now?: number;
}

/** LockIcon is a padlock drawn with CSS. Screen readers do not read it. */
export function LockIcon() {
  return <span className="lock-icon" aria-hidden="true" />;
}

function ReloadButton({ onChanged }: { onChanged: (p: api.OrgPolicy) => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AppError | null>(null);
  const reload = async () => {
    setBusy(true);
    setError(null);
    const r = await attempt(NetworkService.ReloadOrgPolicy());
    setBusy(false);
    if (r.error) {
      setError(r.error);
      return;
    }
    if (r.value) {
      onChanged(r.value);
    }
  };
  return (
    <>
      <div className="toolbar">
        <button type="button" className="btn small" disabled={busy} onClick={() => void reload()} data-testid="org-reload">
          Load the policy again
        </button>
      </div>
      {error ? <ErrorNote error={error} title="Cannot load the organisation policy again" onDismiss={() => setError(null)} /> : null}
    </>
  );
}

export function OrgBanner({ org, error, onChanged, now = Date.now() }: OrgBannerProps) {
  if (error) {
    // An older daemon has no organisation policy.
    if (error.code === Codes.notFound || error.code === Codes.notImplemented) {
      return null;
    }
    return <ErrorNote error={error} title="Cannot load the organisation policy" />;
  }
  const state = orgState(org);
  if (!org || state === "none") {
    return null;
  }

  if (state !== "active") {
    return (
      <section className="note error org-banner" role="alert" aria-labelledby="org-title" data-testid="org-banner" data-state={state}>
        <div className="org-body">
          <h2 id="org-title" className="org-title">
            <LockIcon />
            {state === "expired" ? "The organisation policy has expired" : "The organisation policy is not valid"}
          </h2>
          <p>
            Sandpit refuses new sandboxes and blocks the network of the running sandboxes until the daemon has a valid organisation policy. Ask your
            administrator for a new policy bundle.
          </p>
          {org.error ? (
            <p data-testid="org-error">
              <Untrusted value={org.error} max={Limits.message} />
            </p>
          ) : null}
          <dl className="org-facts">
            {org.name ? (
              <>
                <dt>Policy</dt>
                <dd>
                  <Untrusted value={org.name} max={Limits.short} />
                </dd>
              </>
            ) : null}
            {org.expires ? (
              <>
                <dt>End date</dt>
                <dd>{formatTime(org.expires) || <Untrusted value={org.expires} max={64} />}</dd>
              </>
            ) : null}
            <dt>Bundle folder</dt>
            <dd className="mono">
              <Untrusted value={org.dir} max={Limits.path} empty="Unknown" />
            </dd>
          </dl>
          <p className="hint">
            To see the details, run <span className="mono">sandpit policy org show</span> in a terminal.
          </p>
          <ReloadButton onChanged={onChanged} />
        </div>
      </section>
    );
  }

  const soon = orgExpiresSoon(org, now);
  const rules = orgRuleCount(org);
  const hooks = typeof org.decision_hooks === "number" && org.decision_hooks > 0 ? org.decision_hooks : 0;
  const preset = isPreset(org.preset) ? `${presetLabel(org.preset)}. You cannot change it.` : isPreset(org.max_preset) ? `At most ${presetLabel(org.max_preset)}.` : "";
  return (
    <section className={`note ${soon ? "warn" : "info"} org-banner`} role="note" aria-labelledby="org-title" data-testid="org-banner" data-state={state}>
      <div className="org-body">
        <h2 id="org-title" className="org-title">
          <LockIcon />
          Your organisation manages a part of this policy
        </h2>
        <p>
          The rules with a lock come from your organisation. You cannot change or remove them. Your organisation can also limit the preset and the
          approvals.
        </p>
        <dl className="org-facts">
          <dt>Policy</dt>
          <dd data-testid="org-name">
            <Untrusted value={org.name} max={Limits.short} empty="No name" />
            {typeof org.serial === "number" ? <span className="muted">{` · serial ${org.serial}`}</span> : null}
          </dd>
          {orgModeText(org.mode) ? (
            <>
              <dt>Mode</dt>
              <dd data-testid="org-mode">{orgModeText(org.mode)}</dd>
            </>
          ) : null}
          {preset ? (
            <>
              <dt>Preset</dt>
              <dd data-testid="org-preset">{preset}</dd>
            </>
          ) : null}
          {(org.approvals as string | null | undefined) === "off" ? (
            <>
              <dt>Approvals</dt>
              <dd data-testid="org-approvals">Off. The daemon denies each request that no rule allows, and it does not ask you.</dd>
            </>
          ) : null}
          <dt>Locked rules</dt>
          <dd data-testid="org-rules">{plural(rules, "rule", "rules")}</dd>
          {hooks > 0 ? (
            <>
              <dt>Decision hooks</dt>
              <dd>{`${plural(hooks, "hook", "hooks")} of your organisation also ${hooks === 1 ? "decides" : "decide"} about requests.`}</dd>
            </>
          ) : null}
          {org.key_id ? (
            <>
              <dt>Signing key</dt>
              <dd className="mono">
                <Untrusted value={org.key_id} max={Limits.short} />
              </dd>
            </>
          ) : null}
          {org.expires ? (
            <>
              <dt>End date</dt>
              <dd data-testid="org-expires">
                {formatTime(org.expires) || <Untrusted value={org.expires} max={64} />}
                {soon ? <span className="badge warn org-soon">Ends soon</span> : null}
              </dd>
            </>
          ) : null}
        </dl>
        {soon ? (
          <p data-testid="org-expiry-warning">
            After the end date, Sandpit refuses new sandboxes and blocks the network of the running sandboxes. Ask your administrator for a new policy
            bundle.
          </p>
        ) : null}
        <ReloadButton onChanged={onChanged} />
      </div>
    </section>
  );
}
