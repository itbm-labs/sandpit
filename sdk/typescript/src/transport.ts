// This file selects the daemon and makes the connections to it: a Unix
// socket, a named pipe on Windows, mutual TLS 1.3 for a tcp:// host, or
// the ssh program for an ssh:// host (see transport-ssh.ts).

import { statSync } from "node:fs";
import { Agent, buildConnector, type Dispatcher } from "undici";
import { ForeignDaemonError, HostError, UnreachableError } from "./errors.js";
import { formatHost, parseHost, urlHost, type DaemonHost } from "./host.js";
import { checkRuntimeDir, defaultSocket, runtimeDir, type PathEnv } from "./paths.js";
import { trimSpace } from "./text.js";
import type { TLSOptions } from "./tls.js";
import { createSSHDispatcher } from "./transport-ssh.js";

/** The time limit of a connection to a local socket, in milliseconds. */
export const LOCAL_DIAL_TIMEOUT = 5_000;

/**
 * The time limit of a TLS connection to a tcp:// host, with the TLS
 * handshake, in milliseconds.
 */
export const TLS_DIAL_TIMEOUT = 15_000;

/** The time that an idle connection stays open, in milliseconds. */
export const IDLE_TIMEOUT = 30_000;

/** The base URL of the API on a local socket: the transport ignores the host name. */
export const LOCAL_BASE_URL = "http://sandpitd";

/**
 * resolveHost selects the daemon for a host value. An empty value selects
 * the local daemon: the socket in the runtime folder, or the named pipe of
 * the user on Windows (see defaultSocket). Then resolveHost checks the
 * runtime folder (see checkRuntimeDir). Another value must have one of
 * the forms of parseHost: unix://, an absolute path, npipe:// (Windows),
 * ssh:// or tcp://.
 *
 * resolveHost does not connect to the daemon.
 */
export function resolveHost(host = "", o: PathEnv = {}): DaemonHost {
  if (trimSpace(host) === "") {
    checkRuntimeDir(runtimeDir(o), o);
    return { kind: "local", socket: defaultSocket(o), user: "", hostname: "", port: "" };
  }
  return parseHost(host, { platform: o.platform });
}

/**
 * baseURL returns the URL of the API for a host, with no path:
 * "http://sandpitd" for a local socket, and "https://host:port" for a
 * tcp:// host.
 */
export function baseURL(h: DaemonHost): string {
  return h.kind === "tcp" ? `https://${urlHost(h.hostname, h.port)}` : LOCAL_BASE_URL;
}

/** The settings of createDispatcher. */
export interface DispatcherOptions {
  /** The TLS settings. A tcp:// host needs them. */
  tls?: TLSOptions;
  /**
   * The user ID that may own the socket of a local daemon, as well as
   * root. The default is the user of this process. The value has no effect
   * on Windows.
   */
  uid?: number;
  /** The platform. The default is process.platform. */
  platform?: NodeJS.Platform;
  /**
   * The path of the ssh program for an ssh:// host, for example a wrapper
   * or a test program. The value is one program, with no arguments: the
   * client never splits it and never runs a shell. A name with no path
   * separator is looked up in PATH. The default is "ssh".
   */
  sshCommand?: string;
}

/**
 * createDispatcher returns the undici dispatcher that sends each request
 * to the daemon of h, whatever the host in the URL of the request.
 *
 * For a Unix socket, it checks the owner of the socket file before each
 * connection: this user or root. Node.js cannot read the credentials of
 * the process at the other end of a Unix socket, so this check is weaker
 * than the peer check of the Go SDK. Use a socket in a folder that only
 * you can write to. On Windows, Node.js cannot check the process of a
 * named pipe.
 *
 * For a tcp:// host, it uses TLS 1.3 only, with the client certificate of
 * tls, and it checks the server certificate.
 *
 * For an ssh:// host, each connection is a new process of the ssh program
 * of the system, with the arguments of dialStdioArgs and no shell (see
 * createSSHDispatcher). At most 4 ssh processes run for one dispatcher.
 */
export function createDispatcher(h: DaemonHost, o: DispatcherOptions = {}): Dispatcher {
  let connect: buildConnector.connector;
  switch (h.kind) {
    case "local":
      connect = localConnector(h.socket, ownerCheck(o));
      break;
    case "tcp":
      if (!o.tls) {
        throw new HostError(
          "a tcp:// daemon host needs a client certificate: use the tlsBundle or the tls option, or SANDPIT_TLS_BUNDLE",
        );
      }
      connect = tlsConnector(h, o.tls);
      break;
    case "ssh":
      return withoutBrowserHeaders(createSSHDispatcher(h, { command: o.sshCommand, platform: o.platform }));
  }
  return withoutBrowserHeaders(
    new Agent({
      connect,
      keepAliveTimeout: IDLE_TIMEOUT,
      keepAliveMaxTimeout: IDLE_TIMEOUT,
      // A stream, an attach session or a long request has no time limit,
      // as in the Go SDK. Use an AbortSignal to stop a request.
      headersTimeout: 0,
      bodyTimeout: 0,
    }),
  );
}

// The dispatchers that withoutBrowserHeaders made.
const noBrowserHeaders = new WeakSet<Dispatcher>();

/**
 * isBrowserHeader tells if name is a request header of a web browser: Origin
 * or a Sec-Fetch-* header. The daemon refuses a request with one of these
 * headers (403 forbidden).
 */
export function isBrowserHeader(name: string): boolean {
  const n = name.toLowerCase();
  return n === "origin" || n.startsWith("sec-fetch-");
}

/**
 * stripBrowserHeaders returns the request headers h with no Origin header
 * and no Sec-Fetch-* header. It accepts each form of the headers of an
 * undici dispatch: a flat array, an iterable of pairs or an object. It
 * returns h when h has none of these headers.
 */
export function stripBrowserHeaders(h: Dispatcher.DispatchOptions["headers"]): Dispatcher.DispatchOptions["headers"] {
  if (h === null || h === undefined) {
    return h;
  }
  if (Array.isArray(h)) {
    const flat = h as string[];
    // undici refuses an array with an odd length: keep it for that error.
    if (flat.length % 2 !== 0 || !flat.some((v, i) => i % 2 === 0 && isBrowserHeader(String(v)))) {
      return h;
    }
    const out: string[] = [];
    for (let i = 0; i + 1 < flat.length; i += 2) {
      if (!isBrowserHeader(String(flat[i]))) {
        out.push(flat[i], flat[i + 1]);
      }
    }
    return out;
  }
  if (typeof (h as Iterable<unknown>)[Symbol.iterator] === "function") {
    const pairs: [string, string | string[] | undefined][] = [];
    for (const pair of h as Iterable<[string, string | string[] | undefined]>) {
      if (!Array.isArray(pair) || !isBrowserHeader(String(pair[0]))) {
        pairs.push(pair);
      }
    }
    // An array of pairs is not a flat array: give an iterable that is not an array.
    return { [Symbol.iterator]: () => pairs[Symbol.iterator]() };
  }
  const obj = h as Record<string, string | string[] | undefined>;
  const keys = Object.keys(obj);
  if (!keys.some(isBrowserHeader)) {
    return h;
  }
  // An object with no prototype keeps a header with the name __proto__.
  const out: Record<string, string | string[] | undefined> = Object.create(null) as Record<string, string | string[] | undefined>;
  for (const k of keys) {
    if (!isBrowserHeader(k)) {
      out[k] = obj[k];
    }
  }
  return out as Dispatcher.DispatchOptions["headers"];
}

/**
 * withoutBrowserHeaders returns a dispatcher that sends each request through
 * d with no Origin header and no Sec-Fetch-* header (see
 * stripBrowserHeaders). The daemon refuses the requests of web browsers,
 * and the fetch of undici adds Sec-Fetch-Mode to each request. The
 * returned dispatcher uses the connections of d: when you close one of
 * them, you close d. withoutBrowserHeaders returns d when d is a
 * dispatcher that it made.
 */
export function withoutBrowserHeaders(d: Dispatcher): Dispatcher {
  if (noBrowserHeaders.has(d)) {
    return d;
  }
  const out = d.compose(
    (dispatch) => (opts, handler) => dispatch({ ...opts, headers: stripBrowserHeaders(opts.headers) }, handler),
  );
  noBrowserHeaders.add(out);
  return out;
}

// ownerCheck returns the user ID for the owner check of a local socket,
// or undefined when there is no check (Windows).
function ownerCheck(o: DispatcherOptions): number | undefined {
  if ((o.platform ?? process.platform) === "win32") {
    return undefined;
  }
  if (o.uid !== undefined) {
    return o.uid;
  }
  return typeof process.getuid === "function" ? process.getuid() : undefined;
}

/**
 * checkSocketOwner throws a ForeignDaemonError when the socket file at path
 * belongs to a user other than uid and root. A socket that does not exist
 * passes: the connection then fails.
 */
export function checkSocketOwner(path: string, uid: number): void {
  let owner: number;
  try {
    owner = statSync(path).uid;
  } catch {
    return;
  }
  if (owner !== uid && owner !== 0) {
    throw new ForeignDaemonError(path, owner);
  }
}

// localConnector connects to the Unix socket or the named pipe socket.
function localConnector(socket: string, uid: number | undefined): buildConnector.connector {
  const base = buildConnector({ socketPath: socket, timeout: LOCAL_DIAL_TIMEOUT });
  return (opts, cb) => {
    if (uid !== undefined) {
      try {
        checkSocketOwner(socket, uid);
      } catch (err) {
        cb(new UnreachableError(socket, err), null);
        return;
      }
    }
    base({ ...opts, protocol: "http:", socketPath: socket }, (...args) => {
      if (args[0]) {
        cb(new UnreachableError(socket, args[0]), null);
      } else {
        cb(null, args[1]);
      }
    });
  };
}

// tlsConnector connects to a tcp:// host with mutual TLS 1.3. It always
// connects to the address of h, whatever the URL of the request.
function tlsConnector(h: DaemonHost, t: TLSOptions): buildConnector.connector {
  const base = buildConnector({
    ca: t.ca,
    cert: t.cert,
    key: t.key,
    minVersion: "TLSv1.3",
    maxVersion: "TLSv1.3",
    rejectUnauthorized: true,
    timeout: TLS_DIAL_TIMEOUT,
  });
  const display = formatHost(h);
  const host = urlHost(h.hostname, h.port);
  return (opts, cb) => {
    base(
      {
        ...opts,
        protocol: "https:",
        hostname: h.hostname,
        host,
        port: h.port,
        servername: t.servername,
      },
      (...args) => {
        if (args[0]) {
          cb(new UnreachableError(display, args[0]), null);
        } else {
          cb(null, args[1]);
        }
      },
    );
  };
}
