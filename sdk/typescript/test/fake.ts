// This file starts the fake daemon bin/sandpit-sdk-fake for the tests.
// make sdk-test gives its path in SANDPIT_SDK_FAKE.

import { spawn, type ChildProcess } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";

/** A running fake daemon. */
export interface Fake {
  /** The lines NAME=VALUE that the fake wrote, for example SANDPIT_HOST. */
  env: Record<string, string>;
  /** The token of the fake, with --require-token or --tls. */
  token: string;
  /** stop stops the fake and waits for its end. */
  stop(): Promise<void>;
}

/** fakePath returns the path of the fake daemon. */
export function fakePath(): string {
  const env = process.env.SANDPIT_SDK_FAKE;
  if (env) {
    return env;
  }
  const local = resolve(dirname(fileURLToPath(import.meta.url)), "../../../bin/sandpit-sdk-fake");
  if (existsSync(local)) {
    return local;
  }
  throw new Error("the fake daemon is not there: run make sdk-fake, or set SANDPIT_SDK_FAKE");
}

/** startFake starts the fake daemon with args and waits for SANDPIT_HOST. */
export async function startFake(...args: string[]): Promise<Fake> {
  const child: ChildProcess = spawn(fakePath(), [...args, "--stop-on-eof"], {
    stdio: ["pipe", "pipe", "pipe"],
  });
  let stderr = "";
  child.stderr?.setEncoding("utf8");
  child.stderr?.on("data", (s: string) => {
    stderr += s;
  });
  const env: Record<string, string> = {};
  const lines = createInterface({ input: child.stdout! });
  const ended = new Promise<void>((resolveEnd) => child.once("exit", () => resolveEnd()));
  await new Promise<void>((resolveReady, reject) => {
    const timer = setTimeout(() => reject(new Error(`the fake did not start in time: ${stderr}`)), 20_000);
    child.once("exit", (code) => {
      clearTimeout(timer);
      reject(new Error(`the fake stopped with code ${code}: ${stderr}`));
    });
    lines.on("line", (line) => {
      const i = line.indexOf("=");
      if (i > 0) {
        env[line.slice(0, i)] = line.slice(i + 1);
      }
      if (line.startsWith("SANDPIT_HOST=")) {
        clearTimeout(timer);
        resolveReady();
      }
    });
  });
  const token = env.SANDPIT_TOKEN_FILE ? readFileSync(env.SANDPIT_TOKEN_FILE, "utf8").trim() : "";
  return {
    env,
    token,
    async stop() {
      child.stdin?.end();
      const t = setTimeout(() => child.kill("SIGTERM"), 5_000);
      await ended;
      clearTimeout(t);
    },
  };
}
