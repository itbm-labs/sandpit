// The parts of the Settings screen. Each part registers itself when its
// module loads, and settings/index.tsx imports each part module. To add a
// part, write a module that calls registerSection, and add one import line
// to settings/index.tsx.
//
// The parts of this package use the orders 10, 15, 20, 25, 27, 30, 35,
// 40, 45, 50, 55 and 60. A new part takes an order between them, for example 47.

import type { ComponentType } from "react";

/** SettingsSection is one part of the Settings screen. */
export interface SettingsSection {
  /** id is the last segment of the route, for example "daemon". */
  id: string;
  /** title is the name of the tab. */
  title: string;
  /** order sorts the tabs, smallest first. */
  order: number;
  component: ComponentType;
}

const validID = /^[a-z][a-z0-9-]{0,31}$/;
const sections = new Map<string, SettingsSection>();

/**
 * registerSection adds a part. A part with the same id replaces the old
 * part. It throws for an id that is not valid.
 */
export function registerSection(s: SettingsSection): void {
  if (!validID.test(s.id)) {
    throw new Error(`settings: the part id "${s.id}" is not valid`);
  }
  sections.set(s.id, s);
}

/** allSections returns the parts, sorted by order and then by title. */
export function allSections(): SettingsSection[] {
  return [...sections.values()].sort((a, b) => a.order - b.order || a.title.localeCompare(b.title, "en"));
}

/** findSection returns the part with the id, or undefined. */
export function findSection(id: string): SettingsSection | undefined {
  return sections.get(id);
}
