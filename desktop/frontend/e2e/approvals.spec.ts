// The approval window and the Approvals view in the mock build: the top
// item, the button delay, Escape, a kit approval, the list of the main
// window and the XSS probes. The screenshots go to test-results/screens/.

import { expect, type Page, test } from "@playwright/test";
import { probes } from "../src/mock/probes.ts";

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

test("the approval window shows the oldest item and delays its buttons", async ({ page }) => {
  await page.setViewportSize({ width: 420, height: 340 });
  await page.goto("/#/approval");
  const card = page.getByTestId("approval-item");
  await expect(card).toHaveAttribute("data-id", "ap-1");
  await expect(card.getByRole("heading")).toHaveText("A sandbox asks for a connection");
  await expect(card.getByTestId("approval-host")).toHaveText("files.pythonhosted.org");
  await expect(page.getByTestId("approval-more")).toHaveText("2 more items wait.");
  await expect(card.getByRole("button")).toHaveText(["Allow once", "Allow for this sandbox", "Allow always", "Deny"]);
  await expect(card.getByRole("button", { name: "Allow once" })).toBeEnabled();
  await page.screenshot({ path: "test-results/screens/approval-window.png" });

  // Escape denies the top approval. The next item has its own delay.
  await page.keyboard.press("Escape");
  await expect(card).toHaveAttribute("data-id", "alert-41");
  expect(await calls(page, "ApprovalService.Answer")).toEqual([["ap-1", "deny", "once"]]);
  await expect(card.getByRole("button", { name: "Dismiss" })).toBeDisabled();
  await expect(card.getByRole("button", { name: "Dismiss" })).toBeEnabled();
  await page.screenshot({ path: "test-results/screens/approval-window-alert.png" });
  await card.getByRole("button", { name: "Dismiss" }).click();
  await expect(card).toHaveAttribute("data-id", "login-42");
  await expect(card.getByRole("button", { name: "Open login page" })).toBeEnabled();
  await card.getByRole("button", { name: "Open login page" }).click();
  await expect(page.getByTestId("approval-empty")).toHaveText("No approvals wait.");
  expect(await calls(page, "ApprovalService.OpenLogin")).toEqual([["login-42"]]);
});

test("a new approval shows in the window after an event", async ({ page }) => {
  await page.setViewportSize({ width: 420, height: 340 });
  await page.goto("/#/approval");
  await expect(page.getByTestId("approval-item")).toHaveAttribute("data-id", "ap-1");
  await page.evaluate(() => {
    const m = window.__sandpitMock!;
    const st = m.state();
    st.approvals = [];
    st.queue.items = [];
    st.approvals.push({
      id: "ap-ssh",
      kind: "ssh-sign",
      sandbox: "claude-sandpit",
      host: "",
      port: 0,
      state: "pending",
      created_at: new Date().toISOString(),
      expires_at: new Date(Date.now() + 60_000).toISOString(),
      ssh: { key_comment: "dev@laptop", key_fingerprint: "SHA256:Zm9vYmFy", purpose: "git push" },
    } as never);
    m.sendEvents([{ type: "approval.requested", sandbox: "claude-sandpit", data: { id: "ap-ssh" } }]);
  });
  const card = page.getByTestId("approval-item");
  await expect(card).toHaveAttribute("data-id", "ap-ssh");
  await expect(card.getByRole("button")).toHaveText(["Allow once", "Allow until the sandbox stops", "Deny"]);
  await card.getByRole("button", { name: "Allow until the sandbox stops" }).click();
  await expect(page.getByTestId("approval-empty")).toBeVisible();
  expect(await calls(page, "ApprovalService.Answer")).toEqual([["ap-ssh", "allow", "sandbox"]]);
});

test("the approval window shows a kit approval with Deny focused", async ({ page }) => {
  await page.setViewportSize({ width: 420, height: 340 });
  await page.goto("/#/approval");
  await expect(page.getByTestId("approval-item")).toHaveAttribute("data-id", "ap-1");
  await page.evaluate(() => {
    const m = window.__sandpitMock!;
    const st = m.state();
    st.approvals = [];
    st.queue.items = [];
    m.addKitApproval();
  });
  const card = page.getByTestId("approval-item");
  await expect(card).toHaveAttribute("data-id", "ap-kit");
  await expect(card.getByRole("heading", { level: 2 })).toHaveText("Kits ask for new permissions");
  await expect(card.getByRole("button")).toHaveText(["Deny", "Allow once", "Always for these kits"]);
  await expect(card.getByTestId("kit-widening")).toHaveCount(3);
  await expect(card.getByTestId("kit-widening-warning")).toHaveCount(1);
  await expect(card.getByTestId("kit-kept-volume")).toHaveText([
    "Kept volume: /home/agent/.npm (volume 0123456789abcdef, 1.50 GiB)",
    "Kept volume: /var/lib/docker (volume fedcba9876543210)",
  ]);
  // Deny has the focus when the buttons work.
  await expect(card.getByRole("button", { name: "Deny" })).toBeEnabled();
  await expect(card.getByRole("button", { name: "Deny" })).toBeFocused();
  await page.screenshot({ path: "test-results/screens/approval-window-kit.png" });
  await page.setViewportSize({ width: 420, height: 900 });
  await page.screenshot({ path: "test-results/screens/approval-window-kit-full.png", fullPage: true });
  await card.getByTestId("kit-optional-box").uncheck();
  await card.getByRole("button", { name: "Allow once" }).click();
  await expect(page.getByTestId("approval-empty")).toBeVisible();
  expect(await calls(page, "ApprovalService.AnswerKit")).toEqual([["ap-kit", "allow", "once", ["com.docker.sandbox/port@1"]]]);
});

test("Enter on a kit approval denies it", async ({ page }) => {
  await page.setViewportSize({ width: 420, height: 340 });
  await page.goto("/#/approval");
  await expect(page.getByTestId("approval-item")).toHaveAttribute("data-id", "ap-1");
  await page.evaluate(() => {
    const m = window.__sandpitMock!;
    m.state().approvals = [];
    m.state().queue.items = [];
    m.addKitApproval();
  });
  const card = page.getByTestId("approval-item");
  await expect(card).toHaveAttribute("data-id", "ap-kit");
  await expect(card.getByRole("button", { name: "Deny" })).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByTestId("approval-empty")).toBeVisible();
  expect(await calls(page, "ApprovalService.AnswerKit")).toEqual([["ap-kit", "deny", "once", []]]);
});

test("the Approvals view lists all items with the same buttons", async ({ page }) => {
  await page.goto("/#/approvals");
  await expect(page.getByTestId("approval-item")).toHaveCount(3);
  await expect(page.getByTestId("approval-item").first()).toHaveAttribute("data-id", "ap-1");
  await expect(page.getByText("1 approval waits. 2 alerts or login pages.")).toBeVisible();
  const first = page.getByTestId("approval-item").first();
  await expect(first.getByRole("button", { name: "Allow once" })).toBeEnabled();
  await page.screenshot({ path: "test-results/screens/approvals.png" });
  await first.getByRole("button", { name: "Allow once" }).click();
  await expect(page.getByTestId("approval-item")).toHaveCount(2);
  expect(await calls(page, "ApprovalService.Answer")).toEqual([["ap-1", "allow", "once"]]);
});

test("the approval window and the Approvals view show the probes as text", async ({ page }) => {
  await page.setViewportSize({ width: 420, height: 340 });
  await page.goto("/?mock=xss#/approval");
  const card = page.getByTestId("approval-item");
  await expect(card).toHaveAttribute("data-id", "ap-1");
  await expect(card).toContainText(probes.img.slice(0, 20));
  await expect(card).toContainText("invoice-\uFFFDfdp.exe");
  await expectNoInjection(page);

  await page.setViewportSize({ width: 1200, height: 800 });
  await page.goto("/?mock=xss#/approvals");
  await expect(page.getByTestId("approval-item")).toHaveCount(5);
  const list = page.locator(".approval-list");
  await expect(list).toContainText(probes.iframe.slice(0, 20));
  await expect(list).toContainText(probes.script.slice(0, 20));
  await expect(page.locator('[data-kind="browser"]').getByRole("button", { name: "Allow always" })).toHaveCount(0);
  // A browser request shows its full URL as text, because the daemon opens
  // exactly this URL after an allow.
  await expect(page.locator('[data-kind="browser"]').getByTestId("approval-url")).toHaveText(probes.link);
  await expectNoInjection(page);
  // A kit approval shows the kit texts as text too.
  await page.evaluate(() => window.__sandpitMock!.addKitApproval());
  const kit = page.locator('[data-kind="kit"]');
  await expect(kit.getByTestId("kit-widening")).toHaveCount(3);
  await expect(kit).toContainText(probes.img.slice(0, 20));
  await expectNoInjection(page);
  await page.screenshot({ path: "test-results/screens/approvals-xss.png", fullPage: true });
});
