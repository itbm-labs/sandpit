// This file reads and checks the host value of a daemon. The rules are
// the rules of the Go SDK (parseHost in pkg/client/client.go), so that the
// CLI, the Go SDK and this SDK accept the same values and run ssh with the
// same arguments.

import { HostError } from "./errors.js";
import { cleanText, goQuote, trimSpace } from "./text.js";

/** The transport of a daemon host. */
export type HostKind = "local" | "ssh" | "tcp";

/** A host value that parseHost checked. */
export interface DaemonHost {
  /**
   * The transport: "local" for a Unix socket or a named pipe on Windows,
   * "ssh" for ssh and `sandpit system dial-stdio`, and "tcp" for mutual
   * TLS.
   */
  readonly kind: HostKind;
  /**
   * The path of the local socket or the name of the named pipe ("local"),
   * or the path of the remote socket on the server ("ssh"; "" for the
   * default). "" for "tcp".
   */
  readonly socket: string;
  /** The SSH user, or "" for the default of ssh. */
  readonly user: string;
  /** The server ("ssh" and "tcp"), with no brackets for an IPv6 address. */
  readonly hostname: string;
  /** The port: "" for the default of ssh, and always set for "tcp". */
  readonly port: string;
}

/** The prefix of the named pipes of the local computer on Windows. */
export const PIPE_PREFIX = "\\\\.\\pipe\\";

// Limits of the parts of a remote host value.
const maxHostValue = 2048;
const maxHostname = 253;
const maxSSHUser = 128;
const maxRemotePath = 512;

// maxPipeName is the longest named pipe name that Windows accepts, with
// the \\.\pipe\ part.
const maxPipeName = 256;

const sshForm = "ssh://[user@]host[:port][/socket]";
const tcpForm = "tcp://host:port";

/** The options of parseHost. */
export interface ParseHostOptions {
  /**
   * The platform whose rules apply, for example "win32". The default is
   * process.platform. A named pipe host (npipe://) works only on Windows.
   */
  platform?: NodeJS.Platform;
}

/**
 * isRemoteHost tells if a host value selects a remote daemon: an ssh:// or
 * a tcp:// host. It does not check the rest of the value.
 */
export function isRemoteHost(host: string): boolean {
  const h = trimSpace(host);
  return h.startsWith("ssh://") || h.startsWith("tcp://");
}

/**
 * parseHost checks a host value that is not empty, as the Go SDK reads it:
 *
 * - `unix:///path/to/sandpitd.sock` and `/path/to/sandpitd.sock` select a
 *   Unix socket.
 * - On Windows, `npipe:////./pipe/NAME` and `npipe://./pipe/NAME` select the
 *   named pipe `\\.\pipe\NAME`.
 * - `ssh://[user@]host[:port][/socket]` selects a remote daemon over SSH.
 *   A user or a host that starts with "-" is refused, and the socket must
 *   be an absolute path with only letters, digits and "._/+,:=@-".
 * - `tcp://host:port` selects a remote daemon over mutual TLS 1.3.
 *
 * It throws a HostError for a value that is not valid. An empty value
 * selects the local daemon: use resolveHost for it.
 */
export function parseHost(host: string, options: ParseHostOptions = {}): DaemonHost {
  const h = trimSpace(host);
  const platform = options.platform ?? process.platform;
  if (h === "") {
    throw new HostError("the host is empty; use resolveHost for the local daemon");
  }
  if (h.startsWith("ssh://")) {
    return parseSSHHost(h);
  }
  if (h.startsWith("tcp://")) {
    return parseTCPHost(h);
  }
  if (h.startsWith("unix://")) {
    const s = h.slice("unix://".length);
    if (s === "" || !s.startsWith("/")) {
      throw new HostError(`bad host ${goQuote(host)}: use unix:///absolute/path`);
    }
    return local(s);
  }
  if (h.startsWith("/")) {
    return local(h);
  }
  if (h.startsWith("npipe://")) {
    let name: string;
    try {
      name = parsePipeHost(h);
    } catch (err) {
      throw new HostError(`bad host ${goQuote(host)}: ${(err as Error).message}`);
    }
    if (platform !== "win32") {
      throw new HostError(`bad host ${goQuote(host)}: a named pipe (npipe://) works only on Windows; use unix:///path`);
    }
    return local(name);
  }
  throw new HostError(
    `bad host ${hostForMessage(h)}: unknown daemon host scheme; use unix://, npipe://, ssh:// or tcp:// ` +
      `(unix:///path, npipe:////./pipe/NAME on Windows, ${sshForm}, ${tcpForm})`,
    true,
  );
}

function local(socket: string): DaemonHost {
  return { kind: "local", socket, user: "", hostname: "", port: "" };
}

/**
 * parsePipeHost reads a named pipe host of the local computer:
 * `npipe:////./pipe/NAME` (the form of Docker) or `npipe://./pipe/NAME`. It
 * returns the pipe name `\\.\pipe\NAME`. NAME must not be empty and must
 * not have a slash, a backslash or a control character. A pipe on another
 * computer is refused: the daemon refuses remote clients.
 */
export function parsePipeHost(h: string): string {
  if (!h.startsWith("npipe:")) {
    throw new HostError("not a named pipe host");
  }
  let rest = h.slice("npipe:".length);
  if (rest.startsWith("////./pipe/")) {
    rest = rest.slice("////./pipe/".length);
  } else if (rest.startsWith("//./pipe/")) {
    rest = rest.slice("//./pipe/".length);
  } else {
    throw new HostError("use npipe:////./pipe/NAME or npipe://./pipe/NAME; only a pipe on this computer works");
  }
  if (rest === "") {
    throw new HostError("the pipe name is empty");
  }
  for (const ch of rest) {
    const c = ch.codePointAt(0) ?? 0;
    if (ch === "/" || ch === "\\" || c < 0x20 || c === 0x7f) {
      throw new HostError("the pipe name must not have a slash, a backslash or a control character");
    }
  }
  const name = PIPE_PREFIX + rest;
  if (Buffer.byteLength(name) > maxPipeName) {
    throw new HostError(`the pipe name is longer than ${maxPipeName} characters`);
  }
  return name;
}

/**
 * formatHost returns the normal form of a host, for example
 * "unix:///run/user/1000/sandpit/sandpitd.sock", "ssh://me@server" or
 * "tcp://server:7443". It never has a password.
 */
export function formatHost(h: DaemonHost): string {
  switch (h.kind) {
    case "ssh": {
      let s = "ssh://";
      if (h.user !== "") {
        s += h.user + "@";
      }
      return s + urlHost(h.hostname, h.port) + h.socket;
    }
    case "tcp":
      return "tcp://" + urlHost(h.hostname, h.port);
  }
  if (h.socket.length > PIPE_PREFIX.length && h.socket.slice(0, PIPE_PREFIX.length).toLowerCase() === PIPE_PREFIX) {
    return "npipe:////./pipe/" + h.socket.slice(PIPE_PREFIX.length);
  }
  return "unix://" + h.socket;
}

/**
 * sshArgs returns the arguments of ssh that run the words of remote on the
 * server of an ssh:// host: `-o BatchMode=yes [-p PORT] -- [user@]host
 * remote...`. Run them with the path of ssh as an argument list, never
 * with a shell.
 */
export function sshArgs(h: DaemonHost, ...remote: string[]): string[] {
  if (h.kind !== "ssh") {
    throw new HostError("not an ssh:// host");
  }
  const args = ["-o", "BatchMode=yes"];
  if (h.port !== "") {
    args.push("-p", h.port);
  }
  const dest = h.user !== "" ? `${h.user}@${h.hostname}` : h.hostname;
  args.push("--", dest, ...remote);
  return args;
}

/**
 * dialStdioArgs returns the arguments of ssh for one connection to the
 * daemon of an ssh:// host:
 *
 *     -o BatchMode=yes [-p PORT] -- [user@]host sandpit system dial-stdio [--socket PATH]
 */
export function dialStdioArgs(h: DaemonHost): string[] {
  const remote = ["sandpit", "system", "dial-stdio"];
  if (h.socket !== "") {
    remote.push("--socket", h.socket);
  }
  return sshArgs(h, ...remote);
}

/**
 * sshCommandArgs returns the arguments that the SDK gives to ssh for an
 * ssh:// host, with the words of remote as the command on the server. ssh
 * joins the words with spaces, and a shell on the server reads them. So
 * each word must be one or more letters, digits or the characters
 * "._/+,:=@-", and the first word must not start with "-".
 */
export function sshCommandArgs(host: string, ...remote: string[]): string[] {
  const h = parseHost(host);
  if (h.kind !== "ssh") {
    throw new HostError("not an ssh:// host");
  }
  if (remote.length === 0 || remote[0].startsWith("-")) {
    throw new HostError("the remote command must start with a program name");
  }
  for (const w of remote) {
    if (w === "" || !shellSafe(w)) {
      throw new HostError("a word of the remote command has a character that a shell can change; use only letters, digits and ._/+,:=@-");
    }
  }
  return sshArgs(h, ...remote);
}

// The parts of an ssh:// or a tcp:// value, as Go's net/url reads them.
interface RemoteURL {
  // hasUser is true when the value has an "@".
  hasUser: boolean;
  username: string;
  hasPassword: boolean;
  // host is the host and the port, as in url.URL.Host.
  host: string;
  hostname: string;
  port: string;
  // path is the path with its %XX escapes decoded.
  path: string;
}

function hostError(scheme: string, message: string): HostError {
  return new HostError(`bad ${scheme} host: ${message}`);
}

class URLSyntaxError extends Error {}

// parseRemoteURL parses an ssh:// or a tcp:// value. It refuses the parts
// that no remote host has. The errors never have the value, because it can
// have a password.
function parseRemoteURL(h: string, scheme: string, form: string): RemoteURL {
  if (Buffer.byteLength(h) > maxHostValue) {
    throw hostError(scheme, `the value is longer than ${maxHostValue} bytes`);
  }
  for (let i = 0; i < h.length; i++) {
    const c = h.charCodeAt(i);
    if (c <= 0x20 || c >= 0x7f) {
      throw hostError(scheme, `the value must have only visible ASCII characters; use ${form}`);
    }
  }
  // The value starts with the scheme and "//". The authority ends at the
  // first "/", and the query and the fragment are refused below.
  let rest = h.slice(scheme.length);
  const end = rest.search(/[?#]/);
  const hasQuery = end >= 0;
  const hash = rest.indexOf("#");
  if (hasQuery) {
    rest = rest.slice(0, end);
  }
  let u: RemoteURL;
  try {
    u = parseAuthorityAndPath(rest);
    if (hash >= 0) {
      // Go's url.Parse decodes the fragment, so a bad escape there makes
      // the whole value not valid.
      unescape(h.slice(scheme.length + hash + 1));
    }
  } catch (err) {
    if (err instanceof URLSyntaxError) {
      throw hostError(scheme, `the value is not a valid URL; use ${form}`);
    }
    throw err;
  }
  if (hasQuery) {
    throw hostError(scheme, `the value must not have a query or a fragment; use ${form}`);
  }
  if (u.host === "" || u.hostname === "") {
    throw hostError(scheme, `the value has no host name; use ${form}`);
  }
  if (u.host.endsWith(":")) {
    throw hostError(scheme, `the port is empty; use ${form}`);
  }
  return u;
}

// parseAuthorityAndPath reads "authority[/path]" as Go's url.Parse does.
function parseAuthorityAndPath(rest: string): RemoteURL {
  const slash = rest.indexOf("/");
  const authority = slash >= 0 ? rest.slice(0, slash) : rest;
  const rawPath = slash >= 0 ? rest.slice(slash) : "";
  const at = authority.lastIndexOf("@");
  let hasUser = false;
  let username = "";
  let hasPassword = false;
  let rawHost = authority;
  if (at >= 0) {
    const userinfo = authority.slice(0, at);
    rawHost = authority.slice(at + 1);
    if (!validUserinfo(userinfo)) {
      throw new URLSyntaxError();
    }
    hasUser = true;
    const colon = userinfo.indexOf(":");
    if (colon < 0) {
      username = unescape(userinfo);
    } else {
      username = unescape(userinfo.slice(0, colon));
      unescape(userinfo.slice(colon + 1));
      hasPassword = true;
    }
  }
  const host = parseURLHost(rawHost);
  const [hostname, port] = splitHostPort(host);
  return { hasUser, username, hasPassword, host, hostname, port, path: unescape(rawPath) };
}

// validUserinfo is the check of Go's net/url for the user information.
function validUserinfo(s: string): boolean {
  for (const ch of s) {
    if (/^[A-Za-z0-9]$/.test(ch) || "-._:~!$&'()*+,;=%@".includes(ch)) {
      continue;
    }
    return false;
  }
  return true;
}

function isHex(c: string): boolean {
  return /^[0-9A-Fa-f]$/.test(c);
}

// unescape decodes the %XX escapes of a user name or a path, as Go's
// net/url does. A byte that is not ASCII becomes U+FFFD, which no check of
// this file accepts.
function unescape(s: string): string {
  if (!s.includes("%")) {
    return s;
  }
  let out = "";
  for (let i = 0; i < s.length; i++) {
    if (s[i] !== "%") {
      out += s[i];
      continue;
    }
    if (i + 2 >= s.length || !isHex(s[i + 1]) || !isHex(s[i + 2])) {
      throw new URLSyntaxError();
    }
    const b = parseInt(s.slice(i + 1, i + 3), 16);
    out += b < 0x80 ? String.fromCharCode(b) : "\ufffd";
    i += 2;
  }
  return out;
}

// validOptionalPort tells if port is "" or ":" with digits only.
function validOptionalPort(port: string): boolean {
  if (port === "") {
    return true;
  }
  return /^:[0-9]*$/.test(port);
}

// The characters that Go's net/url accepts in a host, other than letters
// and digits.
const hostChars = "-_.~!$&'()*+,;=:[]<>\"";

// hostEscape tells if Go's net/url must escape the byte b in a host.
function hostEscape(b: number): boolean {
  const c = String.fromCharCode(b);
  return b >= 0x80 || !(/^[A-Za-z0-9]$/.test(c) || hostChars.includes(c));
}

// unescapeHost decodes a host or the zone of an IPv6 address, with the
// rules of Go's net/url. In a host, an escape is allowed only for a byte
// that is not ASCII, or for "%25". A byte that is not ASCII becomes
// U+FFFD, which no check of this file accepts.
function unescapeHost(s: string, zone: boolean): string {
  let out = "";
  for (let i = 0; i < s.length; i++) {
    if (s[i] !== "%") {
      if (hostEscape(s.charCodeAt(i))) {
        throw new URLSyntaxError();
      }
      out += s[i];
      continue;
    }
    if (i + 2 >= s.length || !isHex(s[i + 1]) || !isHex(s[i + 2])) {
      throw new URLSyntaxError();
    }
    const escape = s.slice(i, i + 3);
    const b = parseInt(s.slice(i + 1, i + 3), 16);
    if (!zone && hexValue(s[i + 1]) < 8 && escape !== "%25") {
      throw new URLSyntaxError();
    }
    if (zone && escape !== "%25" && b !== 0x20 && hostEscape(b)) {
      throw new URLSyntaxError();
    }
    out += b < 0x80 ? String.fromCharCode(b) : "\ufffd";
    i += 2;
  }
  return out;
}

// parseURLHost checks the host and the port of a URL and decodes them, as
// Go's net/url does. Only an IPv6 address, with or without a zone, can be
// in brackets.
function parseURLHost(host: string): string {
  const open = host.lastIndexOf("[");
  if (open > 0) {
    throw new URLSyntaxError();
  }
  if (open === 0) {
    const close = host.lastIndexOf("]");
    if (close < 0) {
      throw new URLSyntaxError();
    }
    const colonPort = host.slice(close + 1);
    if (!validOptionalPort(colonPort)) {
      throw new URLSyntaxError();
    }
    const inner = host.slice(1, close);
    const zone = inner.indexOf("%25");
    const name =
      zone >= 0 ? unescapeHost(inner.slice(0, zone), false) + unescapeHost(inner.slice(zone), true) : unescapeHost(inner, false);
    if (!isIPLiteral(name)) {
      throw new URLSyntaxError();
    }
    return "[" + name + "]" + colonPort;
  }
  let colon = host.indexOf(":");
  if (colon >= 0) {
    // Go accepts more than one colon for schemes other than http and
    // https, and then the port starts at the last colon.
    colon = host.lastIndexOf(":");
    if (!validOptionalPort(host.slice(colon))) {
      throw new URLSyntaxError();
    }
  }
  return unescapeHost(host, false);
}

// splitHostPort splits the Host of a URL into the host name, with no
// brackets, and the port, as url.URL.Hostname and url.URL.Port do.
function splitHostPort(hostPort: string): [string, string] {
  let host = hostPort;
  let port = "";
  const colon = host.lastIndexOf(":");
  if (colon >= 0 && validOptionalPort(host.slice(colon))) {
    port = host.slice(colon + 1);
    host = host.slice(0, colon);
  }
  if (host.startsWith("[") && host.endsWith("]")) {
    host = host.slice(1, -1);
  }
  return [host, port];
}

// parseSSHHost reads ssh://[user@]host[:port][/socket].
function parseSSHHost(h: string): DaemonHost {
  const scheme = "ssh://";
  const u = parseRemoteURL(h, scheme, sshForm);
  let user = "";
  if (u.hasUser) {
    if (u.hasPassword) {
      throw hostError(scheme, "the value must not have a password; ssh uses your SSH key");
    }
    user = u.username;
    if (!validSSHUser(user)) {
      throw hostError(scheme, `the user must be 1 to ${maxSSHUser} letters, digits or ._+- characters, and must not start with -`);
    }
  }
  const hostname = checkHostname(u, scheme);
  const port = u.port;
  if (port !== "" && !validPort(port)) {
    throw hostError(scheme, "the port must be a number from 1 to 65535");
  }
  let socket = "";
  if (u.path !== "" && u.path !== "/") {
    if (!validRemotePath(u.path)) {
      throw hostError(
        scheme,
        `the socket must be an absolute path of at most ${maxRemotePath} bytes with only letters, digits and ._/+,:=@- characters`,
      );
    }
    socket = u.path;
  }
  return { kind: "ssh", socket, user, hostname, port };
}

// parseTCPHost reads tcp://host:port.
export function parseTCPHost(h: string): DaemonHost {
  const scheme = "tcp://";
  const u = parseRemoteURL(h, scheme, tcpForm);
  if (u.hasUser) {
    throw hostError(scheme, "the value must not have a user; the client certificate and the token identify you");
  }
  if (u.path !== "" && u.path !== "/") {
    throw hostError(scheme, `the value must not have a path; use ${tcpForm}`);
  }
  const hostname = checkHostname(u, scheme);
  const port = u.port;
  if (port === "") {
    throw hostError(scheme, `the value has no port; use ${tcpForm}`);
  }
  if (!validPort(port)) {
    throw hostError(scheme, "the port must be a number from 1 to 65535");
  }
  return { kind: "tcp", socket: "", user: "", hostname, port };
}

// checkHostname checks the host name of a remote host: a DNS name, a name
// from the configuration of ssh, an IPv4 address or an IPv6 address in
// brackets. A name that starts with "-" is refused, because ssh can read
// it as an option.
function checkHostname(u: RemoteURL, scheme: string): string {
  const name = u.hostname;
  if (u.host.startsWith("[")) {
    if (!isIPv6(name)) {
      throw hostError(scheme, "the address in brackets must be an IPv6 address with no zone");
    }
    return name;
  }
  const bad = `the host name must be 1 to ${maxHostname} letters, digits or ._- characters, and must not start with - or .`;
  if (name.length > maxHostname || name[0] === "-" || name[0] === ".") {
    throw hostError(scheme, bad);
  }
  if (!/^[A-Za-z0-9._-]+$/.test(name)) {
    throw hostError(scheme, bad);
  }
  return name;
}

function validSSHUser(s: string): boolean {
  return s !== "" && s.length <= maxSSHUser && s[0] !== "-" && /^[A-Za-z0-9._+-]+$/.test(s);
}

function validPort(s: string): boolean {
  if (s === "" || s.length > 5 || s[0] === "0" || !/^[0-9]+$/.test(s)) {
    return false;
  }
  const n = Number(s);
  return n >= 1 && n <= 65535;
}

// validRemotePath checks the path of the remote socket. ssh gives it to a
// shell on the server, so it has only characters that a shell does not
// change.
function validRemotePath(p: string): boolean {
  return p.startsWith("/") && Buffer.byteLength(p) <= maxRemotePath && shellSafe(p);
}

// shellSafe tells if a shell on the server reads s as one word with no
// change: letters, digits and ._/+,:=@- only.
function shellSafe(s: string): boolean {
  return /^[A-Za-z0-9._/+,:=@-]*$/.test(s);
}

// isIPv6 tells if s is an IPv6 address with no zone, with the rules of
// Go's netip.ParseAddr. An IPv4 address is not an IPv6 address.
export function isIPv6(s: string): boolean {
  const first = s.search(/[.:%]/);
  if (first < 0 || s[first] !== ":") {
    return false;
  }
  return parseIPv6(s);
}

// isIPLiteral tells if s is an address that Go's net/url accepts in
// brackets: an IPv6 address, with an optional zone after "%" that is not
// empty.
function isIPLiteral(s: string): boolean {
  const first = s.search(/[.:%]/);
  if (first < 0 || s[first] !== ":") {
    return false;
  }
  const pct = s.indexOf("%");
  if (pct < 0) {
    return parseIPv6(s);
  }
  return pct < s.length - 1 && parseIPv6(s.slice(0, pct));
}

function hexValue(c: string): number {
  if (c >= "0" && c <= "9") {
    return c.charCodeAt(0) - 48;
  }
  if (c >= "a" && c <= "f") {
    return c.charCodeAt(0) - 87;
  }
  if (c >= "A" && c <= "F") {
    return c.charCodeAt(0) - 55;
  }
  return -1;
}

// parseIPv6 is the IPv6 parser of Go's netip package, with no zone.
function parseIPv6(input: string): boolean {
  let s = input;
  let ellipsis = -1;
  if (s.length >= 2 && s[0] === ":" && s[1] === ":") {
    ellipsis = 0;
    s = s.slice(2);
    if (s.length === 0) {
      return true;
    }
  }
  let i = 0;
  while (i < 16) {
    let off = 0;
    for (; off < s.length; off++) {
      if (hexValue(s[off]) < 0) {
        break;
      }
      if (off > 3) {
        return false;
      }
    }
    if (off === 0) {
      return false;
    }
    if (off < s.length && s[off] === ".") {
      if (ellipsis < 0 && i !== 12) {
        return false;
      }
      if (i + 4 > 16) {
        return false;
      }
      if (!parseIPv4Fields(s)) {
        return false;
      }
      s = "";
      i += 4;
      break;
    }
    i += 2;
    s = s.slice(off);
    if (s.length === 0) {
      break;
    }
    if (s[0] !== ":" || s.length === 1) {
      return false;
    }
    s = s.slice(1);
    if (s[0] === ":") {
      if (ellipsis >= 0) {
        return false;
      }
      ellipsis = i;
      s = s.slice(1);
      if (s.length === 0) {
        break;
      }
    }
  }
  if (s.length !== 0) {
    return false;
  }
  if (i < 16) {
    return ellipsis >= 0;
  }
  return ellipsis < 0;
}

// parseIPv4Fields is the parser of an IPv4 address at the end of an IPv6
// address in Go's netip package.
function parseIPv4Fields(s: string): boolean {
  let val = 0;
  let pos = 0;
  let digits = 0;
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (c >= "0" && c <= "9") {
      if (digits === 1 && val === 0) {
        return false;
      }
      val = val * 10 + (c.charCodeAt(0) - 48);
      digits++;
      if (val > 255) {
        return false;
      }
    } else if (c === ".") {
      if (i === 0 || i === s.length - 1 || s[i - 1] === ".") {
        return false;
      }
      if (pos === 3) {
        return false;
      }
      pos++;
      val = 0;
      digits = 0;
    } else {
      return false;
    }
  }
  return pos >= 3;
}

// urlHost returns host[:port], with brackets for an IPv6 address.
export function urlHost(host: string, port: string): string {
  const h = host.includes(":") ? `[${host}]` : host;
  return port === "" ? h : `${h}:${port}`;
}

// hostForMessage quotes a host value of an unknown form for an error
// message. A value with an "@" can have a password, so the message leaves
// it out.
function hostForMessage(h: string): string {
  if (h.includes("@")) {
    return "value";
  }
  return goQuote(cleanText(h, 200));
}
