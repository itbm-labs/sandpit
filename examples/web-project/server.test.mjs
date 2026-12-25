import assert from "node:assert/strict";
import { createServer } from "node:net";
import { test } from "node:test";
import { countVisit, newServer } from "./server.mjs";

/** listen starts a server on a free port, and stops it after the test. */
function listen(t, server) {
  t.after(() => server.close());
  return new Promise((resolve) => {
    server.listen(0, "127.0.0.1", () => resolve(server.address().port));
  });
}

test("the page shows the number of visits", async (t) => {
  const port = await listen(t, newServer(async () => 7));
  const response = await fetch(`http://127.0.0.1:${port}/`);
  assert.equal(response.status, 200);
  assert.equal(await response.text(), "Hello from the sandbox. Visits: 7\n");
});

test("the page tells when the database is not available", async (t) => {
  const count = async () => {
    throw new Error("no answer");
  };
  const port = await listen(t, newServer(count));
  const response = await fetch(`http://127.0.0.1:${port}/`);
  assert.equal(response.status, 503);
});

test("countVisit reads the reply of the database", async (t) => {
  const replies = [":41\r\n", "-ERR unknown command\r\n"];
  const database = createServer((socket) => socket.once("data", () => socket.end(replies.shift())));
  const port = await listen(t, database);
  assert.equal(await countVisit(port), 41);
  await assert.rejects(countVisit(port), /refused the command/);
});
