// The Network policy screen in the mock build: the preset, the global
// rules with their source, a new rule and the URL test. The screenshots go
// to test-results/screens/policy*.png.

import { expect, type Page, test } from "@playwright/test";
import { probes } from "../src/mock/probes.ts";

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

test("the screen shows the preset and the global rules with their source", async ({ page }) => {
  await page.goto("/#/policy");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("Network policy");
  await expect(page.getByTestId("nav-policy")).toHaveAttribute("aria-current", "page");
  await expect(page.getByTestId("preset-balanced")).toContainText("In use");
  await expect(page.getByTestId("global-rule")).toHaveCount(2);
  await page.getByTestId("show-preset").check();
  await expect(page.getByTestId("global-rule")).toHaveCount(4);
  await expect(page.locator('[data-testid="global-rule"][data-source="preset"]').first().getByTestId("rule-source")).toHaveText("Preset");
  await expect(page.locator('[data-testid="global-rule"][data-source="preset"]').first().getByRole("button", { name: /^Remove/ })).toBeDisabled();
  await page.screenshot({ path: "test-results/screens/policy.png", fullPage: true });
});

test("the preset changes after the user agrees to allow all", async ({ page }) => {
  await page.goto("/#/policy");
  await expect(page.getByTestId("preset-balanced")).toContainText("In use");
  await page.getByRole("radio", { name: /Allow all/ }).check();
  await expect(page.getByTestId("allow-all-warning")).toBeVisible();
  await page.getByTestId("preset-apply").click();
  await page.getByTestId("confirm-dialog").getByRole("button", { name: "Allow all" }).click();
  await expect(page.getByTestId("preset-allow-all")).toContainText("In use");
  expect(await calls(page, "NetworkService.SetPreset")).toEqual([["allow-all"]]);
});

test("a new rule shows in the list, and Remove takes it away", async ({ page }) => {
  await page.goto("/#/policy");
  await expect(page.getByTestId("global-rule")).toHaveCount(2);
  await page.getByRole("textbox", { name: "Hosts" }).fill("*.example.org");
  await expect(page.getByTestId("wildcard-warning")).toContainText("*.example.org");
  await page.getByTestId("rule-add").click();
  await expect(page.getByTestId("rule-added")).toBeVisible();
  await expect(page.getByTestId("global-rule")).toHaveCount(3);
  expect(await calls(page, "NetworkService.AddRule")).toEqual([[{ decision: "allow", kind: "network", hosts: ["*.example.org"] }]]);
  const id = await page.getByTestId("global-rule").last().locator("td").nth(5).innerText();
  await page.getByRole("button", { name: `Remove the rule ${id}` }).click();
  await expect(page.getByTestId("global-rule")).toHaveCount(2);
});

test("the URL test shows the decision and the rule", async ({ page }) => {
  await page.goto("/#/policy");
  await page.getByRole("textbox", { name: "URL" }).fill("https://telemetry.example.com/collect");
  await page.getByTestId("check-run").click();
  const result = page.getByTestId("check-result");
  await expect(result).toHaveAttribute("data-decision", "deny");
  await expect(result).toContainText("Denied");
  await expect(result).toContainText("telemetry.example.com:443");
  await expect(result).toContainText("rule-4");
  await page.screenshot({ path: "test-results/screens/policy-check.png", fullPage: true });
});

test("the dark theme shows the screen", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/#/policy");
  await expect(page.getByTestId("global-rule")).toHaveCount(2);
  await page.screenshot({ path: "test-results/screens/policy-dark.png", fullPage: true });
});

test("the rule hosts of the xss scenario show as text", async ({ page }) => {
  await page.goto("/?mock=xss#/policy");
  await expect(page.getByTestId("global-rule")).toHaveCount(2);
  await expect(page.getByTestId("global-rule").nth(1)).toContainText(probes.iframe.slice(0, 30));
  await expect(page.getByTestId("global-rule").nth(1)).toContainText("invoice-\uFFFDfdp.exe");
  await page.waitForTimeout(300);
  await expect(page.locator("iframe, frame, embed, object, img, svg, video, audio, portal")).toHaveCount(0);
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
});
