// The Sandbox detail screen in the mock build: the terminal on the mock
// attach stream, the Network tab, the Changes tab and the Settings tab.
// The screenshots go to test-results/screens/sandbox-*.png.

import { expect, type Page, test } from "@playwright/test";
import { probes } from "../src/mock/probes.ts";

// The test looks for the characters that the app must not show.
// eslint-disable-next-line no-control-regex
const unsafe = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u061C\u200B-\u200F\u2028-\u202E\u2060-\u206F\uFEFF]/;

test.beforeEach(async ({ page }) => {
  page.on("pageerror", (err) => {
    throw err;
  });
  page.on("dialog", (d) => {
    throw new Error(`the page opened a dialog: ${d.message()}`);
  });
  page.on("popup", () => {
    throw new Error("the page opened a window");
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
  const hrefs = await page.locator("a[href]").evaluateAll((els) => els.map((e) => e.getAttribute("href") ?? ""));
  for (const h of hrefs) {
    expect(h, "every link is a route of the app").toMatch(/^#\//);
  }
}

function terminalText(page: Page) {
  return page.locator(".xterm-rows");
}

async function typeInTerminal(page: Page, text: string) {
  await page.locator(".xterm-helper-textarea").focus();
  await page.keyboard.type(text);
}

/** linkPoint returns the middle of a text on the terminal screen. */
async function linkPoint(page: Page, text: string): Promise<{ x: number; y: number }> {
  const box = await page.evaluate((want) => {
    const rows = document.querySelector(".xterm-rows");
    if (!rows) {
      return null;
    }
    const walker = document.createTreeWalker(rows, NodeFilter.SHOW_TEXT);
    for (let n = walker.nextNode(); n; n = walker.nextNode()) {
      const i = (n.textContent ?? "").indexOf(want);
      if (i >= 0) {
        const r = document.createRange();
        r.setStart(n, i);
        r.setEnd(n, i + want.length);
        const b = r.getBoundingClientRect();
        return { x: b.left + b.width / 2, y: b.top + b.height / 2 };
      }
    }
    return null;
  }, text);
  if (!box) {
    throw new Error(`the terminal does not show ${text}`);
  }
  return box;
}

/** printLink makes the mock shell echo an OSC 8 link. */
async function printLink(page: Page, url: string, label: string) {
  await page.locator(".xterm-helper-textarea").focus();
  await page.keyboard.press("Escape");
  await page.keyboard.type(`]8;;${url}`);
  await page.keyboard.press("Escape");
  await page.keyboard.type(`\\${label}`);
  await page.keyboard.press("Escape");
  await page.keyboard.type("]8;;");
  await page.keyboard.press("Escape");
  await page.keyboard.type("\\");
}

test("the terminal shows the mock session and sends the keys", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/terminal");
  await expect(page.getByRole("heading", { level: 1 })).toHaveText("claude-sandpit");
  await expect(page.getByTestId("terminal-status")).toHaveAttribute("data-state", "open");
  await expect(terminalText(page)).toContainText("hello from the sandbox");
  const open = await calls(page, "TerminalService.Open");
  expect(open.length).toBe(1);
  expect(open[0].slice(0, 2)).toEqual(["sb-7f3a9c", "agent"]);
  expect(open[0][2]).toBeGreaterThan(20);
  expect(open[0][3]).toBeGreaterThan(5);

  await typeInTerminal(page, "echo hi");
  await page.keyboard.press("Enter");
  await expect(terminalText(page)).toContainText("$ echo hi");
  await page.screenshot({ path: "test-results/screens/sandbox-terminal.png" });

  await typeInTerminal(page, "exit");
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("terminal-status")).toHaveAttribute("data-state", "exited");
  await expect(page.getByTestId("terminal-status")).toHaveText("The command ended with exit code 0.");
  await page.getByRole("button", { name: "Connect again" }).click();
  await expect(page.getByTestId("terminal-status")).toHaveAttribute("data-state", "open");
  expect((await calls(page, "TerminalService.Open")).length).toBe(2);
});

test("a terminal link opens only through the app, and only for https", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/terminal");
  await expect(page.getByTestId("terminal-status")).toHaveAttribute("data-state", "open");

  await printLink(page, "http://example.com/plain", "PLAINLINK");
  await page.keyboard.press("Enter");
  await expect(terminalText(page)).toContainText("PLAINLINK");
  let p = await linkPoint(page, "PLAINLINK");
  await page.mouse.move(p.x, p.y);
  await page.mouse.click(p.x, p.y);
  await expect(page.getByTestId("error-note")).toContainText("only https links");
  expect(await calls(page, "AppService.OpenURL")).toEqual([]);

  await printLink(page, "https://example.com/docs", "DOCSLINK");
  await page.keyboard.press("Enter");
  await expect(terminalText(page)).toContainText("DOCSLINK");
  p = await linkPoint(page, "DOCSLINK");
  await page.mouse.move(p.x, p.y);
  await page.mouse.click(p.x, p.y);
  await expect.poll(() => calls(page, "AppService.OpenURL")).toEqual([["https://example.com/docs"]]);
});

test("the terminal keeps its session while another tab shows", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/terminal");
  await expect(page.getByTestId("terminal-status")).toHaveAttribute("data-state", "open");
  await page.getByTestId("tab-network").click();
  await expect(page.getByTestId("network-tab")).toBeVisible();
  await expect(page.getByTestId("terminal-tab")).toBeHidden();
  await page.getByTestId("tab-terminal").click();
  await expect(page.getByTestId("terminal-status")).toHaveAttribute("data-state", "open");
  expect((await calls(page, "TerminalService.Open")).length).toBe(1);
  expect(await calls(page, "TerminalService.Close")).toEqual([]);
});

test("the Network tab lists the decisions and makes rules for exact hosts", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-2b81d0/network");
  await expect(page.getByTestId("network-row")).toHaveCount(2);
  await expect(page.getByTestId("network-row").first()).toContainText("telemetry.example.com:443");
  await page.screenshot({ path: "test-results/screens/sandbox-network.png" });

  await page.getByRole("button", { name: "Allow 203.0.113.7:22" }).click();
  await expect(page.getByTestId("rule-made")).toContainText("allows 203.0.113.7:22 for this sandbox");
  expect(await calls(page, "NetworkService.RuleForRecord")).toEqual([
    [{ sandbox: "sb-2b81d0", host: "", ip: "203.0.113.7", port: 22, path_type: "tcp", kind: "", decision: "allow", scope: "sandbox" }],
  ]);

  await page.evaluate(() => {
    window.__sandpitMock!.sendEvents([
      { type: "network.decision", sandbox: "codex-webapp", data: { host: "pypi.org", port: 443, decision: "deny", time: new Date().toISOString(), rule_id: "builtin:default" } },
    ]);
  });
  await expect(page.getByTestId("network-row")).toHaveCount(3);
  await expect(page.getByTestId("network-row").first()).toContainText("pypi.org:443");
});

test("the Changes tab applies the selected changes with their digests", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-2b81d0/diff");
  await expect(page.getByTestId("tab-diff")).toContainText("Changes");
  await expect(page.getByTestId("change-row")).toHaveCount(3);
  await page.getByRole("button", { name: "Show the patch of src/app.ts" }).click();
  await expect(page.getByTestId("patch")).toContainText("+const port = 8080;");
  await page.screenshot({ path: "test-results/screens/sandbox-diff.png", fullPage: true });

  await page.getByRole("checkbox", { name: "Select src/app.ts" }).check();
  await page.getByRole("button", { name: "Apply selected" }).click();
  await page.getByTestId("confirm-dialog").getByRole("button", { name: "Apply" }).click();
  await expect(page.getByTestId("apply-result")).toContainText("Applied 1 change.");
  expect(await calls(page, "SandboxService.Apply")).toEqual([
    ["sb-2b81d0", { paths: ["src/app.ts"], expect: [{ path: "src/app.ts", old_digest: "sha256:aa01", new_digest: "sha256:bb02" }] }],
  ]);
  await expect(page.getByTestId("change-row")).toHaveCount(2);
});

test("a sandbox that is not in review mode has no Changes tab", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/settings");
  await expect(page.getByTestId("sandbox-tabs").getByRole("link")).toHaveText(["Terminal", "Display", "Network", "Settings"]);
});

test("the Settings tab shows the sandbox and saves it as a template", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/settings");
  await expect(page.getByTestId("sandbox-details")).toContainText("/home/dev/src/sandpit");
  await expect(page.getByTestId("port-row")).toHaveCount(1);
  await expect(page.getByTestId("sandbox-rule")).toHaveCount(1);
  await page.screenshot({ path: "test-results/screens/sandbox-settings.png", fullPage: true });

  await page.getByTestId("save-template-button").click();
  const dialog = page.getByTestId("save-template");
  await dialog.getByLabel("Template reference").fill("sandpit-dev:1");
  await dialog.getByRole("button", { name: "Save" }).click();
  await expect(page.getByTestId("save-done")).toContainText("sandpit-dev:1");
  // The sandbox runs, so the dialog asks the daemon to stop it for the save.
  expect(await calls(page, "TemplateService.Save")).toEqual([[{ sandbox: "sb-7f3a9c", ref: "sandpit-dev:1", stop: true }]]);
});

test("the dark theme shows the Changes tab", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/#/sandboxes/sb-2b81d0/diff");
  await expect(page.getByTestId("change-row")).toHaveCount(3);
  await page.getByRole("button", { name: "Show the patch of src/app.ts" }).click();
  await expect(page.getByTestId("patch")).toBeVisible();
  await page.screenshot({ path: "test-results/screens/sandbox-diff-dark.png", fullPage: true });
});

test("the paths and the patch of the xss scenario stay text", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes/sb-2b81d0/diff");
  await expect(page.getByTestId("change-row")).toHaveCount(2);
  await expect(page.getByTestId("change-path").first()).toHaveText(probes.img);
  await expect(page.getByTestId("change-path").nth(1)).toHaveText("invoice-\uFFFDfdp.exe");
  await page.getByRole("checkbox", { name: "Select all changes" }).check();
  await page.getByRole("button", { name: "Show the patch of the selection" }).click();
  const patch = page.getByTestId("patch");
  await expect(patch).toContainText(probes.iframe.slice(0, 30));
  await expect(patch).toContainText(probes.script.slice(0, 20));
  await expect(patch).toContainText("+invoice-\uFFFDfdp.exe");
  const kinds = await patch.evaluate((el) => Array.from(el.childNodes).map((n) => n.nodeName));
  expect(new Set(kinds)).toEqual(new Set(["SPAN"]));
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/sandbox-diff-xss.png", fullPage: true });
});

test("the terminal shows the output of the xss scenario as text", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes/sb-7f3a9c/terminal");
  await expect(page.getByTestId("terminal-status")).toHaveAttribute("data-state", "open");
  await expect(terminalText(page)).toContainText("img src=x");
  await expectNoInjection(page);
});

test("the Network and Settings tabs show the probes as text", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes/sb-7f3a9c/network");
  await expect(page.getByTestId("network-row")).toHaveCount(5);
  await expect(page.getByTestId("network-row").first()).toContainText(probes.iframe.slice(0, 30));
  await expectNoInjection(page);
  await page.getByTestId("tab-settings").click();
  await expect(page.getByTestId("sandbox-details")).toContainText(probes.img.slice(0, 30));
  await expectNoInjection(page);
});
