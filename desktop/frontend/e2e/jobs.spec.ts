// The way of a new user in the mock build: the guide to the first sandbox,
// the page of the job with its progress, the messages, and the approvals
// that are off. The tests use the keyboard where a user can.

import { expect, type Page, test } from "@playwright/test";

test.beforeEach(async ({ page }) => {
  page.on("pageerror", (err) => {
    throw err;
  });
});

async function calls(page: Page, method: string): Promise<unknown[][]> {
  return page.evaluate((m) => window.__sandpitMock!.calls(m).map((c) => c.args), method);
}

async function hold(page: Page, phase: "" | "download" | "build" | "create"): Promise<void> {
  // The page makes the mock when it starts.
  await page.waitForFunction(() => window.__sandpitMock !== undefined);
  await page.evaluate((p) => {
    window.__sandpitMock!.state().jobHold = p;
  }, phase);
}

test("the guide takes a new user to the terminal of the first sandbox", async ({ page }) => {
  await page.goto("/?mock=empty#/sandboxes");
  await hold(page, "download");
  const setup = page.getByTestId("setup");
  await expect(setup.getByTestId("setup-check")).toHaveText("This computer is ready, with 1 warning.");
  await expect(page.getByText("0 sandboxes, 0 running")).toBeVisible();
  await expect(setup.getByTestId("agent-claude")).toContainText("First download");
  await setup.getByRole("button", { name: "Select…" }).click();
  await expect(setup.getByLabel("Workspace folder")).toHaveValue("/home/dev/src/new-project");
  await page.screenshot({ path: "test-results/screens/setup.png", fullPage: true });
  await setup.getByRole("button", { name: "Create the sandbox" }).click();

  await expect(page.getByRole("heading", { level: 1 })).toHaveText("New sandbox claude-new-project");
  await expect(page.getByRole("progressbar")).toHaveAttribute("aria-valuenow", "50");
  await expect(page.getByTestId("job-progress")).toHaveText("731 MiB of 1.43 GiB (50 %)");
  await page.screenshot({ path: "test-results/screens/job.png" });

  // The job goes on while the user looks at another screen.
  await page.getByTestId("nav-secrets").click();
  await expect(page.getByTestId("screen-secrets")).toBeVisible();
  await hold(page, "build");
  await page.getByTestId("nav-sandboxes").click();
  const row = page.getByTestId("sandbox-row");
  await expect(row.getByTestId("job-state")).toHaveText("Building");
  await page.screenshot({ path: "test-results/screens/sandboxes-job.png" });
  await row.getByRole("link", { name: "claude-new-project" }).click();
  await expect(page.getByTestId("job-detail")).toContainText("downloading the files of the agent");
  await hold(page, "");
  // The sandbox exists before the build ends, so the page of the sandbox
  // shows the job, and then its first tab, the terminal.
  await expect(page).toHaveURL(/#\/sandboxes\/sb-[0-9]+(\/terminal)?$/);
  await expect(page.getByTestId("terminal-status")).toHaveText("Connected to the agent session.");
});

test("the message about a job opens the sandbox from another screen", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await hold(page, "create");
  await page.getByRole("button", { name: "New sandbox" }).click();
  const dialog = page.getByTestId("new-sandbox");
  // The agent has the focus, and the arrow keys select another one.
  await expect(dialog.getByRole("radio", { name: /Claude Code/ })).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(dialog.getByRole("radio", { name: /Codex CLI/ })).toBeChecked();
  await dialog.getByLabel("Workspace folder").fill("/home/dev/src/api");
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("job-panel")).toBeVisible();
  await page.getByTestId("nav-policy").click();
  await hold(page, "");
  const toast = page.getByTestId("toast");
  await expect(toast).toContainText("The sandbox codex-api is ready.");
  await page.screenshot({ path: "test-results/screens/toast.png" });
  await toast.getByRole("button", { name: "Open the terminal" }).click();
  await expect(page).toHaveURL(/#\/sandboxes\/sb-[0-9]+\/terminal$/);
  await expect(toast).toHaveCount(0);
});

test("Cancel stops the job, and a failed job can start again", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await hold(page, "build");
  const create = async () => {
    await page.getByRole("button", { name: "New sandbox" }).click();
    const dialog = page.getByTestId("new-sandbox");
    await dialog.getByRole("radio", { name: /Gemini CLI/ }).check();
    await expect(dialog.getByTestId("agent-help")).toContainText("Sandpit builds the template of this agent.");
    await dialog.getByLabel("Workspace folder").fill("/home/dev/src/api");
    await dialog.getByRole("button", { name: "Create" }).click();
  };
  await create();
  await expect(page.getByTestId("job-detail")).toContainText("downloading the files of the agent");
  await page.getByRole("button", { name: "Cancel" }).click();
  await expect(page.getByTestId("toast")).toContainText("You cancelled the new sandbox gemini-api.");
  await expect(page.getByTestId("sandbox-row")).toHaveCount(4);
  await expect(page.getByTestId("job-row")).toHaveCount(0);

  await hold(page, "");
  await page.evaluate(() => {
    window.__sandpitMock!.state().jobError = { phase: "build", code: "internal", message: "the build failed: the registry does not answer", hint: "Check the network connection, then try again." };
  });
  await create();
  const panel = page.getByTestId("job-panel");
  await expect(panel).toHaveAttribute("data-state", "failed");
  await expect(panel.getByRole("alert")).toContainText("the build failed: the registry does not answer");
  await page.screenshot({ path: "test-results/screens/job-failed.png" });
  await panel.getByRole("button", { name: "Try again" }).click();
  await expect(page).toHaveURL(/#\/sandboxes\/sb-[0-9]+\/terminal$/);
  expect(await calls(page, "JobService.Retry")).toHaveLength(1);
});

test("the Approvals screen says that approvals are off and turns them on", async ({ page }) => {
  await page.goto("/?mock=empty#/approvals");
  await expect(page.getByTestId("approvals-empty")).toBeVisible();
  await page.evaluate(() => {
    window.__sandpitMock!.state().policy.approvals = { enabled: false, timeout_seconds: 30 };
  });
  await page.getByTestId("nav-sandboxes").click();
  await expect(page.getByTestId("setup")).toBeVisible();
  await page.getByTestId("nav-approvals").click();
  const off = page.getByTestId("approvals-off");
  await expect(off).toContainText("Sandpit denies each connection to a host that no rule allows, and it does not ask you.");
  await page.screenshot({ path: "test-results/screens/approvals-off.png" });
  await off.getByRole("button", { name: "Turn on approvals" }).click();
  await expect(off).toHaveCount(0);
  await expect(page.getByTestId("approvals-empty")).toBeVisible();
  expect(await calls(page, "NetworkService.SetApprovals")).toEqual([[true, 30]]);
});
