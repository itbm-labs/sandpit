// Dialogs and menus in a real browser: the Tab key, a click beside a dialog,
// the place of the buttons, and the arrow keys of a menu.

import { expect, type Page, test } from "@playwright/test";

test.beforeEach(async ({ page }) => {
  page.on("pageerror", (err) => {
    throw err;
  });
  await page.goto("/#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
});

/** focusInDialog tells if the element with the focus is in the open dialog. */
function focusInDialog(page: Page): Promise<boolean> {
  return page.evaluate(() => document.activeElement?.closest('[role="dialog"]') != null);
}

test("Tab stays in a dialog, and a close gives the focus back", async ({ page }) => {
  const opener = page.getByRole("button", { name: "New sandbox" });
  await opener.click();
  const dialog = page.getByTestId("new-sandbox");
  await expect(dialog).toBeVisible();
  const seen = new Set<string>();
  for (let i = 0; i < 30; i++) {
    await page.keyboard.press(i < 20 ? "Tab" : "Shift+Tab");
    expect(await focusInDialog(page)).toBe(true);
    seen.add(await page.evaluate(() => document.activeElement?.textContent ?? ""));
  }
  expect(seen).toContain("Cancel");
  await page.keyboard.press("Escape");
  await expect(dialog).toHaveCount(0);
  await expect(opener).toBeFocused();
});

test("a click beside a dialog keeps the typed values", async ({ page }) => {
  await page.getByRole("button", { name: "New sandbox" }).click();
  const dialog = page.getByTestId("new-sandbox");
  // With no change, the click closes the dialog.
  await page.mouse.click(5, 5);
  await expect(dialog).toHaveCount(0);
  await page.getByRole("button", { name: "New sandbox" }).click();
  await dialog.locator("#ns-name").fill("blog");
  await page.mouse.click(5, 5);
  await expect(dialog.locator("#ns-name")).toHaveValue("blog");
  await expect(dialog.locator("#ns-name")).toBeFocused();
  await expect(dialog.getByText("This window stays open. Press Esc to close it.")).toBeVisible();
});

test("the buttons of a long dialog are always in the window", async ({ page }) => {
  await page.setViewportSize({ width: 800, height: 420 });
  await page.getByRole("button", { name: "New sandbox" }).click();
  const dialog = page.getByTestId("new-sandbox");
  for (const name of ["Cancel", "Create"]) {
    await expect(dialog.getByRole("button", { name, exact: true })).toBeInViewport({ ratio: 1 });
  }
  await dialog.locator(".dialog-body").evaluate((el) => el.scrollTo(0, el.scrollHeight));
  for (const name of ["Cancel", "Create"]) {
    await expect(dialog.getByRole("button", { name, exact: true })).toBeInViewport({ ratio: 1 });
  }
});

test("the arrow keys move in a menu, and its dialog gives the focus back to the button", async ({ page }) => {
  const trigger = page.getByRole("button", { name: "More actions for claude-sandpit" });
  await trigger.focus();
  await page.keyboard.press("ArrowUp");
  await expect(page.getByRole("menuitem", { name: "Remove…" })).toBeFocused();
  await page.keyboard.press("Home");
  const first = page.getByRole("menuitem").first();
  await expect(first).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(page.getByRole("menu")).toHaveCount(0);
  await expect(page.locator(":focus")).toHaveCount(1);
  await trigger.focus();
  await page.keyboard.press("Enter");
  await expect(first).toBeFocused();
  await page.keyboard.press("End");
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("confirm-dialog").getByRole("button", { name: "Cancel" })).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(trigger).toBeFocused();
});

test("a menu at the bottom of the window opens above its button", async ({ page }) => {
  await page.setViewportSize({ width: 1200, height: 380 });
  const trigger = page.getByRole("button", { name: /^More actions for/ }).last();
  await trigger.scrollIntoViewIfNeeded();
  await trigger.click();
  await expect(page.getByRole("menuitem", { name: "Remove…" })).toBeInViewport({ ratio: 1 });
});
