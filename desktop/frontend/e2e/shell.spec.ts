// The shell of the app in the mock build: the sidebar, the routes, the
// daemon banner, and the routes of screens that this build does not have.

import { expect, test } from "@playwright/test";

test.beforeEach(async ({ page }) => {
  page.on("pageerror", (err) => {
    throw err;
  });
});

test("an empty route shows the Sandboxes screen", async ({ page }) => {
  await page.goto("/");
  await expect(page).toHaveURL(/#\/sandboxes$/);
  await expect(page.getByRole("heading", { name: "Sandboxes" })).toBeVisible();
  await expect(page.getByTestId("nav-sandboxes")).toHaveAttribute("aria-current", "page");
  await expect(page.getByTestId("daemon-status")).toContainText("Daemon connected");
  await expect(page.getByTestId("daemon-status")).toContainText("App 0.3.0");
});

test("the sidebar has every main screen", async ({ page }) => {
  await page.goto("/#/sandboxes");
  const nav = page.getByRole("navigation", { name: "Screens" });
  for (const name of ["Sandboxes", "History", "Usage", "Network policy", "Approvals", "Secrets", "MCP servers", "Templates", "Kits", "Settings"]) {
    await expect(nav.getByRole("link", { name: new RegExp(`^${name}`) })).toBeVisible();
  }
});

test("the page of a sandbox belongs to Sandboxes, and has the way back to the list", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-2b81d0/network");
  await expect(page.getByTestId("nav-sandboxes")).toHaveAttribute("aria-current", "true");
  const crumbs = page.getByRole("navigation", { name: "Breadcrumb" });
  await expect(crumbs).toContainText("codex-webapp");
  await crumbs.getByRole("link", { name: "Sandboxes" }).click();
  await expect(page).toHaveURL(/#\/sandboxes$/);
  await expect(page.getByTestId("nav-sandboxes")).toHaveAttribute("aria-current", "page");
});

test("the approvals badge shows the number of approvals that wait", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await expect(page.getByTestId("approvals-badge")).toHaveText("1");
  // An approval.resolved event makes the app ask again.
  await page.evaluate(() => {
    const m = window.__sandpitMock!;
    m.state().approvals[0].state = "allowed" as never;
    m.sendEvents([{ type: "approval.resolved", data: { id: "ap-1" } }]);
  });
  await expect(page.getByTestId("approvals-badge")).toHaveCount(0);
});

test("a route of a screen that this build does not have shows a note", async ({ page }) => {
  await page.goto("/#/secrets");
  await expect(page.getByTestId("not-available").or(page.getByTestId("screen-secrets"))).toBeVisible();
  await expect(page.getByTestId("nav-secrets")).toHaveAttribute("aria-current", "page");
});

test("an unknown route shows the not found page", async ({ page }) => {
  await page.goto("/#/no-such-page/at-all/really");
  await expect(page.getByTestId("not-found")).toBeVisible();
});

test("the approval window route has no sidebar", async ({ page }) => {
  await page.goto("/#/approval");
  await expect(page.getByRole("navigation", { name: "Screens" })).toHaveCount(0);
});

test("a page takes the place of the screen while the daemon is down, and Start starts it", async ({ page }) => {
  await page.goto("/?mock=down#/sandboxes");
  const down = page.getByTestId("no-daemon");
  await expect(down).toBeVisible();
  await expect(down.getByRole("heading", { level: 1 })).toHaveText("The daemon does not run");
  await expect(page.getByTestId("daemon-status")).toContainText("Daemon not reachable");
  await expect(page.getByText("Loading")).toHaveCount(0);
  await page.screenshot({ path: "test-results/screens/no-daemon.png" });
  await down.getByRole("button", { name: "Start the daemon" }).click();
  await expect(down).toHaveCount(0);
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  const calls = await page.evaluate(() => window.__sandpitMock!.calls("SystemService.StartDaemon").length);
  expect(calls).toBe(1);
});

test("a start that fails shows the reason and what to do", async ({ page }) => {
  await page.goto("/?mock=down#/secrets");
  const down = page.getByTestId("no-daemon");
  await expect(down).toBeVisible();
  await page.evaluate(() => {
    window.__sandpitMock!.state().startError = { code: "unavailable", message: "cannot start the daemon: no runsc", hint: "Install runsc, then try again." };
  });
  await down.getByRole("button", { name: "Start the daemon" }).click();
  await expect(down.getByRole("heading", { level: 1 })).toHaveText("The daemon did not start");
  await expect(down.getByTestId("error-note")).toContainText("cannot start the daemon: no runsc");
  await expect(down.getByTestId("error-note")).toContainText("Install runsc, then try again.");
  await page.screenshot({ path: "test-results/screens/no-daemon-failed.png" });
  await down.getByRole("link", { name: "check this computer" }).click();
  await expect(page.getByTestId("doctor-table")).toBeVisible();
});

test("a daemon event shows the banner at once", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await page.evaluate(() => {
    window.__sandpitMock!.state().daemonUp = false;
    window.__sandpitMock!.emit("sandpit:daemon", { connected: false, socket: "unix:///x", error: "the daemon stopped" });
  });
  await expect(page.getByTestId("daemon-banner")).toContainText("the daemon stopped");
});

test("the page has the content security policy", async ({ page }) => {
  await page.goto("/");
  const csp = await page.locator('meta[http-equiv="Content-Security-Policy"]').getAttribute("content");
  expect(csp).toContain("frame-src 'none'");
  expect(csp).toContain("child-src 'none'");
  expect(csp).toContain("object-src 'none'");
  expect(csp).toContain("script-src 'self'");
});
