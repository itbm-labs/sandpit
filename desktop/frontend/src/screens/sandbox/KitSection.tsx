// <KitSection> shows the kits of a sandbox on its Settings tab: the kit
// references, the kit phase, the kept volumes of an earlier sandbox with
// the same name, and the permission surface. The arguments of the kits do
// not show, because a value can be private.
//
// The references, paths and surface lines come from the kits and from the
// daemon: they show only through <Untrusted>.

import { ErrorNote } from "../../components/ErrorNote.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import { useCall } from "../../lib/call.ts";
import { keptVolumeText, phaseText } from "../../lib/kits.ts";
import { href } from "../../lib/router.ts";
import { type api, KitService } from "../../lib/services.ts";
import { Limits } from "../../lib/text.ts";

/** MaxLines is the most entries of each list of the section. */
const MaxLines = 256;

/** KitSection shows the kits of a sandbox, or nothing for a sandbox with no kits. */
export function KitSection({ sandbox }: { sandbox: api.Sandbox }) {
  return sandbox.kit ? <KitDetails sandbox={sandbox} summary={sandbox.kit} /> : null;
}

function KitDetails({ sandbox, summary }: { sandbox: api.Sandbox; summary: api.SandboxKitSummary }) {
  const state = useCall(() => KitService.SandboxKit(sandbox.id), [sandbox.id, summary.phase ?? ""]);
  const refs = state.data?.refs ?? summary.refs ?? [];
  const phase = state.data?.phase || summary.phase || "";
  const kept = (state.data?.retained_volumes ?? []).slice(0, MaxLines);
  const surface = (state.data?.surface ?? []).slice(0, MaxLines);
  return (
    <section className="settings-section" aria-labelledby="kits-title" data-testid="kits-section">
      <h2 id="kits-title">Kits</h2>
      <p className="muted">
        The kits add tools and permissions to this sandbox. Manage the kits and the grants on the <a href={href("/templates/kits")}>Kits</a> tab of the
        Templates screen.
      </p>
      <dl className="details">
        <dt>Kits</dt>
        <dd data-testid="sandbox-kit-refs">
          <ul className="plain-list mono">
            {refs.slice(0, MaxLines).map((r, i) => (
              <li key={i}>
                <Untrusted value={r} max={Limits.path} />
                {i === 0 ? <span className="muted"> (workload kit)</span> : null}
              </li>
            ))}
          </ul>
        </dd>
        <dt>Phase</dt>
        <dd data-testid="sandbox-kit-phase">{phaseText(phase) || <Untrusted value={phase} max={32} empty="Not known" />}</dd>
        {kept.length > 0 ? (
          <>
            <dt>Kept data</dt>
            <dd data-testid="sandbox-kit-kept">
              <ul className="plain-list">
                {kept.map((v, i) => (
                  <li key={i}>
                    <Untrusted value={keptVolumeText(v)} max={Limits.path} />
                  </li>
                ))}
              </ul>
              <span className="muted">These volumes keep the data of an earlier sandbox with the same name.</span>
            </dd>
          </>
        ) : null}
        {surface.length > 0 ? (
          <>
            <dt>Permissions</dt>
            <dd data-testid="sandbox-kit-surface">
              <ul className="plain-list mono">
                {surface.map((l, i) => (
                  <li key={i}>
                    <Untrusted value={l} max={Limits.path} />
                  </li>
                ))}
              </ul>
            </dd>
          </>
        ) : null}
      </dl>
      {state.error ? <ErrorNote error={state.error} title="Cannot load the kit state" /> : null}
    </section>
  );
}
