// This file has the stream to a TCP port of a sandbox (GET
// /v1/sandboxes/{id}/guest-ports/{port}/connect). The daemon connects to the
// port on the loopback address of the sandbox and carries the bytes over a
// WebSocket, in binary messages. It opens no port on its host. The rules
// follow the Go SDK (pkg/client/portconnect.go).

import { ByteStream } from "./ssh.js";
import type { WebSocketConnection } from "./websocket.js";

/** The largest message of the port stream, in bytes (1 MiB). The daemon refuses a larger message. */
export const MAX_PORT_MESSAGE = 1 << 20;

/**
 * PortStream is a Duplex stream that carries the bytes of one connection to a
 * TCP port of a sandbox. The bytes come from the sandbox: they are untrusted.
 *
 * Each direction ends on its own, as with a net.Socket with allowHalfOpen:
 * end tells the server that no more data comes, and the stream still gives
 * the data of the server. After the "end" event, call end too. A connection
 * that the server resets gives an error.
 */
export class PortStream extends ByteStream {
  /** The constructor starts to read the WebSocket. Use Sandpit.dialPort. */
  constructor(ws: WebSocketConnection) {
    super(ws, "port", true);
  }
}
