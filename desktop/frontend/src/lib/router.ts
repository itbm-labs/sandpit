// A small hash router. The route is the part of the URL after "#", for
// example "#/sandboxes/abc/terminal". The Go side shows a route with
// AppService.ShowMain, which sets window.location.hash.

import { useSyncExternalStore } from "react";

/** Params are the values of the ":name" segments of a route pattern. */
export type Params = Record<string, string>;

/** currentPath returns the route path of the URL, for example "/sandboxes". */
export function currentPath(): string {
  return pathFromHash(window.location.hash);
}

/** pathFromHash returns the route path of a hash, for example "/policy". */
export function pathFromHash(hash: string): string {
  let p = hash.startsWith("#") ? hash.slice(1) : hash;
  const q = p.search(/[?#]/);
  if (q >= 0) {
    p = p.slice(0, q);
  }
  if (!p.startsWith("/")) {
    p = "/" + p;
  }
  // Remove a trailing slash, but keep "/".
  if (p.length > 1 && p.endsWith("/")) {
    p = p.replace(/\/+$/, "") || "/";
  }
  return p;
}

/** href returns the link of a route path, for example "#/policy". */
export function href(path: string): string {
  return "#" + (path.startsWith("/") ? path : "/" + path);
}

/** navigate shows a route. With replace, the history gets no new entry. */
export function navigate(path: string, opts: { replace?: boolean } = {}): void {
  const target = href(path);
  if (opts.replace) {
    window.history.replaceState(null, "", target);
    window.dispatchEvent(new HashChangeEvent("hashchange"));
    return;
  }
  if (window.location.hash !== target) {
    window.location.hash = target;
  }
}

/**
 * pathFor builds a route path from a pattern and its params. Each param is
 * encoded, so a value cannot add segments.
 */
export function pathFor(pattern: string, params: Params = {}): string {
  return pattern
    .split("/")
    .map((seg) => {
      if (!seg.startsWith(":")) {
        return seg;
      }
      const v = params[seg.slice(1)];
      return v === undefined ? "" : encodeURIComponent(v);
    })
    .join("/");
}

/**
 * matchPath matches a route path against a pattern such as
 * "/sandboxes/:id/:tab". It returns the decoded params, or null when the
 * path does not match.
 */
export function matchPath(pattern: string, path: string): Params | null {
  const ps = pattern.split("/").filter(Boolean);
  const xs = path.split("/").filter(Boolean);
  if (ps.length !== xs.length) {
    return null;
  }
  const params: Params = {};
  for (let i = 0; i < ps.length; i++) {
    const p = ps[i];
    let x: string;
    try {
      x = decodeURIComponent(xs[i]);
    } catch {
      return null;
    }
    if (p.startsWith(":")) {
      if (x === "") {
        return null;
      }
      params[p.slice(1)] = x;
    } else if (p !== x) {
      return null;
    }
  }
  return params;
}

function subscribe(cb: () => void): () => void {
  window.addEventListener("hashchange", cb);
  return () => window.removeEventListener("hashchange", cb);
}

/** useRoutePath returns the route path and renders again when it changes. */
export function useRoutePath(): string {
  return useSyncExternalStore(subscribe, currentPath, () => "/");
}
