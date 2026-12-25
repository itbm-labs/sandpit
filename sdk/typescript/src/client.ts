// This file has the client of the daemon API: the class Sandpit, with a
// typed helper for each JSON operation. The helpers follow the helpers of
// the Go SDK (package pkg/client).

import { randomBytes } from "node:crypto";
import createClient, { type Client } from "openapi-fetch";
import {
  fetch as undiciFetch,
  Headers,
  Request as UndiciRequest,
  Response as UndiciResponse,
  type Dispatcher,
  type RequestInit,
} from "undici";
import { RequestError, errorFromAnswer, errorFromOperation } from "./errors.js";
import type { operations as Operations, paths } from "./generated/schema.js";
import type {
  AgentAdd,
  AgentInfo,
  AgentUpdate,
  Approval,
  ApprovalAnswer,
  Budget,
  BudgetStatus,
  BuildCacheClear,
  Checkpoint,
  CheckpointCreate,
  CheckpointDiff,
  CheckpointPart,
  CheckpointRestore,
  CustomSecretSpec,
  DaemonSettings,
  DaemonSettingsUpdate,
  DiskUsage,
  DriverPlugin,
  EventSink,
  EventSinkCredential,
  Exec,
  ExecCreate,
  Health,
  GuardAlert,
  GuardChange,
  HistoryEntry,
  HostMount,
  Kit,
  KitGrant,
  KitGrantRequest,
  KitInspectRequest,
  KitInspection,
  LogLevel,
  McpLoginRequest,
  McpServer,
  McpServerSpec,
  ModelCheck,
  ModelCheckResult,
  NetworkConnection,
  NetworkRecord,
  Operation,
  OrgPolicy,
  PackageCache,
  Policy,
  PolicyCheckRequest,
  PolicyCheckResult,
  PolicyGroup,
  PolicyRule,
  PolicyRuleCreate,
  PolicyUpdate,
  Port,
  ReloadResult,
  RemoteAccess,
  ReviewApply,
  ReviewApplyResult,
  ReviewDiff,
  ReviewExpect,
  ReviewPatch,
  Sandbox,
  SandboxBranch,
  SandboxBranchCreate,
  SandboxBundleManifest,
  SandboxCreate,
  SandboxDisplay,
  SandboxFork,
  SandboxImportCheck,
  SandboxImportPlan,
  SandboxKit,
  SandboxLogSource,
  SandboxMcp,
  SandboxRecreate,
  SandboxUpdate,
  Secret,
  SecretHelper,
  SecretHelperKey,
  SecretHelperRef,
  SecretLoginRequest,
  SecretVerification,
  Service,
  SettingsChange,
  SettingsChangeResult,
  SettingsList,
  Skill,
  SkillScope,
  SSHEndpoint,
  SystemInfo,
  Task,
  TaskCreate,
  TaskPick,
  Template,
  TemplatePruneResult,
  TemplateSave,
  TLSClientBundle,
  TLSClientCreate,
  Token,
  TokenCreate,
  TokenCreated,
  UsageReport,
  Volume,
} from "./generated/types.js";
import type { Duplex } from "node:stream";
import { AttachSession, MAX_ATTACH_FRAME, type AttachOptions } from "./attach.js";
import { EventStream, type EventFilter } from "./events.js";
import { filesPath, type CopyFromOptions } from "./files.js";
import { formatHost, type DaemonHost } from "./host.js";
import {
  MAX_ERROR_BODY,
  checkPathSegments,
  okStream,
  readBody,
  readError,
  readStream,
  retryable,
  sameOrigin,
  sleep,
  transportError,
  withQuery,
} from "./http.js";
import { LogStream } from "./logs.js";
import type { PathEnv } from "./paths.js";
import { goQuote, trimSpace } from "./text.js";
import { checkTLSOptions, checkToken, readTLSBundle, tlsOptionsFromBundle, type TLSOptions } from "./tls.js";
import { baseURL, createDispatcher, resolveHost, withoutBrowserHeaders } from "./transport.js";
import { DisplayStream, MAX_DISPLAY_MESSAGE } from "./display.js";
import { MAX_PORT_MESSAGE, PortStream } from "./port.js";
import { MAX_SSH_MESSAGE, SSHStream } from "./ssh.js";
import { VERSION } from "./version.js";
import { WebSocketConnection, dialWebSocket } from "./websocket.js";

/** The environment variables that Sandpit.fromEnv reads. */
export const Env = {
  /** The host of the daemon. Empty selects the local daemon. */
  Host: "SANDPIT_HOST",
  /** The API token. */
  Token: "SANDPIT_TOKEN",
  /** The path of a client bundle file for a tcp:// host. */
  TLSBundle: "SANDPIT_TLS_BUNDLE",
  /** The path of the ssh program for an ssh:// host. The default is "ssh". */
  SSHCommand: "SANDPIT_SSH_COMMAND",
} as const;

export { MAX_ERROR_BODY };

/** The default limit of a JSON answer, in bytes (64 MiB). */
export const DEFAULT_MAX_RESPONSE_BYTES = 64 * 1024 * 1024;

/** The default limit of sandboxPatchText, in bytes (64 MiB). */
export const DEFAULT_MAX_PATCH_BYTES = 64 * 1024 * 1024;

// The number of attempts of a request with an Idempotency-Key when the
// connection breaks, as in the Go SDK.
const maxAttempts = 3;

// OPERATION_WAIT is the time that one request of wait waits for a change of
// the operation, in seconds. It is shorter than the idle time after which
// many proxies close a connection (60 s).
const OPERATION_WAIT = 30;

/** The options of Sandpit.connect. */
export interface SandpitOptions {
  /**
   * The host of the daemon. Empty or not set selects the local daemon.
   * See resolveHost for the forms.
   */
  host?: string;
  /**
   * The API token. The client sends it in the Authorization header of
   * each request, also on a local socket. A remote daemon refuses a
   * request with no token. For a tcp:// host, the default is the token of
   * the client bundle.
   */
  token?: string;
  /**
   * The path of a client bundle file (format sandpit-tls-client/1) for a
   * tcp:// host. Do not use it with `tls`.
   */
  tlsBundle?: string;
  /** The TLS settings for a tcp:// host. Do not use them with `tlsBundle`. */
  tls?: TLSOptions;
  /**
   * The path of the ssh program for an ssh:// host, for example a wrapper
   * or a test program. The value is one program, with no arguments: the
   * client never splits it and never runs a shell. A name with no path
   * separator is looked up in PATH. The default is "ssh".
   */
  sshCommand?: string;
  /** The User-Agent header. The default is "sandpit-ts/VERSION". "" sends the default of undici. */
  userAgent?: string;
  /** The first and the longest interval of `wait` between two polls, in milliseconds. */
  pollInterval?: { first?: number; longest?: number };
  /** The limit of a JSON answer, in bytes. The default is 64 MiB. */
  maxResponseBytes?: number;
  /**
   * A dispatcher that sends each request to the daemon, for tests or for
   * a special transport. With it, the client makes no connection itself.
   * The client removes the Origin header and the Sec-Fetch-* headers of
   * each request before the dispatcher gets it.
   */
  dispatcher?: Dispatcher;
  /**
   * The environment that selects the local daemon: the platform, the
   * variables, the user ID and the SID. The defaults come from this
   * process.
   */
  paths?: PathEnv;
}

/** The options of a call. */
export interface CallOptions {
  /** A signal that stops the request. */
  signal?: AbortSignal;
}

/**
 * The options of a call that sends an Idempotency-Key. When the
 * connection breaks, the client sends the request again, at most 3 times,
 * with the same key. The daemon then does the work only once.
 */
export interface IdempotentCallOptions extends CallOptions {
  /**
   * The Idempotency-Key. For 24 hours, the daemon answers the same key,
   * method and path again with the first answer, and refuses the key for
   * another request. So use a new key for each operation. The default is
   * a new random key for each call.
   */
  idempotencyKey?: string;
}

/** The options of `wait`. */
export interface WaitOptions extends CallOptions {
  /** A function that `wait` calls each time the state or the progress text of the operation changes. */
  onProgress?: (op: Operation) => void;
}

type Query<K extends keyof Operations> = NonNullable<Operations[K]["parameters"]["query"]>;

/** The filters of listSandboxes. */
export type ListSandboxesParams = Query<"listSandboxes">;
/** The filters of listPolicyRules. */
export type ListPolicyRulesParams = Query<"listPolicyRules">;
/** The rules that deletePolicyRules removes. */
export type DeletePolicyRulesParams = Query<"deletePolicyRules">;
/** The filters of policyLog. */
export type PolicyLogParams = Query<"getPolicyLog">;
/** The filter of policyConnections. */
export type PolicyConnectionsParams = Query<"listPolicyConnections">;
/** The filters of listHostMounts. */
export type ListHostMountsParams = Query<"listHostMounts">;
/** The filters of listHistory. */
export type ListHistoryParams = Query<"listHistory">;
/** The filters of usage. */
export type UsageParams = Query<"getUsage">;
/** The filters of listVolumes. */
export type ListVolumesParams = Query<"listVolumes">;
/** The filters of listGuardAlerts. */
export type ListGuardAlertsParams = Query<"listGuardAlerts">;
/** The filters of listMCPServers. */
export type ListMCPServersParams = Query<"listMcpServers">;
/** The parameters of listAgents. */
export type ListAgentsParams = Query<"listAgents">;

/** The options of startSandbox. */
export interface StartSandboxOptions extends IdempotentCallOptions {
  /**
   * False starts the sandbox with no agent session. createExec with agent then
   * starts the agent, for example with resume or agent_args. The default is
   * true. A daemon with no agent-run in the features of systemInfo starts the
   * agent too.
   */
  startAgent?: boolean;
}

/** The options of stopSandbox. */
export interface StopSandboxOptions extends IdempotentCallOptions {
  /** The number of seconds before the daemon kills the guest. The default comes from the daemon. */
  timeout?: number;
}

/** The options of updateAgent. */
export interface UpdateAgentOptions extends IdempotentCallOptions {
  /** "pinned", "latest" or a version number. With no value, the agent gets the newest version. */
  version?: string;
}

/** The options of restartSandbox. */
export type RestartSandboxOptions = StopSandboxOptions;

/** The options of sandboxLogs. */
export interface SandboxLogsOptions extends CallOptions {
  /** Give only the entries of this source: "agent" or "helper". The default is both. */
  source?: SandboxLogSource;
  /** Give only the last entries, this number of each source. The default is all entries. */
  tail?: number;
  /** Wait for new entries until the sandbox stops. */
  follow?: boolean;
}

/** The options of pruneTemplates. */
export interface PruneTemplatesOptions extends CallOptions {
  /** Also remove each template that no sandbox uses. */
  all?: boolean;
  /** Remove nothing, and return what the call would remove. */
  dryRun?: boolean;
}

/** The options of removeSandbox. */
export interface RemoveSandboxOptions extends CallOptions {
  /** Also remove a sandbox that runs. */
  force?: boolean;
  /**
   * Also remove the Git worktree that is the workspace, and its branch when
   * Sandpit made it. The daemon refuses this when work is lost, also with
   * force. An older daemon ignores the option.
   */
  worktree?: boolean;
}

/** The options of unpublishPort. */
export interface UnpublishPortOptions extends CallOptions {
  /**
   * The host address of the port to remove, for example "127.0.0.1" or
   * "::1". With no value, the call removes the port on all host addresses.
   */
  hostIP?: string;
}

/** The options of removeVolume. */
export interface RemoveVolumeOptions extends CallOptions {
  /** The sandbox of a sandbox volume. */
  sandbox?: string;
}

/** The options of sandboxMCP. */
export interface SandboxMCPOptions extends CallOptions {
  /** Also list the tools of each MCP server. */
  tools?: boolean;
}

/** The options of diffCheckpoint. */
export interface CheckpointDiffOptions extends CallOptions {
  /** The other checkpoint. With no value, the state of the sandbox now. */
  to?: string;
  /** The parts to compare. With no value, each part that the two states have. */
  parts?: CheckpointPart[];
  /** Also give the changes of the workspace as a patch. */
  patch?: boolean;
}

/** The options of sandboxDiff. */
export interface DiffOptions extends CallOptions {
  /**
   * Select the changes at these paths, or in these folders. A path is
   * relative to the workspace, or absolute in the workspace. Empty means
   * all changes.
   */
  paths?: string[];
  /** Count the added and deleted lines of each text file. */
  stat?: boolean;
  /** Also list the changes in the .git folders. */
  git?: boolean;
  /** Also list the changes of the paths that .gitignore ignores. */
  ignored?: boolean;
}

/** The options of sandboxPatch. */
export interface PatchOptions extends CallOptions {
  /** Select the changes at these paths, or in these folders, as for sandboxDiff. */
  paths?: string[];
  /** The number of context lines around each change, from 0 to 100. The default of the daemon is 3. */
  context?: number;
  /** Put the content of the binary files in the patch, as git diff --binary does. */
  binary?: boolean;
  /** Also show the changes of the paths that .gitignore ignores. */
  ignored?: boolean;
  /**
   * The digests of the changes that you saw, from the ReviewDiff of
   * sandboxDiff. With items, the call uses POST, and the daemon gives a
   * conflict when the changes of the patch are not exactly these changes.
   * Send the same items in the expect list of applySandboxChanges.
   */
  expect?: ReviewExpect[];
}

/** The options of sandboxPatchText. */
export interface PatchTextOptions extends PatchOptions {
  /** The limit of the patch, in bytes. The default is 64 MiB. */
  maxBytes?: number;
}

/**
 * A tar stream that the client sends to the daemon: a web stream, an async
 * iterable of bytes (for example a Node.js stream), bytes or a Blob.
 */
export type TarBody = ReadableStream<Uint8Array> | AsyncIterable<Uint8Array> | Uint8Array | Blob;

/** The options of exportSandbox. */
export interface ExportSandboxOptions extends CallOptions {
  /**
   * Put the template of the sandbox in the bundle. The default is true.
   * Set false when the target daemon has the template.
   */
  template?: boolean;
  /** The form of the disk: "rootfs-layer" or "disk-image". The default comes from the backend. */
  disk?: Query<"exportSandbox">["disk"];
}

/** The options of releaseBuilder. */
export interface ReleaseBuilderOptions extends CallOptions {
  /** Keep the builder as an ordinary sandbox. */
  keep?: boolean;
}

/** The options of daemonProfile. */
export interface DaemonProfileOptions extends CallOptions {
  /** The data of the profile: "cpu" (the default), "heap" or "goroutine". */
  kind?: Query<"getDaemonProfile">["kind"];
  /** The time of a CPU profile in seconds, 1 to 120. The default is 30. */
  seconds?: number;
}

/** The options of importSandbox. An option that you do not set takes the value of the manifest. */
export interface ImportSandboxOptions extends CallOptions {
  /** The name of the new sandbox. */
  name?: string;
  /** The absolute path of the workspace on the host of the daemon. */
  workspace?: string;
  /** The backend of the new sandbox. */
  backend?: string;
  /** Leave out the extra mounts of the sandbox. */
  dropMounts?: boolean;
  /**
   * Accept a workspace or a mount that is the home folder of the user, that
   * holds it, or that has keys or logins.
   */
  allowSensitiveFolders?: boolean;
  /** Start the sandbox after the import. */
  start?: boolean;
}

/** The options of importTemplate. */
export interface ImportTemplateOptions extends CallOptions {
  /** The format of the stream: "docker-archive" (the output of docker save) or "oci-layout". */
  format: Query<"importTemplate">["format"];
  /** The reference of the new template, for example "my-template:1". The default is the name in the stream. */
  tag?: string;
}

/** The options of addSkill. */
export interface AddSkillOptions extends CallOptions {
  /** The folder or the Git URL that the skill comes from. */
  source: string;
  /** The name of the skill. The default is the name in SKILL.md. */
  name?: string;
  /** The full commit of a Git source. */
  commit?: string;
  /** The branch, the tag or the commit that the user gave for a Git source. */
  ref?: string;
  /** The folder of the skill in the repository. */
  path?: string;
  /** "user" (the default), or "project" for the sandboxes of workspace. */
  scope?: SkillScope;
  /** The absolute path of the project folder on the daemon host. */
  workspace?: string;
  /** The agents that get the skill. The default is all agents. */
  agents?: string[];
  /** Replace the skill with the same name in the same scope. */
  replace?: boolean;
}

/** The options of removeSkill. */
export interface RemoveSkillOptions extends CallOptions {
  /** The scope of the skill. The default is "user". */
  scope?: SkillScope;
  /** The project folder, for the scope "project". */
  workspace?: string;
}

/** The options of taskLog. */
export interface TaskLogOptions extends CallOptions {
  /** Get the output of the check command, and not the one of the agent. */
  check?: boolean;
  /** Leave out this number of bytes from the start. To follow a log, give the number of bytes that you have. */
  offset?: number;
}

/** The query of policyLogOCSF. */
export type PolicyLogOCSFParams = Query<"getPolicyLogOCSF">;

/**
 * The filter of ocsfEvents: the types, the sandbox, the Last-Event-ID and
 * the signal, as in EventFilter. The OCSF stream does not connect again,
 * so it has no reconnect settings.
 */
export type OCSFEventFilter = Pick<EventFilter, "types" | "sandbox" | "lastEventId" | "signal">;

type Answer<T> = { data?: T; error?: unknown; response: { status: number; ok: boolean } };

/**
 * Sandpit is a client of the Sandpit daemon API. Make one with
 * Sandpit.connect or Sandpit.fromEnv. It does not connect until the first
 * call, and it keeps idle connections for 30 seconds. Call close at the
 * end.
 *
 * Each helper throws a SandpitError for an error answer of the daemon,
 * an UnreachableError when it cannot connect to the daemon, and a
 * RequestError when the request fails after that. An AbortSignal stops a
 * call with its abort reason.
 *
 * The strings of the answers can come from a guest, for example file
 * paths, command output and patches. They are untrusted data: escape
 * them before you show them on a terminal or in HTML.
 */
export class Sandpit {
  /**
   * The client that openapi-fetch generated from the API contract. Use it
   * for a call that has no helper. It adds the token and the User-Agent,
   * and it limits the size of the answers.
   */
  readonly api: Client<paths>;
  /** The daemon host, for example "unix:///run/user/1000/sandpit/sandpitd.sock" or "tcp://server:7443". */
  readonly host: string;
  /** The URL of the API with no path: "http://sandpitd" for a local socket, "https://host:port" for TLS. */
  readonly baseUrl: string;
  /** The path of the API socket, or the name of the named pipe on Windows. "" for a remote host. */
  readonly socket: string;
  /** True for a remote host (ssh:// or tcp://). */
  readonly remote: boolean;
  /**
   * The undici dispatcher that sends the requests to the daemon. It
   * removes the Origin header and the Sec-Fetch-* headers of each request,
   * because the daemon refuses the requests of web browsers.
   */
  readonly dispatcher: Dispatcher;

  readonly #transport: Dispatcher;
  #closing: Promise<void> | undefined;
  // #stopStreams aborts in close. It ends the open event streams, because
  // the close of the dispatcher waits until each request in progress ends.
  readonly #stopStreams = new AbortController();
  readonly #token: string;
  readonly #userAgent: string;
  readonly #origin: string;
  readonly #pollMin: number;
  readonly #pollMax: number;
  readonly #operationWait: number;
  readonly #maxResponseBytes: number;

  private constructor(h: DaemonHost, dispatcher: Dispatcher, token: string, o: SandpitOptions) {
    this.host = formatHost(h);
    this.baseUrl = baseURL(h);
    this.socket = h.kind === "local" ? h.socket : "";
    this.remote = h.kind !== "local";
    this.#transport = dispatcher;
    this.dispatcher = withoutBrowserHeaders(dispatcher);
    this.#token = token;
    this.#userAgent = o.userAgent ?? `sandpit-ts/${VERSION}`;
    this.#origin = new URL(this.baseUrl).origin;
    let pollMin = 50;
    let pollMax = 1000;
    const first = o.pollInterval?.first ?? 0;
    const longest = o.pollInterval?.longest ?? 0;
    if (first > 0) {
      pollMin = first;
    }
    if (longest >= pollMin && longest > 0) {
      pollMax = longest;
    } else if (pollMax < pollMin) {
      pollMax = pollMin;
    }
    this.#pollMin = pollMin;
    this.#pollMax = pollMax;
    // An ssh:// host has 4 connections, and a request that waits would keep
    // one of them from the other calls.
    this.#operationWait = h.kind === "ssh" ? 0 : OPERATION_WAIT;
    this.#maxResponseBytes = o.maxResponseBytes && o.maxResponseBytes > 0 ? o.maxResponseBytes : DEFAULT_MAX_RESPONSE_BYTES;
    this.api = createClient<paths>({
      baseUrl: this.baseUrl,
      redirect: "manual",
      Request: CheckedRequest as unknown as typeof globalThis.Request,
      fetch: (req) => this.#apiFetch(req as unknown as UndiciRequest) as unknown as Promise<globalThis.Response>,
    });
  }

  /**
   * connect returns a client for the daemon of opts.host. It reads and
   * checks the host, the token and the TLS settings, but it does not
   * connect to the daemon. For an ssh:// host, each connection runs the
   * ssh program of the system (see createDispatcher).
   */
  static connect(opts: SandpitOptions = {}): Sandpit {
    if (opts.tls !== undefined && opts.tlsBundle !== undefined) {
      throw new TypeError("use the tlsBundle option or the tls option, not both");
    }
    const h = resolveHost(opts.host ?? "", opts.paths);
    let token = opts.token ?? "";
    let tls: TLSOptions | undefined;
    if (h.kind === "tcp") {
      if (opts.tlsBundle) {
        const b = readTLSBundle(opts.tlsBundle);
        tls = tlsOptionsFromBundle(b);
        if (token === "") {
          token = b.token.value;
        }
      } else if (opts.tls) {
        checkTLSOptions(opts.tls);
        tls = opts.tls;
      }
    }
    if (token !== "") {
      checkToken(token);
    }
    const dispatcher =
      opts.dispatcher ??
      createDispatcher(h, { tls, uid: opts.paths?.uid, platform: opts.paths?.platform, sshCommand: opts.sshCommand });
    return new Sandpit(h, dispatcher, token, opts);
  }

  /**
   * fromEnv returns a client for the host in SANDPIT_HOST, with the token
   * in SANDPIT_TOKEN, the client bundle in SANDPIT_TLS_BUNDLE and the ssh
   * program in SANDPIT_SSH_COMMAND. A value in opts replaces the value of a
   * variable. An empty variable has no effect. With no SANDPIT_HOST, the
   * client uses the local daemon.
   */
  static fromEnv(opts: SandpitOptions = {}, env: Record<string, string | undefined> = process.env): Sandpit {
    const o: SandpitOptions = { ...opts, paths: { env, ...opts.paths } };
    if (o.host === undefined) {
      o.host = env[Env.Host] ?? "";
    }
    if (o.token === undefined) {
      const t = trimSpace(env[Env.Token] ?? "");
      if (t !== "") {
        o.token = t;
      }
    }
    if (o.tlsBundle === undefined && o.tls === undefined) {
      const b = env[Env.TLSBundle] ?? "";
      if (b !== "") {
        o.tlsBundle = b;
      }
    }
    if (o.sshCommand === undefined) {
      const c = env[Env.SSHCommand] ?? "";
      if (c !== "") {
        o.sshCommand = c;
      }
    }
    return Sandpit.connect(o);
  }

  /**
   * close closes the connections to the daemon. The client cannot send
   * requests after it. You can call close more than one time.
   *
   * close ends each open event stream of events with a RequestError. It
   * waits until the other requests in progress end. An attach session and
   * an SSH stream stay open: close them yourself.
   */
  async close(): Promise<void> {
    if (!this.#stopStreams.signal.aborted) {
      this.#stopStreams.abort(new RequestError("the client is closed"));
    }
    this.#closing ??= this.#transport.close();
    await this.#closing;
  }

  /** toJSON gives the host only: the client never shows its token. */
  toJSON(): { host: string } {
    return { host: this.host };
  }

  /** The text of util.inspect and console.log. It has no token. */
  [Symbol.for("nodejs.util.inspect.custom")](): string {
    return `Sandpit { host: ${JSON.stringify(this.host)} }`;
  }

  /**
   * fetch sends a request to the daemon and returns the answer, with no
   * check of the status and no limit of the body. path is the path of the
   * API with the query, for example "/v1/system/health". The client adds
   * the token and the User-Agent. Use it for the streams of the API. A
   * transport error is an UnreachableError or a RequestError. A path with
   * a segment that is empty, "." or ".." gives a TypeError: the URL parser
   * would remove the segment and send the request to another path.
   */
  async fetch(path: string, init: RequestInit = {}): Promise<UndiciResponse> {
    if (!path.startsWith("/") || path.startsWith("//")) {
      throw new TypeError("the path must start with one /, for example /v1/system/health");
    }
    checkPathSegments(path);
    return this.#send(new UndiciRequest(this.baseUrl + path, { redirect: "manual", ...init }));
  }

  // #send sends one request. It adds the token (only to the daemon) and
  // the User-Agent, and it maps the errors of the transport.
  async #send(req: UndiciRequest): Promise<UndiciResponse> {
    const headers = new Headers(req.headers);
    if (this.#userAgent !== "") {
      headers.set("user-agent", this.#userAgent);
    }
    if (this.#token !== "" && !headers.has("authorization") && sameOrigin(req.url, this.#origin)) {
      headers.set("authorization", `Bearer ${this.#token}`);
    }
    try {
      return await undiciFetch(req, { dispatcher: this.dispatcher, headers, redirect: "manual" });
    } catch (err) {
      throw transportError(err, req.signal);
    }
  }

  // #apiFetch is the fetch of the openapi-fetch client: #send, with a
  // limit for the size of the answer.
  async #apiFetch(req: UndiciRequest): Promise<UndiciResponse> {
    const res = await this.#send(req);
    if (res.body === null) {
      return res;
    }
    const limit = res.ok ? this.#maxResponseBytes : MAX_ERROR_BODY;
    const { data, over } = await readBody(res, limit, req.signal);
    if (over && res.ok) {
      throw new RequestError(`the answer of the daemon is larger than ${limit} bytes`);
    }
    const headers = new Headers(res.headers);
    headers.set("content-length", String(data.byteLength));
    headers.delete("transfer-encoding");
    return new UndiciResponse(data, { status: res.status, statusText: res.statusText, headers });
  }

  // #operation reads the Operation of a 202 answer of fetch, up to the
  // limit of a JSON answer.
  async #operation(res: UndiciResponse, signal?: AbortSignal): Promise<Operation> {
    return this.#object<Operation>(res, 202, "an operation", signal);
  }

  // #object returns the JSON object of an answer with the status ok. what
  // names it in an error.
  async #object<T>(res: UndiciResponse, ok: number, what: string, signal?: AbortSignal): Promise<T> {
    if (res.status !== ok) {
      throw await readError(res, signal);
    }
    const { data, over } = await readBody(res, this.#maxResponseBytes, signal);
    if (over) {
      throw new RequestError(`the answer of the daemon is larger than ${this.#maxResponseBytes} bytes`);
    }
    let v: unknown;
    try {
      v = JSON.parse(Buffer.from(data).toString("utf8"));
    } catch {
      throw new RequestError("the answer of the daemon is not valid JSON");
    }
    if (typeof v !== "object" || v === null || Array.isArray(v)) {
      throw new RequestError(`the answer of the daemon is not ${what}`);
    }
    return v as T;
  }

  // #json returns the body of a JSON answer with the status ok.
  async #json<T>(ok: number, p: Promise<Answer<T>>): Promise<T> {
    const r = await answer(p);
    if (r.response.status !== ok || r.data === undefined) {
      throw errorFromAnswer(r.response.status, r.response.ok ? r.data : r.error);
    }
    return r.data;
  }

  // #empty checks an answer with no body.
  async #empty(p: Promise<Answer<unknown>>): Promise<void> {
    const r = await answer(p);
    if (r.response.status < 200 || r.response.status >= 300) {
      throw errorFromAnswer(r.response.status, r.error);
    }
  }

  // #retry runs a call that sends an Idempotency-Key. When the connection
  // breaks, it sends the request again with the same key, as the Go SDK
  // does.
  async #retry<T>(o: IdempotentCallOptions, fn: (key: string) => Promise<T>): Promise<T> {
    const key = o.idempotencyKey || randomBytes(16).toString("hex");
    for (let attempt = 0; ; attempt++) {
      try {
        return await fn(key);
      } catch (err) {
        if (attempt + 1 >= maxAttempts || !retryable(err) || o.signal?.aborted) {
          throw err;
        }
        await sleep((attempt + 1) * 100, o.signal);
      }
    }
  }

  // Sandboxes and command sessions.

  /** listSandboxes lists the sandboxes. */
  async listSandboxes(params: ListSandboxesParams = {}, o: CallOptions = {}): Promise<Sandbox[]> {
    return this.#json(200, this.api.GET("/v1/sandboxes", { params: { query: params }, signal: o.signal }));
  }

  /** getSandbox gets one sandbox by ID or name. */
  async getSandbox(id: string, o: CallOptions = {}): Promise<Sandbox> {
    return this.#json(200, this.api.GET("/v1/sandboxes/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  /** createSandbox starts the operation that creates a sandbox. Use wait to wait for the sandbox. */
  async createSandbox(req: SandboxCreate, o: IdempotentCallOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/sandboxes", { params: { header: { "Idempotency-Key": key } }, body: req, signal: o.signal }),
      ),
    );
  }

  /** startSandbox starts the operation that starts a stopped sandbox. */
  async startSandbox(id: string, o: StartSandboxOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/sandboxes/{id}/start", {
          params: { path: { id }, header: { "Idempotency-Key": key }, query: { start_agent: o.startAgent } },
          signal: o.signal,
        }),
      ),
    );
  }

  /** stopSandbox starts the operation that stops a sandbox. */
  async stopSandbox(id: string, o: StopSandboxOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/sandboxes/{id}/stop", {
          params: { path: { id }, header: { "Idempotency-Key": key }, query: { timeout: o.timeout } },
          signal: o.signal,
        }),
      ),
    );
  }

  /**
   * restartSandbox starts the operation that stops a sandbox, if it runs,
   * and starts it again. The disk stays. The new run has the settings that
   * wait in pending (see updateSandbox).
   */
  async restartSandbox(id: string, o: RestartSandboxOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/sandboxes/{id}/restart", {
          params: { path: { id }, header: { "Idempotency-Key": key }, query: { timeout: o.timeout } },
          signal: o.signal,
        }),
      ),
    );
  }

  /**
   * updateSandbox changes the settings of a sandbox, and returns the
   * sandbox. A setting that is not in req does not change. The restart
   * policy, the idle timeout and auto_remove apply at once. The other
   * settings apply at the next start: a sandbox that runs shows them in
   * pending until it stops or starts again.
   */
  async updateSandbox(id: string, req: SandboxUpdate, o: CallOptions = {}): Promise<Sandbox> {
    return this.#json(
      200,
      this.api.PATCH("/v1/sandboxes/{id}", { params: { path: { id } }, body: req, signal: o.signal }),
    );
  }

  /**
   * sandboxLogs returns the output of the agent session and the log of the
   * helper process of a sandbox, sorted by time. The daemon keeps the logs
   * after the sandbox stops. Read the entries with for await. With follow,
   * the stream waits for new entries until the sandbox stops, you call
   * close, or the signal aborts. Sandpit.close also ends it.
   *
   * The messages are untrusted data of the sandbox. The daemon removes the
   * control characters from them.
   */
  async sandboxLogs(id: string, o: SandboxLogsOptions = {}): Promise<LogStream> {
    const q = new URLSearchParams();
    if (o.source) {
      q.set("source", o.source);
    }
    if (o.tail !== undefined) {
      q.set("tail", String(o.tail));
    }
    if (o.follow) {
      q.set("follow", "true");
    }
    // close ends the stream with the signal.
    const stop = this.#stopStreams.signal;
    const signal = o.signal ? AbortSignal.any([o.signal, stop]) : stop;
    const res = await this.fetch(withQuery(`/v1/sandboxes/${encodeURIComponent(id)}/logs`, q), {
      headers: { accept: "application/x-ndjson" },
      signal,
    });
    return new LogStream(await okStream(res, signal), signal);
  }

  /** removeSandbox starts the operation that removes a sandbox and its disk. */
  async removeSandbox(id: string, o: RemoveSandboxOptions = {}): Promise<Operation> {
    const query: Query<"deleteSandbox"> = { force: o.force ?? false };
    if (o.worktree) {
      query.worktree = true;
    }
    return this.#json(202, this.api.DELETE("/v1/sandboxes/{id}", { params: { path: { id }, query }, signal: o.signal }));
  }

  /**
   * checkSandboxClone counts the commits and the files that only the clone
   * of a sandbox in clone mode has, and returns the sandbox. The daemon
   * first gets the commits into the host repository, unless the setting
   * clone.auto_fetch is off.
   */
  async checkSandboxClone(id: string, o: CallOptions = {}): Promise<Sandbox> {
    return this.#json(200, this.api.POST("/v1/sandboxes/{id}/clone/check", { params: { path: { id } }, signal: o.signal }));
  }

  /**
   * recreateSandbox starts the operation that makes a sandbox again from
   * its template and its kits. The answer has the new sandbox when the
   * operation ends.
   */
  async recreateSandbox(id: string, req: SandboxRecreate, o: IdempotentCallOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/sandboxes/{id}/recreate", {
          params: { path: { id }, header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  /**
   * renewLease starts the lease time of a builder sandbox again. leaseId is
   * the ID that the client gave in the create request (builder.lease_id).
   * When the lease ended, the call gives a SandpitError with the code
   * conflict.
   */
  async renewLease(id: string, leaseId: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(
      this.api.POST("/v1/sandboxes/{id}/lease", { params: { path: { id } }, body: { lease_id: leaseId }, signal: o.signal }),
    );
  }

  /**
   * releaseBuilder ends the lease of a builder sandbox at the end of a
   * build. With keep, the builder becomes an ordinary sandbox. You do not
   * have to wait for the end of the operation.
   */
  async releaseBuilder(id: string, leaseId: string, o: ReleaseBuilderOptions = {}): Promise<Operation> {
    return this.#json(
      202,
      this.api.POST("/v1/sandboxes/{id}/release", {
        params: { path: { id } },
        body: { lease_id: leaseId, keep: o.keep ?? false },
        signal: o.signal,
      }),
    );
  }

  /** sandboxKit gets the kits of a sandbox and the state of their phases. */
  async sandboxKit(id: string, o: CallOptions = {}): Promise<SandboxKit> {
    return this.#json(200, this.api.GET("/v1/sandboxes/{id}/kit", { params: { path: { id } }, signal: o.signal }));
  }

  /** sandboxMCP gets the MCP servers of a sandbox. */
  async sandboxMCP(id: string, o: SandboxMCPOptions = {}): Promise<SandboxMcp> {
    return this.#json(
      200,
      this.api.GET("/v1/sandboxes/{id}/mcp", { params: { path: { id }, query: { tools: o.tools } }, signal: o.signal }),
    );
  }

  /** sandboxSSH gets the SSH endpoint of a sandbox: the user, the host key and the state. */
  async sandboxSSH(id: string, o: CallOptions = {}): Promise<SSHEndpoint> {
    return this.#json(200, this.api.GET("/v1/sandboxes/{id}/ssh", { params: { path: { id } }, signal: o.signal }));
  }

  /**
   * sandboxDisplay gets the display of a sandbox: the screen size, the
   * state of the VNC server in the guest and the number of open viewers. A
   * sandbox with no display gives enabled false and the state off.
   */
  async sandboxDisplay(id: string, o: CallOptions = {}): Promise<SandboxDisplay> {
    return this.#json(200, this.api.GET("/v1/sandboxes/{id}/display", { params: { path: { id } }, signal: o.signal }));
  }

  /** exportManifest gets the manifest of the bundle that an export of the sandbox makes. */
  async exportManifest(id: string, o: CallOptions = {}): Promise<SandboxBundleManifest> {
    return this.#json(
      200,
      this.api.GET("/v1/sandboxes/{id}/export/manifest", { params: { path: { id } }, signal: o.signal }),
    );
  }

  /**
   * exportSandbox returns a stopped sandbox as a move bundle: a tar stream
   * in the format sandpit-move/1. The bundle never has secret values. A
   * sandbox that is not stopped gives a SandpitError with the code
   * conflict. The daemon sends the bundle as it reads the disk, so an
   * error in the middle breaks the connection, and the read of the stream
   * fails. Do not import a bundle whose read failed. Cancel the stream if
   * you do not read it to the end.
   */
  async exportSandbox(id: string, o: ExportSandboxOptions = {}): Promise<ReadableStream<Uint8Array>> {
    const q = new URLSearchParams();
    if (o.template !== undefined) {
      q.set("template", String(o.template));
    }
    if (o.disk) {
      q.set("disk", o.disk);
    }
    const res = await this.fetch(withQuery(`/v1/sandboxes/${encodeURIComponent(id)}/export`, q), { signal: o.signal });
    return okStream(res, o.signal);
  }

  /**
   * importSandbox sends a move bundle (the stream of exportSandbox) to the
   * daemon, and returns the operation that makes the sandbox. Use wait to
   * wait for the sandbox. Send the manifest to checkImport first. The call
   * sends no Idempotency-Key and does not send the bundle again, because
   * the client cannot read a stream two times.
   */
  async importSandbox(body: TarBody, o: ImportSandboxOptions = {}): Promise<Operation> {
    const q = new URLSearchParams();
    if (o.name) {
      q.set("name", o.name);
    }
    if (o.workspace) {
      q.set("workspace", o.workspace);
    }
    if (o.backend) {
      q.set("backend", o.backend);
    }
    if (o.dropMounts) {
      q.set("drop_mounts", "true");
    }
    if (o.allowSensitiveFolders) {
      q.set("allow_sensitive_folders", "true");
    }
    if (o.start) {
      q.set("start", "true");
    }
    const res = await this.fetch(withQuery("/v1/sandboxes/import", q), {
      method: "POST",
      headers: { "content-type": "application/x-tar" },
      body,
      duplex: "half",
      signal: o.signal,
    });
    return this.#operation(res, o.signal);
  }

  /** checkImport checks a bundle manifest before an import, and gives the plan of the import. */
  async checkImport(req: SandboxImportCheck, o: IdempotentCallOptions = {}): Promise<SandboxImportPlan> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.POST("/v1/sandboxes/import/check", {
          params: { header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  /**
   * createExec makes a command session in a sandbox. With agent, it gives the
   * agent session and starts the agent when it does not run: resume continues
   * the last conversation, and prompt runs one task with no terminal.
   */
  async createExec(sandbox: string, req: ExecCreate, o: IdempotentCallOptions = {}): Promise<Exec> {
    return this.#retry(o, (key) =>
      this.#json(
        201,
        this.api.POST("/v1/sandboxes/{id}/exec", {
          params: { path: { id: sandbox }, header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  /** getExec gets a command session. */
  async getExec(id: string, o: CallOptions = {}): Promise<Exec> {
    return this.#json(200, this.api.GET("/v1/execs/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  // Ports.

  /** listPorts lists the published ports of a sandbox. */
  async listPorts(sandbox: string, o: CallOptions = {}): Promise<Port[]> {
    return this.#json(
      200,
      this.api.GET("/v1/sandboxes/{id}/ports", { params: { path: { id: sandbox } }, signal: o.signal }),
    );
  }

  /**
   * publishPort publishes a guest port on the host. The default host
   * address is 127.0.0.1. The daemon ignores the read-only fields of p.
   */
  async publishPort(sandbox: string, p: Port, o: CallOptions = {}): Promise<Port> {
    return this.#json(
      201,
      this.api.POST("/v1/sandboxes/{id}/ports", { params: { path: { id: sandbox } }, body: p, signal: o.signal }),
    );
  }

  /** unpublishPort removes the published ports of a sandbox with this host port. */
  async unpublishPort(sandbox: string, hostPort: number, o: UnpublishPortOptions = {}): Promise<void> {
    return this.#empty(
      this.api.DELETE("/v1/sandboxes/{id}/ports", {
        params: { path: { id: sandbox }, query: { host_port: hostPort, host_ip: o.hostIP || undefined } },
        signal: o.signal,
      }),
    );
  }

  // Review and clone mode. The paths, link targets and patches come from the guest.

  /**
   * sandboxDiff lists the changes of a sandbox in review or clone mode. In
   * clone mode, the answer has the field clone.
   */
  async sandboxDiff(sandbox: string, o: DiffOptions = {}): Promise<ReviewDiff> {
    const query: Query<"getSandboxDiff"> = {};
    if (o.paths && o.paths.length > 0) {
      query.path = [...o.paths];
    }
    if (o.stat) {
      query.stat = true;
    }
    if (o.git) {
      query.git = true;
    }
    if (o.ignored) {
      query.ignored = true;
    }
    return this.#json(
      200,
      this.api.GET("/v1/sandboxes/{id}/diff", { params: { path: { id: sandbox }, query }, signal: o.signal }),
    );
  }

  /**
   * sandboxPatch returns the changes of a sandbox in review or clone mode as a
   * patch in the format of git diff. The patch comes from the guest:
   * escape the control characters before you show it on a terminal. When
   * a large patch fails after the start, the daemon breaks the
   * connection, and the read of the stream fails. Do not use a patch whose
   * read failed. Cancel the stream if you do not read it to the end.
   */
  async sandboxPatch(sandbox: string, o: PatchOptions = {}): Promise<ReadableStream<Uint8Array>> {
    const base = `/v1/sandboxes/${encodeURIComponent(sandbox)}/diff/patch`;
    let res: UndiciResponse;
    if (o.expect && o.expect.length > 0) {
      const body: ReviewPatch = { expect: [...o.expect] };
      if (o.paths && o.paths.length > 0) {
        body.paths = [...o.paths];
      }
      if (o.context !== undefined) {
        body.context = o.context;
      }
      if (o.binary) {
        body.binary = true;
      }
      if (o.ignored) {
        body.ignored = true;
      }
      res = await this.fetch(base, {
        method: "POST",
        headers: { "content-type": "application/json" },
        body: JSON.stringify(body),
        signal: o.signal,
      });
    } else {
      const q = new URLSearchParams();
      for (const p of o.paths ?? []) {
        q.append("path", p);
      }
      if (o.context !== undefined) {
        q.set("context", String(o.context));
      }
      if (o.binary) {
        q.set("binary", "true");
      }
      if (o.ignored) {
        q.set("ignored", "true");
      }
      const qs = q.toString();
      res = await this.fetch(qs === "" ? base : `${base}?${qs}`, { signal: o.signal });
    }
    if (res.status !== 200) {
      throw await readError(res, o.signal);
    }
    return (res.body ?? new ReadableStream<Uint8Array>({ start: (c) => c.close() })) as ReadableStream<Uint8Array>;
  }

  /**
   * sandboxPatchText is sandboxPatch that reads the whole patch as UTF-8
   * text, up to maxBytes.
   */
  async sandboxPatchText(sandbox: string, o: PatchTextOptions = {}): Promise<string> {
    const limit = o.maxBytes && o.maxBytes > 0 ? o.maxBytes : DEFAULT_MAX_PATCH_BYTES;
    const stream = await this.sandboxPatch(sandbox, o);
    const { data, over } = await readStream(stream, limit, o.signal);
    if (over) {
      throw new RequestError(`the patch is larger than ${limit} bytes`);
    }
    return Buffer.from(data).toString("utf8");
  }

  /**
   * applySandboxChanges copies the selected changes of a sandbox in review
   * mode to the host workspace, or discards them (req.discard).
   */
  async applySandboxChanges(sandbox: string, req: ReviewApply, o: IdempotentCallOptions = {}): Promise<ReviewApplyResult> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.POST("/v1/sandboxes/{id}/apply", {
          params: { path: { id: sandbox }, header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  // Long operations.

  // Checkpoints and forks. A checkpoint key is the ID or the name of a
  // checkpoint, or "latest".

  /** listCheckpoints lists the checkpoints of a sandbox, the oldest first. */
  async listCheckpoints(sandbox: string, o: CallOptions = {}): Promise<Checkpoint[]> {
    return (
      await this.#json(200, this.api.GET("/v1/sandboxes/{id}/checkpoints", { params: { path: { id: sandbox } }, signal: o.signal }))
    ).items;
  }

  /** getCheckpoint gets one checkpoint of a sandbox. */
  async getCheckpoint(sandbox: string, checkpoint: string, o: CallOptions = {}): Promise<Checkpoint> {
    return this.#json(
      200,
      this.api.GET("/v1/sandboxes/{id}/checkpoints/{checkpoint}", { params: { path: { id: sandbox, checkpoint } }, signal: o.signal }),
    );
  }

  /**
   * createCheckpoint starts the operation that copies the state of a
   * sandbox: its disk, and in direct and review mode also the files of the
   * workspace. A running sandbox runs on. After wait, the field checkpoint
   * of the operation is the new checkpoint.
   */
  async createCheckpoint(sandbox: string, req: CheckpointCreate = {}, o: IdempotentCallOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/sandboxes/{id}/checkpoints", {
          params: { path: { id: sandbox }, header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  /**
   * restoreCheckpoint starts the operation that puts the state of a
   * checkpoint back. A restore of the disk stops a running sandbox, and
   * starts it again. The daemon first makes a checkpoint of the state of
   * now: after wait, it is the field checkpoint of the operation.
   */
  async restoreCheckpoint(
    sandbox: string,
    checkpoint: string,
    req: CheckpointRestore = {},
    o: IdempotentCallOptions = {},
  ): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/sandboxes/{id}/checkpoints/{checkpoint}/restore", {
          params: { path: { id: sandbox, checkpoint }, header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  /** removeCheckpoint removes a checkpoint of a sandbox, and gives it back. */
  async removeCheckpoint(sandbox: string, checkpoint: string, o: CallOptions = {}): Promise<Checkpoint> {
    return this.#json(
      200,
      this.api.DELETE("/v1/sandboxes/{id}/checkpoints/{checkpoint}", { params: { path: { id: sandbox, checkpoint } }, signal: o.signal }),
    );
  }

  /**
   * diffCheckpoint lists the files that changed between a checkpoint and the
   * state of now, or another checkpoint (to). The paths and the patch come
   * from the sandbox: escape the control characters before you show them on
   * a terminal.
   */
  async diffCheckpoint(sandbox: string, checkpoint: string, o: CheckpointDiffOptions = {}): Promise<CheckpointDiff> {
    return this.#json(
      200,
      this.api.GET("/v1/sandboxes/{id}/checkpoints/{checkpoint}/diff", {
        params: {
          path: { id: sandbox, checkpoint },
          query: { to: o.to || undefined, parts: o.parts?.length ? o.parts : undefined, patch: o.patch || undefined },
        },
        signal: o.signal,
      }),
    );
  }

  /**
   * forkSandbox starts the operation that makes a new sandbox from the state
   * of a sandbox, or of one of its checkpoints. The source does not change,
   * and it can run on. After wait, the field sandbox of the operation is the
   * new sandbox.
   */
  async forkSandbox(sandbox: string, req: SandboxFork = {}, o: IdempotentCallOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/sandboxes/{id}/fork", {
          params: { path: { id: sandbox }, header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  // Tasks and branches. A task key is the name or the ID of a task, and an
  // attempt is a number from 1.

  /**
   * createBranch starts the operation that makes a Git branch of the host
   * repository from the work of a sandbox. After wait, the field branch of
   * the operation is the result. Its branch is empty when the sandbox has no
   * work.
   */
  async createBranch(sandbox: string, req: SandboxBranchCreate = {}, o: IdempotentCallOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/sandboxes/{id}/branch", {
          params: { path: { id: sandbox }, header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  /** listTasks lists the tasks, the newest first. */
  async listTasks(o: CallOptions = {}): Promise<Task[]> {
    return (await this.#json(200, this.api.GET("/v1/tasks", { signal: o.signal }))).items;
  }

  /** getTask gets a task with its attempts. */
  async getTask(task: string, o: CallOptions = {}): Promise<Task> {
    return this.#json(200, this.api.GET("/v1/tasks/{task}", { params: { path: { task } }, signal: o.signal }));
  }

  /**
   * createTask runs a prompt in more than one sandbox, in the background.
   * There is no operation: read the task again until active is false.
   */
  async createTask(req: TaskCreate, o: IdempotentCallOptions = {}): Promise<Task> {
    return this.#retry(o, (key) =>
      this.#json(
        201,
        this.api.POST("/v1/tasks", { params: { header: { "Idempotency-Key": key } }, body: req, signal: o.signal }),
      ),
    );
  }

  /** stopTask stops all the attempts of a task that did not end, or only one attempt. */
  async stopTask(task: string, o: IdempotentCallOptions & { attempt?: number } = {}): Promise<Task> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.POST("/v1/tasks/{task}/stop", {
          params: { path: { task }, query: { attempt: o.attempt }, header: { "Idempotency-Key": key } },
          signal: o.signal,
        }),
      ),
    );
  }

  /**
   * removeTask removes a task, its results and its sandboxes. A task with an
   * attempt that did not end needs force.
   */
  async removeTask(task: string, o: CallOptions & { force?: boolean } = {}): Promise<void> {
    return this.#empty(
      this.api.DELETE("/v1/tasks/{task}", { params: { path: { task }, query: { force: o.force || undefined } }, signal: o.signal }),
    );
  }

  /** pickTaskAttempt makes a Git branch of the host repository from the result of an attempt. */
  async pickTaskAttempt(task: string, attempt: number, req: TaskPick = {}, o: IdempotentCallOptions = {}): Promise<SandboxBranch> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.POST("/v1/tasks/{task}/attempts/{attempt}/pick", {
          params: { path: { task, attempt }, header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  /**
   * taskLog returns the output of the agent of an attempt, or of its check
   * command. The output comes from the sandbox: escape the control
   * characters before you show it on a terminal. Cancel the stream if you do
   * not read it to the end.
   */
  async taskLog(task: string, attempt: number, o: TaskLogOptions = {}): Promise<ReadableStream<Uint8Array>> {
    const q = new URLSearchParams();
    if (o.check) {
      q.set("check", "true");
    }
    if (o.offset) {
      q.set("offset", String(o.offset));
    }
    return okStream(await this.fetch(withQuery(`${attemptPath(task, attempt)}/log`, q), { signal: o.signal }), o.signal);
  }

  /**
   * taskDiff returns the changes of an attempt as a patch in the format of
   * git diff, or the changes from its result to the result of the attempt
   * to. The patch comes from the sandbox: escape the control characters
   * before you show it on a terminal. Cancel the stream if you do not read
   * it to the end.
   */
  async taskDiff(task: string, attempt: number, o: CallOptions & { to?: number } = {}): Promise<ReadableStream<Uint8Array>> {
    const q = new URLSearchParams();
    if (o.to !== undefined) {
      q.set("to", String(o.to));
    }
    return okStream(await this.fetch(withQuery(`${attemptPath(task, attempt)}/diff`, q), { signal: o.signal }), o.signal);
  }

  /** getOperation gets a long operation. */
  async getOperation(id: string, o: CallOptions = {}): Promise<Operation> {
    return this.#json(200, this.api.GET("/v1/operations/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  /** cancelOperation asks the daemon to stop a long operation. */
  async cancelOperation(id: string, o: CallOptions = {}): Promise<Operation> {
    return this.#json(202, this.api.DELETE("/v1/operations/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  /** submitOperationCode sends the code of a login operation that waits for a code. */
  async submitOperationCode(id: string, code: string, o: IdempotentCallOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.POST("/v1/operations/{id}/code", {
          params: { path: { id }, header: { "Idempotency-Key": key } },
          body: { code },
          signal: o.signal,
        }),
      ),
    );
  }

  /**
   * wait waits until a long operation succeeds or fails, and returns the
   * final operation. The daemon answers each request when the operation
   * changes. With an ssh:// host, and with an older daemon, wait polls the
   * operation: the interval starts at 50 ms and grows to 1 s (see the
   * pollInterval option). For a failed operation, it throws a SandpitError
   * with the code and the message of the operation error, and the operation
   * in `operation`.
   */
  async wait(opId: string, o: WaitOptions = {}): Promise<Operation> {
    let delay = this.#pollMin;
    let revision = 0;
    let lastState = "";
    let lastProgress = "";
    let first = true;
    for (;;) {
      const start = performance.now();
      const op = await this.#json(
        200,
        this.api.GET("/v1/operations/{id}", {
          params: { path: { id: opId }, query: { wait: this.#operationWait, revision } },
          signal: o.signal,
        }),
      );
      const progress = op.progress ?? "";
      if (o.onProgress && (first || op.state !== lastState || progress !== lastProgress)) {
        o.onProgress(op);
      }
      first = false;
      lastState = op.state;
      lastProgress = progress;
      if (op.state === "succeeded") {
        return op;
      }
      if (op.state === "failed") {
        throw errorFromOperation(op);
      }
      // An answer with nothing new comes at the end of the wait. When it
      // comes sooner, the daemon stops: do not send requests in a loop.
      if (
        this.#operationWait > 0 &&
        op.revision !== undefined &&
        (op.revision !== revision || performance.now() - start >= delay)
      ) {
        revision = op.revision;
        continue;
      }
      // An older daemon answers at once, and its operation has no revision.
      await sleep(delay, o.signal);
      delay = Math.min(Math.floor((delay * 3) / 2), this.#pollMax);
    }
  }

  // Network policy.

  /** getPolicy gets the policy preset and the approval settings. */
  async getPolicy(o: CallOptions = {}): Promise<Policy> {
    return this.#json(200, this.api.GET("/v1/policy", { signal: o.signal }));
  }

  /** updatePolicy changes the policy preset or the approval settings. */
  async updatePolicy(u: PolicyUpdate, o: CallOptions = {}): Promise<Policy> {
    return this.#json(200, this.api.PUT("/v1/policy", { body: u, signal: o.signal }));
  }

  /** listPolicyRules lists the policy rules. */
  async listPolicyRules(params: ListPolicyRulesParams = {}, o: CallOptions = {}): Promise<PolicyRule[]> {
    return this.#json(200, this.api.GET("/v1/policy/rules", { params: { query: params }, signal: o.signal }));
  }

  /** createPolicyRule adds a policy rule. */
  async createPolicyRule(r: PolicyRuleCreate, o: IdempotentCallOptions = {}): Promise<PolicyRule> {
    return this.#retry(o, (key) =>
      this.#json(
        201,
        this.api.POST("/v1/policy/rules", { params: { header: { "Idempotency-Key": key } }, body: r, signal: o.signal }),
      ),
    );
  }

  /**
   * policyGroups lists the groups of hosts of common tools. A rule with the
   * kind "group" allows the hosts of its groups.
   */
  async policyGroups(o: CallOptions = {}): Promise<PolicyGroup[]> {
    return this.#json(200, this.api.GET("/v1/policy/groups", { signal: o.signal }));
  }

  /**
   * deletePolicyRules removes one rule (params.id), or all user rules of a
   * sandbox (params.sandbox), or all global user rules (no value).
   */
  async deletePolicyRules(params: DeletePolicyRulesParams = {}, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/policy/rules", { params: { query: params }, signal: o.signal }));
  }

  /** checkPolicy gets the decision for a destination, and the rule that made it. */
  async checkPolicy(req: PolicyCheckRequest, o: CallOptions = {}): Promise<PolicyCheckResult> {
    return this.#json(200, this.api.POST("/v1/policy/check", { body: req, signal: o.signal }));
  }

  /** policyLog gets network decision records, newest last. */
  async policyLog(params: PolicyLogParams = {}, o: CallOptions = {}): Promise<NetworkRecord[]> {
    return this.#json(200, this.api.GET("/v1/policy/log", { params: { query: params }, signal: o.signal }));
  }

  /**
   * policyConnections lists the open connections of a sandbox, or of all
   * sandboxes, oldest first. The policy log has a connection only after its
   * end.
   */
  async policyConnections(params: PolicyConnectionsParams = {}, o: CallOptions = {}): Promise<NetworkConnection[]> {
    return this.#json(200, this.api.GET("/v1/policy/connections", { params: { query: params }, signal: o.signal }));
  }

  /**
   * policyLogOCSF returns the network decision records as OCSF records:
   * one JSON object on each line (application/x-ndjson), newest last. The
   * records have host names from the guest: escape them before you show
   * them. Cancel the stream if you do not read it to the end.
   */
  async policyLogOCSF(params: PolicyLogOCSFParams = {}, o: CallOptions = {}): Promise<ReadableStream<Uint8Array>> {
    const q = new URLSearchParams();
    for (const [k, v] of Object.entries(params)) {
      if (v !== undefined && v !== null) {
        q.set(k, String(v));
      }
    }
    const res = await this.fetch(withQuery("/v1/policy/log/ocsf", q), {
      headers: { accept: "application/x-ndjson" },
      signal: o.signal,
    });
    return okStream(res, o.signal);
  }

  // Secrets and credential services. No call returns a secret value, and
  // the value is never in an error.

  /** listSecrets lists the names and the scopes of the secrets. */
  async listSecrets(o: CallOptions = {}): Promise<Secret[]> {
    return this.#json(200, this.api.GET("/v1/secrets", { signal: o.signal }));
  }

  /**
   * putSecret sets a secret. scope is "global", a sandbox name, or
   * "account_NAME" for an account. name is a built-in service, or a custom
   * secret with a definition. The daemon keeps the value in the keychain.
   */
  async putSecret(scope: string, name: string, value: string, o: CallOptions = {}): Promise<Secret> {
    return this.#json(
      200,
      this.api.PUT("/v1/secrets/{scope}/{name}", { params: { path: { scope, name } }, body: { value }, signal: o.signal }),
    );
  }

  /**
   * putCustomSecret sets a custom secret and its definition: the hosts that
   * get the value, the places of a request where it goes, and the guest
   * variables that get the placeholder.
   */
  async putCustomSecret(
    scope: string,
    name: string,
    value: string,
    spec: CustomSecretSpec,
    o: CallOptions = {},
  ): Promise<Secret> {
    return this.#json(
      200,
      this.api.PUT("/v1/secrets/{scope}/{name}", {
        params: { path: { scope, name } },
        body: { value, custom: spec },
        signal: o.signal,
      }),
    );
  }

  /**
   * redefineCustomSecret changes the definition of a custom secret and keeps
   * its value. A part that spec does not have stays as it is. A new host
   * gets the value that the secret has.
   */
  async redefineCustomSecret(
    scope: string,
    name: string,
    spec: CustomSecretSpec,
    o: CallOptions = {},
  ): Promise<Secret> {
    return this.#json(
      200,
      this.api.PUT("/v1/secrets/{scope}/{name}", {
        params: { path: { scope, name } },
        body: { value: "", keep_value: true, custom: spec },
        signal: o.signal,
      }),
    );
  }

  /**
   * verifySecret asks the server of a built-in service if it accepts the
   * stored secret. The daemon sends one request that costs nothing.
   */
  async verifySecret(scope: string, name: string, o: CallOptions = {}): Promise<SecretVerification> {
    return this.#json(
      200,
      this.api.POST("/v1/secrets/{scope}/{name}/verify", { params: { path: { scope, name } }, signal: o.signal }),
    );
  }

  /** deleteSecret removes a secret. */
  async deleteSecret(scope: string, name: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/secrets/{scope}/{name}", { params: { path: { scope, name } }, signal: o.signal }));
  }

  /** startSecretLogin starts the operation of a login for a service secret. */
  async startSecretLogin(
    scope: string,
    name: string,
    req: SecretLoginRequest,
    o: IdempotentCallOptions = {},
  ): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/secrets/{scope}/{name}/login", {
          params: { path: { scope, name }, header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  /** setSecretHelper makes a secret that a credential helper gives. */
  async setSecretHelper(
    scope: string,
    name: string,
    ref: SecretHelperRef,
    o: IdempotentCallOptions = {},
  ): Promise<Secret> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.PUT("/v1/secrets/{scope}/{name}/helper", {
          params: { path: { scope, name }, header: { "Idempotency-Key": key } },
          body: ref,
          signal: o.signal,
        }),
      ),
    );
  }

  /** secretHelpers lists the credential helpers. */
  async secretHelpers(o: CallOptions = {}): Promise<SecretHelper[]> {
    return (await this.#json(200, this.api.GET("/v1/secret-helpers", { signal: o.signal }))).items;
  }

  /** secretHelperKeys lists the keys of a credential helper. */
  async secretHelperKeys(name: string, o: CallOptions = {}): Promise<SecretHelperKey[]> {
    return (
      await this.#json(200, this.api.GET("/v1/secret-helpers/{name}/keys", { params: { path: { name } }, signal: o.signal }))
    ).items;
  }

  /** listServices lists the built-in credential services. */
  async listServices(o: CallOptions = {}): Promise<Service[]> {
    return this.#json(200, this.api.GET("/v1/services", { signal: o.signal }));
  }

  // Approvals.

  /** listApprovals lists the approvals that wait for an answer. */
  async listApprovals(o: CallOptions = {}): Promise<Approval[]> {
    return this.#json(200, this.api.GET("/v1/approvals", { signal: o.signal }));
  }

  /** answerApproval answers an approval. */
  async answerApproval(id: string, a: ApprovalAnswer, o: CallOptions = {}): Promise<Approval> {
    return this.#json(200, this.api.POST("/v1/approvals/{id}", { params: { path: { id } }, body: a, signal: o.signal }));
  }

  // Templates.

  /** listTemplates lists the templates on the host. */
  async listTemplates(o: CallOptions = {}): Promise<Template[]> {
    return this.#json(200, this.api.GET("/v1/templates", { signal: o.signal }));
  }

  /**
   * pullTemplate starts the operation that pulls a template. ref is an
   * image reference, "oci-layout:/path[:tag]" or "docker-archive:/path.tar".
   */
  async pullTemplate(ref: string, o: IdempotentCallOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/templates/pull", {
          params: { header: { "Idempotency-Key": key } },
          body: { ref },
          signal: o.signal,
        }),
      ),
    );
  }

  /**
   * importTemplate sends an image as a tar stream to the daemon, and
   * returns the operation that makes the template from it. o.format is
   * "docker-archive" (the output of docker save) or "oci-layout" (an OCI
   * image layout in a tar stream). The call sends no Idempotency-Key and
   * does not send the stream again, because the client cannot read a
   * stream two times.
   */
  async importTemplate(body: TarBody, o: ImportTemplateOptions): Promise<Operation> {
    const format: string = o.format;
    if (format !== "docker-archive" && format !== "oci-layout") {
      throw new TypeError(`the template import format must be docker-archive or oci-layout, not ${goQuote(format)}`);
    }
    const q = new URLSearchParams({ format });
    if (o.tag) {
      q.set("tag", o.tag);
    }
    const res = await this.fetch(withQuery("/v1/templates/import", q), {
      method: "POST",
      headers: { "content-type": "application/x-tar" },
      body,
      duplex: "half",
      signal: o.signal,
    });
    return this.#operation(res, o.signal);
  }

  /** saveTemplate starts the operation that saves a sandbox as a template. */
  async saveTemplate(req: TemplateSave, o: IdempotentCallOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/templates/save", {
          params: { header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  /**
   * exportTemplate returns a template as a tar stream, which is an OCI image
   * layout and also a Docker archive. id is an ID, a digest or a reference.
   * The daemon first looks for secrets in the image, and gives a
   * SandpitError with the code conflict when it finds one. An error in the
   * middle breaks the connection, and the read of the stream fails. Cancel
   * the stream if you do not read it to the end.
   */
  async exportTemplate(id: string, o: CallOptions = {}): Promise<ReadableStream<Uint8Array>> {
    const res = await this.fetch(`/v1/templates/${encodeURIComponent(id)}/archive`, { signal: o.signal });
    return okStream(res, o.signal);
  }

  /**
   * pushTemplate starts the operation that copies a template to a registry,
   * with the registry logins of the host user. template is an ID, a digest
   * or a reference, and destination is the reference in the registry. The
   * daemon first looks for secrets in the image, as in exportTemplate.
   */
  async pushTemplate(template: string, destination: string, o: IdempotentCallOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/templates/push", {
          params: { header: { "Idempotency-Key": key } },
          body: { template, destination },
          signal: o.signal,
        }),
      ),
    );
  }

  /** deleteTemplate removes a template that no sandbox uses. id is an ID, a digest or a reference. */
  async deleteTemplate(id: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/templates/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  /**
   * pruneTemplates removes the templates that have no reference any more
   * and the files that a stopped pull left. With all, it also removes each
   * template that no sandbox uses. While a pull or a create runs, it gives
   * a SandpitError with the code conflict.
   */
  async pruneTemplates(o: PruneTemplatesOptions = {}): Promise<TemplatePruneResult> {
    return this.#json(
      200,
      this.api.POST("/v1/templates/prune", {
        body: { all: o.all ?? false, dry_run: o.dryRun ?? false },
        signal: o.signal,
      }),
    );
  }

  // The daemon.

  /** systemInfo gets the information of the daemon and the host. */
  async systemInfo(o: CallOptions = {}): Promise<SystemInfo> {
    return this.#json(200, this.api.GET("/v1/system/info", { signal: o.signal }));
  }

  /** health checks that the daemon works. */
  async health(o: CallOptions = {}): Promise<Health> {
    return this.#json(200, this.api.GET("/v1/system/health", { signal: o.signal }));
  }

  /** diskUsage gets the disk use of the templates and the sandboxes. */
  async diskUsage(o: CallOptions = {}): Promise<DiskUsage> {
    return this.#json(200, this.api.GET("/v1/system/df", { signal: o.signal }));
  }

  /**
   * daemonProfile records a performance profile of the daemon, in the
   * format of the Go tool pprof. A CPU profile takes the time of the option
   * seconds. Only a client of the local socket can get a profile. The
   * profile has no secrets. Cancel the stream if you do not read it to the
   * end.
   */
  async daemonProfile(o: DaemonProfileOptions = {}): Promise<ReadableStream<Uint8Array>> {
    const q = new URLSearchParams();
    if (o.kind) {
      q.set("kind", o.kind);
    }
    if (o.seconds !== undefined) {
      q.set("seconds", String(o.seconds));
    }
    const res = await this.fetch(withQuery("/v1/system/profile", q), { signal: o.signal });
    return okStream(res, o.signal);
  }

  /** clearMirror removes all data from the cache of the registry mirror, and returns the number of bytes that it removed. */
  async clearMirror(o: CallOptions = {}): Promise<number> {
    return (await this.#json(200, this.api.DELETE("/v1/system/mirror", { signal: o.signal }))).freed_bytes;
  }

  /** clearBuildCache removes the builder sandboxes that keep the build cache and that no build uses. */
  async clearBuildCache(o: CallOptions = {}): Promise<BuildCacheClear> {
    return this.#json(200, this.api.DELETE("/v1/system/build-cache", { signal: o.signal }));
  }

  /** daemonSettings gets the default backend and resources of new sandboxes. */
  async daemonSettings(o: CallOptions = {}): Promise<DaemonSettings> {
    return this.#json(200, this.api.GET("/v1/system/settings", { signal: o.signal }));
  }

  /** updateDaemonSettings changes the default backend or resources of new sandboxes. */
  async updateDaemonSettings(u: DaemonSettingsUpdate, o: CallOptions = {}): Promise<DaemonSettings> {
    return this.#json(200, this.api.PUT("/v1/system/settings", { body: u, signal: o.signal }));
  }

  /**
   * settings gets the keys of the settings file of the daemon with their
   * values. It needs a token with the scope admin. No value has a password or
   * a token.
   */
  async settings(o: CallOptions = {}): Promise<SettingsList> {
    return this.#json(200, this.api.GET("/v1/system/settings/keys", { signal: o.signal }));
  }

  /**
   * changeSettings sets or removes keys of the settings file in one step. The
   * daemon then reads its files again: an error of that is in reload.
   */
  async changeSettings(c: SettingsChange, o: CallOptions = {}): Promise<SettingsChangeResult> {
    return this.#json(200, this.api.PATCH("/v1/system/settings/keys", { body: c, signal: o.signal }));
  }

  /** setLogLevel changes the level of the daemon log until the daemon stops. */
  async setLogLevel(level: LogLevel, o: CallOptions = {}): Promise<void> {
    await this.#json(200, this.api.PUT("/v1/system/log-level", { body: { level }, signal: o.signal }));
  }

  /**
   * reloadDaemon makes the daemon read the settings and the policy again. A
   * part with an error keeps its old state, and does not reject the promise:
   * check ok and parts of the result.
   */
  async reloadDaemon(o: IdempotentCallOptions = {}): Promise<ReloadResult> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.POST("/v1/system/reload", { params: { header: { "Idempotency-Key": key } }, signal: o.signal }),
      ),
    );
  }

  /** shutdownDaemon tells the daemon to stop. The sandboxes keep running. */
  async shutdownDaemon(o: IdempotentCallOptions = {}): Promise<void> {
    await this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/system/shutdown", { params: { header: { "Idempotency-Key": key } }, signal: o.signal }),
      ),
    );
  }

  /** remoteAccess gets the state of the remote socket and the TLS listener. */
  async remoteAccess(o: CallOptions = {}): Promise<RemoteAccess> {
    return this.#json(200, this.api.GET("/v1/system/remote", { signal: o.signal }));
  }

  /**
   * createTLSClient makes a client certificate and a token for the TLS
   * listener, and returns the client bundle. The bundle has a private key
   * and a token: keep it in a file that only you can read. The call sends
   * no Idempotency-Key, so it does not send the request again.
   */
  async createTLSClient(req: TLSClientCreate, o: CallOptions = {}): Promise<TLSClientBundle> {
    return this.#json(201, this.api.POST("/v1/system/remote/tls-clients", { body: req, signal: o.signal }));
  }

  /** eventSinks lists the event sinks of the daemon. */
  async eventSinks(o: CallOptions = {}): Promise<EventSink[]> {
    return (await this.#json(200, this.api.GET("/v1/system/sinks", { signal: o.signal }))).items;
  }

  /** putEventSinkCredential sets the credential of an event sink. */
  async putEventSinkCredential(name: string, cred: EventSinkCredential, o: IdempotentCallOptions = {}): Promise<void> {
    await this.#retry(o, (key) =>
      this.#empty(
        this.api.PUT("/v1/system/sinks/{name}/credential", {
          params: { path: { name }, header: { "Idempotency-Key": key } },
          body: cred,
          signal: o.signal,
        }),
      ),
    );
  }

  /** driverPlugins lists the driver plug-ins of the daemon. */
  async driverPlugins(o: CallOptions = {}): Promise<DriverPlugin[]> {
    return (await this.#json(200, this.api.GET("/v1/system/plugins", { signal: o.signal }))).items;
  }

  // Skills.

  /**
   * listSkills lists the skills on the host. The name, the description and
   * the license come from the author of the skill, so they are untrusted
   * text.
   */
  async listSkills(o: CallOptions = {}): Promise<Skill[]> {
    return (await this.#json(200, this.api.GET("/v1/skills", { signal: o.signal }))).items;
  }

  /**
   * addSkill adds a skill, or replaces one. body is a tar stream with the
   * files of the skill, with SKILL.md in its top folder. The call sends no
   * Idempotency-Key and does not send the stream again.
   */
  async addSkill(body: TarBody, o: AddSkillOptions): Promise<Skill> {
    const q = new URLSearchParams({ source: o.source });
    const { name, commit, ref, path, scope, workspace } = o;
    for (const [k, v] of Object.entries({ name, commit, ref, path, scope, workspace, agents: o.agents?.join(",") })) {
      if (v) {
        q.set(k, v);
      }
    }
    if (o.replace) {
      q.set("replace", "true");
    }
    const res = await this.fetch(withQuery("/v1/skills", q), {
      method: "POST",
      headers: { "content-type": "application/x-tar" },
      body,
      duplex: "half",
      signal: o.signal,
    });
    return this.#object<Skill>(res, 200, "a skill", o.signal);
  }

  /** removeSkill removes a skill. */
  async removeSkill(skill: string, o: RemoveSkillOptions = {}): Promise<void> {
    const { scope, workspace, signal } = o;
    return this.#empty(
      this.api.DELETE("/v1/skills/{skill}", { params: { path: { skill }, query: { scope, workspace } }, signal }),
    );
  }

  // Agents.

  /**
   * listAgents lists the built-in agents and the agents of the user, with
   * the version that a new sandbox gets.
   * With check: true, the daemon first asks the vendors for the newest
   * versions, which can take up to one minute.
   */
  async listAgents(params: ListAgentsParams = {}, o: CallOptions = {}): Promise<AgentInfo[]> {
    return this.#json(200, this.api.GET("/v1/agents", { params: { query: params }, signal: o.signal }));
  }

  /**
   * updateAgent starts the operation that gives new sandboxes another
   * version of an agent. o.version selects the version.
   */
  async updateAgent(name: string, o: UpdateAgentOptions = {}): Promise<Operation> {
    const body: AgentUpdate = o.version === undefined ? {} : { version: o.version };
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/agents/{name}/update", {
          params: { path: { name }, header: { "Idempotency-Key": key } },
          body,
          signal: o.signal,
        }),
      ),
    );
  }

  /** agent gets one agent. definition is the text of the agent file of the user. */
  async agent(name: string, o: CallOptions = {}): Promise<AgentInfo> {
    return this.#json(200, this.api.GET("/v1/agents/{name}", { params: { path: { name } }, signal: o.signal }));
  }

  /** addAgent adds an agent from the text of an agent file. */
  async addAgent(req: AgentAdd, o: IdempotentCallOptions = {}): Promise<AgentInfo> {
    return this.#retry(o, (key) =>
      this.#json(
        201,
        this.api.POST("/v1/agents", { params: { header: { "Idempotency-Key": key } }, body: req, signal: o.signal }),
      ),
    );
  }

  /** removeAgent removes the agent file of an agent. */
  async removeAgent(name: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/agents/{name}", { params: { path: { name } }, signal: o.signal }));
  }

  /** checkModel checks the model server of a new sandbox. With list_only, it gets the models of the server. */
  async checkModel(req: ModelCheck, o: CallOptions = {}): Promise<ModelCheckResult> {
    return this.#json(200, this.api.POST("/v1/models/check", { body: req, signal: o.signal }));
  }

  // Kits, kit grants, host mounts and volumes.

  /** listKits lists the kits on the host. */
  async listKits(o: CallOptions = {}): Promise<Kit[]> {
    return (await this.#json(200, this.api.GET("/v1/kits", { signal: o.signal }))).items;
  }

  /** pullKit starts the operation that pulls a kit. */
  async pullKit(ref: string, o: IdempotentCallOptions = {}): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/kits/pull", { params: { header: { "Idempotency-Key": key } }, body: { ref }, signal: o.signal }),
      ),
    );
  }

  /** inspectKit checks a kit and gives what it asks for. */
  async inspectKit(req: KitInspectRequest, o: IdempotentCallOptions = {}): Promise<KitInspection> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.POST("/v1/kits/inspect", { params: { header: { "Idempotency-Key": key } }, body: req, signal: o.signal }),
      ),
    );
  }

  /** removeKit removes a kit that no sandbox uses. */
  async removeKit(id: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/kits/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  /** listKitGrants lists the kit grants. */
  async listKitGrants(o: CallOptions = {}): Promise<KitGrant[]> {
    return (await this.#json(200, this.api.GET("/v1/kits/grants", { signal: o.signal }))).items;
  }

  /** putKitGrant adds or replaces a kit grant. */
  async putKitGrant(req: KitGrantRequest, o: IdempotentCallOptions = {}): Promise<KitGrant> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.PUT("/v1/kits/grants", { params: { header: { "Idempotency-Key": key } }, body: req, signal: o.signal }),
      ),
    );
  }

  /** deleteKitGrant removes a kit grant. */
  async deleteKitGrant(id: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/kits/grants/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  /** listHostMounts lists the host mounts of the kits. */
  async listHostMounts(params: ListHostMountsParams = {}, o: CallOptions = {}): Promise<HostMount[]> {
    return (await this.#json(200, this.api.GET("/v1/kits/host-mounts", { params: { query: params }, signal: o.signal })))
      .items;
  }

  /** removeHostMount removes a host mount. */
  async removeHostMount(id: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/kits/host-mounts/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  /** listVolumes lists the volumes. */
  async listVolumes(params: ListVolumesParams = {}, o: CallOptions = {}): Promise<Volume[]> {
    return (await this.#json(200, this.api.GET("/v1/volumes", { params: { query: params }, signal: o.signal }))).items;
  }

  /** removeVolume removes a volume that no sandbox uses. */
  async removeVolume(name: string, o: RemoveVolumeOptions = {}): Promise<void> {
    return this.#empty(
      this.api.DELETE("/v1/volumes/{name}", {
        params: { path: { name }, query: { sandbox: o.sandbox || undefined } },
        signal: o.signal,
      }),
    );
  }

  /** listPackageCaches lists the package caches that sandboxes share. */
  async listPackageCaches(o: CallOptions = {}): Promise<PackageCache[]> {
    return (await this.#json(200, this.api.GET("/v1/caches", { signal: o.signal }))).items;
  }

  /** removePackageCache removes a package cache that no running sandbox uses, and its files. */
  async removePackageCache(cache: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/caches/{cache}", { params: { path: { cache } }, signal: o.signal }));
  }

  // The conversations of the agents that the daemon keeps.

  /**
   * listHistory lists the conversations of the agents that the daemon
   * keeps on its host, the last one first. The titles come from sandboxes:
   * escape the control characters before you show them on a terminal.
   */
  async listHistory(params: ListHistoryParams = {}, o: CallOptions = {}): Promise<HistoryEntry[]> {
    return (await this.#json(200, this.api.GET("/v1/history", { params: { query: params }, signal: o.signal }))).items;
  }

  /** removeHistory removes a conversation from the host. It does not change a sandbox. */
  async removeHistory(id: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/history/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  /**
   * historyTranscript returns a conversation as Markdown (UTF-8). The text
   * comes from a sandbox, so do not trust it, and it can have secrets.
   * Cancel the stream if you do not read it to the end.
   */
  async historyTranscript(id: string, o: CallOptions = {}): Promise<ReadableStream<Uint8Array>> {
    const res = await this.fetch(`/v1/history/${encodeURIComponent(id)}/transcript`, { signal: o.signal });
    return okStream(res, o.signal);
  }

  /**
   * historyFiles returns the files of a conversation as a tar stream. The
   * names are the paths in the home folder of the agent. Cancel the stream
   * if you do not read it to the end.
   */
  async historyFiles(id: string, o: CallOptions = {}): Promise<ReadableStream<Uint8Array>> {
    const res = await this.fetch(`/v1/history/${encodeURIComponent(id)}/files`, { signal: o.signal });
    return okStream(res, o.signal);
  }

  /**
   * restoreHistory copies a conversation to a running sandbox with the same
   * agent. The text can hold instructions of an attacker for the agent, so
   * call it only when the user asks for it.
   */
  async restoreHistory(id: string, sandbox: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(
      this.api.POST("/v1/history/{id}/restore", { params: { path: { id } }, body: { sandbox }, signal: o.signal }),
    );
  }

  // The tokens and the cost of the agents.

  /**
   * usage returns the tokens and the estimated cost of the agents. The
   * default is one item for each sandbox, for all days. since is a time as
   * an RFC 3339 text. A cost is an estimate and not an invoice.
   */
  async usage(params: UsageParams = {}, o: CallOptions = {}): Promise<UsageReport> {
    return this.#json(200, this.api.GET("/v1/usage", { params: { query: params }, signal: o.signal }));
  }

  /** sandboxBudget returns the budget of a sandbox and its use. */
  async sandboxBudget(id: string, o: CallOptions = {}): Promise<BudgetStatus> {
    return this.#json(200, this.api.GET("/v1/sandboxes/{id}/budget", { params: { path: { id } }, signal: o.signal }));
  }

  /**
   * putSandboxBudget gives a sandbox its own budget. A budget with no limit
   * turns the budget of the settings off for the sandbox.
   */
  async putSandboxBudget(id: string, budget: Budget, o: CallOptions = {}): Promise<BudgetStatus> {
    return this.#json(
      200,
      this.api.PUT("/v1/sandboxes/{id}/budget", { params: { path: { id } }, body: budget, signal: o.signal }),
    );
  }

  /** deleteSandboxBudget removes the budget of a sandbox itself. The budget of the settings applies again. */
  async deleteSandboxBudget(id: string, o: CallOptions = {}): Promise<BudgetStatus> {
    return this.#json(200, this.api.DELETE("/v1/sandboxes/{id}/budget", { params: { path: { id } }, signal: o.signal }));
  }

  // The alerts of the workspace guards.

  /**
   * checkSandboxGuards compares the files of the workspace that run programs
   * on the host with the start of the session. It returns the open alerts of
   * the sandbox that no earlier call returned.
   */
  async checkSandboxGuards(id: string, o: CallOptions = {}): Promise<GuardAlert[]> {
    return this.#json(200, this.api.POST("/v1/sandboxes/{id}/guard/check", { params: { path: { id } }, signal: o.signal }));
  }

  /** listGuardAlerts lists the alerts of the workspace guards, the newest first. */
  async listGuardAlerts(params: ListGuardAlertsParams = {}, o: CallOptions = {}): Promise<GuardAlert[]> {
    return this.#json(200, this.api.GET("/v1/guard/alerts", { params: { query: params }, signal: o.signal }));
  }

  /** guardAlert gives an alert with its change. The text comes from the sandbox. */
  async guardAlert(id: string, o: CallOptions = {}): Promise<GuardChange> {
    return this.#json(200, this.api.GET("/v1/guard/alerts/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  /**
   * restoreGuardAlert puts the copy of an alert back: a Git hook or a Git
   * config value that Sandpit removed, or a file as it was at the start of
   * the session. A hook runs on the host, so look at the change first.
   */
  async restoreGuardAlert(id: string, o: CallOptions = {}): Promise<GuardAlert> {
    return this.#json(200, this.api.POST("/v1/guard/alerts/{id}/restore", { params: { path: { id } }, signal: o.signal }));
  }

  /** acceptGuardAlert closes an alert, and changes no file. */
  async acceptGuardAlert(id: string, o: CallOptions = {}): Promise<GuardAlert> {
    return this.#json(200, this.api.POST("/v1/guard/alerts/{id}/accept", { params: { path: { id } }, signal: o.signal }));
  }

  /** deleteGuardAlert deletes an alert and its copy. */
  async deleteGuardAlert(id: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/guard/alerts/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  // API tokens.

  /** listTokens lists the API tokens. No call returns a token value again. */
  async listTokens(o: CallOptions = {}): Promise<Token[]> {
    return (await this.#json(200, this.api.GET("/v1/tokens", { signal: o.signal }))).items;
  }

  /**
   * createToken makes an API token. The answer has the value, once. The
   * call sends no Idempotency-Key, so it does not send the request again.
   */
  async createToken(req: TokenCreate, o: CallOptions = {}): Promise<TokenCreated> {
    return this.#json(201, this.api.POST("/v1/tokens", { body: req, signal: o.signal }));
  }

  /** deleteToken revokes an API token. id is the ID or the name. */
  async deleteToken(id: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(this.api.DELETE("/v1/tokens/{id}", { params: { path: { id } }, signal: o.signal }));
  }

  // MCP servers.

  /** listMCPServers lists the MCP servers. */
  async listMCPServers(params: ListMCPServersParams = {}, o: CallOptions = {}): Promise<McpServer[]> {
    return (await this.#json(200, this.api.GET("/v1/mcp/servers", { params: { query: params }, signal: o.signal }))).items;
  }

  /** mcpServer gets one MCP server. */
  async mcpServer(scope: string, name: string, o: CallOptions = {}): Promise<McpServer> {
    return this.#json(
      200,
      this.api.GET("/v1/mcp/servers/{scope}/{name}", { params: { path: { scope, name } }, signal: o.signal }),
    );
  }

  /** putMCPServer adds or replaces an MCP server. */
  async putMCPServer(scope: string, name: string, spec: McpServerSpec, o: IdempotentCallOptions = {}): Promise<McpServer> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.PUT("/v1/mcp/servers/{scope}/{name}", {
          params: { path: { scope, name }, header: { "Idempotency-Key": key } },
          body: spec,
          signal: o.signal,
        }),
      ),
    );
  }

  /** deleteMCPServer removes an MCP server, its helpers and its OAuth tokens. */
  async deleteMCPServer(scope: string, name: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(
      this.api.DELETE("/v1/mcp/servers/{scope}/{name}", { params: { path: { scope, name } }, signal: o.signal }),
    );
  }

  /** approveMCPServer approves the definition of an MCP server. */
  async approveMCPServer(scope: string, name: string, o: IdempotentCallOptions = {}): Promise<McpServer> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.POST("/v1/mcp/servers/{scope}/{name}/approve", {
          params: { path: { scope, name }, header: { "Idempotency-Key": key } },
          signal: o.signal,
        }),
      ),
    );
  }

  /** startMCPLogin starts the operation of an OAuth login for an MCP server. */
  async startMCPLogin(
    scope: string,
    name: string,
    req: McpLoginRequest,
    o: IdempotentCallOptions = {},
  ): Promise<Operation> {
    return this.#retry(o, (key) =>
      this.#json(
        202,
        this.api.POST("/v1/mcp/servers/{scope}/{name}/login", {
          params: { path: { scope, name }, header: { "Idempotency-Key": key } },
          body: req,
          signal: o.signal,
        }),
      ),
    );
  }

  /** deleteMCPLogin removes the OAuth tokens of an MCP server. */
  async deleteMCPLogin(scope: string, name: string, o: CallOptions = {}): Promise<void> {
    return this.#empty(
      this.api.DELETE("/v1/mcp/servers/{scope}/{name}/login", { params: { path: { scope, name } }, signal: o.signal }),
    );
  }

  // Organisation policy.

  /** orgPolicy gets the organisation policy and its state. */
  async orgPolicy(o: CallOptions = {}): Promise<OrgPolicy> {
    return this.#json(200, this.api.GET("/v1/policy/org", { signal: o.signal }));
  }

  /** reloadOrgPolicy tells the daemon to read the organisation policy again. */
  async reloadOrgPolicy(o: IdempotentCallOptions = {}): Promise<OrgPolicy> {
    return this.#retry(o, (key) =>
      this.#json(
        200,
        this.api.POST("/v1/policy/org/reload", { params: { header: { "Idempotency-Key": key } }, signal: o.signal }),
      ),
    );
  }

  // Streams: the events, the attach, SSH and display WebSockets, and the files.

  /**
   * events opens the event stream of the daemon (server-sent events). It
   * throws the error of the first connection. Read the events with for
   * await, and close the stream at the end. When the connection breaks,
   * the stream connects again with Last-Event-ID (see EventStream). A
   * line of the stream must be at most 1 MiB, and the data of one event
   * at most 4 MiB.
   */
  async events(filter: EventFilter = {}): Promise<EventStream> {
    // close ends the stream with the signal.
    const stop = this.#stopStreams.signal;
    const ended = filter.signal ? AbortSignal.any([filter.signal, stop]) : stop;
    return EventStream.open(async (lastEventId, signal) => {
      const q = new URLSearchParams();
      if (filter.types !== undefined && filter.types.length > 0) {
        q.set("types", filter.types.join(","));
      }
      if (filter.sandbox) {
        q.set("sandbox", filter.sandbox);
      }
      const headers: Record<string, string> = { accept: "text/event-stream" };
      if (lastEventId !== "") {
        headers["last-event-id"] = lastEventId;
      }
      const res = await this.fetch(withQuery("/v1/events", q), { headers, signal });
      return okStream(res, signal);
    }, { ...filter, signal: ended });
  }

  /**
   * ocsfEvents opens the event stream of the daemon in the OCSF format
   * (GET /v1/events?format=ocsf). It returns the stream of bytes: one OCSF
   * 1.10.0 record as JSON on each line (application/x-ndjson). Skip empty
   * lines: the daemon sends them to keep the connection open. The
   * metadata.sequence of a record is the sequence number of its event.
   *
   * The stream stays open until you cancel it, the signal aborts or the
   * connection breaks. Sandpit.close also ends it. It does not connect
   * again: to continue, call ocsfEvents again with lastEventId set to the
   * metadata.sequence of the last record. The SDK does not limit the
   * length of a line. ocsfEvents throws the error of the connection, and a
   * RequestError when the answer is not JSON lines, for example from an
   * older daemon. The records hold data from sandboxes, for example host
   * names: escape them before you show them.
   */
  async ocsfEvents(filter: OCSFEventFilter = {}): Promise<ReadableStream<Uint8Array>> {
    const ndjson = "application/x-ndjson";
    // close ends the stream with the signal.
    const stop = this.#stopStreams.signal;
    const signal = filter.signal ? AbortSignal.any([filter.signal, stop]) : stop;
    const q = new URLSearchParams({ format: "ocsf" });
    if (filter.types !== undefined && filter.types.length > 0) {
      q.set("types", filter.types.join(","));
    }
    if (filter.sandbox) {
      q.set("sandbox", filter.sandbox);
    }
    const headers: Record<string, string> = { accept: ndjson };
    if (filter.lastEventId) {
      headers["last-event-id"] = filter.lastEventId;
    }
    const res = await this.fetch(withQuery("/v1/events", q), { headers, signal });
    const body = await okStream(res, signal);
    const type = (res.headers.get("content-type") ?? "").split(";")[0].trim().toLowerCase();
    if (type !== ndjson) {
      await body.cancel().catch(() => undefined);
      throw new RequestError(`the daemon did not send OCSF records: the answer has the type ${goQuote(type)}`);
    }
    return body;
  }

  /**
   * attach connects to a command session (see createExec) with the attach
   * WebSocket, and starts to copy the input and the output. Use wait to
   * get the exit code. Call close, or abort the signal, to end the attach:
   * the command session keeps running in the sandbox. Each frame is at
   * most 1 MiB. An unknown session gives a SandpitError with the code
   * not_found.
   */
  async attach(execId: string, o: AttachOptions = {}): Promise<AttachSession> {
    const ws = await this.#webSocket(`/v1/execs/${encodeURIComponent(execId)}/attach`, MAX_ATTACH_FRAME, o.signal);
    return AttachSession.start(ws, o);
  }

  /**
   * dialSSH opens an SSH connection to a sandbox. It returns a Duplex
   * stream that carries the bytes of one SSH connection, as WebSocket
   * binary messages of at most 1 MiB. Give the stream to an SSH client,
   * and check the host key of the server against the key of sandboxSSH.
   *
   * A sandbox that does not run gives a SandpitError with the code
   * conflict. An old guest agent, or a sandbox with 32 open SSH
   * connections, gives the code unavailable: for an old guest agent, stop
   * and start the sandbox. The signal limits only the dial. Destroy or end
   * the stream when you are done.
   */
  async dialSSH(sandbox: string, o: CallOptions = {}): Promise<Duplex> {
    const ws = await this.#webSocket(`/v1/sandboxes/${encodeURIComponent(sandbox)}/ssh/connect`, MAX_SSH_MESSAGE, o.signal);
    return new SSHStream(ws);
  }

  /**
   * dialDisplay opens a VNC viewer connection to the display of a sandbox.
   * It returns a Duplex stream that carries the bytes of one RFB
   * connection (RFC 6143), as WebSocket binary messages of at most 1 MiB.
   * The guest VNC server offers the security type None.
   *
   * A sandbox with no display gives a SandpitError with the code conflict
   * and the reason display_off. A sandbox that does not run gives the code
   * conflict. A sandbox with 4 open viewers gives the code
   * too_many_requests. An organisation policy that does not allow the
   * display gives the code forbidden and the reason org_locked. A VNC
   * server that is not ready, or an old guest agent, gives the code
   * unavailable. The signal limits only the dial. Destroy or end the
   * stream when you are done.
   */
  async dialDisplay(sandbox: string, o: CallOptions = {}): Promise<Duplex> {
    const ws = await this.#webSocket(
      `/v1/sandboxes/${encodeURIComponent(sandbox)}/display/connect`,
      MAX_DISPLAY_MESSAGE,
      o.signal,
    );
    return new DisplayStream(ws);
  }

  /**
   * dialPort connects to a TCP port on the loopback address of a running
   * sandbox. The port needs no published port. It returns a Duplex stream
   * with a half close (see PortStream).
   *
   * A port with no server gives a SandpitError with the code conflict and
   * the reason port_closed. A sandbox that does not run gives the code
   * conflict. A sandbox with 128 open connections gives the code
   * too_many_requests. An old guest agent gives the code unavailable: stop
   * and start the sandbox. The signal limits only the dial. Destroy or end
   * the stream when you are done.
   */
  async dialPort(sandbox: string, port: number, o: CallOptions = {}): Promise<Duplex> {
    if (!Number.isInteger(port) || port < 1 || port > 65535) {
      throw new RangeError(`the port must be from 1 to 65535, not ${port}`);
    }
    const ws = await this.#webSocket(
      `/v1/sandboxes/${encodeURIComponent(sandbox)}/guest-ports/${port}/connect`,
      MAX_PORT_MESSAGE,
      o.signal,
    );
    return new PortStream(ws);
  }

  /**
   * copyFrom returns a tar stream of the absolute path in a sandbox. The
   * top entry has the base name of path. Cancel the stream if you do not
   * read it to the end.
   *
   * The stream comes from the guest, so it is untrusted, and nothing makes
   * the guest keep to one top entry. Before you write an entry to disk,
   * refuse an absolute name, a name with "..", and a link that points out
   * of the target folder. The SDK does not extract tar streams.
   */
  async copyFrom(sandbox: string, path: string, o: CopyFromOptions = {}): Promise<ReadableStream<Uint8Array>> {
    const res = await this.fetch(filesPath(sandbox, path, o.followLinks ?? false), {
      headers: { accept: "application/x-tar" },
      signal: o.signal,
    });
    return okStream(res, o.signal);
  }

  /**
   * copyTo sends a tar stream to a sandbox. The guest extracts it into the
   * folder at the absolute path. The guest refuses entries that go out of
   * the folder, never writes through a symbolic link, drops the set-user-ID
   * and set-group-ID bits, and skips devices and FIFOs. The call does not
   * send the stream again after an error.
   */
  async copyTo(sandbox: string, path: string, body: TarBody, o: CallOptions = {}): Promise<void> {
    const res = await this.fetch(filesPath(sandbox, path), {
      method: "PUT",
      headers: { "content-type": "application/x-tar" },
      body,
      duplex: "half",
      signal: o.signal,
    });
    if (res.status < 200 || res.status >= 300) {
      throw await readError(res, o.signal);
    }
    await readBody(res, MAX_ERROR_BODY, o.signal);
  }

  // #webSocket sends the WebSocket handshake for path through the
  // dispatcher of the client, with the token and the User-Agent. maxMessage
  // limits the size of each message that the client reads.
  async #webSocket(path: string, maxMessage: number, signal?: AbortSignal): Promise<WebSocketConnection> {
    checkPathSegments(path);
    const headers: Record<string, string> = {};
    if (this.#userAgent !== "") {
      headers["user-agent"] = this.#userAgent;
    }
    if (this.#token !== "") {
      headers.authorization = `Bearer ${this.#token}`;
    }
    const socket = await dialWebSocket({ dispatcher: this.dispatcher, origin: this.#origin, path, headers, signal });
    return new WebSocketConnection(socket, maxMessage);
  }
}

// CheckedRequest is the Request of the openapi-fetch client. It refuses a
// path segment that is empty, "." or "..", before the URL parser removes
// it (see checkPathSegments).
class CheckedRequest extends UndiciRequest {
  constructor(input: ConstructorParameters<typeof UndiciRequest>[0], init?: RequestInit) {
    if (typeof input === "string") {
      checkPathSegments(urlPath(input));
    }
    super(input, init);
  }
}

/** attemptPath returns the path of an attempt of a task. */
function attemptPath(task: string, attempt: number): string {
  return `/v1/tasks/${encodeURIComponent(task)}/attempts/${encodeURIComponent(String(attempt))}`;
}

// urlPath returns the path and the query of an absolute URL, with no
// change by the URL parser.
function urlPath(url: string): string {
  const scheme = url.indexOf("://");
  if (scheme < 0) {
    return url;
  }
  const slash = url.indexOf("/", scheme + 3);
  return slash < 0 ? "/" : url.slice(slash);
}

// answer waits for an answer of openapi-fetch. A JSON body that is not
// valid gives a RequestError with no part of the body.
async function answer<T>(p: Promise<Answer<T>>): Promise<Answer<T>> {
  try {
    return await p;
  } catch (err) {
    if (err instanceof SyntaxError) {
      throw new RequestError("the answer of the daemon is not valid JSON");
    }
    throw err;
  }
}
