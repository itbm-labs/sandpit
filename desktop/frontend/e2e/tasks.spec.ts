// The Tasks screen in a real browser: start a task, compare its attempts,
// read the changes, and open a pull request.

import { expect, test } from "@playwright/test";

test.beforeEach(({ page }) => {
  page.on("pageerror", (err) => {
    throw err;
  });
});

test("a new task shows its attempts", async ({ page }) => {
  await page.goto("/#/tasks");
  await page.getByTestId("new-task-open").click();
  const dialog = page.getByTestId("new-task");
  await dialog.locator("#nt-folder").fill("/home/dev/src/webapp");
  await dialog.locator("#nt-prompt").fill("Add a page for the settings.");
  await dialog.getByTestId("agent-codex").click();
  await dialog.locator("#nt-count").fill("2");
  await dialog.getByRole("button", { name: "Start 4 attempts" }).click();
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("add-a-page-for");
  await expect(page.getByTestId("attempt-row")).toHaveCount(4);
});

test("the changes of an attempt go to a pull request", async ({ page }) => {
  await page.goto("/#/tasks");
  await page.getByRole("link", { name: "fix-login" }).click();
  await page.getByRole("link", { name: "Changes of attempt 1" }).click();
  await expect(page.getByTestId("task-file")).toHaveCount(2);
  await page.getByRole("button", { name: "Split", exact: true }).click();
  await expect(page.getByTestId("patch").first()).toHaveAttribute("data-view", "split");
  await page.getByRole("link", { name: "Output", exact: true }).click();
  await expect(page.getByTestId("output-text")).toContainText("I change login() to use URLSearchParams");
  await page.getByRole("button", { name: "Pick attempt 1" }).click();
  await page.getByRole("menuitem", { name: "Open a pull request…" }).click();
  const dialog = page.getByTestId("pull-request");
  await dialog.getByRole("button", { name: "Show the changes" }).click();
  await expect(dialog.locator("#pr-title")).toHaveValue("Accept a space in the password");
  await dialog.getByRole("button", { name: "Push and open…" }).click();
  await expect(dialog.getByRole("heading", { level: 2 })).toHaveText("The pull request is open");
  await expect(dialog.getByRole("button", { name: "Open the page" })).toBeFocused();
});
