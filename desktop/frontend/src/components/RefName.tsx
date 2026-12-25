// <RefName> shows the reference of a template or a kit: the name and the tag
// first, and the registry under it. The full reference is in the tooltip, and
// a button copies it. The reference comes from the daemon or a registry.

import { placeText, refParts } from "../lib/ref.ts";
import { cleanText, Limits } from "../lib/text.ts";
import { CopyButton } from "./CopyButton.tsx";
import { Untrusted } from "./Untrusted.tsx";

export interface RefNameProps {
  value: unknown;
  /** label names the reference for the copy button. */
  label?: string;
  /** empty shows when there is no reference. */
  empty?: string;
}

export function RefName({ value, label = "the template reference", empty = "-" }: RefNameProps) {
  const full = cleanText(value, Limits.path);
  if (full === "") {
    return <span className="muted">{empty}</span>;
  }
  const { name, place } = refParts(full);
  return (
    <span className="ref-name" title={full} data-testid="ref-name" data-ref={full}>
      <span className="ref-main">
        <Untrusted value={name} max={Limits.short} className="mono" />
        <CopyButton text={full} label={label} />
      </span>
      {place ? <Untrusted value={placeText(place)} max={Limits.path} className="ref-place" /> : null}
    </span>
  );
}
