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

test("an organisation policy shows a banner, locked rules and the presets it does not allow", async ({ page }) => {
  await page.goto("/?mock=org#/policy");
  const banner = page.getByTestId("org-banner");
  await expect(banner).toHaveAttribute("data-state", "active");
  await expect(banner).toContainText("Your organisation manages a part of this policy");
  await expect(page.getByTestId("org-name")).toContainText("acme-engineering");
  await expect(page.getByTestId("org-preset")).toHaveText("At most Balanced.");
  await expect(page.getByTestId("org-expiry-warning")).toBeVisible();
  await expect(page.getByTestId("global-rule")).toHaveCount(4);
  const locked = page.locator('[data-testid="global-rule"][data-locked="yes"]');
  await expect(locked).toHaveCount(2);
  await expect(locked.first().getByTestId("rule-locked")).toHaveAttribute("title", "Your organisation locked the rule. You cannot change or remove it.");
  await expect(locked.first().getByRole("button", { name: /^Remove/ })).toBeDisabled();
  await expect(page.getByRole("radio", { name: /Allow all/ })).toBeDisabled();
  await expect(page.getByTestId("preset-allow-all").getByTestId("preset-block")).toHaveText("Your organisation allows at most the preset Balanced.");
  await expect(page.getByRole("radio", { name: /Deny all/ })).toBeEnabled();
  await page.screenshot({ path: "test-results/screens/policy-org.png", fullPage: true });
  await page.getByRole("textbox", { name: "URL" }).fill("https://pastebin.com/");
  await page.getByTestId("check-run").click();
  await expect(page.getByTestId("check-org")).toContainText("The organisation policy made this decision.");
});

test("an expired organisation policy shows an alert, and the user can load it again", async ({ page }) => {
  await page.goto("/?mock=org#/policy");
  await expect(page.getByTestId("org-banner")).toHaveAttribute("data-state", "active");
  await page.evaluate(() => {
    const st = window.__sandpitMock!.state();
    st.orgPolicy = { ...st.orgPolicy, state: "expired" as typeof st.orgPolicy.state, error: "the policy bundle has expired" };
  });
  await page.getByTestId("org-reload").click();
  const banner = page.getByTestId("org-banner");
  await expect(banner).toHaveAttribute("data-state", "expired");
  await expect(banner).toHaveAttribute("role", "alert");
  await expect(banner).toContainText("blocks the network of the running sandboxes");
  await expect(page.getByTestId("org-error")).toHaveText("the policy bundle has expired");
  await expect(page.getByTestId("preset-block")).toHaveCount(0);
  expect((await calls(page, "NetworkService.ReloadOrgPolicy")).length).toBe(1);
  await page.screenshot({ path: "test-results/screens/policy-org-expired.png", fullPage: true });
});

test("the organisation policy of the xss scenario shows as text", async ({ page }) => {
  await page.goto("/?mock=xss#/policy");
  const banner = page.getByTestId("org-banner");
  await expect(banner).toHaveAttribute("data-state", "expired");
  await expect(banner).toContainText(probes.img.slice(0, 20));
  await expect(page.getByTestId("org-error")).toContainText(probes.iframe.slice(0, 20));
  await page.waitForTimeout(300);
  await expect(page.locator("iframe, frame, embed, object, img, svg, video, audio, portal")).toHaveCount(0);
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
  const text = await banner.innerText();
  expect(text).not.toContain("\u202E");
});
