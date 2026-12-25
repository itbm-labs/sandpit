// sandpit-sdk is the TypeScript SDK of the Sandpit daemon API.
//
// Make a client with Sandpit.connect or Sandpit.fromEnv, then call its
// helpers. See the README of the package.

export {
  DEFAULT_MAX_PATCH_BYTES,
  DEFAULT_MAX_RESPONSE_BYTES,
  Env,
  MAX_ERROR_BODY,
  Sandpit,
  type AddSkillOptions,
  type CallOptions,
  type CheckpointDiffOptions,
  type DaemonProfileOptions,
  type DeletePolicyRulesParams,
  type DiffOptions,
  type ExportSandboxOptions,
  type IdempotentCallOptions,
  type ImportSandboxOptions,
  type ImportTemplateOptions,
  type ListAgentsParams,
  type ListGuardAlertsParams,
  type ListHistoryParams,
  type ListHostMountsParams,
  type ListMCPServersParams,
  type ListPolicyRulesParams,
  type ListSandboxesParams,
  type ListVolumesParams,
  type OCSFEventFilter,
  type PatchOptions,
  type PatchTextOptions,
  type PolicyConnectionsParams,
  type PolicyLogOCSFParams,
  type PolicyLogParams,
  type PruneTemplatesOptions,
  type ReleaseBuilderOptions,
  type RemoveSandboxOptions,
  type RemoveSkillOptions,
  type RemoveVolumeOptions,
  type RestartSandboxOptions,
  type SandboxLogsOptions,
  type SandboxMCPOptions,
  type SandpitOptions,
  type StartSandboxOptions,
  type StopSandboxOptions,
  type TarBody,
  type UnpublishPortOptions,
  type UpdateAgentOptions,
  type UsageParams,
  type WaitOptions,
} from "./client.js";
export {
  DEFAULT_DETACH_KEYS,
  DetachedError,
  Detacher,
  FrameType,
  MAX_ATTACH_FRAME,
  NoExitCodeError,
  decodeAttachFrame,
  encodeAttachFrame,
  parseExitPayload,
  type AttachFrame,
  type AttachOptions,
  AttachSession,
  type InputSource,
  type OutputSink,
} from "./attach.js";
export {
  Code,
  ForeignDaemonError,
  HostError,
  Reason,
  RequestError,
  SandpitError,
  TLSBundleError,
  UnreachableError,
  UnsafeDirError,
  errorFromAnswer,
  errorFromOperation,
  isConflict,
  isForbidden,
  isNotFound,
  isNotImplemented,
  isSandpitError,
  isUnauthenticated,
  isUnreachable,
  type SandpitErrorInit,
} from "./errors.js";
export {
  EventStream,
  MAX_SSE_DATA,
  MAX_SSE_LINE,
  MAX_SSE_RETRY,
  SSEParser,
  decodeEvent,
  type EventConnector,
  type EventFilter,
  type SSEMessage,
} from "./events.js";
export { filesPath, type CopyFromOptions } from "./files.js";
export { LogStream, MAX_LOG_LINE, decodeLogLine } from "./logs.js";
export {
  PIPE_PREFIX,
  dialStdioArgs,
  formatHost,
  isRemoteHost,
  parseHost,
  parsePipeHost,
  sshArgs,
  sshCommandArgs,
  type DaemonHost,
  type HostKind,
  type ParseHostOptions,
} from "./host.js";
export { checkRuntimeDir, defaultSocket, pipeName, runtimeDir, windowsRuntimeDir, type PathEnv } from "./paths.js";
export { DisplayStream, MAX_DISPLAY_MESSAGE, MAX_DISPLAY_VIEWERS } from "./display.js";
export { MAX_PORT_MESSAGE, PortStream } from "./port.js";
export { MAX_SSH_MESSAGE, SSHStream } from "./ssh.js";
export { cleanLines, cleanText } from "./text.js";
export {
  MAX_TLS_BUNDLE_SIZE,
  MAX_TOKEN_LENGTH,
  TLS_BUNDLE_FORMAT,
  checkToken,
  parseTLSBundle,
  readTLSBundle,
  tlsOptionsFromBundle,
  type TLSOptions,
} from "./tls.js";
export {
  IDLE_TIMEOUT,
  LOCAL_BASE_URL,
  LOCAL_DIAL_TIMEOUT,
  TLS_DIAL_TIMEOUT,
  baseURL,
  createDispatcher,
  resolveHost,
  type DispatcherOptions,
} from "./transport.js";
export {
  DEFAULT_SSH_COMMAND,
  MAX_SSH_COMMAND,
  MAX_SSH_CONNECTIONS,
  SSHConnection,
  SSHError,
  checkSSHCommand,
  createSSHDispatcher,
  type SSHDispatcherOptions,
} from "./transport-ssh.js";
export { VERSION } from "./version.js";
export { WebSocketCloseError, WebSocketProtocolError } from "./websocket.js";
export { API_VERSION, operations, type Method, type OperationId, type OperationInfo, type Scope } from "./generated/operations.js";
export type { components, paths } from "./generated/schema.js";
export type * from "./generated/types.js";
