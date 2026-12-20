// This file has a small HTTP server on a Unix socket that records the
// requests of the client and gives the answers of a test.

import { mkdtempSync, rmSync } from "node:fs";
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";

/** A request that the server got. */
export interface Recorded {
  method: string;
  url: string;
  headers: IncomingMessage["headers"];
  body: string;
}

/** The function that answers a request. */
export type Handler = (req: Recorded, res: ServerResponse, n: number) => void;

/** A test server on a Unix socket. */
export interface TestServer {
  socket: string;
  host: string;
  requests: Recorded[];
  handler: Handler;
  server: Server;
  close(): Promise<void>;
}

/** json writes a JSON answer. */
export function json(res: ServerResponse, status: number, body: unknown): void {
  const text = JSON.stringify(body);
  res.writeHead(status, { "content-type": "application/json", "content-length": Buffer.byteLength(text) });
  res.end(text);
}

/** startServer starts a test server. Change `handler` to change the answers. */
export async function startServer(): Promise<TestServer> {
  const dir = mkdtempSync(join(tmpdir(), "sdk-srv-"));
  const socket = join(dir, "d.sock");
  const ts: TestServer = {
    socket,
    host: `unix://${socket}`,
    requests: [],
    handler: (_req, res) => json(res, 200, {}),
    server: undefined as unknown as Server,
    async close() {
      ts.server.closeAllConnections();
      await new Promise<void>((resolve) => ts.server.close(() => resolve()));
      rmSync(dir, { recursive: true, force: true });
    },
  };
  ts.server = createServer((req, res) => {
    const chunks: Buffer[] = [];
    req.on("data", (c: Buffer) => chunks.push(c));
    req.on("end", () => {
      const r: Recorded = {
        method: req.method ?? "",
        url: req.url ?? "",
        headers: req.headers,
        body: Buffer.concat(chunks).toString("utf8"),
      };
      ts.requests.push(r);
      ts.handler(r, res, ts.requests.length);
    });
  });
  await new Promise<void>((resolve) => ts.server.listen(socket, () => resolve()));
  return ts;
}
