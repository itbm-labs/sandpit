// XSS probes. The scenario "xss" of the mock puts HTML, script links, bidi
// controls and control characters into every text that comes from the
// daemon or a guest. The app must show each one as plain text: no element
// of a probe gets into the page, no probe runs, and no bidi control or
// control character reaches the screen.

import { expect, type Page, test } from "@playwright/test";
import { probes } from "../src/mock/probes.ts";

// The test looks for the characters that the app must not show.
// eslint-disable-next-line no-control-regex
const unsafe = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u061c\u200b-\u200f\u2028-\u202e\u2060-\u206f\ufeff]/;

test.beforeEach(async ({ page }) => {
  page.on("pageerror", (err) => {
    throw err;
  });
  page.on("dialog", (d) => {
    throw new Error(`the page opened a dialog: ${d.message()}`);
  });
});

async function expectNoInjection(page: Page): Promise<void> {
  // The probes had time to load and run.
  await page.waitForTimeout(300);
  await expect(page.locator("iframe, frame, embed, object, img, svg, video, audio, portal")).toHaveCount(0);
  const scripts = await page.locator("script").evaluateAll((els) => els.map((e) => (e as HTMLScriptElement).src));
  for (const src of scripts) {
    expect(src, "every script of the page is a file of the app").toMatch(/^http:\/\/127\.0\.0\.1:\d+\/assets\//);
  }
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
  const text = await page.evaluate(() => document.body.innerText);
  expect(text, "no bidi control or control character on the screen").not.toMatch(unsafe);
  const titles = await page.locator("[title]").evaluateAll((els) => els.map((e) => e.getAttribute("title") ?? ""));
  for (const t of titles) {
    expect(t).not.toMatch(unsafe);
  }
  const hrefs = await page.locator("a[href]").evaluateAll((els) => els.map((e) => e.getAttribute("href") ?? ""));
  for (const h of hrefs) {
    expect(h, "every link is a route of the app").toMatch(/^#\//);
  }
}

test("the Sandboxes screen shows the probes as text", async ({ page }) => {
  // One probe is in the column Backend, which needs a very wide window here.
  await page.setViewportSize({ width: 2400, height: 800 });
  await page.goto("/?mock=xss#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  const table = page.getByTestId("sandboxes-table");
  // The probes show as text: the "<" and the attribute text are visible.
  await expect(table).toContainText(probes.img.slice(0, 30));
  await expect(table).toContainText(probes.iframe.slice(0, 30));
  await expect(table).toContainText(probes.script.slice(0, 20));
  // The bidi override is replaced, so the name shows in its true order.
  await expect(table).toContainText("invoice-\uFFFDfdp.exe");
  await expect(table).toContainText("\uFFFDadmin\uFFFD sandbox");
  await expect(table).toContainText("git\uFFFDhub.com");
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/sandboxes-xss.png" });
});

test("the editor note shows the probes as text", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  const sb = page.locator('[data-testid="sandbox-row"][data-id="sb-7f3a9c"]');
  await sb.getByRole("button", { name: /^More actions for / }).click();
  await page.getByRole("menuitem", { name: "Open in an editor" }).click();
  const note = page.getByTestId("editor-note");
  await expect(note).toContainText(probes.img.slice(0, 30));
  await expect(note.getByTestId("editor-note-line")).toContainText(probes.img.slice(0, 30));
  await expectNoInjection(page);
});

test("a sandbox ID cannot make a link that runs a script", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await page.evaluate((id) => {
    const m = window.__sandpitMock!;
    m.state().sandboxes[0].id = id;
    m.sendEvents([{ type: "sandbox.state", data: {} }]);
  }, probes.link);
  await expect(page.locator(`[data-id="${probes.link}"]`)).toHaveCount(1);
  const href = await page.locator(`[data-id="${probes.link}"] a`).first().getAttribute("href");
  expect(href).toBe("#/sandboxes/" + encodeURIComponent(probes.link));
  await expectNoInjection(page);
});

test("the remove question and the error note show the probes as text", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  // The first sandbox of the mock has the probe <img> as its name.
  const first = page.locator('[data-testid="sandbox-row"][data-id="sb-7f3a9c"]');
  await first.getByRole("button", { name: /^More actions for/ }).click();
  await page.getByRole("menuitem", { name: "Remove…" }).click();
  await expect(page.getByTestId("confirm-dialog")).toContainText(probes.img.slice(0, 30));
  await expectNoInjection(page);
  await page.getByTestId("confirm-dialog").getByRole("button", { name: "Cancel" }).click();

  // The mock refuses the folder with an error text that holds the name.
  await page.evaluate(() => {
    const sb = window.__sandpitMock!.state().sandboxes[0];
    sb.workspace = "";
  });
  await first.getByRole("button", { name: /^More actions for/ }).click();
  await page.getByRole("menuitem", { name: "Open the folder" }).click();
  await expect(page.getByTestId("error-note")).toContainText(probes.img.slice(0, 30));
  await expectNoInjection(page);
});

test("the daemon banner shows a probe in the error as text", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await page.evaluate((err) => {
    window.__sandpitMock!.state().daemonUp = false;
    window.__sandpitMock!.emit("sandpit:daemon", { connected: false, error: err });
  }, `${probes.iframe} ${probes.bidi} ${probes.control}`);
  await expect(page.getByTestId("daemon-banner")).toContainText(probes.iframe.slice(0, 30));
  await expectNoInjection(page);
});

test("daemon events with probes in their data change nothing", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await page.evaluate((p) => {
    const m = window.__sandpitMock!;
    m.emit("sandpit:events", [
      { seq: 1, time: p.img, type: "sandbox.state", sandbox: p.iframe, data: { name: p.script, state: p.bidi } },
      { seq: "x", type: 7, data: "not an object" },
      null,
      p.img,
    ]);
    m.emit("sandpit:events", { dropped: p.iframe, events: p.img });
    m.emit("sandpit:daemon", { connected: "yes", error: p.img });
  }, probes);
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await expect(page.getByTestId("daemon-banner")).toHaveCount(0);
  await expectNoInjection(page);
});

test("the version of the daemon shows as text", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes");
  await expect(page.getByTestId("daemon-status")).toContainText(probes.img.slice(0, 20));
  await expectNoInjection(page);
});
