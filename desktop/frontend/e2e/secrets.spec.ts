// The Secrets screen in the mock build: the list, a new key, a sign-in
// with a device code, a custom secret, the dark theme and the XSS probes.
// A secret value must never stay on the page after the submit. The
// screenshots go to test-results/screens/.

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

/** pageHolds tells if the value is anywhere in the DOM: text, attributes or field values. */
async function pageHolds(page: Page, value: string): Promise<boolean> {
  return page.evaluate((v) => {
    if ((document.documentElement.textContent ?? "").includes(v)) {
      return true;
    }
    for (const el of Array.from(document.querySelectorAll("*"))) {
      if (Array.from(el.attributes).some((a) => a.value.includes(v))) {
        return true;
      }
    }
    return Array.from(document.querySelectorAll("input, textarea")).some((el) => (el as HTMLInputElement).value.includes(v));
  }, value);
}

test("the Secrets screen lists the services and sets a key", async ({ page }) => {
  await page.goto("/#/secrets");
  await expect(page.getByTestId("service-row")).toHaveCount(3);
  await expect(page.getByTestId("custom-row")).toHaveCount(1);
  await page.screenshot({ path: "test-results/screens/secrets.png", fullPage: true });

  await page.getByRole("button", { name: "Set the API key of github" }).click();
  const dialog = page.getByTestId("set-secret");
  const field = dialog.getByTestId("secret-value");
  await expect(field).toHaveAttribute("type", "password");
  const value = "ghp_ScreenTestValue_0123456789";
  await field.fill(value);
  await page.screenshot({ path: "test-results/screens/secrets-set.png" });
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.locator('[data-testid="service-row"][data-name="github"]')).toHaveAttribute("data-state", "set");
  expect(await calls(page, "SecretService.Set")).toEqual([["global", "github", value]]);
  expect(await pageHolds(page, value), "the value is gone from the page").toBe(false);
});

test("a sign-in with a device code shows the code and can be cancelled", async ({ page }) => {
  await page.goto("/#/secrets");
  await expect(page.getByTestId("service-row")).toHaveCount(3);
  await page.evaluate(() => {
    window.__sandpitMock!.state().opDelay = 60_000;
  });
  await page.getByRole("button", { name: "Sign in to openai" }).click();
  const dialog = page.getByTestId("login-dialog");
  await dialog.getByLabel("Type a code on the page of the provider").check();
  await page.screenshot({ path: "test-results/screens/secrets-login.png" });
  await dialog.getByRole("button", { name: "Sign in" }).click();
  await expect(dialog.getByTestId("login-user-code")).toHaveText("WDJB-MJHT");
  await page.screenshot({ path: "test-results/screens/secrets-login-device.png" });
  await dialog.getByTestId("login-cancel").click();
  await expect(dialog).toHaveCount(0);
  expect(await calls(page, "SecretService.Login")).toEqual([["global", "openai", "device"]]);
  await expect.poll(async () => (await calls(page, "SecretService.CancelLogin")).length).toBe(1);
});

test("a custom secret needs a host and a value", async ({ page }) => {
  await page.goto("/#/secrets");
  await expect(page.getByTestId("service-row")).toHaveCount(3);
  await page.getByRole("button", { name: "Add a custom secret" }).click();
  const dialog = page.getByTestId("custom-secret");
  await expect(dialog.getByRole("button", { name: "Add" })).toBeDisabled();
  await dialog.getByLabel("Name").fill("stripe");
  await dialog.getByLabel("Host").fill("api.stripe.com");
  await dialog.getByLabel("Variables").fill("STRIPE_API_KEY");
  await dialog.getByTestId("secret-value").fill("sk_live_ScreenTestValue");
  await page.screenshot({ path: "test-results/screens/secrets-custom.png" });
  await dialog.getByRole("button", { name: "Add" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByTestId("custom-row")).toHaveCount(2);
  expect(await pageHolds(page, "sk_live_ScreenTestValue")).toBe(false);
});

test("the dark theme shows the Secrets screen", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/#/secrets");
  await expect(page.getByTestId("service-row")).toHaveCount(3);
  await page.screenshot({ path: "test-results/screens/secrets-dark.png", fullPage: true });
});

test("the Secrets screen shows the probes as text", async ({ page }) => {
  await page.goto("/?mock=xss#/secrets");
  await expect(page.getByTestId("service-row")).toHaveCount(3);
  await expect(page.getByTestId("custom-table")).toContainText(probes.iframe.slice(0, 20));
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/secrets-xss.png", fullPage: true });
});

test("a service gets its value from a credential helper", async ({ page }) => {
  await page.goto("/#/secrets");
  await expect(page.getByTestId("service-row")).toHaveCount(3);
  await page.getByRole("button", { name: "Use a credential helper for github" }).click();
  const dialog = page.getByTestId("helper-dialog");
  await expect(dialog.getByTestId("helper-name").locator("option")).toHaveCount(3);
  await dialog.getByTestId("helper-name").selectOption("vault");
  await dialog.getByTestId("helper-list-keys").click();
  await expect(dialog.getByTestId("helper-key-item")).toHaveCount(2);
  await dialog.getByTestId("helper-key-item").first().click();
  await expect(dialog.getByTestId("helper-key")).toHaveValue("secret/data/anthropic#api_key");
  await dialog.getByTestId("helper-key").fill("secret/data/github#token");
  await dialog.getByTestId("helper-cache").fill("600");
  await page.screenshot({ path: "test-results/screens/secrets-helper.png", fullPage: true });
  await dialog.getByTestId("helper-save").click();
  await expect(dialog).toHaveCount(0);
  expect(await calls(page, "SecretService.UseHelper")).toEqual([
    ["global", "github", { helper: "vault", key: "secret/data/github#token", cache_seconds: 600 }],
  ]);
  const row = page.locator('[data-testid="service-row"][data-name="github"]');
  await expect(row.getByTestId("helper-badge")).toContainText("vault");
  await expect(row.getByRole("button", { name: "Set the API key of github" })).toBeDisabled();
});

test("a helper that cannot list its keys shows a note", async ({ page }) => {
  await page.goto("/#/secrets");
  await page.getByTestId("use-helper").click();
  const dialog = page.getByTestId("helper-dialog");
  await expect(dialog.getByTestId("helper-name")).toHaveValue("1password");
  await dialog.getByTestId("helper-list-keys").click();
  await expect(dialog.getByTestId("helper-keys-error")).toContainText("Type the key in the field.");
});

test("the helper dialog shows the probes as text", async ({ page }) => {
  await page.goto("/?mock=xss#/secrets");
  await page.getByTestId("use-helper").click();
  const dialog = page.getByTestId("helper-dialog");
  await expect(dialog.getByTestId("helper-name").locator("option")).toHaveCount(3);
  await dialog.getByTestId("helper-name").selectOption("pass");
  await dialog.getByTestId("helper-list-keys").click();
  await expect(dialog.getByTestId("helper-key-item")).toHaveCount(2);
  await expect(dialog.getByTestId("helper-keys")).toContainText(probes.img.slice(0, 20));
  await expectNoInjection(page);
});
