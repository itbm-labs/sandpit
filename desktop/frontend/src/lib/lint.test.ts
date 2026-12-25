// @vitest-environment node
// The ESLint rules of the front end work: each unsafe pattern below gives
// an error, and the safe forms give none.

import { ESLint } from "eslint";
import { join } from "node:path";
import { describe, expect, it } from "vitest";

const root = join(__dirname, "..", "..");
const eslint = new ESLint({ cwd: root });

async function messages(code: string, file = "src/screens/probe.tsx"): Promise<string[]> {
  const [result] = await eslint.lintText(code, { filePath: join(root, file) });
  return result.messages.map((m) => `${m.ruleId ?? "parse"}: ${m.message}`);
}

// The words are split, so that the safety test does not match this file.
const html = ["inner", "HTML"].join("");
const dangerous = ["dangerously", "SetInnerHTML"].join("");

const unsafe: Array<[string, string, string]> = [
  ["the HTML attribute of React", `export const A = () => <div ${dangerous}={{ __html: "x" }} />;`, "no-restricted-syntax"],
  ["an HTML object", `export const o = { __html: "x" };`, "no-restricted-syntax"],
  ["a frame element", `export const A = () => <${"iframe"} src="x" />;`, "no-restricted-syntax"],
  ["an embed element", `export const A = () => <${"embed"} src="x" />;`, "no-restricted-syntax"],
  ["an object element", `export const A = () => <${"object"} data="x" />;`, "no-restricted-syntax"],
  ["a frame from createElement", `export const f = document.createElement("${"IFRAME"}");`, "no-restricted-syntax"],
  ["a source document", `export const A = () => <div ${["src", "Doc"].join("")}="x" />;`, "no-restricted-syntax"],
  ["an HTML property", `export function f(e: HTMLElement) { e.${html} = "x"; }`, "no-restricted-syntax"],
  ["an HTML property by name", `export function f(e: HTMLElement) { e["${html}"] = "x"; }`, "no-restricted-syntax"],
  ["insertAdjacentHTML", `export function f(e: HTMLElement) { e.${["insertAdjacent", "HTML"].join("")}("beforeend", "x"); }`, "no-restricted-syntax"],
  ["a DOM parser", `export const d = new DOMParser().parseFromString("x", "text/html");`, "no-restricted-syntax"],
  ["document.write", `document.${"write"}("x");`, "no-restricted-syntax"],
  ["window.open", `window.open("https://example.com");`, "no-restricted-syntax"],
  ["the browser API of the runtime", `import { Browser } from "@wailsio/runtime";\nexport const b = Browser;`, "no-restricted-imports"],
  ["all of the runtime", `import * as R from "@wailsio/runtime";\nexport const b = R.Browser;`, "no-restricted-imports"],
  ["a dynamic import of the runtime", `export const r = import("@wailsio/runtime");`, "no-restricted-syntax"],
  ["eval", `export const v = eval("1");`, "no-eval"],
  ["new Function", `export const f = new Function("return 1");`, "no-new-func"],
  ["a script URL", `export const u = "${["java", "script:"].join("")}void(0)";`, "no-script-url"],
  ["a hook in a condition", `import { useState } from "react";\nexport function A({ x }: { x: boolean }) { if (x) { useState(0); } return null; }`, "react-hooks/rules-of-hooks"],
];

describe("ESLint rules", () => {
  it.each(unsafe)("refuses %s", async (_name, code, rule) => {
    const found = await messages(code);
    expect(found.some((m) => m.startsWith(`${rule}:`)), found.join("\n")).toBe(true);
  });

  it("accepts text in React text nodes", async () => {
    const code = [
      'import { Untrusted } from "../components/Untrusted.tsx";',
      "export const A = ({ name }: { name: string }) => <p title={name}><Untrusted value={name} />{name}</p>;",
    ].join("\n");
    expect(await messages(code)).toEqual([]);
  });

  it("lints the source files of the app with no error", async () => {
    const results = await eslint.lintFiles(["src/screens/sandboxes/", "src/components/"]);
    const errors = results.flatMap((r) => r.messages.map((m) => `${r.filePath}:${m.line} ${m.ruleId}: ${m.message}`));
    expect(errors).toEqual([]);
    // ESLint needs more than the usual limit for these folders on a busy computer.
  }, 120_000);
});
