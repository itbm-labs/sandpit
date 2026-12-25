// The keyboard shortcuts in a real browser, and the keys of a terminal.

import { expect, test } from "@playwright/test";

test.beforeEach(async ({ page }) => {
  page.on("pageerror", (err) => {
    throw err;
  });
});

test("the palette finds a sandbox and opens it", async ({ page }) => {
  await page.goto("/#/policy");
  await expect(page.getByTestId("daemon-status")).toContainText("Daemon connected");
  await page.keyboard.press("Control+k");
  const palette = page.getByTestId("palette");
  await expect(palette.getByRole("option").first()).toHaveText(/Open claude-sandpit/);
  await page.screenshot({ path: "test-results/screens/palette.png" });
  await page.keyboard.type("webapp");
  await expect(palette.getByRole("option").first()).toHaveText(/Open codex-webapp/);
  await page.keyboard.press("ArrowDown");
  await expect(palette.getByRole("option", { selected: true })).toHaveText(/Open a terminal in codex-webapp/);
  await page.keyboard.press("Enter");
  await expect(page).toHaveURL(/#\/sandboxes\/sb-2b81d0\/terminal$/);
  await expect(palette).toHaveCount(0);
});

test("the selected entry of the palette stays in view", async ({ page }) => {
  await page.setViewportSize({ width: 900, height: 400 });
  await page.goto("/#/policy");
  await expect(page.getByTestId("daemon-status")).toContainText("Daemon connected");
  await page.keyboard.press("Control+k");
  const palette = page.getByTestId("palette");
  await expect(palette.getByRole("option").first()).toHaveText(/Open claude-sandpit/);
  await page.keyboard.press("ArrowUp");
  await expect(palette.getByRole("option", { selected: true })).toHaveText("Keyboard shortcuts");
  await expect(palette.getByRole("option", { selected: true })).toBeInViewport({ ratio: 0.95 });
  await expect(palette.getByRole("combobox")).toBeInViewport({ ratio: 1 });
});

test("a terminal gets each key, and no shortcut runs", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/terminal");
  await expect(page.getByTestId("terminal-status")).toHaveAttribute("data-state", "open");
  const input = page.getByTestId("terminal").locator("textarea");
  await expect(input).toBeFocused();
  for (const key of ["Control+k", "Control+n", "Control+,", "Control+2", "/", "?"]) {
    await page.keyboard.press(key);
  }
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(page).toHaveURL(/#\/sandboxes\/sb-7f3a9c\/terminal$/);
  // Outside the terminal, the same key opens the palette. After a close,
  // the terminal does not get the focus by itself.
  await page.getByTestId("nav-find").focus();
  await page.keyboard.press("Control+k");
  await expect(page.getByTestId("palette")).toBeVisible();
});

test("Ctrl+N opens the dialog from each screen, and / goes to the filter", async ({ page }) => {
  await page.goto("/#/secrets");
  await expect(page.getByTestId("daemon-status")).toContainText("Daemon connected");
  await page.keyboard.press("Control+n");
  await expect(page.getByTestId("new-sandbox")).toBeVisible();
  // The dialog can open before the list has its sandboxes. The filter comes
  // together with them.
  await expect(page.getByTestId("sandbox-filter")).toBeVisible();
  await page.keyboard.press("Escape");
  await page.keyboard.press("/");
  await expect(page.getByTestId("sandbox-filter")).toBeFocused();
  await expect(page.getByTestId("sandbox-filter")).toHaveValue("");
});
