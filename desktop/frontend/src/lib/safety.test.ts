// @vitest-environment node
// The safety rules of the front end, checked on the source text: no file
// of the app puts HTML into the page or shows a frame. ESLint has the same
// rules (see lint.test.ts). This test also catches a rule that somebody
// turns off with an ESLint comment. The test files and the generated
// bindings are not part of this check.

import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { describe, expect, it } from "vitest";
import { CSP } from "../../vite.config.ts";

const root = join(__dirname, "..", "..");
const src = join(root, "src");

// The words are split, so that this file does not match itself.
const banned: RegExp[] = [
  new RegExp(["dangerously", "SetInnerHTML"].join("")),
  new RegExp(["inner", "HTML"].join("")),
  new RegExp(["outer", "HTML"].join("")),
  new RegExp(["insertAdjacent", "HTML"].join("")),
  new RegExp(["createContextual", "Fragment"].join("")),
  new RegExp(["setHTML", "Unsafe"].join("")),
  new RegExp(["src", "doc"].join(""), "i"),
  new RegExp(["document", "\\.write"].join("")),
  new RegExp(["<", "(iframe|frame|frameset|embed|object|portal|webview)\\b"].join(""), "i"),
  new RegExp(["eslint-disable[^\\n]*no-restricted-", "(syntax|imports)"].join("")),
];

function files(dir: string): string[] {
  const out: string[] = [];
  for (const name of readdirSync(dir)) {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) {
      if (path !== join(src, "bindings")) {
        out.push(...files(path));
      }
      continue;
    }
    if (/\.(ts|tsx|js|css|html)$/.test(name) && !/\.test\.(ts|tsx)$/.test(name)) {
      out.push(path);
    }
  }
  return out;
}

describe("source safety", () => {
  const all = [...files(src), join(root, "index.html")];

  it("checks the files of the app", () => {
    expect(all.length).toBeGreaterThan(20);
    expect(all.some((f) => f.endsWith(join("screens", "sandboxes", "index.tsx")))).toBe(true);
  });

  it("puts no HTML into the page and shows no frame", () => {
    const found: string[] = [];
    for (const file of all) {
      const text = readFileSync(file, "utf8");
      for (const re of banned) {
        if (re.test(text)) {
          found.push(`${relative(root, file)}: ${re.source}`);
        }
      }
    }
    expect(found).toEqual([]);
  });

  it("has no inline script in index.html", () => {
    const html = readFileSync(join(root, "index.html"), "utf8");
    const scripts = [...html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script\b[^>]*>/gi)];
    expect(scripts.length).toBe(1);
    for (const s of scripts) {
      expect(s[1]).toMatch(/\bsrc="/);
      expect(s[2].trim()).toBe("");
    }
    expect(html).not.toMatch(/\son[a-z]+=/i);
  });

  it("blocks frames, objects and inline scripts in the policy", () => {
    const rules = new Map(CSP.split("; ").map((r) => [r.split(" ")[0], r.slice(r.indexOf(" ") + 1)]));
    expect(rules.get("frame-src")).toBe("'none'");
    expect(rules.get("child-src")).toBe("'none'");
    expect(rules.get("object-src")).toBe("'none'");
    expect(rules.get("script-src")).toBe("'self'");
    expect(rules.get("default-src")).toBe("'self'");
    expect(CSP).not.toMatch(/unsafe-eval/);
  });
});
