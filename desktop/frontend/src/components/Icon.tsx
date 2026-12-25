// <Icon> is a small picture beside or in place of a text. It has no name for
// a screen reader: the text, or the aria-label of the button, tells the same.

import "./icons.css";

export type IconName =
  | "box"
  | "clock"
  | "chart"
  | "globe"
  | "shield"
  | "key"
  | "plug"
  | "layers"
  | "case"
  | "sliders"
  | "search"
  | "help"
  | "copy"
  | "done"
  | "chevron"
  | "folder"
  | "close"
  | "plus"
  | "up"
  | "down"
  | "smaller"
  | "larger"
  | "tasks";

export function Icon({ name }: { name: IconName }) {
  return <span className={`icon icon-${name}`} aria-hidden="true" />;
}
