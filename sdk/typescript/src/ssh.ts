// This file has the SSH stream of a sandbox (GET
// /v1/sandboxes/{id}/ssh/connect). The guest agent of the sandbox is the
// SSH server. The daemon carries the bytes of each SSH connection over a
// WebSocket, in binary messages, and it does not read them: the SSH
// protocol encrypts them from end to end between the SSH client and the
// guest agent. The rules follow the Go SDK (pkg/client/ssh.go).

import { Duplex } from "node:stream";
import { RequestError } from "./errors.js";
import { CloseCode, type WebSocketConnection } from "./websocket.js";

/** The largest message of the SSH stream, in bytes (1 MiB). The daemon refuses a larger message. */
export const MAX_SSH_MESSAGE = 1 << 20;

// The largest message that the client sends.
const maxSend = 64 * 1024;

/**
 * ByteStream is a Duplex stream that carries the bytes of one connection
 * over a WebSocket, in binary messages. SSHStream and DisplayStream use
 * it. A text message of the daemon closes the stream with a RequestError.
 * When the daemon closes the WebSocket with the code 1000, the stream
 * ends; another code gives a WebSocketCloseError.
 *
 * A WebSocket cannot close one direction only: end closes the WebSocket.
 * The stream then drops the bytes that come after its close frame, and it
 * ends when the daemon answers the close.
 */
export class ByteStream extends Duplex {
  readonly #ws: WebSocketConnection;
  readonly #name: string;
  #resume: (() => void) | undefined;

  /** The constructor starts to read the WebSocket. name is the name of the stream in the errors. */
  constructor(ws: WebSocketConnection, name: string) {
    super({ allowHalfOpen: false });
    this.#ws = ws;
    this.#name = name;
    ws.start({
      onMessage: (type, data) => this.#onMessage(type, data),
      onEnd: (err) => {
        if (err === undefined) {
          this.push(null);
        } else {
          this.destroy(err);
        }
      },
    });
  }

  override _read(): void {
    const r = this.#resume;
    this.#resume = undefined;
    r?.();
  }

  override _write(chunk: Buffer, _enc: BufferEncoding, cb: (err?: Error | null) => void): void {
    void this.#send(chunk).then(
      () => cb(),
      (err: unknown) => cb(err instanceof Error ? err : new Error(String(err))),
    );
  }

  override _final(cb: (err?: Error | null) => void): void {
    void this.#ws.close(CloseCode.Normal);
    cb();
  }

  override _destroy(err: Error | null, cb: (err?: Error | null) => void): void {
    if (!this.#ws.ended) {
      void this.#ws.close(err ? CloseCode.GoingAway : CloseCode.Normal);
    }
    const r = this.#resume;
    this.#resume = undefined;
    r?.();
    cb(err);
  }

  async #send(b: Buffer): Promise<void> {
    for (let off = 0; off < b.length; off += maxSend) {
      await this.#ws.send("binary", b.subarray(off, off + maxSend));
    }
  }

  // #onMessage pushes the bytes of a message. The WebSocket reads the next
  // message when the reader of the stream wants more bytes.
  async #onMessage(type: "text" | "binary", data: Buffer): Promise<void> {
    if (type !== "binary") {
      void this.#ws.close(CloseCode.UnsupportedData, `the ${this.#name} stream takes only binary messages`);
      this.destroy(new RequestError(`the daemon sent a text message on the ${this.#name} stream`));
      return;
    }
    if (this.destroyed) {
      return;
    }
    if (!this.push(data)) {
      await new Promise<void>((resolve) => {
        this.#resume = resolve;
      });
    }
  }
}

/**
 * SSHStream is a Duplex stream that carries the bytes of one SSH
 * connection to a sandbox. Give it to an SSH client, for example as the
 * sock option of the ssh2 package. The rules of ByteStream apply.
 */
export class SSHStream extends ByteStream {
  /** The constructor starts to read the WebSocket. Use Sandpit.dialSSH. */
  constructor(ws: WebSocketConnection) {
    super(ws, "SSH");
  }
}
