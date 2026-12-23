// This file has the transport of an ssh:// host. For each HTTP connection,
// the client runs the ssh program of the system with the command "sandpit
// system dial-stdio" on the server. dial-stdio joins its stdin and its
// stdout to the remote socket of the daemon. The client sends HTTP over
// the stdin and the stdout of ssh. The rules follow the Go SDK
// (pkg/client/transport_ssh.go).

import { spawn, type ChildProcess } from "node:child_process";
import type { Socket } from "node:net";
import { Duplex } from "node:stream";
import { Client, Pool, type Dispatcher, type buildConnector } from "undici";
import { UnreachableError } from "./errors.js";
import { dialStdioArgs, formatHost, type DaemonHost } from "./host.js";
import { cleanLines, cleanText, goQuote } from "./text.js";

/** The ssh program when the sshCommand option and SANDPIT_SSH_COMMAND are not set. */
export const DEFAULT_SSH_COMMAND = "ssh";

/** The largest number of ssh processes of one client. */
export const MAX_SSH_CONNECTIONS = 4;

/** The size of the end of the stderr of ssh that the client keeps for an error, in bytes. */
export const SSH_STDERR_TAIL = 64 * 1024;

/**
 * How long the client waits for ssh to exit after the end of its output,
 * or after the end of the connection before it stops ssh, in milliseconds.
 */
export const SSH_EXIT_WAIT = 2_000;

/** The longest wait for a free ssh process, in milliseconds. */
export const SSH_SLOT_WAIT = 30_000;

/** The longest path of the ssh program, in bytes. */
export const MAX_SSH_COMMAND = 4096;

// The longest line of stderr in the message of an SSHError, in bytes.
const maxSSHErrorLine = 300;

// The time that an idle connection stays open, in milliseconds, as in
// transport.ts. The value is here to keep the modules apart.
const idleTimeout = 30_000;

// The base URL of the API on a local socket or over ssh, as in transport.ts.
const baseURL = "http://sandpitd";

/**
 * checkSSHCommand throws a TypeError when the path of the ssh program is
 * longer than 4096 bytes or has a control character. The path is one
 * program with no arguments: the client never splits it and never runs a
 * shell.
 */
export function checkSSHCommand(path: string): void {
  if (path === "") {
    throw new TypeError("the path of the ssh program is empty");
  }
  if (Buffer.byteLength(path) > MAX_SSH_COMMAND) {
    throw new TypeError("the path of the ssh program is too long");
  }
  for (let i = 0; i < path.length; i++) {
    const c = path.charCodeAt(i);
    if (c < 0x20 || c === 0x7f) {
      throw new TypeError("the path of the ssh program has a control character");
    }
  }
}

/**
 * SSHError tells that ssh stopped before the daemon answered: ssh cannot
 * connect or log in to the server, or "sandpit system dial-stdio" failed
 * on the server. An UnreachableError holds it as its cause.
 */
export class SSHError extends Error {
  /**
   * The exit code of ssh, or -1 when ssh did not exit with a code. ssh
   * exits with 255 when it cannot connect or log in.
   */
  readonly exitCode: number;
  /**
   * The end of the stderr of ssh (at most 64 KiB). Each control character
   * other than a line break and a tab is a space.
   */
  readonly stderr: string;
  /** What to do for a known problem, or "". */
  readonly hint: string;

  constructor(exitCode: number, stderr: string) {
    const text = cleanLines(stderr, SSH_STDERR_TAIL);
    let msg = exitCode >= 0 ? `ssh exited with code ${exitCode}` : "ssh closed the connection";
    const line = lastLine(text);
    if (line !== "") {
      msg += ": " + cleanText(line, maxSSHErrorLine);
    }
    super(msg);
    this.name = "SSHError";
    this.exitCode = exitCode;
    this.stderr = text;
    this.hint = sshHint(exitCode, text);
  }
}

// sshHint tells what to do for a known problem of ssh, or returns "".
function sshHint(exitCode: number, stderr: string): string {
  if (stderr.includes("Host key verification failed")) {
    return "Connect to the server once with ssh, and check and accept its host key. Sandpit runs ssh with BatchMode=yes, so ssh cannot ask.";
  }
  if (stderr.includes("Permission denied")) {
    return "Add your SSH key to the SSH agent with ssh-add, or set the key for the server in ~/.ssh/config. Sandpit runs ssh with BatchMode=yes, so ssh cannot ask for a password.";
  }
  if (stderr.includes("command not found") || stderr.includes("sandpit: not found") || exitCode === 127) {
    return "Install Sandpit on the server. Make sure that sandpit is in the PATH of a non-interactive SSH session.";
  }
  if (stderr.includes("Could not resolve hostname")) {
    return "Check the host name, or add the host to ~/.ssh/config.";
  }
  return "";
}

// lastLine returns the last line of s that is not empty.
function lastLine(s: string): string {
  const t = s.replace(/[ \t\r\n]+$/, "");
  const i = t.lastIndexOf("\n");
  return (i >= 0 ? t.slice(i + 1) : t).trim();
}

// SSHStartError tells that the client cannot start the ssh program. It
// has no errno code, so that the UnreachableError shows its own text.
class SSHStartError extends Error {
  constructor(command: string, cause: unknown) {
    const code = (cause as NodeJS.ErrnoException | undefined)?.code;
    let text: string;
    if (code === "ENOENT") {
      text = `${goQuote(command)} is not in PATH, or the file does not exist`;
    } else if (code === "EACCES") {
      text = `${goQuote(command)}: permission denied`;
    } else {
      text = cause instanceof Error ? cause.message : String(cause);
    }
    super(`cannot start the ssh program: ${text}`, { cause });
    this.name = "SSHStartError";
  }
}

// TailBuffer keeps the last max bytes that are written to it.
class TailBuffer {
  #chunks: Buffer[] = [];
  #size = 0;
  readonly #max: number;

  constructor(max: number) {
    this.#max = max;
  }

  write(b: Buffer): void {
    if (b.length >= this.#max) {
      this.#chunks = [Buffer.from(b.subarray(b.length - this.#max))];
      this.#size = this.#max;
      return;
    }
    this.#chunks.push(b);
    this.#size += b.length;
    while (this.#size > this.#max) {
      const first = this.#chunks[0];
      const over = this.#size - this.#max;
      if (first.length <= over) {
        this.#chunks.shift();
        this.#size -= first.length;
      } else {
        this.#chunks[0] = first.subarray(over);
        this.#size -= over;
      }
    }
  }

  toString(): string {
    return Buffer.concat(this.#chunks, this.#size).toString("utf8");
  }
}

// A stream of a child process: the stdio streams are net.Socket values,
// which have ref and unref.
type RefStream = { ref?: () => unknown; unref?: () => unknown };

/** The settings of startSSH. */
export interface SSHProcessOptions {
  /** The path of the ssh program. */
  command: string;
  /** The arguments of ssh, from dialStdioArgs. */
  args: string[];
  /** The daemon host for the errors, for example "ssh://me@server". */
  display: string;
  /** The platform. The default is process.platform. */
  platform?: NodeJS.Platform;
  /** A function that runs once, when ssh has exited. */
  onExit?: () => void;
}

/**
 * SSHConnection is a connection over the stdin and the stdout of one ssh
 * process. When the output ends before the daemon sent a byte, or when
 * ssh exits with 255, the stream fails with an UnreachableError that holds
 * an SSHError. When the stream ends, the client closes the pipes. ssh then
 * gets the end of its input and exits. If it does not exit within 2
 * seconds, the client stops it, and on Unix also the other processes of
 * its process group.
 */
export class SSHConnection extends Duplex {
  readonly #child: ChildProcess;
  readonly #display: string;
  readonly #platform: NodeJS.Platform;
  readonly #stderr = new TailBuffer(SSH_STDERR_TAIL);
  readonly #closed: Promise<void>;
  #exitCode: number | undefined;
  #done = false;
  #readAny = false;
  #closing = false;
  #killTimer: NodeJS.Timeout | undefined;

  private constructor(child: ChildProcess, o: SSHProcessOptions) {
    super({ allowHalfOpen: false });
    this.#child = child;
    this.#display = o.display;
    this.#platform = o.platform ?? process.platform;
    const stdin = child.stdin!;
    const stdout = child.stdout!;
    const stderr = child.stderr!;
    // The callbacks of the writes and the end of stdout report the errors
    // of the pipes. A listener stops an error event from crashing the
    // process.
    stdin.on("error", () => undefined);
    stderr.on("error", () => undefined);
    stderr.on("data", (b: Buffer) => this.#stderr.write(b));
    stdout.on("data", (b: Buffer) => {
      this.#readAny = true;
      if (!this.push(b)) {
        stdout.pause();
      }
    });
    stdout.on("end", () => void this.#outputEnded());
    stdout.on("error", () => void this.#outputEnded());
    child.once("exit", (code) => {
      this.#exitCode = code ?? -1;
      if (this.#killTimer !== undefined) {
        clearTimeout(this.#killTimer);
      }
      o.onExit?.();
    });
    this.#closed = new Promise((resolve) =>
      child.once("close", () => {
        this.#done = true;
        resolve();
      }),
    );
  }

  /**
   * start runs ssh, and returns the connection over its stdin and its
   * stdout. A program that does not start gives an UnreachableError.
   */
  static start(o: SSHProcessOptions): Promise<SSHConnection> {
    const platform = o.platform ?? process.platform;
    let child: ChildProcess;
    try {
      child = spawn(o.command, o.args, {
        stdio: ["pipe", "pipe", "pipe"],
        // On Unix, ssh gets its own process group, so that the client can
        // stop it with the processes that a wrapper started.
        detached: platform !== "win32",
        windowsHide: true,
        shell: false,
      });
    } catch (err) {
      o.onExit?.();
      return Promise.reject(new UnreachableError(o.display, new SSHStartError(o.command, err)));
    }
    return new Promise((resolve, reject) => {
      const onError = (err: Error): void => {
        child.off("spawn", onSpawn);
        child.stdin?.destroy();
        child.stdout?.destroy();
        child.stderr?.destroy();
        o.onExit?.();
        reject(new UnreachableError(o.display, new SSHStartError(o.command, err)));
      };
      const onSpawn = (): void => {
        child.off("error", onError);
        // A later error event (for example a failed kill) has no use.
        child.on("error", () => undefined);
        resolve(new SSHConnection(child, o));
      };
      child.once("error", onError);
      child.once("spawn", onSpawn);
    });
  }

  /** The process ID of ssh. */
  get pid(): number | undefined {
    return this.#child.pid;
  }

  override _read(): void {
    this.#child.stdout?.resume();
  }

  override _write(chunk: Buffer, _enc: BufferEncoding, cb: (err?: Error | null) => void): void {
    this.#child.stdin!.write(chunk, (err) => {
      if (!err) {
        cb();
        return;
      }
      if (this.#closing) {
        cb(err);
        return;
      }
      // ssh closed its stdin: it stopped, or it cannot connect.
      void this.#exitError(true).then((e) => cb(e ?? err));
    });
  }

  override _final(cb: (err?: Error | null) => void): void {
    this.#child.stdin!.end();
    cb();
  }

  override _destroy(err: Error | null, cb: (err?: Error | null) => void): void {
    this.#closing = true;
    this.#child.stdin?.destroy();
    this.#child.stdout?.destroy();
    if (this.#exitCode === undefined) {
      this.#killTimer = setTimeout(() => this.#kill(), SSH_EXIT_WAIT);
      this.#killTimer.unref();
    }
    cb(err);
  }

  /** ref keeps the Node.js process alive while ssh runs. */
  ref(): this {
    this.#child.ref();
    for (const s of [this.#child.stdin, this.#child.stdout, this.#child.stderr]) {
      (s as RefStream | null)?.ref?.();
    }
    return this;
  }

  /** unref lets the Node.js process exit while ssh runs. */
  unref(): this {
    this.#child.unref();
    for (const s of [this.#child.stdin, this.#child.stdout, this.#child.stderr]) {
      (s as RefStream | null)?.unref?.();
    }
    return this;
  }

  // #outputEnded handles the end of the output of ssh.
  async #outputEnded(): Promise<void> {
    if (this.#closing || this.destroyed) {
      return;
    }
    const e = await this.#exitError(!this.#readAny);
    if (this.destroyed) {
      return;
    }
    if (e) {
      this.destroy(e);
    } else {
      this.push(null);
    }
  }

  // #exitError waits a short time for ssh to exit. It returns the error of
  // ssh when early is true (the connection broke before the daemon
  // answered) or when ssh exited with 255, and undefined for a normal end.
  async #exitError(early: boolean): Promise<UnreachableError | undefined> {
    if (!this.#done) {
      let timer: NodeJS.Timeout | undefined;
      await Promise.race([
        this.#closed,
        new Promise<void>((resolve) => {
          timer = setTimeout(resolve, SSH_EXIT_WAIT);
        }),
      ]);
      clearTimeout(timer);
    }
    const code = this.#exitCode;
    if (code === undefined) {
      return early ? new UnreachableError(this.#display, new SSHError(-1, this.#stderr.toString())) : undefined;
    }
    if (!early && code !== 255) {
      return undefined;
    }
    return new UnreachableError(this.#display, new SSHError(code, this.#stderr.toString()));
  }

  // #kill stops ssh and, on Unix, each other process of its process group.
  #kill(): void {
    const pid = this.#child.pid;
    if (this.#platform !== "win32" && pid !== undefined) {
      try {
        // The process group has the ID of the ssh process (detached).
        process.kill(-pid, "SIGKILL");
      } catch {
        // The group is gone.
      }
    }
    try {
      this.#child.kill("SIGKILL");
    } catch {
      // The process is gone.
    }
  }
}

// Slots counts the ssh processes that run. It hands a free slot to the
// waiters in order.
class Slots {
  #free: number;
  readonly #waiters: Array<(ok: boolean) => void> = [];

  constructor(n: number) {
    this.#free = n;
  }

  tryTake(): boolean {
    if (this.#free > 0) {
      this.#free--;
      return true;
    }
    return false;
  }

  take(timeout: number): Promise<boolean> {
    if (this.tryTake()) {
      return Promise.resolve(true);
    }
    return new Promise((resolve) => {
      const waiter = (ok: boolean): void => {
        clearTimeout(timer);
        resolve(ok);
      };
      const timer = setTimeout(() => {
        const i = this.#waiters.indexOf(waiter);
        if (i >= 0) {
          this.#waiters.splice(i, 1);
        }
        resolve(false);
      }, timeout);
      timer.unref();
      this.#waiters.push(waiter);
    });
  }

  release(): void {
    const next = this.#waiters.shift();
    if (next) {
      next(true);
    } else {
      this.#free++;
    }
  }
}

/** The settings of createSSHDispatcher. */
export interface SSHDispatcherOptions {
  /**
   * The path of the ssh program. A name with no path separator is looked
   * up in PATH. The default is "ssh".
   */
  command?: string;
  /** The platform. The default is process.platform. */
  platform?: NodeJS.Platform;
}

// A client of the pool and its connection.
interface PoolClient {
  client: Client;
  conn: SSHConnection | undefined;
}

/**
 * createSSHDispatcher returns the undici dispatcher of an ssh:// host. Each
 * connection is a new ssh process, with the arguments of dialStdioArgs. At
 * most 4 ssh processes run for one dispatcher, also for the WebSocket
 * connections of attach and dialSSH. When all 4 run, a new connection
 * first closes the idle connections, then waits at most 30 seconds for a
 * free process.
 */
export function createSSHDispatcher(h: DaemonHost, o: SSHDispatcherOptions = {}): Dispatcher {
  const command = o.command ?? DEFAULT_SSH_COMMAND;
  checkSSHCommand(command);
  const args = dialStdioArgs(h);
  const display = formatHost(h);
  const slots = new Slots(MAX_SSH_CONNECTIONS);
  const clients = new Set<PoolClient>();

  // closeIdle stops the ssh processes of the idle connections, so that
  // their slots become free.
  const closeIdle = (): void => {
    for (const pc of clients) {
      const s = pc.client.stats;
      if (pc.conn && !pc.conn.destroyed && s.connected && s.running === 0 && s.pending === 0) {
        pc.conn.destroy();
      }
    }
  };

  const dial = (pc: PoolClient, cb: buildConnector.Callback): void => {
    const start = (): void => {
      SSHConnection.start({ command, args, display, platform: o.platform, onExit: () => slots.release() }).then(
        (conn) => {
          pc.conn = conn;
          conn.once("close", () => {
            if (pc.conn === conn) {
              pc.conn = undefined;
            }
          });
          // undici uses only the methods of a Duplex stream.
          cb(null, conn as unknown as Socket);
        },
        (err: unknown) => cb(err as Error, null),
      );
    };
    if (slots.tryTake()) {
      start();
      return;
    }
    // Idle connections can hold the slots: close them, and wait for a
    // free slot.
    closeIdle();
    void slots.take(SSH_SLOT_WAIT).then((ok) => {
      if (ok) {
        start();
      } else {
        cb(
          new UnreachableError(display, new Error(`all ${MAX_SSH_CONNECTIONS} ssh connections of the client are in use`)),
          null,
        );
      }
    });
  };

  return new Pool(baseURL, {
    connections: MAX_SSH_CONNECTIONS,
    keepAliveTimeout: idleTimeout,
    keepAliveMaxTimeout: idleTimeout,
    // A stream, an attach session or a long request has no time limit,
    // as in the Go SDK. Use an AbortSignal to stop a request.
    headersTimeout: 0,
    bodyTimeout: 0,
    factory: (origin: URL, opts: object) => {
      const pc: PoolClient = { client: undefined as unknown as Client, conn: undefined };
      pc.client = new Client(origin, {
        ...(opts as Client.Options),
        connect: (_opts, cb) => dial(pc, cb),
      });
      clients.add(pc);
      // After a failed connection, the pool drops the client and makes a
      // new one: drop it here too, so that the set does not grow.
      pc.client.on("connectionError", () => clients.delete(pc));
      return pc.client;
    },
  });
}
