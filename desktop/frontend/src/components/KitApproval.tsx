// <KitApproval> shows the body of a kit approval: the new permissions
// (the widenings) with their warnings, the optional capabilities with a
// box for each type, the kept volumes of an earlier sandbox, and the
// number of entries that the app does not show. The approval card of the
// approval window and of the Approvals view puts the buttons under it.
//
// All text comes from the kits and from the daemon: kit names,
// descriptions, types and paths show only through <Untrusted>. The app
// never loads the icon of a kit.

import { useId } from "react";
import { keptVolumeText, type OptionalGroup, optionalGroups, wideningText } from "../lib/kits.ts";
import type { api } from "../lib/services.ts";
import { cleanText, Limits } from "../lib/text.ts";
import { Untrusted } from "./Untrusted.tsx";
import "./kits.css";

export interface KitApprovalProps {
  /** kit is the kit data of the approval, cleaned by the Go side. */
  kit: api.KitApproval | null | undefined;
  /** more is the number of entries that the Go side did not send (ApprovalItem.kit_more). */
  more?: number;
  /** off are the optional capability types that the user turned off. */
  off: readonly string[];
  /** disabled disables the boxes, for example while an answer runs. */
  disabled?: boolean;
  /** heading is the level of the headings of the lists. */
  heading?: "h2" | "h3" | "h4";
  /** onToggle turns an optional capability type on or off. */
  onToggle: (type: string, on: boolean) => void;
}

/**
 * MaxShown is the most entries of each list that the component shows. It
 * is services.MaxKitWidenings, so that the window shows each entry that
 * the Go side sends: the user must see all new permissions and all
 * optional capabilities before an allow.
 */
export const MaxShown = 256;

export function KitApproval({ kit, more = 0, off, disabled = false, heading: Heading = "h3", onToggle }: KitApprovalProps) {
  const ids = useId();
  const widenings = (kit?.widenings ?? []).slice(0, MaxShown);
  const groups = optionalGroups(kit?.optional).slice(0, MaxShown);
  const kept = (kit?.retained_volumes ?? []).slice(0, MaxShown);
  const notShown =
    Math.max(0, (kit?.widenings ?? []).length - widenings.length) +
    Math.max(0, optionalGroups(kit?.optional).length - groups.length) +
    Math.max(0, (kit?.retained_volumes ?? []).length - kept.length) +
    (Number.isFinite(more) && more > 0 ? more : 0);
  return (
    <div className="kit-approval" data-testid="kit-approval">
      <section aria-labelledby={`${ids}-new`}>
        <Heading id={`${ids}-new`}>New permissions</Heading>
        {widenings.length === 0 ? (
          <p className="muted">The kits ask for no new permissions.</p>
        ) : (
          <ul className="kit-list" data-testid="kit-widenings">
            {widenings.map((w, i) => (
              <li key={i} data-testid="kit-widening">
                <Untrusted value={wideningText(w)} max={Limits.path} />
                {w.warning ? " " : null}
                {w.warning ? (
                  <span className="kit-warning" data-testid="kit-widening-warning">
                    <span className="badge warn">Warning</span> <Untrusted value={w.warning} max={Limits.message} />
                  </span>
                ) : null}
              </li>
            ))}
          </ul>
        )}
      </section>
      {groups.length > 0 ? <KitOptionalToggles groups={groups} off={off} disabled={disabled} onToggle={onToggle} /> : null}
      {kept.length > 0 ? (
        <section aria-labelledby={`${ids}-kept`} data-testid="kit-kept">
          <Heading id={`${ids}-kept`}>Data of an earlier sandbox</Heading>
          <p className="help">
            The sandbox gets these volumes again. They keep the data of an earlier sandbox with the same name. If this sandbox must not see that data,
            deny the request.
          </p>
          <ul className="kit-list">
            {kept.map((v, i) => (
              <li key={i} data-testid="kit-kept-volume">
                <Untrusted value={keptVolumeText(v)} max={Limits.path} />
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      {notShown > 0 ? (
        <p className="muted" data-testid="kit-more">
          {notShown === 1 ? "1 more entry is not shown." : `${notShown} more entries are not shown.`} Run “sandpit approvals” to see all.
        </p>
      ) : null}
    </div>
  );
}

export interface KitOptionalTogglesProps {
  /** groups are the optional capabilities, grouped by type (optionalGroups). */
  groups: readonly OptionalGroup[];
  off: readonly string[];
  disabled?: boolean;
  onToggle: (type: string, on: boolean) => void;
}

/** KitOptionalToggles shows a box for each optional capability type. A cleared box turns the type off. */
export function KitOptionalToggles({ groups, off, disabled = false, onToggle }: KitOptionalTogglesProps) {
  return (
    <fieldset className="kit-optional" data-testid="kit-optional" disabled={disabled}>
      <legend>Optional permissions</legend>
      <p className="help">The kits also work without these. Clear a box to turn the permission off.</p>
      {groups.map((g) => (
        <label key={g.type} className="kit-toggle" data-testid="kit-optional-item" data-type={cleanText(g.short, Limits.short)}>
          <input type="checkbox" checked={!off.includes(g.type)} onChange={(e) => onToggle(g.type, e.target.checked)} data-testid="kit-optional-box" />
          <span>
            <Untrusted value={g.short} max={Limits.short} className="mono" />
            {g.names.length > 0 ? (
              <>
                {" "}
                (<Untrusted value={g.names.join(", ")} max={Limits.short} />)
              </>
            ) : null}
            {g.descriptions.length > 0 ? (
              <span className="muted kit-description">
                <Untrusted value={g.descriptions.join(" ")} max={500} />
              </span>
            ) : null}
          </span>
        </label>
      ))}
    </fieldset>
  );
}
