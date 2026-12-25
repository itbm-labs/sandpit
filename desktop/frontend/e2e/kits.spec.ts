// The Kits screen and the Kits part of the sandbox
// Settings tab in the mock build: the lists, an inspection with an
// optional capability, a grant, a remove, a kit build and the XSS probes.
// The screenshots go to test-results/screens/.

import { expect, type Page, test } from "@playwright/test";
import { probes } from "../src/mock/probes.ts";

// The characters that the app must not show.
// eslint-disable-next-line no-control-regex
const unsafe = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u061c\u200b-\u200f\u2028-\u202e\u2060-\u206f\ufeff]/;

const prefix = "com.docker.sandbox/";
const gh = "ghcr.io/acme/kits/gh-cli:1";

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

async function expectNoInjection(page: Page): Promise<void> {
  await page.waitForTimeout(300);
  await expect(page.locator("iframe, frame, embed, object, img, svg, video, audio, portal")).toHaveCount(0);
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
  const text = await page.evaluate(() => document.body.innerText);
  expect(text, "no bidi control or control character on the screen").not.toMatch(unsafe);
  const titles = await page.locator("[title]").evaluateAll((els) => els.map((e) => e.getAttribute("title") ?? ""));
  for (const t of titles) {
    expect(t).not.toMatch(unsafe);
  }
}

test("the Kits screen lists the kits, grants, volumes and host folders", async ({ page }) => {
  await page.goto("/#/templates");
  await expect(page.getByTestId("template-row")).toHaveCount(3);
  await page.getByTestId("nav-kits").click();
  await expect(page).toHaveURL(/#\/kits$/);
  await expect(page.getByTestId("kit-row")).toHaveCount(3);
  await expect(page.getByTestId("nav-kits")).toHaveAttribute("aria-current", "page");
  await expect(page.getByTestId("grant-row")).toHaveCount(1);
  await expect(page.getByTestId("volume-row")).toHaveCount(2);
  await expect(page.getByTestId("mount-row")).toHaveCount(1);
  await expect(page.getByText("3 kits, 1 grant, 2 volumes")).toBeVisible();
  await page.screenshot({ path: "test-results/screens/kits.png", fullPage: true });
  // The address of an earlier version still works.
  await page.goto("/#/templates/kits");
  await expect(page.getByTestId("kit-row")).toHaveCount(3);
});

test("the name and the tag of each kit are in view in a narrow window", async ({ page }) => {
  await page.setViewportSize({ width: 800, height: 700 });
  await page.goto("/#/kits");
  await expect(page.getByTestId("kit-row")).toHaveCount(3);
  const names = page.locator('[data-testid="kit-row"] .ref-main bdi, [data-testid="grant-row"] .ref-main bdi');
  await expect(names).toHaveText(["docker:2", "gh-cli:1", "node-tools:1.4", "docker@a91f03d4c2b7", "node-tools@4b8e2f1c9a7d"]);
  const cut = await names.evaluateAll((els) =>
    els
      .filter((el) => {
        const r = el.getBoundingClientRect();
        const cell = el.closest("td")!.getBoundingClientRect();
        return r.left < cell.left || r.right > cell.right || r.bottom > cell.bottom || r.height > 30;
      })
      .map((el) => el.textContent),
  );
  expect(cut).toEqual([]);
  // The reference is under the display name, not beside it.
  const row = page.getByTestId("kit-row").filter({ hasText: "Docker engine" });
  const title = (await row.locator(".kit-name").boundingBox())!;
  const ref = (await row.getByTestId("ref-name").boundingBox())!;
  expect(ref.y).toBeGreaterThanOrEqual(title.y + title.height - 1);
  await page.screenshot({ path: "test-results/screens/kits-narrow.png", fullPage: true });
});

test("an inspection turns off an optional capability and stores a grant", async ({ page }) => {
  await page.goto("/#/kits");
  const row = page.locator(`[data-testid="kit-row"][data-ref="${gh}"]`);
  await row.getByRole("button", { name: `Inspect ${gh}` }).click();
  const panel = page.getByTestId("kit-inspect");
  await expect(panel.getByTestId("kit-widening")).toHaveText(["credential (credential@1): GitHub token", "open-url (open-url@1): browser"]);
  await page.screenshot({ path: "test-results/screens/kits-inspect.png", fullPage: true });
  await panel.getByTestId("kit-optional-box").uncheck();
  await expect(panel.getByTestId("kit-widening")).toHaveCount(1);
  await expect(panel.getByTestId("kit-inspect-capabilities")).toContainText("Turned off");
  await panel.getByTestId("kit-grant-button").click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText("Turned off: open-url@1");
  await dialog.getByRole("button", { name: "Store the grant" }).click();
  await expect(page.getByTestId("grant-row")).toHaveCount(2);
  await expect(panel.getByTestId("kit-inspect-covered")).toBeVisible();
  expect(await calls(page, "KitService.Grant")).toEqual([
    [{ kits: [{ ref: gh }], accept: [`${prefix}credential@1`], reject_capabilities: [`${prefix}open-url@1`] }],
  ]);
});

test("a kit volume is removed after a confirmation", async ({ page }) => {
  await page.goto("/#/kits");
  await expect(page.getByRole("button", { name: "Remove the volume 0123456789abcdef" })).toBeDisabled();
  await page.getByRole("button", { name: "Remove the volume fedcba9876543210" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Remove" }).click();
  await expect(page.getByTestId("volume-row")).toHaveCount(1);
  expect(await calls(page, "KitService.RemoveVolume")).toEqual([["fedcba9876543210", "old-builder"]]);
});

test("a kit build shows its live output and adds the kit", async ({ page }) => {
  await page.goto("/#/kits");
  await expect(page.getByTestId("kit-row")).toHaveCount(3);
  await page.getByRole("button", { name: "Build a kit" }).click();
  const dialog = page.getByTestId("kit-build-dialog");
  await dialog.getByTestId("kit-build-pick-folder").click();
  await expect(dialog.getByTestId("kit-build-folder")).toHaveText("/home/dev/src/new-project");
  await dialog.getByTestId("kit-build-tag").fill("my-kit:1");
  await dialog.getByTestId("kit-build-args").fill("TOKEN=hunter2-secret");
  await page.screenshot({ path: "test-results/screens/kits-build-dialog.png" });
  await dialog.getByRole("button", { name: "Build" }).click();
  await expect(page.getByTestId("build-log-text")).toContainText("Built my-kit:1", { timeout: 10_000 });
  await expect(page.getByTestId("kit-build-row")).toHaveAttribute("data-state", "succeeded");
  await expect(page.getByTestId("kit-row")).toHaveCount(4);
  expect(await page.evaluate(() => document.body.innerText)).not.toContain("hunter2");
});

test("the sandbox Settings tab shows the kits of the sandbox", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/settings");
  const section = page.getByTestId("kits-section");
  await expect(section.getByTestId("sandbox-kit-phase")).toHaveText("Kits ready");
  await expect(section.getByTestId("sandbox-kit-kept")).toContainText("Kept volume: /home/agent/.npm (volume 0123456789abcdef, 380 MiB)");
  await section.scrollIntoViewIfNeeded();
  await page.screenshot({ path: "test-results/screens/sandbox-kits.png" });
});

test("the Kits screen shows the probes as text", async ({ page }) => {
  await page.goto("/?mock=xss#/kits");
  await expect(page.getByTestId("kit-row")).toHaveCount(3);
  await expect(page.getByTestId("screen-kits")).toContainText(probes.img.slice(0, 20));
  await page.getByTestId("kit-row").first().getByRole("button", { name: /^Inspect / }).click();
  await expect(page.getByTestId("kit-inspect-capabilities")).toBeVisible();
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/kits-xss.png", fullPage: true });
  await page.goto("/?mock=xss#/sandboxes/sb-7f3a9c/settings");
  await expect(page.getByTestId("sandbox-kit-kept")).toContainText(probes.iframe.slice(0, 20));
  await expectNoInjection(page);
});
