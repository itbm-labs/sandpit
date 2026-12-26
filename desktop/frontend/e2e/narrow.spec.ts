// Each screen at 800 pixels, the smallest width of the window: nothing is
// wider than the window, and each button of a row is in view.

import { expect, type Page, test } from "@playwright/test";
import { openScreen, screenCases } from "./screens.ts";

for (const width of [800, 1000]) {
  test.describe(`${width} pixels`, () => {
    test.use({ viewport: { width, height: 700 } });
    for (const c of screenCases.filter((x) => x.name !== "approval window")) {
      test(`${c.name} fits the window`, async ({ page }) => {
        await openScreen(page, c);
        // The font of another computer can be wider.
        await page.addStyleTag({ content: "table * { letter-spacing: 0.4px !important }" });
        const problems = await page.evaluate(() => {
          const out: string[] = [];
          const root = document.scrollingElement!;
          if (root.scrollWidth > root.clientWidth) {
            out.push(`the page is ${root.scrollWidth - root.clientWidth} pixels too wide`);
          }
          for (const el of document.querySelectorAll<HTMLElement>("main button, main a.btn, [role=dialog] button")) {
            const r = el.getBoundingClientRect();
            if (r.width === 0) {
              continue;
            }
            const name = el.getAttribute("aria-label") ?? el.textContent;
            if (r.left < 0 || r.right > window.innerWidth + 0.5) {
              out.push(`"${name}" is outside the window`);
              continue;
            }
            // The button is on top of the other cells of its row.
            const box = el.closest(".table-wrap")?.getBoundingClientRect();
            if (box && (r.left < box.left || r.right > box.right + 0.5)) {
              out.push(`"${name}" is outside its table`);
            }
          }
          return out;
        });
        expect(problems).toEqual([]);
      });
    }
  });
}

test("the sidebar has only icons in a narrow window, and each one has a name", async ({ page }) => {
  await page.setViewportSize({ width: 999, height: 700 });
  await page.goto("/#/sandboxes");
  const nav = page.getByRole("navigation", { name: "Screens" });
  const box = await nav.boundingBox();
  expect(box!.width).toBeLessThan(60);
  for (const name of ["Sandboxes", "History", "Usage", "Network policy", "Approvals", "Secrets", "MCP servers", "Templates", "Kits", "Settings"]) {
    await expect(nav.getByRole("link", { name: new RegExp(`^${name}`) })).toBeVisible();
  }
  await page.setViewportSize({ width: 1000, height: 700 });
  await expect(nav.getByText("Network policy")).toBeVisible();
  expect((await nav.boundingBox())!.width).toBeGreaterThan(150);
});

test("the columns with the least value go away in a narrow window", async ({ page }) => {
  await page.setViewportSize({ width: 800, height: 600 });
  await page.goto("/#/sandboxes");
  const heads = page.getByTestId("sandboxes-table").getByRole("columnheader");
  await expect(heads).toHaveText(["Name", "Agent", "Workspace", "State", "Actions"]);
  await expect(page.getByRole("button", { name: "More actions for claude-sandpit" })).toBeInViewport({ ratio: 1 });
  await page.setViewportSize({ width: 1400, height: 600 });
  await expect(heads).toHaveText(["Name", "Agent", "Workspace", "Backend", "State", "CPU", "Memory", "Actions"]);
});

test("a long folder keeps its last part, and a short one stays whole", async ({ page }) => {
  await page.setViewportSize({ width: 1100, height: 700 });
  await page.goto("/#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await page.evaluate(() => {
    const s = window.__sandpitMock!.state().sandboxes;
    s[0].workspace = "/home/dev/src/company/services/payments-api";
    s[1].workspace = "/srv/web";
  });
  await page.getByRole("button", { name: "Refresh" }).click();
  const cut = (path: string) => page.getByTitle(path, { exact: true }).locator(".untrusted").evaluateAll((parts) => parts.map((x) => x.scrollWidth > x.clientWidth));
  await expect(page.getByTitle("/home/dev/src/company/services/payments-api")).toBeVisible();
  expect(await cut("/home/dev/src/company/services/payments-api")).toEqual([true, false]);
  expect(await cut("/srv/web")).toEqual([false, false]);
});

test("long names stay whole, and do not break the buttons of a row", async ({ page }) => {
  await page.setViewportSize({ width: 900, height: 600 });
  await page.goto("/#/settings/app");
  await expect(page.getByTestId("settings-tab-app")).toBeVisible();
  const name = "claude-authentication-service-of-the-session-store-for-tenants-2";
  await page.evaluate((n) => {
    const s = window.__sandpitMock!.state();
    s.sandboxes[0].name = n;
    s.secrets[2].name = n;
    s.templates[0].ref = `registry.example.com:5000/platform/${n}:1`;
    window.location.hash = "#/sandboxes";
  }, name);
  // The buttons of a row are in one line.
  const oneLine = async (testId: string) => {
    const tops = await page.getByTestId(testId).first().locator(".actions button").evaluateAll((all) => all.map((b) => Math.round(b.getBoundingClientRect().top)));
    expect(tops.length).toBeGreaterThan(0);
    expect(new Set(tops).size).toBe(1);
  };
  const link = page.getByRole("link", { name });
  await expect(link).toBeVisible();
  expect(await link.evaluate((a) => a.scrollWidth <= a.clientWidth)).toBe(true);
  await oneLine("sandbox-row");
  await page.goto("/#/secrets");
  await expect(page.getByTestId("custom-row")).toContainText(name);
  await oneLine("custom-row");
  await page.goto("/#/templates");
  await expect(page.getByTestId("template-row").first()).toBeVisible();
  // "claude" is one word.
  const agent = page.getByTestId("template-row").filter({ hasText: name }).getByText("claude", { exact: true });
  expect((await agent.boundingBox())!.height).toBeLessThan(26);
});

for (const width of [800, 1000]) {
  test(`the buttons cover no column of the event sinks and of the MCP servers at ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 });
    // The number of pixels that the table is wider than its frame.
    const tooWide = (testId: string) =>
      page.getByTestId(testId).evaluate((t) => {
        const wrap = t.closest(".table-wrap")!;
        return wrap.scrollWidth - wrap.clientWidth;
      });
    await page.goto("/#/settings/sinks");
    await expect(page.getByTestId("sink-row")).toHaveCount(3);
    expect(await tooWide("sinks-table")).toBe(0);
    await page.evaluate(() => {
      window.__sandpitMock!.state().sinks[1].name = "audit-collector-of-the-platform-team-in-europe";
    });
    await page.getByTestId("sinks-refresh").click();
    await expect(page.getByTestId("sinks-table")).toContainText("audit-collector-of-the-platform-team-in-europe");
    expect(await tooWide("sinks-table")).toBe(0);
    await page.goto("/#/mcp");
    await expect(page.getByTestId("mcp-row").first()).toBeVisible();
    expect(await tooWide("mcp-table")).toBe(0);
  });
}

// wholeText tells if each cell with the text shows all of it, and if its table is
// not wider than its frame. A cell of a hidden column does not show the text.
async function wholeText(page: Page, text: string) {
  const all = page.getByText(text, { exact: true });
  await expect(all.first()).toBeVisible();
  return all.evaluateAll((found) =>
    found.every((x) => {
      const cell = x.closest(".cell-wrap, .cell-clip")!;
      const wrap = x.closest(".table-wrap")!;
      return cell.scrollWidth <= cell.clientWidth && cell.scrollHeight <= cell.clientHeight && wrap.scrollWidth <= wrap.clientWidth;
    }),
  );
}

for (const width of [800, 1000, 1200]) {
  test(`the program of a plug-in is not cut at ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 });
    await page.goto("/#/settings/plugins");
    expect(await wholeText(page, "/usr/local/lib/sandpit/plugins/sandpit-firecracker")).toBe(true);
    // A path that needs more than three lines.
    const path = "/home/dev/.local/share/sandpit/driver-plugins/2026.12/linux-amd64/release/bin/sandpit-driver-cloud-hypervisor";
    await page.evaluate((p) => {
      window.__sandpitMock!.state().plugins[0].path = p;
    }, path);
    await page.getByTestId("plugins-refresh").click();
    expect(await wholeText(page, path)).toBe(true);
  });
}

// A window that is narrower than 1160 pixels does not show the column of the
// rule.
for (const width of [1160, 1200]) {
  test(`the rule of a decision is not cut at ${width} pixels`, async ({ page }) => {
    await page.setViewportSize({ width, height: 700 });
    await page.goto("/#/settings/app");
    await expect(page.getByTestId("settings-tab-app")).toBeVisible();
    // The rule of each host that no rule allows.
    const rule = "preset:default-deny";
    await page.evaluate((id) => {
      for (const r of window.__sandpitMock!.state().records) {
        r.rule_id = id;
      }
      window.location.hash = "#/sandboxes/sb-2b81d0/network";
    }, rule);
    await expect(page.getByTestId("network-row")).toHaveCount(2);
    expect(await wholeText(page, rule)).toBe(true);
  });
}

test("the command palette keeps the name of a sandbox in one line beside a long folder", async ({ page }) => {
  await page.goto("/#/settings/app");
  await expect(page.getByTestId("settings-tab-app")).toBeVisible();
  await page.evaluate(() => {
    window.__sandpitMock!.state().sandboxes[0].workspace = "/home/dev/src/customers/acme-international/platform/services/session-store";
  });
  await page.getByTestId("nav-find").click();
  const item = page.getByTestId("palette-item").filter({ hasText: "claude-sandpit" }).first();
  await expect(item).toBeVisible();
  const heights = await page.getByTestId("palette-item").evaluateAll((all) => all.map((x) => Math.round(x.getBoundingClientRect().height)));
  expect(new Set(heights).size).toBe(1);
});
