// The "New sandbox" dialog in a real browser: the Advanced section, the
// notes on the folder, the sign-in and the command of the CLI.

import { expect, type Locator, type Page, test } from "@playwright/test";

test.beforeEach(async ({ page }) => {
  page.on("pageerror", (err) => {
    throw err;
  });
  await page.goto("/#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
});

async function open(page: Page): Promise<Locator> {
  await page.getByRole("button", { name: "New sandbox" }).click();
  return page.getByTestId("new-sandbox");
}

function calls(page: Page, method: string): Promise<unknown[][]> {
  return page.evaluate((m) => window.__sandpitMock!.calls(m).map((c) => c.args), method);
}

test("the Advanced section is closed, and Create opens it at a mistake", async ({ page }) => {
  const dialog = await open(page);
  await expect(dialog.getByLabel("CPUs")).toBeHidden();
  await dialog.getByLabel("Workspace folder").fill("~/src/api");
  // The keyboard goes past the fields of a closed section.
  await dialog.getByTestId("advanced").locator("summary").focus();
  await page.keyboard.press("Tab");
  await expect(dialog.getByText("Show the command for the terminal")).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await page.keyboard.press("Enter");
  await dialog.getByLabel("Memory").fill("32m");
  await dialog.getByLabel("CPUs").fill("2");
  await expect(dialog.getByText("Give at least 64m.")).toBeVisible();
  await expect(dialog.getByTestId("advanced-changed")).toHaveText("(2 changed)");
  await dialog.getByTestId("advanced").locator("summary").click();
  await expect(dialog.getByLabel("Memory")).toBeHidden();
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(dialog.getByLabel("Memory")).toBeFocused();
  await expect(dialog.getByLabel("Memory")).toBeInViewport({ ratio: 0.95 });
  expect(await calls(page, "JobService.CreateSandbox")).toEqual([]);

  await dialog.getByLabel("Memory").fill("2g");
  await page.keyboard.press("Enter");
  await expect(dialog).toHaveCount(0);
  expect(await calls(page, "JobService.CreateSandbox")).toEqual([
    [{ agent: "claude", mode: "direct", start: true, workspace: "~/src/api", resources: { cpus: 2, memory_bytes: 2 * 1024 ** 3 } }, ""],
  ]);
});

test("a line over the buttons tells that the dialog has more below", async ({ page }) => {
  const dialog = await open(page);
  const body = dialog.locator(".dialog-body");
  const foot = dialog.locator(".dialog-foot");
  const shadow = () => foot.evaluate((el) => getComputedStyle(el).boxShadow);
  await dialog.getByTestId("advanced").locator("summary").click();
  await expect(body).toHaveAttribute("data-more", "true");
  expect(await shadow()).not.toBe("none");
  await body.evaluate((el) => el.scrollTo(0, el.scrollHeight));
  await expect(body).toHaveAttribute("data-more", "false");
  expect(await shadow()).toBe("none");
  // A section that opens makes the content longer.
  await dialog.getByText("Show the command for the terminal").click();
  await expect(body).toHaveAttribute("data-more", "true");
});

test("a problem that shows does not move the button under the mouse", async ({ page }) => {
  const dialog = await open(page);
  await dialog.getByTestId("advanced").locator("summary").click();
  await dialog.getByLabel("CPUs").fill("99");
  const add = dialog.getByRole("button", { name: "Add a folder" });
  await add.scrollIntoViewIfNeeded();
  const box = (await add.boundingBox())!;
  await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
  await page.mouse.down();
  await page.waitForTimeout(200);
  await page.mouse.up();
  await expect(dialog.getByTestId("mount-row")).toHaveCount(1);
  await expect(dialog.getByText("This computer has 8 CPUs.")).toBeVisible();
});

test("the network choice becomes a rule of the new sandbox", async ({ page }) => {
  const dialog = await open(page);
  await dialog.getByLabel("Workspace folder").fill("~/src/api");
  await dialog.getByTestId("advanced").locator("summary").click();
  await expect(dialog.getByLabel("Network").locator("option").first()).toHaveText("Policy of this computer (Balanced)");
  await dialog.getByLabel("Network").selectOption("Block all hosts");
  await expect(dialog.getByText("The agent cannot reach its model either.")).toBeVisible();
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(page).toHaveURL(/#\/sandboxes\/sb-[0-9]+\/terminal$/);
  const rules = await page.evaluate(() => window.__sandpitMock!.state().rules.filter((r) => r.sandbox === "claude-api"));
  expect(rules).toMatchObject([{ decision: "deny", kind: "network", hosts: ["**"], source: "user" }]);
});

test("a recent folder and the top folder of the repository are one click away", async ({ page }) => {
  const dialog = await open(page);
  const folder = dialog.getByLabel("Workspace folder");
  await dialog.getByRole("button", { name: "Recent folders" }).click();
  await page.getByRole("menuitem", { name: "/home/dev/src/docs" }).click();
  await expect(folder).toHaveValue("/home/dev/src/docs");
  await folder.fill("~/src/webapp/web");
  await dialog.getByRole("button", { name: "Use /home/dev/src/webapp" }).click();
  await expect(folder).toHaveValue("/home/dev/src/webapp");
  await expect(dialog.getByText("Git does not work in the sandbox")).toHaveCount(0);
});

test("Copy puts the command of the CLI in the clipboard", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read"]);
  const dialog = await open(page);
  await dialog.getByLabel("Workspace folder").fill("~/src/my api");
  await dialog.getByLabel("Mode", { exact: true }).selectOption("review");
  await dialog.getByText("Show the command for the terminal").click();
  await dialog.getByRole("button", { name: "Copy" }).click();
  await expect(dialog.getByText("The command is in the clipboard.")).toBeVisible();
  expect(await page.evaluate(() => navigator.clipboard.readText())).toBe("sandpit create claude '~/src/my api' --mode review");
});

test("a sign-in from the dialog keeps the dialog and its values", async ({ page }) => {
  await page.evaluate(() => {
    window.__sandpitMock!.state().secrets = [];
  });
  const dialog = await open(page);
  await dialog.getByLabel("Workspace folder").fill("~/src/api");
  await dialog.getByRole("button", { name: "Sign in to Anthropic" }).click();
  const login = page.getByTestId("login-dialog");
  await expect(login).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(login).toHaveCount(0);
  await expect(dialog.getByRole("button", { name: "Sign in to Anthropic" })).toBeFocused();
  await expect(dialog.getByLabel("Workspace folder")).toHaveValue("~/src/api");
});

test("the dialog has no wide content in a small window", async ({ page }) => {
  await page.setViewportSize({ width: 480, height: 600 });
  const dialog = await open(page);
  await dialog.getByTestId("advanced").locator("summary").click();
  await dialog.getByRole("button", { name: "Add a folder" }).click();
  await dialog.getByLabel("Let the agent sign with SSH keys of this computer").check();
  await dialog.getByText("Show the command for the terminal").click();
  const wide = await dialog.locator(".dialog-body").evaluate((el) => el.scrollWidth - el.clientWidth);
  expect(wide).toBeLessThanOrEqual(0);
});
