// The Sandboxes screen in the mock build: the table, the actions and the
// "New sandbox" dialog. The screenshot of the table goes to
// test-results/screens/sandboxes.png.

import { expect, type Page, test } from "@playwright/test";

test.beforeEach(async ({ page }) => {
  page.on("pageerror", (err) => {
    throw err;
  });
});

function row(page: Page, name: string) {
  return page.getByTestId("sandbox-row").filter({ has: page.getByTestId("sandbox-name").getByText(name, { exact: true }) });
}

async function more(page: Page, name: string, item: string) {
  await row(page, name).getByRole("button", { name: `More actions for ${name}` }).click();
  await page.getByRole("menuitem", { name: item }).click();
}

async function calls(page: Page, method: string): Promise<unknown[][]> {
  return page.evaluate((m) => window.__sandpitMock!.calls(m).map((c) => c.args), method);
}

test("the table shows the columns of each sandbox", async ({ page }) => {
  await page.goto("/#/sandboxes");
  const table = page.getByTestId("sandboxes-table");
  await expect(table.locator("thead th")).toHaveText(["Name", "Agent", "Workspace", "Backend", "State", "CPU", "Memory", "Actions"]);
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await expect(page.getByText("4 sandboxes, 2 running")).toBeVisible();
  await page.screenshot({ path: "test-results/screens/sandboxes.png" });

  const claude = row(page, "claude-sandpit");
  await expect(claude.locator("td").nth(1)).toHaveText("claude");
  await expect(claude.getByTestId("sandbox-folder")).toHaveText("/home/dev/src/sandpit");
  await expect(claude.getByTestId("sandbox-backend")).toHaveText("gvisor");
  await expect(claude.getByTestId("sandbox-state")).toContainText("Running");
  await expect(claude.getByTestId("sandbox-cpu")).toHaveText("23 %");
  await expect(claude.getByTestId("sandbox-memory")).toHaveText("1.40 GiB");

  const codex = row(page, "codex-webapp");
  await expect(codex).toContainText("review");
  await expect(codex.getByTestId("sandbox-backend")).toHaveText("libkrun");

  const shell = row(page, "shell-scratch");
  await expect(shell.getByTestId("sandbox-folder")).toHaveText("No folder");
  await expect(shell.getByTestId("sandbox-state")).toHaveText("Error");
  await expect(shell.getByTestId("sandbox-cpu")).toHaveText("-");
  await shell.getByRole("button", { name: "More actions for shell-scratch" }).click();
  await expect(page.getByRole("menuitem", { name: "Open the folder" })).toBeDisabled();
  // VS Code and Cursor open a sandbox with no host folder over SSH.
  await expect(page.getByRole("menuitem", { name: "Open in an editor" })).toBeEnabled();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menu")).toHaveCount(0);
});

test("the dark theme shows the table", async ({ page }) => {
  await page.emulateMedia({ colorScheme: "dark" });
  await page.goto("/#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await page.screenshot({ path: "test-results/screens/sandboxes-dark.png" });
});

test("the screen lists the sandboxes every 3 seconds while it shows", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  const first = (await calls(page, "SandboxService.List")).length;
  await page.waitForTimeout(3500);
  const second = (await calls(page, "SandboxService.List")).length;
  expect(second).toBeGreaterThan(first);
  // Another screen stops the list.
  await page.getByTestId("nav-policy").click();
  await page.waitForTimeout(500);
  const third = (await calls(page, "SandboxService.List")).length;
  await page.waitForTimeout(3500);
  expect((await calls(page, "SandboxService.List")).length).toBe(third);
});

test("a hidden window stops the list", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await page.evaluate(() => {
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await page.waitForTimeout(3200);
  const n = (await calls(page, "SandboxService.List")).length;
  await page.waitForTimeout(3500);
  expect((await calls(page, "SandboxService.List")).length).toBe(n);
  await page.evaluate(() => {
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
    document.dispatchEvent(new Event("visibilitychange"));
  });
  await expect.poll(async () => (await calls(page, "SandboxService.List")).length).toBeGreaterThan(n);
});

test("Stop stops a running sandbox and Start starts it again", async ({ page }) => {
  await page.goto("/#/sandboxes");
  const claude = row(page, "claude-sandpit");
  await claude.getByRole("button", { name: "Stop claude-sandpit" }).click();
  await expect(claude.getByTestId("sandbox-state")).toHaveText("Stopped");
  expect(await calls(page, "SandboxService.Stop")).toEqual([["sb-7f3a9c"]]);
  await expect(claude.getByRole("button", { name: /^Open a terminal/ })).toBeDisabled();
  await claude.getByRole("button", { name: "Start claude-sandpit" }).click();
  await expect(claude.getByTestId("sandbox-state")).toContainText("Running");
  expect(await calls(page, "SandboxService.Start")).toEqual([["sb-7f3a9c"]]);
});

test("Remove asks first and removes a running sandbox with force", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await more(page, "claude-sandpit", "Remove…");
  const dialog = page.getByTestId("confirm-dialog");
  await expect(dialog).toContainText("Sandpit stops it first");
  await expect(dialog.getByRole("button", { name: "Cancel" })).toBeFocused();
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toHaveCount(0);
  expect(await calls(page, "SandboxService.Remove")).toEqual([]);

  await more(page, "claude-sandpit", "Remove…");
  await page.getByTestId("confirm-dialog").getByRole("button", { name: "Remove" }).click();
  await expect(page.getByTestId("sandbox-row")).toHaveCount(3);
  expect(await calls(page, "SandboxService.Remove")).toEqual([["sb-7f3a9c", true]]);
});

test("Escape closes the remove question", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await more(page, "gemini-docs", "Remove…");
  await page.keyboard.press("Escape");
  await expect(page.getByTestId("confirm-dialog")).toHaveCount(0);
  expect(await calls(page, "SandboxService.Remove")).toEqual([]);
});

test("Terminal opens the terminal tab of the sandbox", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await row(page, "claude-sandpit").getByRole("button", { name: "Open a terminal in claude-sandpit" }).click();
  await expect(page).toHaveURL(/#\/sandboxes\/sb-7f3a9c\/terminal$/);
});

test("Folder and Editor send only the sandbox ID", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await more(page, "gemini-docs", "Open the folder");
  await more(page, "gemini-docs", "Open in an editor");
  await expect.poll(() => calls(page, "SandboxService.OpenEditor")).toEqual([["sb-c4e512"]]);
  expect(await calls(page, "SandboxService.OpenFolder")).toEqual([["sb-c4e512"]]);
  expect(await calls(page, "SandboxService.OpenInEditor")).toEqual([]);
});

test("Open in an editor over SSH shows the host name and the notes", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await more(page, "shell-scratch", "Open in an editor");
  const note = page.getByTestId("editor-note");
  await expect(note).toContainText("VS Code opens the sandbox shell-scratch over SSH, with the host name shell-scratch.sandpit.");
  await expect(note.getByTestId("editor-note-line")).toContainText("sandpit policy allow network update.code.visualstudio.com --sandbox shell-scratch");
  await expect(row(page, "shell-scratch").getByTestId("sandbox-state")).toHaveText("Running");
  await page.screenshot({ path: "test-results/screens/sandboxes-editor.png" });
  expect(await calls(page, "SandboxService.OpenEditor")).toEqual([["sb-09aa41"]]);
  await note.getByRole("button", { name: "Close the editor message" }).click();
  await expect(note).toHaveCount(0);
});

test("with SSH off, Open in an editor needs a host folder", async ({ page }) => {
  await page.goto("/#/settings/app");
  await page.getByTestId("app-editor-remote").uncheck();
  await page.getByRole("button", { name: "Save" }).click();
  await expect(page.getByTestId("app-note")).toBeVisible();
  await page.getByRole("navigation", { name: "Screens" }).getByRole("link", { name: /Sandboxes/ }).click();
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await row(page, "shell-scratch").getByRole("button", { name: "More actions for shell-scratch" }).click();
  const item = page.getByRole("menuitem", { name: "Open in an editor" });
  await expect(item).toBeDisabled();
  await expect(item).toHaveAttribute("title", /Settings > App/);
  await page.keyboard.press("Escape");
  await more(page, "gemini-docs", "Open in an editor");
  await expect.poll(() => calls(page, "SandboxService.OpenEditor")).toEqual([["sb-c4e512"]]);
  await expect(page.getByTestId("editor-note")).toHaveCount(0);
});

test("an error of an action shows its message and hint", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  // The workspace goes away, so the mock refuses the folder.
  await page.evaluate(() => {
    const sb = window.__sandpitMock!.state().sandboxes.find((s) => s.id === "sb-c4e512")!;
    sb.workspace = "";
    sb.clone = undefined;
  });
  await more(page, "gemini-docs", "Open the folder");
  const note = page.getByTestId("error-note");
  await expect(note).toContainText("Cannot open the folder");
  await expect(note).toContainText('the sandbox "gemini-docs" has no host folder');
  await expect(note).not.toContainText("raw Go error");
  await note.getByRole("button", { name: "Close the error message" }).click();
  await expect(note).toHaveCount(0);
});

test("New sandbox creates a sandbox", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await page.getByRole("button", { name: "New sandbox" }).click();
  const dialog = page.getByTestId("new-sandbox");
  // With no folder, Create tells what to do and starts nothing.
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(dialog.getByLabel("Workspace folder")).toBeFocused();
  await expect(dialog.getByText("Select the workspace folder.")).toBeVisible();
  expect(await calls(page, "JobService.CreateSandbox")).toEqual([]);
  await dialog.getByRole("radio", { name: /Codex CLI/ }).check();
  await dialog.getByRole("button", { name: "Select…" }).click();
  await expect(dialog.getByLabel("Workspace folder")).toHaveValue("/home/dev/src/new-project");
  await expect(dialog.getByLabel("Name")).toHaveAttribute("placeholder", "codex-new-project");
  await dialog.getByLabel("Mode", { exact: true }).selectOption("review");
  await dialog.getByLabel("Backend").selectOption("libkrun");
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page).toHaveURL(/#\/sandboxes\/sb-[0-9]+\/terminal$/);
  await page.getByTestId("nav-sandboxes").click();
  const created = row(page, "codex-new-project");
  await expect(created.getByTestId("sandbox-state")).toHaveText("Running");
  await expect(created).toContainText("review");
  expect(await calls(page, "JobService.CreateSandbox")).toEqual([
    [{ agent: "codex", mode: "review", start: true, workspace: "/home/dev/src/new-project", backend: "libkrun" }, ""],
  ]);
});

test("New sandbox can use another base template", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await page.getByRole("button", { name: "New sandbox" }).click();
  const dialog = page.getByTestId("new-sandbox");
  await dialog.getByRole("button", { name: "Select…" }).click();
  await expect(dialog.getByLabel("Base template")).toHaveValue("");
  await dialog.getByLabel("Base template").selectOption("docker");
  await expect(dialog).toContainText("Docker Engine");
  await page.screenshot({ path: "test-results/screens/new-sandbox.png" });
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(dialog).toHaveCount(0);
  expect(await calls(page, "JobService.CreateSandbox")).toEqual([
    [{ agent: "claude", mode: "direct", start: true, workspace: "/home/dev/src/new-project", template: "docker" }, ""],
  ]);
});

test("New sandbox shows the error of the daemon", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await page.getByRole("button", { name: "New sandbox" }).click();
  const dialog = page.getByTestId("new-sandbox");
  await dialog.getByLabel("Workspace folder").fill("/home/dev/src/sandpit");
  await dialog.getByLabel("Name").fill("claude-sandpit");
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(dialog.getByTestId("error-note")).toContainText('a sandbox with the name "claude-sandpit" exists');
});

test("a sandbox.state event lists the sandboxes at once", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await page.evaluate(() => {
    const m = window.__sandpitMock!;
    m.state().sandboxes[2].state = "running" as never;
    m.sendEvents([{ type: "sandbox.state", sandbox: "sb-c4e512", data: { state: "running" } }]);
  });
  await expect(row(page, "gemini-docs").getByTestId("sandbox-state")).toHaveText("Running", { timeout: 1500 });
});

test("the filter, the headers and the boxes work together", async ({ page }) => {
  await page.goto("/#/sandboxes");
  const names = page.getByTestId("sandbox-name");
  await expect(names).toHaveText(["claude-sandpit", "codex-webapp", "gemini-docs", "shell-scratch"]);
  await page.getByRole("button", { name: "Memory" }).click();
  await expect(names.first()).toHaveText("codex-webapp");
  await page.getByRole("button", { name: "Name" }).click();
  await page.getByTestId("sandbox-filter").fill("src");
  await expect(names).toHaveText(["claude-sandpit", "codex-webapp", "gemini-docs"]);
  await page.getByLabel("Select claude-sandpit").check();
  await page.getByLabel("Select gemini-docs").click({ modifiers: ["Shift"] });
  await expect(page.getByTestId("bulk-bar")).toContainText("3 selected");
  await page.screenshot({ path: "test-results/screens/sandboxes-selected.png" });
  await page.getByTestId("bulk-stop").click();
  await expect(page.getByTestId("bulk-start")).toHaveText("Start 3");
  expect((await calls(page, "SandboxService.Stop")).length).toBe(2);
  await page.getByTestId("bulk-remove").click();
  const dialog = page.getByTestId("confirm-dialog");
  // The clone has work that is not on the host, so the question tells it.
  await expect(dialog.locator("li")).toHaveText([
    "claude-sandpit",
    "codex-webapp (review mode)",
    "gemini-docsThe clone has 1 file that is not committed. This work is lost.",
  ]);
  await dialog.getByRole("button", { name: "Remove 3 sandboxes" }).click();
  await expect(page.getByTestId("sandboxes-empty")).toContainText("No sandbox matches the filter.");
  await page.getByRole("button", { name: "Clear the filter" }).click();
  await expect(names).toHaveText(["shell-scratch"]);
});

test("the actions of each row are in the window at each width", async ({ page }) => {
  for (const width of [1200, 1024, 900, 800]) {
    await page.setViewportSize({ width, height: 600 });
    await page.goto("/#/sandboxes");
    const claude = row(page, "claude-sandpit");
    for (const name of ["Open a terminal in claude-sandpit", "Stop claude-sandpit", "More actions for claude-sandpit"]) {
      await expect(claude.getByRole("button", { name })).toBeInViewport({ ratio: 1 });
    }
    // Nothing is behind the edge of the table.
    await expect.poll(() => page.locator(".table-wrap").evaluate((el) => el.scrollWidth - el.clientWidth), { message: `at ${width}` }).toBe(0);
  }
});
