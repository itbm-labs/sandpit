// A web server that counts its visits in Valkey (or Redis). It uses only
// modules of Node.js, so there is nothing to install.
import { createServer } from "node:http";
import { connect } from "node:net";
import { fileURLToPath } from "node:url";

/** countVisit adds one to the key "visits", and returns the new number. */
export function countVisit(port = 6379, host = "127.0.0.1") {
  return new Promise((resolve, reject) => {
    const socket = connect(port, host, () => socket.write("INCR visits\r\n"));
    socket.setTimeout(2000, () => socket.destroy(new Error("the database does not answer")));
    socket.on("error", reject);
    let reply = "";
    socket.on("data", (data) => {
      reply += data;
      if (!reply.includes("\r\n")) {
        return;
      }
      socket.end();
      // The reply is ":7" for the number 7, or "-ERR ..." for an error.
      if (/^:\d+\r\n/.test(reply)) {
        resolve(Number.parseInt(reply.slice(1), 10));
      } else {
        reject(new Error("the database refused the command"));
      }
    });
    socket.on("close", () => reject(new Error("the database closed the connection")));
  });
}

/** newServer returns the web server. count gives the number of visits. */
export function newServer(count = countVisit) {
  return createServer(async (_request, response) => {
    try {
      const visits = await count();
      response.writeHead(200, { "content-type": "text/plain" });
      response.end(`Hello from the sandbox. Visits: ${visits}\n`);
    } catch (error) {
      response.writeHead(503, { "content-type": "text/plain" });
      response.end(`The database is not available: ${error.message}\n`);
    }
  });
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const port = Number(process.env.PORT ?? 3000);
  newServer().listen(port, () => console.log(`The server listens on port ${port}.`));
}
