// The package caches that sandboxes share (docs/package-caches.md). A sandbox
// gets a cache only when the user selects it for a new sandbox. The names
// and the folders in a list come from the daemon.

import type { api } from "./services.ts";

/** cacheNames are the package managers that can have a cache, in the order of the documentation. */
export const cacheNames = ["npm", "pip", "uv", "go", "cargo", "maven", "gradle"] as const;

/** oneAtATime are the caches that only one running sandbox can use at the same time. */
const oneAtATime: readonly string[] = ["cargo", "maven", "gradle"];

/** isExclusive tells if only one running sandbox at a time can use a cache. */
export function isExclusive(name: string): boolean {
  return oneAtATime.includes(name);
}

/** isForAll tells if a cache is shared between all projects. */
export function isForAll(c: { scope?: unknown }): boolean {
  return String(c.scope) === "all";
}

/** isFree tells if no sandbox has a cache, so that a clean-up selects it. */
export function isFree(c: api.PackageCache): boolean {
  return !c.in_use && (c.sandboxes ?? []).length === 0;
}

/** cachesSize returns the bytes of some caches. A cache with a size that the daemon does not know counts as nothing. */
export function cachesSize(list: readonly api.PackageCache[]): number {
  return list.reduce((n, c) => n + (c.size_bytes ?? 0), 0);
}
