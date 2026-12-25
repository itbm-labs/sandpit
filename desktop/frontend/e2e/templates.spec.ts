// The Templates screen in the mock build: the list with a saved template,
// a pull with its progress, a build with its live output, the save dialog
// and the XSS probes. The screenshots go to test-results/screens/.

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

/** addSaved puts a saved template into the state of the mock. */
async function addSaved(page: Page): Promise<void> {
  await page.waitForFunction(() => window.__sandpitMock !== undefined);
  await page.evaluate(() => {
    window.__sandpitMock!.state().templates.push({
      id: "tpl-saved",
      ref: "fix-login:1",
      digest: "sha256:aa11bb22cc33dd44",
      agent: "claude",
      in_use: false,
      pulled_at: new Date().toISOString(),
      size_bytes: 1400 << 20,
      labels: { "org.opencontainers.image.base.name": "sandpit.invalid/claude-code:3f1c9a7be204" },
    });
  });
}

test("the Templates screen lists the templates and the saved templates", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await addSaved(page);
  await page.goto("/#/templates");
  await expect(page.getByTestId("template-row")).toHaveCount(3);
  await expect(page.getByTestId("saved-row")).toHaveCount(1);
  await expect(page.getByTestId("saved-base")).toHaveText("claude-code:3f1c9a7be204Built on this computer");
  await page.screenshot({ path: "test-results/screens/templates.png", fullPage: true });
});

test("a pull shows its progress", async ({ page }) => {
  await page.goto("/#/templates");
  await expect(page.getByTestId("template-row")).toHaveCount(3);
  await page.evaluate(() => {
    window.__sandpitMock!.state().jobHold = "download";
  });
  await page.getByRole("button", { name: "Add a template" }).click();
  await page.getByTestId("pull-ref").fill("ghcr.io/acme/tools:2");
  await expect(page.getByTestId("official-gemini")).toContainText("Not built");
  await page.screenshot({ path: "test-results/screens/templates-add-dialog.png" });
  await page.getByTestId("pull-dialog").getByRole("button", { name: "Pull" }).click();
  await expect(page.getByTestId("tpl-job-progress")).toHaveText("731 MiB of 1.43 GiB (50 %)");
  await page.screenshot({ path: "test-results/screens/templates-pull.png" });
  await page.evaluate(() => {
    window.__sandpitMock!.state().jobHold = "";
  });
  await expect(page.getByTestId("template-row")).toHaveCount(4);
  await expect(page.getByTestId("toast")).toContainText("The template ghcr.io/acme/tools:2 is ready.");
  expect(await calls(page, "JobService.PullTemplate")).toEqual([["ghcr.io/acme/tools:2"]]);
});

test("a build shows its live output", async ({ page }) => {
  await page.goto("/#/templates");
  await expect(page.getByTestId("template-row")).toHaveCount(3);
  await page.getByRole("button", { name: "Build a template" }).click();
  const dialog = page.getByTestId("build-dialog");
  await dialog.getByTestId("build-official").selectOption("codex");
  await dialog.getByTestId("build-args").fill("VERSION=1.2");
  await page.screenshot({ path: "test-results/screens/templates-build-dialog.png" });
  await dialog.getByRole("button", { name: "Build" }).click();
  await expect(page.getByTestId("build-log-text")).toContainText("Built codex");
  await expect(page.getByTestId("build-row")).toHaveAttribute("data-state", "succeeded");
  await page.screenshot({ path: "test-results/screens/templates-build.png", fullPage: true });
  expect(await calls(page, "TemplateService.Build")).toEqual([
    [{ context: "", dockerfile: "", tag: "", build_args: ["VERSION=1.2"], official: "codex" }],
  ]);
});

test("the save dialog tells that it stops a running sandbox", async ({ page }) => {
  await page.goto("/#/templates");
  await expect(page.getByTestId("template-row")).toHaveCount(3);
  await page.getByRole("button", { name: "Save a sandbox" }).click();
  const dialog = page.getByTestId("save-dialog");
  await expect(dialog.getByTestId("save-ref")).toHaveValue("claude-sandpit:1");
  await expect(dialog.getByRole("alert")).toHaveCount(0);
  await expect(dialog.getByTestId("save-stops")).toContainText("Sandpit stops it for the save");
  await dialog.getByTestId("save-exclude").fill("~/.cache");
  await page.screenshot({ path: "test-results/screens/templates-save.png" });
  await dialog.getByRole("button", { name: "Stop and save" }).click();
  await expect(page.getByTestId("saved-row")).toHaveCount(1);
  expect(await calls(page, "TemplateService.Save")).toEqual([
    [{ sandbox: "sb-7f3a9c", ref: "claude-sandpit:1", stop: true, include_workspace: false, exclude: ["~/.cache"] }],
  ]);
});

test("the dark theme shows the Templates screen", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/#/templates");
  await expect(page.getByTestId("template-row")).toHaveCount(3);
  await page.screenshot({ path: "test-results/screens/templates-dark.png", fullPage: true });
});

test("the Templates screen shows the probes as text", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes");
  await page.waitForFunction(() => window.__sandpitMock !== undefined);
  await page.evaluate((line) => {
    window.__sandpitMock!.state().builds.push({
      info: {
        id: "build-x",
        request: { context: "", dockerfile: "", tag: line, build_args: null, official: "" },
        started_at: new Date().toISOString(),
        done: true,
        exit_code: 1,
        error: line,
        cancelled: false,
      },
      lines: [line, line],
    });
  }, probes.script);
  await page.goto("/?mock=xss#/templates");
  await expect(page.getByTestId("template-row")).toHaveCount(3);
  await expect(page.getByTestId("templates-table")).toContainText(probes.img.slice(0, 20));
  await page.getByTestId("build-row").getByRole("button", { name: /Show the output/ }).click();
  await expect(page.getByTestId("build-log-text")).toContainText(probes.script.slice(0, 20));
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/templates-xss.png", fullPage: true });
});
