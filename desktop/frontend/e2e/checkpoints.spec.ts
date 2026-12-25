// The Checkpoints tab in the mock build: the way from a new checkpoint to a
// restore and its undo, the comparison, and the undo of an apply.

import { expect, type Page, test } from "@playwright/test";

const direct = "/#/sandboxes/sb-7f3a9c/checkpoints";
const review = "/#/sandboxes/sb-2b81d0";

test.beforeEach(async ({ page }) => {
  page.on("pageerror", (err) => {
    throw err;
  });
});

async function calls(page: Page, method: string): Promise<unknown[][]> {
  return page.evaluate((m) => window.__sandpitMock!.calls(m).map((c) => c.args), method);
}

test("makes a checkpoint, goes back to it and undoes the restore", async ({ page }) => {
  await page.goto(direct);
  const rows = page.getByTestId("checkpoint-row");
  await expect(rows).toHaveCount(3);
  await page.getByTestId("checkpoint-create").click();
  await page.keyboard.type("before-sqlite");
  await page.keyboard.press("Enter");
  await expect(rows).toHaveCount(4);
  await expect(rows.first()).toContainText("before-sqlite");

  await page.getByRole("button", { name: "Restore before-sqlite" }).click();
  await expect(page.getByTestId("restore-effects")).toContainText("Disk:");
  await page.getByText("Only the workspace").click();
  await expect(page.getByTestId("restore-effects")).not.toContainText("Disk:");
  await page.getByTestId("checkpoint-restore-ok").click();
  await expect(page.getByTestId("restore-result")).toContainText("back to the checkpoint before-sqlite");
  await page.getByTestId("undo-restore").click();
  await page.getByTestId("checkpoint-restore-ok").click();
  await expect(page.getByTestId("restore-result")).toContainText("Sandpit undid the last restore.");
  expect((await calls(page, "SandboxService.RestoreCheckpoint")).map((a) => a[2])).toEqual([{ parts: ["workspace"] }, { parts: ["workspace"] }]);
});

test("moves in a comparison with the keyboard", async ({ page }) => {
  await page.goto(direct);
  await page.getByRole("button", { name: "Compare before-refactor" }).click();
  await page.locator('[data-path="internal/policy/log.go"]').click();
  await expect(page.getByTestId("patch")).toContainText("A record with no decision is not a match.");
  await page.keyboard.press("j");
  await expect(page.getByTestId("compare-path")).toHaveText("internal/policy/log_test.go");
  await page.getByTestId("compare-disk").click();
  await expect(page.getByTestId("compare-path")).toHaveText(/^\//);
});

test("undoes an apply in the Changes tab", async ({ page }) => {
  await page.goto(`${review}/diff`);
  const row = page.locator('[data-testid="change-row"][data-path="src/app.ts"]');
  await row.getByTestId("change-tick").click();
  await page.getByRole("button", { name: "Apply selected" }).click();
  await page.getByTestId("confirm-dialog").getByRole("button", { name: "Apply" }).click();
  await expect(row).toHaveCount(0);
  await page.getByTestId("undo-apply-open").click();
  await page.getByTestId("undo-apply-ok").click();
  await expect(page.getByTestId("undo-result")).toBeVisible();
  await expect(row).toHaveCount(1);
});
