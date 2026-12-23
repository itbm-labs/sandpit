// The Updates part of the Settings screen in the mock build: an update,
// its install after a click, the restart, a build that does not look for
// updates, and the XSS probes. The screenshots go to test-results/screens/.

import { expect, type Page, test } from "@playwright/test";
import { probes } from "../src/mock/probes.ts";

// The characters that the app must not show.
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

async function calls(page: Page, method: string): Promise<unknown[][]> {
  return page.evaluate((m) => window.__sandpitMock!.calls(m).map((c) => c.args), method);
}

test("the Updates part installs an update after a click", async ({ page }) => {
  await page.goto("/#/settings/updates");
  const part = page.getByTestId("settings-updates");
  await expect(part).toHaveAttribute("data-state", "available");
  await expect(page.getByTestId("updates-state")).toHaveText("Sandpit 0.4.0 is available.");
  await expect(page.getByTestId("updates-notes")).toContainText("The app can install its own updates.");
  await page.screenshot({ path: "test-results/screens/settings-updates.png", fullPage: true });
  expect(await calls(page, "UpdateService.Install")).toEqual([]);
  await page.getByTestId("updates-install").click();
  await expect(part).toHaveAttribute("data-state", /downloading|verifying|installing/);
  await expect(part).toHaveAttribute("data-state", "ready", { timeout: 10_000 });
  await expect(page.getByTestId("updates-state")).toContainText("Restart the app to use it.");
  await page.screenshot({ path: "test-results/screens/settings-updates-ready.png", fullPage: true });
  await page.getByTestId("updates-restart").click();
  await expect.poll(() => calls(page, "UpdateService.Restart")).toEqual([[]]);
  expect(await calls(page, "UpdateService.Install")).toEqual([[]]);
});

test("the Updates part tells that a build has no release key", async ({ page }) => {
  await page.goto("/#/settings/doctor");
  await page.waitForFunction(() => window.__sandpitMock !== undefined);
  await page.evaluate(() => {
    const st = window.__sandpitMock!.state();
    st.update = {
      ...st.update,
      enabled: false,
      state: "off",
      release: undefined,
      message: "This build has no release key, so the app does not look for updates. Install new versions in the same way that you installed this one.",
    };
  });
  await page.getByTestId("settings-tab-updates").click();
  await expect(page.getByTestId("updates-off")).toContainText("no release key");
  await expect(page.getByTestId("updates-check")).toHaveCount(0);
  await expect(page.getByTestId("updates-install")).toHaveCount(0);
  await page.emulateMedia({ colorScheme: "dark" });
  await page.screenshot({ path: "test-results/screens/settings-updates-off-dark.png", fullPage: true });
  await page.getByTestId("updates-releases").click();
  await expect.poll(() => calls(page, "AppService.OpenURL")).toEqual([["https://github.com/itbm-labs/sandpit/releases"]]);
});

test("the Updates part shows the probes as text", async ({ page }) => {
  await page.goto("/?mock=xss#/settings/updates");
  await expect(page.getByTestId("updates-notes")).toContainText(probes.iframe.slice(0, 20));
  await expect(page.getByTestId("updates-release")).toContainText(probes.img.slice(0, 20));
  await expect(page.getByTestId("updates-manual")).toContainText("invoice-\uFFFDfdp.exe");
  await page.waitForTimeout(300);
  await expect(page.locator("iframe, frame, embed, object, img, svg, video, audio, portal")).toHaveCount(0);
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
  const text = await page.evaluate(() => document.body.innerText);
  expect(text, "no bidi control or control character on the screen").not.toMatch(unsafe);
  const hrefs = await page.locator("a[href]").evaluateAll((els) => els.map((e) => e.getAttribute("href") ?? ""));
  for (const h of hrefs) {
    expect(h, "every link is a route of the app").toMatch(/^#\//);
  }
  await page.getByTestId("updates-releases").click();
  await expect(page.getByTestId("error-note")).toHaveAttribute("data-code", "invalid_argument");
  await page.screenshot({ path: "test-results/screens/settings-updates-xss.png", fullPage: true });
});
