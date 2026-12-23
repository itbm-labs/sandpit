// This file has the display stream of a sandbox (GET
// /v1/sandboxes/{id}/display/connect). A sandbox made with a display has a
// virtual X server with a VNC server in the guest. The daemon carries the
// bytes of each VNC viewer connection over a WebSocket, in binary
// messages, and it does not read them. The rules follow the Go SDK
// (pkg/client/display.go).
//
// The guest VNC server asks for no password: the daemon is the only way
// in, and the API token or the local socket controls who can connect. A
// program that gives the stream to a VNC viewer on the host must keep the
// viewer port private, or add its own password, as "sandpit display" does.

import { ByteStream } from "./ssh.js";
import type { WebSocketConnection } from "./websocket.js";

/** The largest message of the display stream, in bytes (1 MiB). The daemon refuses a larger message. */
export const MAX_DISPLAY_MESSAGE = 1 << 20;

/** The largest number of open viewers of one sandbox display. A fifth viewer gives the code too_many_requests. */
export const MAX_DISPLAY_VIEWERS = 4;

/**
 * DisplayStream is a Duplex stream that carries the bytes of one RFB (VNC)
 * connection (RFC 6143) to the display of a sandbox. The guest VNC server
 * offers the security type None. Give the stream to an RFB client. The
 * rules of ByteStream apply.
 */
export class DisplayStream extends ByteStream {
  /** The constructor starts to read the WebSocket. Use Sandpit.dialDisplay. */
  constructor(ws: WebSocketConnection) {
    super(ws, "display");
  }
}
