// The parts of an image reference (a template or a kit), so that the screens
// can show the part that tells two references apart first.

/** RefParts are the parts of a reference. */
export interface RefParts {
  /** name is the last part of the path with the tag or the digest, for example "claude:1.4". */
  name: string;
  /** place is the registry and the path before the name, or "". */
  place: string;
}

/** LocalRegistry is the registry of the templates that Sandpit builds on this computer (templates/embed.go). */
const LocalRegistry = "sandpit.invalid";

/** placeText returns the text for the place of a reference. */
export function placeText(place: string): string {
  return place === LocalRegistry ? "Built on this computer" : place;
}

/** DigestLength is the number of characters of a digest in a name. */
const DigestLength = 12;

/**
 * refParts cuts a reference into its parts. The name has the tag, or the
 * start of the digest when there is no tag. A text that is not a reference
 * gives the text as the name.
 */
export function refParts(ref: unknown): RefParts {
  const text = typeof ref === "string" ? ref.trim() : "";
  const at = text.indexOf("@");
  const path = at < 0 ? text : text.slice(0, at);
  const digest = at < 0 ? "" : text.slice(at + 1);
  const cut = path.lastIndexOf("/");
  const base = path.slice(cut + 1);
  if (base === "") {
    return { name: text, place: "" };
  }
  const place = cut > 0 ? path.slice(0, cut) : "";
  if (digest === "" || base.includes(":")) {
    return { name: base, place };
  }
  const hex = /^[a-z0-9]+:([0-9a-f]+)$/i.exec(digest)?.[1] ?? digest;
  return { name: `${base}@${hex.slice(0, DigestLength)}`, place };
}
