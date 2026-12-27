// Formats of numbers and times for the screens.

const units = ["B", "KiB", "MiB", "GiB", "TiB", "PiB"];

/** formatBytes formats a size in bytes with binary units, for example 1.5 GiB. */
export function formatBytes(n: number | null | undefined): string {
  if (n === null || n === undefined || !Number.isFinite(n) || n < 0) {
    return "";
  }
  let v = n;
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  if (i === 0) {
    return `${Math.round(v)} B`;
  }
  return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)} ${units[i]}`;
}

/** formatPercent formats a percentage, for example 12.5 %. */
export function formatPercent(p: number | null | undefined): string {
  if (p === null || p === undefined || !Number.isFinite(p)) {
    return "";
  }
  const v = Math.min(Math.max(p, 0), 100000);
  return `${v >= 10 ? v.toFixed(0) : v.toFixed(1)} %`;
}

/**
 * formatAgo formats the time from an RFC 3339 time to now, for example
 * "5 min ago". It returns "" for a time that is not valid.
 */
export function formatAgo(iso: string | null | undefined, now: number = Date.now()): string {
  if (!iso) {
    return "";
  }
  const t = Date.parse(iso);
  if (!Number.isFinite(t)) {
    return "";
  }
  const s = Math.max(0, Math.floor((now - t) / 1000));
  if (s < 60) {
    return `${s} s ago`;
  }
  const m = Math.floor(s / 60);
  if (m < 60) {
    return `${m} min ago`;
  }
  const h = Math.floor(m / 60);
  if (h < 48) {
    return `${h} h ago`;
  }
  return `${Math.floor(h / 24)} d ago`;
}

/** formatTime formats an RFC 3339 time in the local time zone, with the seconds when the caller asks for them. */
export function formatTime(iso: string | null | undefined, seconds = false): string {
  if (!iso) {
    return "";
  }
  const t = Date.parse(iso);
  if (!Number.isFinite(t)) {
    return "";
  }
  return new Date(t).toLocaleString("en-GB", {
    year: "numeric",
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
    second: seconds ? "2-digit" : undefined,
  });
}

/** plural returns "1 sandbox", "2 sandboxes" or "1,994 requests". */
export function plural(n: number, one: string, many: string): string {
  return `${n.toLocaleString("en-GB")} ${n === 1 ? one : many}`;
}

/**
 * nameClass returns the class of a name in a table. Two long names often
 * differ only at their end, so a long name goes on more lines and stays whole.
 */
export function nameClass(name: string): string {
  return name.length > 16 ? "cell-clip name long" : "cell-clip name";
}

/**
 * splitPath returns the start of a path and its last part. The start ends
 * with the separator, so the two texts together are the path. It knows the
 * separators of all systems, because a remote daemon can use another one.
 */
export function splitPath(path: string): [string, string] {
  const at = Math.max(path.lastIndexOf("/", path.length - 2), path.lastIndexOf("\\", path.length - 2)) + 1;
  return path.length < 2 ? ["", path] : [path.slice(0, at), path.slice(at)];
}
