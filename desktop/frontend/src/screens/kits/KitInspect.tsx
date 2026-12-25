// <KitInspectPanel> shows the inspection of a composition of kits: the
// kits, the composed permission surface, the new permissions over the
// stored grant, the capabilities and the warnings. The user can turn off
// optional capabilities and store a grant for the surface.
//
// All text comes from the kits and from the daemon: it shows only through
// <Untrusted>. The panel shows the names of the kit arguments, never their
// values.

import { ErrorNote } from "../../components/ErrorNote.tsx";
import { KitOptionalToggles } from "../../components/KitApproval.tsx";
import { Untrusted } from "../../components/Untrusted.tsx";
import type { AppError } from "../../lib/errors.ts";
import { plural } from "../../lib/format.ts";
import { kitName, optionalGroups, shortType, wideningText } from "../../lib/kits.ts";
import type { api, KitInspection } from "../../lib/services.ts";
import { cleanText, Limits } from "../../lib/text.ts";

export interface KitInspectPanelProps {
  /** kits are the kits of the composition, as the user gave them. */
  kits: api.KitRefArgs[];
  inspection: KitInspection | null;
  loading: boolean;
  error: AppError | null;
  /** off are the optional capability types that the user turned off. */
  off: readonly string[];
  offline: boolean;
  onToggle: (type: string, on: boolean) => void;
  onGrant: () => void;
  onEdit: () => void;
  onClose: () => void;
}

/** MaxRows is the most rows of each list of the panel. */
const MaxRows = 256;

function argNames(k: api.KitRefArgs): string {
  const names = Object.keys(k.args ?? {}).sort();
  return names.length > 0 ? ` (arguments: ${names.join(", ")})` : "";
}

export function KitInspectPanel({ kits, inspection, loading, error, off, offline, onToggle, onGrant, onEdit, onClose }: KitInspectPanelProps) {
  const ins = inspection;
  const optional = optionalGroups((ins?.capabilities ?? []).filter((c) => c.optional === true));
  const widenings = (ins?.widenings ?? []).slice(0, MaxRows);
  const caps = (ins?.capabilities ?? []).slice(0, MaxRows);
  const surface = (ins?.surface ?? []).slice(0, MaxRows);
  const warnings = (ins?.warnings ?? []).slice(0, MaxRows);
  // notShown counts the entries that the Go side left out (more) and the
  // rows over MaxRows that the panel leaves out.
  const left = (all: readonly unknown[] | null | undefined, shown: readonly unknown[]) => (all ?? []).length - shown.length;
  const notShown =
    (ins && Number.isFinite(ins.more) && ins.more > 0 ? ins.more : 0) +
    left(ins?.widenings, widenings) +
    left(ins?.capabilities, caps) +
    left(ins?.surface, surface) +
    left(ins?.warnings, warnings);
  return (
    <section className="tpl-output kit-inspect" data-testid="kit-inspect" aria-labelledby="kit-inspect-title">
      <div className="tpl-output-head">
        <h3 id="kit-inspect-title">Inspection</h3>
        {loading ? <span className="badge info">Loading…</span> : null}
        <button type="button" className="btn small" onClick={onEdit}>
          Change the kits
        </button>
        <button type="button" className="btn small" onClick={onClose}>
          Close
        </button>
      </div>
      <ul className="plain-list mono" data-testid="kit-inspect-refs">
        {kits.map((k, i) => (
          <li key={i}>
            <Untrusted value={k.ref + argNames(k)} max={Limits.path} />
          </li>
        ))}
      </ul>
      <ErrorNote error={error} title="Cannot inspect the kits" />
      {ins ? (
        <>
          {(ins.unsupported ?? []).length > 0 ? (
            <div className="note warn" data-testid="kit-unsupported">
              <p>
                This daemon does not support some capability types of the kits. A sandbox with these kits cannot start:{" "}
                <Untrusted value={(ins.unsupported ?? []).map(shortType).join(", ")} max={Limits.message} className="mono" />
              </p>
            </div>
          ) : null}
          {warnings.length > 0 ? (
            <div className="note warn" data-testid="kit-warnings">
              <ul>
                {warnings.map((w, i) => (
                  <li key={i}>
                    <Untrusted value={w} max={Limits.message} />
                  </li>
                ))}
              </ul>
            </div>
          ) : null}
          <h4>Kits of the composition</h4>
          <ul className="plain-list" data-testid="kit-inspect-kits">
            {(ins.kits ?? []).slice(0, MaxRows).map((k, i) => (
              <li key={i}>
                <Untrusted value={kitName(k)} max={Limits.short} />{" "}
                <span className="muted">
                  (<Untrusted value={k.kind} max={32} />
                  {k.version ? (
                    <>
                      , version <Untrusted value={k.version} max={64} />
                    </>
                  ) : null}
                  )
                </span>
              </li>
            ))}
          </ul>
          <h4>New permissions</h4>
          {widenings.length === 0 ? (
            <p className="muted" data-testid="kit-inspect-covered">
              A stored grant covers the permissions of these kits. A sandbox with these kits does not ask for an approval.
            </p>
          ) : (
            <ul className="kit-list" data-testid="kit-inspect-widenings">
              {widenings.map((w, i) => (
                <li key={i} data-testid="kit-widening">
                  <Untrusted value={wideningText(w)} max={Limits.path} />
                  {w.warning ? " " : null}
                  {w.warning ? (
                    <span className="kit-warning">
                      <span className="badge warn">Warning</span> <Untrusted value={w.warning} max={Limits.message} />
                    </span>
                  ) : null}
                </li>
              ))}
            </ul>
          )}
          {optional.length > 0 ? <KitOptionalToggles groups={optional} off={off} disabled={loading || offline} onToggle={onToggle} /> : null}
          <h4>Permission surface</h4>
          {surface.length === 0 ? (
            <p className="muted">The kits ask for no permissions.</p>
          ) : (
            <ul className="kit-list mono" data-testid="kit-inspect-surface">
              {surface.map((l, i) => (
                <li key={i}>
                  <Untrusted value={l} max={Limits.path} />
                </li>
              ))}
            </ul>
          )}
          <h4>Capabilities</h4>
          <div className="table-wrap">
            <table className="table" data-testid="kit-inspect-capabilities">
              <thead>
                <tr>
                  <th scope="col">Type</th>
                  <th scope="col">Name</th>
                  <th scope="col">Kit</th>
                  <th scope="col">State</th>
                </tr>
              </thead>
              <tbody>
                {caps.map((c, i) => (
                  <tr key={i}>
                    <td className="mono">
                      <Untrusted value={shortType(c.type)} max={Limits.short} />
                      {c.optional ? <span className="muted"> (optional)</span> : null}
                    </td>
                    <td>
                      <Untrusted value={c.name ?? ""} max={Limits.short} empty="-" />
                      {c.description ? (
                        <span className="muted kit-description">
                          <Untrusted value={c.description} max={500} />
                        </span>
                      ) : null}
                    </td>
                    <td>
                      <span className="cell-clip mono">
                        <Untrusted value={c.kit ?? ""} max={Limits.path} empty="-" />
                      </span>
                    </td>
                    <td>
                      {!c.claimed ? (
                        <span className="badge warn">Not supported</span>
                      ) : off.includes(c.type) ? (
                        <span className="badge">Turned off</span>
                      ) : c.decision && !c.decision.accepted ? (
                        <span className="badge bad" title={cleanText(c.decision.message ?? "", Limits.message) || undefined}>
                          Refused
                        </span>
                      ) : (
                        <span className="badge ok">Supported</span>
                      )}
                    </td>
                  </tr>
                ))}
                {caps.length === 0 ? (
                  <tr>
                    <td colSpan={4} className="empty">
                      The kits ask for no capabilities.
                    </td>
                  </tr>
                ) : null}
              </tbody>
            </table>
          </div>
          {notShown > 0 ? (
            <p className="muted" data-testid="kit-inspect-more">
              {plural(notShown, "more entry is", "more entries are")} not shown. Run “sandpit kit inspect” to see all.
            </p>
          ) : null}
          <div className="toolbar kit-grant-bar">
            <button type="button" className="btn primary" onClick={onGrant} disabled={loading || offline} data-testid="kit-grant-button">
              Store a grant
            </button>
            <span className="muted">
              A grant lets sandboxes with these kits and arguments start with this permission surface, and they do not ask for an approval.
            </span>
          </div>
        </>
      ) : null}
    </section>
  );
}
