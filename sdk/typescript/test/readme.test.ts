// The TypeScript examples of README.md run against the fake daemon.

import { readFileSync } from "node:fs";
import { PassThrough, Readable } from "node:stream";
import ts from "typescript";
import { describe, expect, it, vi } from "vitest";

import * as sdk from "../src/index.js";
import { startFake } from "./fake.js";

const readme = readFileSync(new URL("../README.md", import.meta.url), "utf8");
const examples = [...readme.matchAll(/^```ts\n([^]*?)^```$/gm)].map((m) => m[1]!);

// The fake daemon has other names and commands than the examples.
const names: [string, string][] = [
  ['"my-box"', '"sdk-claude"'],
  ['["sh"]', '["echo", "hi"]'],
];

// Enough stops an example that reads events with no end.
class Enough extends Error {}

// compile makes a function of an example. The names of its imports are
// arguments.
function compile(source: string, args: string[]): (...values: unknown[]) => Promise<void> {
  const file = ts.createSourceFile("example.ts", source, ts.ScriptTarget.ES2022);
  const imports: string[] = [];
  let body = source;
  for (const s of file.statements.filter(ts.isImportDeclaration).reverse()) {
    const text = source.slice(s.getStart(file), s.end);
    expect(text).toMatch(/^import \{ [\w, ]+ \} from "sandpit-sdk";$/);
    imports.push(text.slice("import ".length, text.lastIndexOf(" from ")));
    body = body.slice(0, s.getStart(file)) + body.slice(s.end);
  }
  const { outputText } = ts.transpileModule(body, { compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext } });
  const uses = imports.map((i) => `const ${i} = sdk;`).join("\n");
  // The examples use await outside a function.
  return new Function("sdk", ...args, `return (async () => { ${uses}\n${outputText}\n})();`) as (...values: unknown[]) => Promise<void>;
}

describe("README.md", () => {
  it("has examples", () => {
    expect(examples.length).toBeGreaterThanOrEqual(5);
    for (const [name] of names) {
      expect(examples.some((e) => e.includes(name)), name).toBe(true);
    }
  });

  it.each(examples.map((e, i) => [i + 1, e] as const))("runs example %i", async (_, example) => {
    const source = names.reduce((s, [name, value]) => s.replaceAll(name, value), example);
    const fake = await startFake("--events", "20ms", "--agent-states");
    const sandpit = sdk.Sandpit.connect({ host: fake.env.SANDPIT_HOST! });
    vi.stubEnv("SANDPIT_HOST", fake.env.SANDPIT_HOST);
    const printed: unknown[][] = [];
    const console = {
      log(...args: unknown[]) {
        printed.push(args);
        if (source.includes(".events(") && printed.length === 3) {
          throw new Enough();
        }
      },
    };
    const process = { stdin: Readable.from([Buffer.from("hello\n")]), stdout: new PassThrough() };
    try {
      await compile(source, ["sandpit", "console", "process"])(sdk, sandpit, console, process);
    } catch (err) {
      if (!(err instanceof Enough)) {
        throw err;
      }
    } finally {
      vi.unstubAllEnvs();
      await sandpit.close();
      await fake.stop();
    }
  });
});
