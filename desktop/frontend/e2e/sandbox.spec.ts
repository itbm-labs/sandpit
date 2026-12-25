// The Sandbox detail screen in the mock build: the terminal on the mock
// attach stream, the Overview tab, the Network tab, the Changes tab and the
// Settings tab.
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
  await expect(page.locator("iframe, frame, embed, object, img, svg:not([data-chart]), video, audio, portal")).toHaveCount(0);
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
  const text = await page.evaluate(() => document.body.innerText);
  expect(text, "no bidi control or control character on the screen").not.toMatch(unsafe);
  const hrefs = await page.locator("a[href]").evaluateAll((els) => els.map((e) => e.getAttribute("href") ?? ""));
  for (const h of hrefs) {
    expect(h, "every link is a route of the app").toMatch(/^#\//);
  }
}

/** changeRow returns the row of a path in the tree of the Changes tab. */
function changeRow(page: Page, path: string) {
  return page.locator(`[data-testid="change-row"][data-path=${JSON.stringify(path)}]`);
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

test("a sandbox has more than one terminal, and a shell stays when the user leaves", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/terminal");
  await expect(page.getByTestId("terminal-status")).toHaveAttribute("data-state", "open");
  const tabs = page.getByTestId("terminal-sessions").getByRole("tab");
  await page.getByTestId("terminal-new-shell").click();
  await expect(tabs).toHaveText(["Agent session", "Shell 1"]);
  await expect(page.getByTestId("terminal-status")).toHaveText("Connected to a shell.");
  const shell = page.getByRole("tabpanel", { name: "Shell 1" });
  await expect(shell.locator("textarea")).toBeFocused();
  await page.keyboard.type("echo in-the-shell");
  await expect(shell.locator(".xterm-rows")).toContainText("in-the-shell");
  await page.screenshot({ path: "test-results/screens/sandbox-shells.png" });

  await page.getByTestId("nav-sandboxes").click();
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await page.getByTestId("sandbox-name").first().click();
  await expect(tabs).toHaveText(["Agent session", "Shell 1"]);
  expect((await calls(page, "TerminalService.Open")).map((c) => c[1])).toEqual(["agent", "shell", "agent"]);
  await tabs.nth(1).click();
  await expect(page.getByTestId("terminal-status")).toHaveText("Connected to a shell.");
  await page.keyboard.press("Control+Shift+M");
  await expect(tabs.nth(1)).toBeFocused();
  await page.keyboard.press("Delete");
  await page.getByTestId("confirm-dialog").getByRole("button", { name: "End the shell" }).click();
  await expect(tabs).toHaveText(["Agent session"]);
});

test("the terminal copies, pastes, finds and changes the size of the text", async ({ page, context }) => {
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  const clipboard = () => page.evaluate(() => navigator.clipboard.readText());
  await page.goto("/#/sandboxes/sb-7f3a9c/terminal");
  await expect(page.getByTestId("terminal-status")).toHaveAttribute("data-state", "open");
  await expect(terminalText(page)).toContainText("hello from the sandbox");
  const at = await linkPoint(page, "sandbox");
  await page.mouse.dblclick(at.x, at.y);
  await page.keyboard.press("Control+Shift+C");
  await expect.poll(clipboard).toBe("sandbox");

  // The menu of a right click. A paste shows a native dialog, which the
  // mock answers with a text.
  await page.getByTestId("terminal").click({ button: "right", position: { x: 300, y: 200 } });
  await expect(page.getByRole("menuitem")).toHaveText(["Copy", "Paste…", "Select all", "Clear", "Find…"]);
  await page.screenshot({ path: "test-results/screens/sandbox-terminal-menu.png" });
  await page.getByRole("menuitem", { name: "Paste…" }).click();
  await expect(terminalText(page)).toContainText("npm test");
  await expect(page.getByTestId("terminal").locator("textarea")).toBeFocused();

  // A paste with the keys of the browser loses its control characters.
  await page.evaluate(() => navigator.clipboard.writeText("one\u001b[201~two"));
  await page.keyboard.press("Control+Shift+V");
  await expect(terminalText(page)).toContainText("one[201~two");

  await page.keyboard.press("Control+Shift+F");
  await page.getByRole("textbox", { name: "Find in the terminal" }).fill("hello");
  await expect(page.getByTestId("terminal-find")).toContainText("1 of 1");
  await page.keyboard.press("Escape");
  await expect(page.getByTestId("terminal").locator("textarea")).toBeFocused();

  const size = () => page.locator(".xterm-rows").evaluate((el) => getComputedStyle(el).fontSize);
  expect(await size()).toBe("13px");
  await page.keyboard.press("Control+Equal");
  await page.keyboard.press("Control+Equal");
  await expect.poll(size).toBe("15px");
  await page.reload();
  await expect.poll(size).toBe("15px");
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

test("the Overview tab shows the use, the denied hosts and the ports", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/overview");
  await expect(page.getByTestId("tile-cpu")).toContainText("23 %");
  await expect(page.getByTestId("tile-network")).toContainText("3.44 MiB received");
  await page.getByTestId("tile-memory").getByRole("img").hover();
  await expect(page.getByTestId("tile-memory").locator(".spark-tip")).toHaveText(/^\d\d:\d\d:\d\d: 1\.\d+ GiB$/);
  await page.screenshot({ path: "test-results/screens/sandbox-overview.png", fullPage: true });
  await page.getByRole("button", { name: "Open port 3000 in the browser" }).click();
  await expect.poll(() => calls(page, "SandboxService.OpenPort")).toEqual([["sb-7f3a9c", "127.0.0.1", 3000]]);
  await page.goto("/#/sandboxes/sb-2b81d0/overview");
  await expect(page.getByTestId("denied-row")).toHaveCount(2);
  await page.getByRole("button", { name: "Allow 203.0.113.7:22" }).click();
  await expect(page.getByTestId("denied-row").nth(1)).toContainText("Allowed now");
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

  await expect(page.getByTestId("network-now")).toHaveText("Allowed now");

  await page.evaluate(() => {
    window.__sandpitMock!.sendEvents([
      { type: "network.decision", sandbox: "codex-webapp", data: { host: "pypi.org", port: 443, decision: "deny", time: new Date().toISOString(), rule_id: "builtin:default" } },
    ]);
  });
  await expect(page.getByTestId("network-row")).toHaveCount(3);
  await expect(page.getByTestId("network-row").first()).toContainText("pypi.org:443");
});

test("the Changes tab shows a diff beside the tree, and applies the selected files", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-2b81d0/diff");
  // The folders of the tree do not count as changes.
  await expect(page.getByTestId("tab-diff")).toHaveText("Changes5");
  await expect(page.getByTestId("change-row").first()).toBeVisible();
  await changeRow(page, "src/app.ts").click();
  await expect(page.getByTestId("patch")).toContainText("const limit = limiter({ perMinute: Limits.requests });");
  await page.screenshot({ path: "test-results/screens/sandbox-diff.png" });
  await page.getByRole("button", { name: "Split" }).click();
  await expect(page.getByTestId("patch")).toHaveAttribute("data-view", "split");

  // j and k go to the next and the previous file, and v marks a file as viewed.
  const path = page.getByTestId("shown-path");
  await expect(path).toHaveText("src/app.ts");
  await page.keyboard.press("j");
  await expect(path).toHaveText("src/new-feature.ts");
  await page.keyboard.press("k");
  await expect(path).toHaveText("src/app.ts");
  await page.keyboard.press("v");
  await expect(page.getByTestId("viewed-count")).toHaveText("1 of 5 viewed");

  await changeRow(page, "src/app.ts").getByTestId("change-tick").click();
  await page.getByRole("button", { name: "Apply selected" }).click();
  await page.getByTestId("confirm-dialog").getByRole("button", { name: "Apply" }).click();
  await expect(page.getByTestId("apply-result")).toContainText("Applied 1 change.");
  expect(await calls(page, "SandboxService.Apply")).toEqual([
    ["sb-2b81d0", { paths: ["src/app.ts"], expect: [{ path: "src/app.ts", old_digest: "sha256:aa01", new_digest: "sha256:bb02" }] }],
  ]);
  await expect(page.getByTestId("tab-diff")).toHaveText("Changes4");
});

test("a sandbox that is not in review mode has no Changes tab", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-7f3a9c/settings");
  await expect(page.getByTestId("sandbox-tabs").getByRole("link")).toHaveText(["Terminal", "Overview", "Display", "Network", "Checkpoints", "Logs", "Settings"]);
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
  await dialog.getByRole("button", { name: "Stop and save" }).click();
  await expect(page.getByTestId("save-done")).toContainText("sandpit-dev:1");
  // The sandbox runs, so the dialog asks the daemon to stop it for the save.
  expect(await calls(page, "TemplateService.Save")).toEqual([[{ sandbox: "sb-7f3a9c", ref: "sandpit-dev:1", stop: true }]]);
});

test("the dark theme shows the Changes tab", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/#/sandboxes/sb-2b81d0/diff");
  await changeRow(page, "src/app.ts").click();
  await expect(page.getByTestId("patch")).toBeVisible();
  await page.screenshot({ path: "test-results/screens/sandbox-diff-dark.png" });
});

test("the paths and the patch of the xss scenario stay text", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes/sb-2b81d0/diff");
  await expect(page.getByTestId("change-tree")).toContainText("invoice-\uFFFDfdp.exe");
  await changeRow(page, probes.img).click();
  await expect(page.getByTestId("shown-path")).toHaveText(probes.img);
  const patch = page.getByTestId("patch");
  await expect(patch).toContainText(probes.iframe.slice(0, 30));
  await expect(patch).toContainText(probes.script.slice(0, 20));
  await expect(patch).toContainText("+invoice-\uFFFDfdp.exe");
  const kinds = await patch.evaluate((el) => Array.from(el.querySelectorAll("*")).map((n) => n.nodeName));
  expect(new Set(kinds)).toEqual(new Set(["DIV", "SPAN"]));
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/sandbox-diff-xss.png" });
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
