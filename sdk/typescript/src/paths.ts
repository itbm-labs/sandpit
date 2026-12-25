// This file finds the socket of the local daemon, with the rules of the Go
// package internal/paths.
//
// On Linux and macOS, the socket is sandpitd.sock in the runtime folder:
// $SANDPIT_RUNTIME_DIR, else $XDG_RUNTIME_DIR/sandpit, else
// /run/user/<uid>/sandpit when /run/user/<uid> is a folder of the user,
// else ~/.sandpit/run on macOS (if the socket paths are not too long), else
// $TMPDIR/sandpit-<uid> (/tmp/sandpit-<uid> with no TMPDIR).
//
// On Windows, the socket is the named pipe of pipeName for the user and
// the runtime folder: $SANDPIT_RUNTIME_DIR, else %LOCALAPPDATA%\sandpit\run
// (or %LOCALAPPDATA%\sp when that path is too long).

import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { lstatSync, type Stats } from "node:fs";
import { posix, win32 } from "node:path";
import { UnsafeDirError } from "./errors.js";
import { PIPE_PREFIX } from "./host.js";

/** The environment that the functions of this file read. */
export interface PathEnv {
  /** The platform, for example "linux" or "win32". The default is process.platform. */
  platform?: NodeJS.Platform;
  /** The environment variables. The default is process.env. */
  env?: Record<string, string | undefined>;
  /** The user ID on Linux and macOS. The default is process.getuid(). */
  uid?: number;
  /**
   * The user SID on Windows. The default comes from
   * %SystemRoot%\System32\whoami.exe.
   */
  sid?: string;
}

/**
 * pipeName returns the named pipe of the daemon API on Windows for the
 * user with the SID sid and the runtime folder runtimeDir:
 *
 *     \\.\pipe\sandpitd-<sid>-<the first 8 hex digits of SHA-256(runtime folder)>
 *
 * The runtime folder goes into the hash in lower case, after the clean-up
 * of windowsClean. This is PipeName of the Go package internal/paths.
 */
export function pipeName(sid: string, runtimeDir: string): string {
  const sum = createHash("sha256").update(goToLower(windowsClean(runtimeDir)), "utf8").digest("hex");
  return `${PIPE_PREFIX}sandpitd-${sid}-${sum.slice(0, 8)}`;
}

/**
 * goToLower changes text to lower case as Go's strings.ToLower does: one
 * character at a time, with the simple case mapping of Unicode.
 */
export function goToLower(s: string): string {
  let out = "";
  for (const ch of s) {
    if (ch === "\u0130") {
      // The full mapping of JavaScript gives "i" and U+0307.
      out += "i";
    } else {
      out += ch.toLowerCase();
    }
  }
  return out;
}

// The length limits of the runtime folder on Windows, as in the Go
// package internal/paths. An AF_UNIX socket path on Windows has at most
// 107 bytes, and the sockets of a sandbox need room after the runtime
// folder: \sb\, a sandbox ID of 12 hex digits, \ and a name of up to 24
// bytes.
const maxWindowsSocketPath = 107;
const sandboxSocketRoom = "\\sb\\".length + 12 + 1 + 24;

/**
 * windowsRuntimeDir returns the default runtime folder on Windows for the
 * local application data folder local (%LOCALAPPDATA%): local\sandpit\run,
 * or the shorter local\sp when the sockets of a sandbox in
 * local\sandpit\run would be too long.
 */
export function windowsRuntimeDir(local: string): string {
  // A regular expression would be slow for a text with many separators.
  let end = local.length;
  while (end > 0 && (local[end - 1] === "\\" || local[end - 1] === "/")) {
    end--;
  }
  const base = local.slice(0, end);
  const run = `${base}\\sandpit\\run`;
  if (Buffer.byteLength(run) + sandboxSocketRoom <= maxWindowsSocketPath) {
    return run;
  }
  return `${base}\\sp`;
}

// The largest length of a Unix socket path on macOS.
const maxMacSocketPath = 103;

/**
 * macRuntimeDir returns the default runtime folder on macOS for the home
 * folder home: home/.sandpit/run. It returns "" when home is empty, or when
 * the sockets of a sandbox in the folder would be too long.
 */
export function macRuntimeDir(home: string): string {
  if (home === "") {
    return "";
  }
  const dir = posix.join(home, ".sandpit", "run");
  return Buffer.byteLength(dir) + sandboxSocketRoom <= maxMacSocketPath ? dir : "";
}

/**
 * runtimeDir returns the runtime folder of the local daemon. It does not
 * check the folder: see checkRuntimeDir.
 */
export function runtimeDir(o: PathEnv = {}): string {
  const env = o.env ?? process.env;
  const platform = o.platform ?? process.platform;
  const override = env.SANDPIT_RUNTIME_DIR;
  if (override) {
    return override;
  }
  if (platform === "win32") {
    const local = env.LOCALAPPDATA ?? "";
    if (!windowsIsAbs(local)) {
      throw new Error(
        "find the local application data folder (%LOCALAPPDATA%): it is not set; set SANDPIT_RUNTIME_DIR",
      );
    }
    return windowsRuntimeDir(local);
  }
  const xdg = env.XDG_RUNTIME_DIR;
  if (xdg) {
    return posix.join(xdg, "sandpit");
  }
  const uid = userID(o);
  const login = loginRuntimeDir(uid);
  if (login !== "") {
    return posix.join(login, "sandpit");
  }
  if (platform === "darwin") {
    const mac = macRuntimeDir(env.HOME ?? "");
    if (mac !== "") {
      return mac;
    }
  }
  return posix.join(env.TMPDIR || "/tmp", `sandpit-${uid}`);
}

/**
 * defaultSocket returns the socket of the local daemon: sandpitd.sock in
 * the runtime folder, or the named pipe of pipeName on Windows.
 */
export function defaultSocket(o: PathEnv = {}): string {
  const dir = runtimeDir(o);
  if ((o.platform ?? process.platform) === "win32") {
    return pipeName(o.sid ?? currentUserSID(), dir);
  }
  return posix.join(dir, "sandpitd.sock");
}

/**
 * checkRuntimeDir checks the runtime folder of the local daemon: it is a
 * folder and not a symbolic link, it belongs to this user, and no other
 * user can write to it. A folder that does not exist passes: no daemon
 * listens in it. It throws an UnsafeDirError.
 *
 * On Windows, Node.js cannot read the owner and the access list of a
 * folder, so the check refuses only a link and a file. The name of the
 * named pipe has the SID of the user, and the daemon gives the pipe an
 * access list for the user only.
 */
export function checkRuntimeDir(dir: string, o: PathEnv = {}): void {
  const platform = o.platform ?? process.platform;
  const clean = platform === "win32" ? windowsClean(dir) : posixClean(dir);
  let st: Stats;
  try {
    st = lstatSync(clean);
  } catch (err) {
    if ((err as NodeJS.ErrnoException).code === "ENOENT") {
      return;
    }
    throw new Error(`check the runtime folder ${clean}: ${(err as Error).message}`, { cause: err });
  }
  const hint = `Remove ${clean}, or ${runtimeDirHint(o)}`;
  if (st.isSymbolicLink()) {
    throw new UnsafeDirError(clean, platform === "win32" ? "is a symbolic link or a junction" : "is a symbolic link", hint);
  }
  if (!st.isDirectory()) {
    throw new UnsafeDirError(clean, "is not a folder", hint);
  }
  if (platform === "win32") {
    return;
  }
  const uid = userID(o);
  if (st.uid !== uid) {
    throw new UnsafeDirError(clean, `belongs to another user (uid ${st.uid})`, hint);
  }
  if ((st.mode & 0o022) !== 0) {
    throw new UnsafeDirError(clean, `can be changed by other users (mode ${(st.mode & 0o777).toString(8).padStart(4, "0")})`, hint);
  }
}

function runtimeDirHint(o: PathEnv): string {
  if ((o.platform ?? process.platform) === "win32") {
    return "set SANDPIT_RUNTIME_DIR to a folder that only you can write to (the default is %LOCALAPPDATA%\\sandpit\\run).";
  }
  return (
    "set XDG_RUNTIME_DIR or SANDPIT_RUNTIME_DIR to a folder that only you can write to " +
    `(the daemon of a systemd user service uses /run/user/${userID(o)}/sandpit).`
  );
}

function userID(o: PathEnv): number {
  if (o.uid !== undefined) {
    return o.uid;
  }
  if (typeof process.getuid !== "function") {
    throw new Error("this system has no user ID");
  }
  return process.getuid();
}

// userRuntimeBase is the folder of the per-user runtime folders of
// systemd-logind.
const userRuntimeBase = "/run/user";

// loginRuntimeDir returns /run/user/<uid> when it is a folder of this user
// that no other user can write to, else "".
function loginRuntimeDir(uid: number): string {
  const d = `${userRuntimeBase}/${uid}`;
  try {
    const st = lstatSync(d);
    if (st.isSymbolicLink() || !st.isDirectory() || st.uid !== uid || (st.mode & 0o022) !== 0) {
      return "";
    }
    return d;
  } catch {
    return "";
  }
}

// posixClean is Go's filepath.Clean on Linux and macOS.
function posixClean(p: string): string {
  if (p === "") {
    return ".";
  }
  const n = posix.normalize(p);
  return n.length > 1 && n.endsWith("/") ? n.slice(0, -1) : n;
}

// windowsIsAbs is Go's filepath.IsAbs on Windows.
function windowsIsAbs(p: string): boolean {
  const l = volumeNameLen(p);
  if (l === 0) {
    return false;
  }
  if (isSep(p[0]) && isSep(p[1])) {
    return true;
  }
  const rest = p.slice(l);
  return rest !== "" && isSep(rest[0]);
}

function isSep(c: string | undefined): boolean {
  return c === "\\" || c === "/";
}

function toUpperASCII(c: string): string {
  return c >= "a" && c <= "z" ? c.toUpperCase() : c;
}

// pathHasPrefixFold tells if s starts with prefix, with no regard to the
// case of ASCII letters, and with "\" and "/" as the same character. When
// s is longer than prefix, the next character of s must be a separator.
function pathHasPrefixFold(s: string, prefix: string): boolean {
  if (s.length < prefix.length) {
    return false;
  }
  for (let i = 0; i < prefix.length; i++) {
    if (isSep(prefix[i])) {
      if (!isSep(s[i])) {
        return false;
      }
    } else if (toUpperASCII(prefix[i]) !== toUpperASCII(s[i])) {
      return false;
    }
  }
  return !(s.length > prefix.length && !isSep(s[prefix.length]));
}

// uncLen returns the length of the volume part of a UNC path. prefixLen
// is the length of the part before the UNC host.
function uncLen(p: string, prefixLen: number): number {
  let count = 0;
  for (let i = prefixLen; i < p.length; i++) {
    if (isSep(p[i])) {
      count++;
      if (count === 2) {
        return i;
      }
    }
  }
  return p.length;
}

function cutPath(p: string): [string, string, boolean] {
  for (let i = 0; i < p.length; i++) {
    if (isSep(p[i])) {
      return [p.slice(0, i), p.slice(i + 1), true];
    }
  }
  return [p, "", false];
}

function validVolumeNameLen(p: string, n: number): number {
  let rest = p.slice(0, n);
  while (rest !== "") {
    const [part, after] = cutPath(rest);
    if (part === "..") {
      return 0;
    }
    rest = after;
  }
  return n;
}

// volumeNameLen returns the length of the volume name at the start of a
// Windows path, as Go's path/filepath does.
function volumeNameLen(p: string): number {
  if (p.length >= 2 && p[1] === ":") {
    return 2;
  }
  if (p.length === 0 || !isSep(p[0])) {
    return 0;
  }
  if (pathHasPrefixFold(p, "\\\\.") || pathHasPrefixFold(p, "\\\\?") || pathHasPrefixFold(p, "\\??")) {
    if (p.length === 3) {
      return 3;
    }
    if (pathHasPrefixFold(p.slice(4), "UNC")) {
      return validVolumeNameLen(p, uncLen(p, "\\\\.\\UNC\\".length));
    }
    const [, rest, ok] = cutPath(p.slice(4));
    if (!ok) {
      return validVolumeNameLen(p, p.length);
    }
    return validVolumeNameLen(p, p.length - rest.length - 1);
  }
  if (p.length >= 2 && isSep(p[1])) {
    return validVolumeNameLen(p, uncLen(p, 2));
  }
  return 0;
}

// lazyBuf is the lazybuf of Go's path/filepath: it makes a buffer only
// when the output is no longer a prefix of the input. The clean-up after
// Clean (postClean) depends on that.
class LazyBuf {
  buf: string[] | null = null;
  w = 0;

  constructor(
    readonly path: string,
    readonly volAndPath: string,
    readonly volLen: number,
  ) {}

  index(i: number): string {
    return this.buf ? this.buf[i] : this.path[i];
  }

  append(c: string): void {
    if (!this.buf) {
      if (this.w < this.path.length && this.path[this.w] === c) {
        this.w++;
        return;
      }
      this.buf = new Array<string>(this.path.length).fill("\0");
      for (let i = 0; i < this.w; i++) {
        this.buf[i] = this.path[i];
      }
    }
    this.buf[this.w] = c;
    this.w++;
  }

  prepend(...prefix: string[]): void {
    this.buf = [...prefix, ...(this.buf ?? [])];
    this.w += prefix.length;
  }

  toString(): string {
    if (!this.buf) {
      return this.volAndPath.slice(0, this.volLen + this.w);
    }
    return this.volAndPath.slice(0, this.volLen) + this.buf.slice(0, this.w).join("");
  }
}

/**
 * windowsClean is Go's filepath.Clean on Windows. It works on any system,
 * so the tests of the pipe name run on Linux too.
 */
export function windowsClean(input: string): string {
  const volLen = volumeNameLen(input);
  const p = input.slice(volLen);
  if (p === "") {
    if (volLen > 1 && isSep(input[0]) && isSep(input[1])) {
      return input.replaceAll("/", "\\");
    }
    return input + ".";
  }
  const rooted = isSep(p[0]);
  const n = p.length;
  const out = new LazyBuf(p, input, volLen);
  let r = 0;
  let dotdot = 0;
  if (rooted) {
    out.append("\\");
    r = 1;
    dotdot = 1;
  }
  while (r < n) {
    if (isSep(p[r])) {
      r++;
    } else if (p[r] === "." && (r + 1 === n || isSep(p[r + 1]))) {
      r++;
    } else if (p[r] === "." && p[r + 1] === "." && (r + 2 === n || isSep(p[r + 2]))) {
      r += 2;
      if (out.w > dotdot) {
        out.w--;
        while (out.w > dotdot && !isSep(out.index(out.w))) {
          out.w--;
        }
      } else if (!rooted) {
        if (out.w > 0) {
          out.append("\\");
        }
        out.append(".");
        out.append(".");
        dotdot = out.w;
      }
    } else {
      if ((rooted && out.w !== 1) || (!rooted && out.w !== 0)) {
        out.append("\\");
      }
      for (; r < n && !isSep(p[r]); r++) {
        out.append(p[r]);
      }
    }
  }
  if (out.w === 0) {
    out.append(".");
  }
  postClean(out);
  return out.toString().replaceAll("/", "\\");
}

// postClean keeps Clean from making a relative path absolute or rooted.
function postClean(out: LazyBuf): void {
  if (out.volLen !== 0 || !out.buf) {
    return;
  }
  for (const c of out.buf) {
    if (isSep(c)) {
      break;
    }
    if (c === ":") {
      out.prepend(".", "\\");
      return;
    }
  }
  if (out.buf.length >= 3 && isSep(out.buf[0]) && out.buf[1] === "?" && out.buf[2] === "?") {
    out.prepend("\\", ".");
  }
}

/**
 * currentUserSID returns the SID of the user of this process on Windows.
 * It runs %SystemRoot%\System32\whoami.exe /user. When the SID cannot be
 * read, it returns "unknown", as the Go SDK does: no daemon listens on
 * that pipe name.
 */
export function currentUserSID(env: Record<string, string | undefined> = process.env): string {
  const root = env.SystemRoot || env.SYSTEMROOT || "C:\\Windows";
  try {
    const out = execFileSync(win32.join(root, "System32", "whoami.exe"), ["/user", "/fo", "csv", "/nh"], {
      encoding: "utf8",
      timeout: 10_000,
      maxBuffer: 64 * 1024,
      windowsHide: true,
      stdio: ["ignore", "pipe", "ignore"],
    });
    return parseWhoami(out);
  } catch {
    return "unknown";
  }
}

/**
 * parseWhoami reads the SID from the output of `whoami /user /fo csv /nh`,
 * for example `"host\me","S-1-5-21-1-2-3-1001"`. It returns "unknown" when
 * the output has no SID.
 */
export function parseWhoami(out: string): string {
  const m = /"(S-1-[0-9]+(?:-[0-9]+)+)"\s*$/.exec(out.trim());
  return m ? m[1] : "unknown";
}
