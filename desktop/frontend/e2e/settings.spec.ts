// The Settings screen in the mock build: each part, a save of the
// defaults, the approvals and the preferences, the dark theme and the XSS
// probes. The screenshots go to test-results/screens/.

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

test("the Daemon part shows the daemon and its service", async ({ page }) => {
  await page.goto("/#/settings");
  await expect(page.getByTestId("daemon-state")).toHaveAttribute("data-connected", "yes");
  await expect(page.getByTestId("daemon-service")).toHaveAttribute("data-installed", "yes");
  await expect(page.getByTestId("daemon-disk")).toBeVisible();
  await page.screenshot({ path: "test-results/screens/settings-daemon.png", fullPage: true });
});

test("the Defaults part saves only the changed fields", async ({ page }) => {
  await page.goto("/#/settings/defaults");
  await page.getByTestId("defaults-backend").selectOption("libkrun");
  await page.getByTestId("defaults-cpus").fill("8");
  await page.screenshot({ path: "test-results/screens/settings-defaults.png", fullPage: true });
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByTestId("defaults-note")).toBeVisible();
  expect(await calls(page, "SystemService.UpdateDaemonSettings")).toEqual([[{ backend: "libkrun", resources: { cpus: 8 } }]]);
  await page.getByTestId("defaults-memory").fill("0.1");
  await expect(page.getByRole("alert")).toContainText("256 MiB");
  await expect(page.getByRole("button", { name: "Save" })).toBeDisabled();
});

test("the Approvals part changes the timeout", async ({ page }) => {
  await page.goto("/#/settings/approvals");
  await expect(page.getByTestId("approvals-timeout")).toHaveValue("60");
  await page.getByTestId("approvals-timeout").fill("300");
  await page.screenshot({ path: "test-results/screens/settings-approvals.png", fullPage: true });
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByTestId("approvals-note")).toBeVisible();
  expect(await calls(page, "NetworkService.SetApprovals")).toEqual([[true, 300]]);
});

test("the App part saves the preferences", async ({ page }) => {
  await page.goto("/#/settings/app");
  await expect(page.getByTestId("app-editor-remote")).toBeChecked();
  await page.getByTestId("app-editor").selectOption("code");
  await page.getByTestId("app-channel-beta").check();
  await page.screenshot({ path: "test-results/screens/settings-app.png", fullPage: true });
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByTestId("app-note")).toBeVisible();
  expect(await calls(page, "PrefsService.Set")).toEqual([
    [{ update_channel: "beta", editor: "code", editor_remote: true, notifications: true, start_at_login: false, close_to_tray: true, start_daemon: true, theme: "system" }],
  ]);
});

test("the Remote access part shows the access and revokes a token", async ({ page }) => {
  await page.goto("/#/settings/remote");
  await expect(page.getByTestId("remote-token")).toHaveCount(3);
  await expect(page.getByTestId("remote-ssh-state")).toHaveAttribute("data-on", "yes");
  await expect(page.getByTestId("remote-tls-state")).toHaveAttribute("data-on", "yes");
  await expect(page.getByTestId("remote-tls")).toContainText("0.0.0.0:7443");
  await expect(page.getByTestId("remote-http")).toContainText("127.0.0.1:7780");
  await expect(page.getByTestId("remote-commands")).toContainText("sandpit token create NAME --scope SCOPE");
  await page.screenshot({ path: "test-results/screens/settings-remote.png", fullPage: true });
  await page.getByRole("button", { name: "Revoke the token laptop" }).click();
  await expect(page.getByTestId("remote-token")).toHaveCount(2);
  await expect(page.getByTestId("remote-token-note")).toHaveText("Revoked the token laptop.");
  expect(await calls(page, "SystemService.RevokeToken")).toEqual([["tok-1a2b3c"]]);
  expect(await calls(page, "SystemService.Tokens")).toHaveLength(2);
});

test("the Daemon log part shows and filters the log", async ({ page }) => {
  await page.goto("/#/settings/log");
  await expect(page.getByTestId("log-line")).toHaveCount(4);
  await page.screenshot({ path: "test-results/screens/settings-log.png", fullPage: true });
  await page.getByTestId("log-level").selectOption("error");
  await expect(page.getByTestId("log-line")).toHaveCount(1);
});

test("the Doctor part shows the checks", async ({ page }) => {
  await page.goto("/#/settings/doctor");
  await expect(page.getByTestId("doctor-row")).toHaveCount(4);
  await expect(page.getByTestId("doctor-summary")).toHaveText("2 OK, 1 warning");
  await page.screenshot({ path: "test-results/screens/settings-doctor.png", fullPage: true });
});

test("the dark theme shows the Settings screen", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/#/settings/defaults");
  await expect(page.getByTestId("defaults-backend")).toBeVisible();
  await page.screenshot({ path: "test-results/screens/settings-dark.png", fullPage: true });
});

test("the Settings screen shows the probes as text", async ({ page }) => {
  await page.goto("/?mock=xss#/settings/log");
  await expect(page.getByTestId("log-lines")).toContainText(probes.iframe.slice(0, 20));
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/settings-log-xss.png", fullPage: true });
  await page.goto("/?mock=xss#/settings/doctor");
  await expect(page.getByTestId("doctor-table")).toContainText(probes.img.slice(0, 20));
  await expectNoInjection(page);
  await page.goto("/?mock=xss#/settings/remote");
  await expect(page.getByTestId("remote-tokens")).toContainText(probes.img.slice(0, 20));
  await expect(page.getByTestId("remote-tls")).toContainText(probes.iframe.slice(0, 20));
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/settings-remote-xss.png", fullPage: true });
  await page.goto("/?mock=xss#/settings/daemon");
  await expect(page.getByTestId("daemon-state")).toHaveAttribute("data-connected", "yes");
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/settings-xss.png", fullPage: true });
});

test("the Event sinks part shows the sinks and sets a credential that it does not keep", async ({ page }) => {
  await page.goto("/#/settings/sinks");
  await expect(page.getByTestId("sink-row")).toHaveCount(3);
  await expect(page.locator('[data-testid="sink-row"][data-name="siem"]')).toHaveAttribute("data-state", "failing");
  await expect(page.locator('[data-testid="sink-row"][data-name="siem"]')).toContainText("HTTP status 401");
  await expect(page.locator('[data-testid="sink-row"][data-name="audit-file"]')).toContainText("No credential");
  await page.screenshot({ path: "test-results/screens/settings-sinks.png", fullPage: true });
  await page.getByRole("button", { name: "Set the credential of siem" }).click();
  const form = page.getByTestId("sink-credential");
  await expect(form.getByTestId("sink-header-name")).toHaveValue("Authorization");
  await form.getByTestId("sink-header-value").fill("Bearer NeverOnPage5150");
  await page.screenshot({ path: "test-results/screens/settings-sink-credential.png", fullPage: true });
  await form.getByTestId("sink-credential-save").click();
  await expect(page.getByTestId("sinks-note")).toContainText("Saved the credential of the sink siem");
  await expect(form).toHaveCount(0);
  expect(await calls(page, "SystemService.SetSinkCredential")).toEqual([["siem", [{ name: "Authorization", value: "Bearer NeverOnPage5150" }]]]);
  const onPage = await page.evaluate(() => {
    const v = "NeverOnPage5150";
    if ((document.documentElement.textContent ?? "").includes(v)) {
      return true;
    }
    return Array.from(document.querySelectorAll("input")).some((el) => el.value.includes(v));
  });
  expect(onPage).toBe(false);
  await page.getByRole("button", { name: "Remove the credential of otel" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Remove" }).click();
  await expect(page.getByTestId("sinks-note")).toHaveText("Removed the credential of the sink otel.");
  expect(await calls(page, "SystemService.RemoveSinkCredential")).toEqual([["otel"]]);
});

test("the Plug-ins part shows the driver plug-ins", async ({ page }) => {
  await page.goto("/#/settings/plugins");
  await expect(page.getByTestId("plugin-row")).toHaveCount(2);
  await expect(page.locator('[data-testid="plugin-row"][data-name="firecracker"]').getByTestId("plugin-state")).toHaveText("Running");
  await expect(page.locator('[data-testid="plugin-row"][data-name="chv"]').getByTestId("plugin-error")).toHaveText("the plug-in stopped: exit status 1");
  await page.screenshot({ path: "test-results/screens/settings-plugins.png", fullPage: true });
});

test("the sinks of the organisation policy have a mark", async ({ page }) => {
  await page.goto("/?mock=org#/settings/sinks");
  await expect(page.getByTestId("sink-row")).toHaveCount(4);
  await expect(page.locator('[data-testid="sink-row"][data-name="acme-siem"]').getByTestId("sink-org")).toHaveText("Organisation");
});

test("the Event sinks and Plug-ins parts show the probes as text", async ({ page }) => {
  await page.goto("/?mock=xss#/settings/sinks");
  await expect(page.getByTestId("sink-row")).toHaveCount(4);
  await expect(page.getByTestId("sinks-table")).toContainText(probes.img.slice(0, 20));
  await expectNoInjection(page);
  await page.goto("/?mock=xss#/settings/plugins");
  await expect(page.getByTestId("plugin-row")).toHaveCount(3);
  await expect(page.getByTestId("plugins-table")).toContainText(probes.script.slice(0, 20));
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/settings-plugins-xss.png", fullPage: true });
});
