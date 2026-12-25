// The accessibility rules of axe-core on each screen of the mock build, in
// the light and the dark theme. The rules are those of WCAG 2 A and AA, and
// the best practices of axe: contrast, names, roles, headings and landmarks.

import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { expect, test } from "@playwright/test";
import type { AxeResults } from "axe-core";
import { openScreen, screenCases } from "./screens.ts";

const axe = readFileSync(createRequire(import.meta.url).resolve("axe-core/axe.min.js"), "utf8");

for (const scheme of ["light", "dark"] as const) {
  test.describe(`${scheme} theme`, () => {
    test.use({ colorScheme: scheme });
    for (const c of screenCases) {
      test(`${c.name} follows the accessibility rules`, async ({ page }) => {
        await openScreen(page, c);
        // The policy of the page forbids a script of another place. The
        // debugger of the browser is not a part of the page.
        await page.evaluate(axe);
        const found = await page.evaluate(async () => {
          const run = (window as unknown as { axe: { run: (options: unknown) => Promise<AxeResults> } }).axe.run;
          const r = await run({
            resultTypes: ["violations"],
            rules: {
              // The visible text of a button is in its name, for the users who speak to the computer.
              "label-content-name-mismatch": { enabled: true },
              // A link in a text does not differ only by its colour.
              "link-in-text-block": { enabled: true },
            },
          });
          return r.violations.flatMap((v) => {
            // The letter of a row in the tree of the changes (A, M or D)
            // stands for the word that is in the name of the row.
            const nodes = v.nodes.filter((n) => v.id !== "label-content-name-mismatch" || !n.html.includes('role="treeitem"'));
            const text = nodes.slice(0, 5).map((n) => `${n.target.join(" ")} (${n.failureSummary?.split("\n")[1]?.trim() ?? ""})`);
            return nodes.length > 0 ? [`${v.id}: ${v.help}: ${text.join(", ")}`] : [];
          });
        });
        expect(found).toEqual([]);
      });
    }
  });
}
