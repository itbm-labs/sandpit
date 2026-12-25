// The MCP servers screen, the MCP part of the sandbox
// Settings tab and the MCP rows of the Network tab in the mock build: the
// lists, an add, an approval, a sign-in, the tools of a sandbox and the
// XSS probes. The screenshots go to test-results/screens/.

import { expect, type Page, test } from "@playwright/test";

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

function mcpRow(page: Page, name: string, scope = "global") {
  return page.locator(`[data-testid="mcp-row"][data-name="${name}"][data-scope="${scope}"]`);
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

test("the MCP servers screen lists the definitions and adds a remote server", async ({ page }) => {
  await page.goto("/#/secrets");
  await expect(page.getByTestId("service-row")).toHaveCount(3);
  await page.getByTestId("nav-mcp").click();
  await expect(page).toHaveURL(/#\/mcp$/);
  await expect(page.getByTestId("mcp-row")).toHaveCount(5);
  await expect(page.getByText("5 MCP servers, 1 waits for approval")).toBeVisible();
  await page.screenshot({ path: "test-results/screens/mcp-servers.png", fullPage: true });

  await page.getByTestId("mcp-add").click();
  const dialog = page.getByTestId("mcp-add-dialog");
  await dialog.getByTestId("mcp-add-name").fill("notion");
  await dialog.getByTestId("mcp-add-url").fill("https://mcp.notion.com/mcp");
  await dialog.getByTestId("mcp-add-auth").selectOption("oauth");
  await page.screenshot({ path: "test-results/screens/mcp-add.png", fullPage: true });
  await dialog.getByRole("button", { name: "Add" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByTestId("mcp-row")).toHaveCount(6);
  await expect(mcpRow(page, "notion").getByTestId("mcp-state")).toHaveText("OnSign-in needed");
  expect((await calls(page, "McpService.AddRemote"))[0][0]).toMatchObject({ name: "notion", scope: "global", auth: "oauth", url: "https://mcp.notion.com/mcp" });
});

test("a definition of an environment file is checked and approved", async ({ page }) => {
  await page.goto("/#/mcp");
  const row = mcpRow(page, "files", "claude-sandpit");
  await expect(row.getByTestId("mcp-state")).toHaveText("Waits for approval");
  await row.getByRole("button", { name: "Check and approve files" }).click();
  const dialog = page.getByTestId("mcp-definition");
  await expect(dialog.getByTestId("mcp-env-warning")).toBeVisible();
  await expect(dialog.getByTestId("mcp-def-command")).toContainText("@modelcontextprotocol/server-filesystem");
  await page.screenshot({ path: "test-results/screens/mcp-approve.png", fullPage: true });
  await dialog.getByTestId("mcp-approve").click();
  await expect(dialog).toHaveCount(0);
  await expect(row).toHaveAttribute("data-approved", "true");
  expect(await calls(page, "McpService.Approve")).toEqual([["claude-sandpit", "files"]]);
});

test("a sign-in with the browser goes through AppService.OpenURL", async ({ page }) => {
  await page.goto("/#/mcp");
  await mcpRow(page, "linear").getByRole("button", { name: "Sign in to linear" }).click();
  const dialog = page.getByTestId("mcp-login-dialog");
  await dialog.getByRole("button", { name: "Sign in" }).click();
  await expect(dialog.getByTestId("mcp-login-running")).toBeVisible();
  await expect.poll(() => calls(page, "AppService.OpenURL")).toHaveLength(1);
  await expect(dialog.getByTestId("mcp-login-done")).toBeVisible({ timeout: 10_000 });
  await dialog.getByRole("button", { name: "Close" }).click();
  await expect(mcpRow(page, "linear").getByTestId("mcp-state")).toHaveText("OnSigned in");
});

test("the Settings tab shows the MCP state and the tools of the sandbox", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/settings");
  const section = page.getByTestId("mcp-section");
  await expect(section.getByTestId("sandbox-mcp-row")).toHaveCount(4);
  await expect(section.getByTestId("mcp-gateway-url")).toHaveText("http://mcp.sandpit.internal:8811/mcp");
  await section.getByTestId("mcp-show-tools").click();
  await expect(section.getByTestId("sandbox-mcp-tool")).toHaveCount(3);
  await section.scrollIntoViewIfNeeded();
  await page.screenshot({ path: "test-results/screens/sandbox-mcp.png", fullPage: true });
  await section.getByRole("button", { name: "Turn off github for this sandbox" }).click();
  await expect(section.locator('[data-testid="sandbox-mcp-row"][data-name="github"]')).toHaveAttribute("data-state", "disabled");
  expect(await calls(page, "McpService.SetEnabled")).toEqual([["claude-sandpit", "github", false]]);
});

test("the Network tab shows the server and the tool of an MCP call", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/network");
  await expect(page.getByTestId("network-row")).toHaveCount(4);
  const mcp = page.locator('[data-testid="network-row"][data-kind="mcp"]');
  await expect(mcp).toHaveCount(2);
  await expect(mcp.first().getByTestId("network-mcp")).toHaveText("MCP global/github tool delete_repository");
  // A rule of the network policy does not change the policy of a tool.
  await expect(mcp.first().getByRole("button", { name: /^(Allow|Deny)/ })).toHaveCount(0);
  await page.getByTestId("network-filter").selectOption("mcp");
  await expect(page.getByTestId("network-row")).toHaveCount(2);
  await page.screenshot({ path: "test-results/screens/network-mcp.png", fullPage: true });
});

test("the MCP texts of the xss scenario show as text", async ({ page }) => {
  await page.goto("/?mock=xss#/mcp");
  await expect(page.getByTestId("mcp-row")).toHaveCount(5);
  await expectNoInjection(page);
  await page.getByTestId("mcp-row").first().getByRole("button", { name: /^Details of / }).click();
  await expect(page.getByTestId("mcp-definition-fields")).toBeVisible();
  await expectNoInjection(page);
  await page.goto("/?mock=xss#/sandboxes/sb-7f3a9c/settings");
  const section = page.getByTestId("mcp-section");
  await expect(section.getByTestId("sandbox-mcp-row")).toHaveCount(3);
  await section.getByTestId("mcp-show-tools").click();
  await expect(section.getByTestId("sandbox-mcp-tool")).toHaveCount(2);
  await expectNoInjection(page);
  await page.goto("/?mock=xss#/sandboxes/sb-7f3a9c/network");
  await expect(page.locator('[data-testid="network-row"][data-kind="mcp"]')).toHaveCount(3);
  await expectNoInjection(page);
});
