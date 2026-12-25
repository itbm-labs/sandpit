// The screens of the app in the mock build, for the tests that look at each
// one: axe.spec.ts and narrow.spec.ts.

import { expect, type Page } from "@playwright/test";

/** ScreenCase is one view of a screen. */
export interface ScreenCase {
  name: string;
  /** url is the address with the scenario of the mock. */
  url: string;
  /** ready is the test ID of an element that shows after the data loaded. */
  ready: string;
  /** open opens a dialog or a part of the screen. */
  open?: (page: Page) => Promise<void>;
}

const review = "sb-2b81d0";
const direct = "sb-7f3a9c";

/** openChange shows the lines of a change in one of the two views. */
async function openChange(page: Page, view: "Unified" | "Split"): Promise<void> {
  await page.locator('[data-testid="change-row"][data-path="src/app.ts"]').click();
  await page.getByRole("button", { name: view, exact: true }).click();
  await expect(page.getByTestId("patch")).toHaveAttribute("data-view", view.toLowerCase());
}

export const screenCases: readonly ScreenCase[] = [
  { name: "sandboxes", url: "/#/sandboxes", ready: "sandbox-row" },
  { name: "sandboxes, none", url: "/?mock=empty#/sandboxes", ready: "screen-sandboxes" },
  { name: "no daemon", url: "/?mock=down#/sandboxes", ready: "no-daemon" },
  { name: "new sandbox", url: "/#/sandboxes", ready: "sandbox-row", open: (p) => p.getByRole("button", { name: "New sandbox" }).first().click() },
  { name: "sandbox terminal", url: `/#/sandboxes/${direct}/terminal`, ready: "terminal" },
  { name: "sandbox overview", url: `/#/sandboxes/${review}/overview`, ready: "denied-row" },
  { name: "sandbox display", url: `/#/sandboxes/${direct}/display`, ready: "display-tab" },
  { name: "sandbox network", url: `/#/sandboxes/${review}/network`, ready: "network-row" },
  { name: "sandbox changes", url: `/#/sandboxes/${review}/diff`, ready: "change-row", open: (p) => openChange(p, "Unified") },
  { name: "sandbox changes, split", url: `/#/sandboxes/${review}/diff`, ready: "change-row", open: (p) => openChange(p, "Split") },
  { name: "sandbox changes, binary file", url: `/#/sandboxes/${review}/diff`, ready: "change-row" },
  { name: "sandbox checkpoints", url: `/#/sandboxes/${direct}/checkpoints`, ready: "checkpoint-row" },
  { name: "compare a checkpoint", url: `/#/sandboxes/${direct}/checkpoints`, ready: "checkpoint-row", open: (p) => p.getByRole("button", { name: "Compare before-refactor" }).click() },
  { name: "restore a checkpoint", url: `/#/sandboxes/${direct}/checkpoints`, ready: "checkpoint-row", open: (p) => p.getByRole("button", { name: "Restore before-refactor" }).click() },
  { name: "fork a sandbox", url: `/#/sandboxes/${direct}/checkpoints`, ready: "checkpoint-row", open: (p) => p.getByTestId("fork-now").click() },
  { name: "sandbox logs", url: `/#/sandboxes/${direct}/logs`, ready: "logs-line" },
  { name: "sandbox settings", url: `/#/sandboxes/${direct}/settings`, ready: "sandbox-mcp-row" },
  { name: "history", url: "/#/history", ready: "history-row" },
  { name: "conversation", url: "/#/history/3f9a2c41d0be", ready: "talk", open: (p) => p.getByTestId("talk-tool").first().locator("summary").click() },
  { name: "continue a conversation", url: "/#/history/3f9a2c41d0be", ready: "talk", open: (p) => p.getByRole("button", { name: "Continue in a sandbox" }).click() },
  { name: "usage", url: "/#/usage", ready: "usage-row" },
  { name: "budget", url: "/#/usage", ready: "budget-row", open: (p) => p.getByTestId("budget-row").first().getByRole("button").click() },
  { name: "network policy", url: "/#/policy", ready: "global-rule", open: (p) => p.getByTestId("show-preset").check() },
  { name: "approvals", url: "/#/approvals", ready: "screen-approvals" },
  { name: "secrets", url: "/#/secrets", ready: "service-row" },
  { name: "MCP servers", url: "/#/mcp", ready: "mcp-row" },
  { name: "templates", url: "/#/templates", ready: "template-row" },
  { name: "save a sandbox", url: "/#/templates", ready: "template-row", open: (p) => p.getByRole("button", { name: "Save a sandbox" }).click() },
  { name: "kits", url: "/#/kits", ready: "kit-row" },
  ...["daemon", "remote", "defaults", "plugins", "history", "approvals", "notifications", "app", "updates", "log", "sinks", "doctor"].map((id) => ({
    name: `settings ${id}`,
    url: `/#/settings/${id}`,
    ready: `settings-tab-${id}`,
  })),
  { name: "package caches", url: "/#/settings/daemon", ready: "disk-caches", open: (p) => p.getByRole("button", { name: "Clean up…" }).click() },
  { name: "command palette", url: "/#/policy", ready: "global-rule", open: (p) => p.getByTestId("nav-find").click() },
  { name: "approval window", url: "/#/approval", ready: "screen-approval" },
];

/** openScreen shows a screen, and waits for its data. */
export async function openScreen(page: Page, c: ScreenCase): Promise<void> {
  await page.goto(c.url);
  await expect(page.getByTestId(c.ready).first()).toBeVisible();
  await expect(page.getByText("Loading…")).toHaveCount(0);
  await c.open?.(page);
  await page.waitForTimeout(150);
}
