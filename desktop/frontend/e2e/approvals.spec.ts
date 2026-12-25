// The approval window and the Approvals view in the mock build: the top
// item, the button delay, Escape, a kit approval, the list of the main
// window and the XSS probes. The screenshots go to test-results/screens/.

import { expect, type Locator, type Page, test } from "@playwright/test";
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

/** answers returns the buttons that answer a card. */
function answers(card: Locator): Locator {
  return card.getByRole("group", { name: "Answer" }).getByRole("button");
}

/** expectAllButtonsInView checks that each button of the page is fully inside the window, and that nothing covers it. */
async function expectAllButtonsInView(page: Page): Promise<void> {
  const out = await page.evaluate(() => {
    const bad: string[] = [];
    const list = [...document.querySelectorAll("button")];
    for (const b of list) {
      const r = b.getBoundingClientRect();
      const inside = r.width > 0 && r.top >= 0 && r.left >= 0 && r.bottom <= window.innerHeight && r.right <= window.innerWidth;
      const at = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
      if (!inside || !(at && b.contains(at))) {
        bad.push(`${b.textContent}: ${r.left},${r.top} to ${r.right},${r.bottom} in ${window.innerWidth}x${window.innerHeight}`);
      }
    }
    return { bad, count: list.length };
  });
  expect(out.bad).toEqual([]);
  expect(out.count).toBeGreaterThan(0);
}

/** onlyApprovals replaces the queue of the mock with some approvals of one sandbox. */
async function onlyApprovals(page: Page, list: Record<string, unknown>[]): Promise<void> {
  await page.evaluate((items) => {
    const m = window.__sandpitMock!;
    const st = m.state();
    st.queue.items = [];
    st.approvals = items.map((a, i) => ({
      id: `ap-${i}`,
      sandbox: "claude-sandpit",
      host: "",
      port: 0,
      state: "pending",
      created_at: new Date(Date.now() + i * 1000).toISOString(),
      expires_at: new Date(Date.now() + 60_000).toISOString(),
      ...a,
    })) as never;
    m.sendEvents([{ type: "approval.requested", sandbox: "claude-sandpit", data: { id: "ap-0" } }]);
  }, list);
}

const longProcess = { pid: 4242, command: `node ${"/workspace/node_modules/some-package/bin/tool.js ".repeat(5)}`, user: "agent" };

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
  await expect(card.getByRole("heading")).toHaveText("sb-7f3a9c wants to connect to files.pythonhosted.org:443");
  await expect(card.getByTestId("approval-process")).toHaveText("pip install requests");
  // The headline has the host already. The user can open the other details.
  await expect(card.getByTestId("approval-host")).toBeHidden();
  await card.getByText("More details").click();
  await expect(card.getByTestId("approval-host")).toHaveText("files.pythonhosted.org");
  await card.getByText("More details").click();
  await expect(page.getByTestId("approval-more")).toHaveText("2 more items wait.");
  await expect(answers(card)).toHaveText(["Allow once", "Allow for this sandbox", "Allow always", "Deny"]);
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
  await expect(answers(card)).toHaveText(["Allow once", "Allow until the sandbox stops", "Deny"]);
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
  await expect(card.getByRole("heading", { level: 1 })).toHaveText(/^The kits of .+ ask for new permissions$/);
  await expect(answers(card)).toHaveText(["Deny", "Allow once", "Always for these kits"]);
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

// A button with no headline would let the user answer a request that is not on
// the screen.
for (const size of [
  { width: 1200, height: 800 },
  { width: 800, height: 420 },
]) {
  test(`a button of the Approvals view shows only with the headline of its request (${size.width}x${size.height})`, async ({ page }) => {
    await page.setViewportSize(size);
    await page.goto("/#/approvals");
    await expect(page.getByTestId("approval-item")).toHaveCount(3);
    await page.evaluate(() => window.__sandpitMock!.addKitApproval());
    await expect(page.getByTestId("approval-item")).toHaveCount(4);
    const got = await page.getByTestId("approval-item").first().evaluate((first) => {
      let box = first.parentElement!;
      while (box.scrollHeight <= box.clientHeight || !/auto|scroll/.test(getComputedStyle(box).overflowY)) {
        box = box.parentElement!;
      }
      /** shows tells if the point of an element is on the screen, with nothing over it. */
      const shows = (el: Element, x: number, y: number) => el.contains(document.elementFromPoint(x, y));
      const bad: string[] = [];
      let seen = 0;
      for (let top = 0; top <= box.scrollHeight - box.clientHeight; top += 5) {
        box.scrollTop = top;
        for (const card of document.querySelectorAll('[data-testid="approval-item"]')) {
          const buttons = Array.from(card.querySelectorAll(".approval-buttons button")).filter((b) => {
            const r = b.getBoundingClientRect();
            return shows(b, r.left + r.width / 2, r.top + 3) || shows(b, r.left + r.width / 2, r.bottom - 3);
          });
          if (buttons.length === 0) {
            continue;
          }
          seen++;
          const h = card.querySelector('[data-testid="approval-headline"]')!;
          const r = h.getBoundingClientRect();
          if (!shows(h, r.left + 20, r.top + 13) || !shows(h, r.left + 20, r.bottom - 9)) {
            bad.push(`${card.getAttribute("data-id")} at ${top}`);
          }
        }
      }
      return { bad, seen };
    });
    expect(got.seen).toBeGreaterThan(20);
    expect(got.bad).toEqual([]);
  });
}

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

const requests: Record<string, Record<string, unknown>> = {
  network: { kind: "network", host: `${"long-label.".repeat(12)}example.com`, port: 443, warning: "The allow is for this host and port 443.", process: longProcess },
  address: { kind: "network", host: "", ip: "203.0.113.7", port: 8443, warning: "Sandpit does not know the name of this host. The allow is for the address.", process: longProcess },
  "ssh-sign": {
    kind: "ssh-sign",
    ssh: { key_comment: "dev@laptop", key_fingerprint: "SHA256:0123456789abcdefghijklmnopqrstuvwxyzABCDEFG", purpose: "git push", user: "git", server_host_key: "SHA256:0123456789" },
    process: longProcess,
  },
  browser: { kind: "browser", browser: { host: "example.com", path: "/a", login: false, url: `https://example.com/a?${"q=1&".repeat(1500)}end=1` }, process: longProcess },
};

for (const size of [
  { width: 420, height: 340 },
  { width: 360, height: 240 },
]) {
  test(`all buttons of the approval window are in view at ${size.width}x${size.height}`, async ({ page }) => {
    await page.setViewportSize(size);
    await page.goto("/#/approval");
    const card = page.getByTestId("approval-item");
    await expect(card).toHaveAttribute("data-id", "ap-1");
    for (const [name, request] of Object.entries(requests)) {
      await test.step(name, async () => {
        await onlyApprovals(page, [request]);
        await expect(card).toHaveAttribute("data-id", "ap-0");
        await expect(card).toHaveAttribute("data-kind", String(request.kind));
        await expectAllButtonsInView(page);
        // More requests of the same sandbox add a line and two buttons.
        await onlyApprovals(page, [request, request, request, request, request]);
        await expect(page.getByTestId("approval-more")).toHaveText("4 more items wait.");
        await expect(page.getByRole("button", { name: "Deny all 5" })).toBeVisible();
        await expectAllButtonsInView(page);
        // Open the details: only the part above the buttons scrolls.
        await card.getByText("More details").click();
        await expectAllButtonsInView(page);
        expect(await page.evaluate(() => document.scrollingElement!.scrollHeight <= window.innerHeight)).toBe(true);
        await onlyApprovals(page, []);
        await expect(page.getByTestId("approval-empty")).toBeVisible();
      });
    }
    // A kit approval, an alert and a login page.
    await page.evaluate(() => window.__sandpitMock!.addKitApproval());
    await expect(card).toHaveAttribute("data-kind", "kit");
    await expectAllButtonsInView(page);
    await page.goto("/");
    await page.goto("/#/approval");
    await page.reload();
    await expect(card).toHaveAttribute("data-id", "ap-1");
    await expect(card.getByRole("button", { name: "Deny", exact: true })).toBeEnabled();
    await page.keyboard.press("Escape");
    await expect(card).toHaveAttribute("data-id", "alert-41");
    await expectAllButtonsInView(page);
    await expect(card.getByRole("button", { name: "Dismiss" })).toBeEnabled();
    await page.keyboard.press("Escape");
    await expect(card).toHaveAttribute("data-id", "login-42");
    await expectAllButtonsInView(page);
  });
}

test("the approval window asks for the height of its content, and the buttons keep their place when more requests come", async ({ page }) => {
  await page.setViewportSize({ width: 420, height: 340 });
  await page.goto("/#/approval");
  const card = page.getByTestId("approval-item");
  await expect(card).toHaveAttribute("data-id", "ap-1");
  await onlyApprovals(page, [requests.network]);
  await expect(card).toHaveAttribute("data-id", "ap-0");
  await expect.poll(async () => (await calls(page, "ApprovalService.FitWindow")).length).toBe(2);
  const [content, view] = (await calls(page, "ApprovalService.FitWindow")).at(-1) as [number, number];
  expect(view).toBe(340);
  // With this height the request does not scroll, and no space is empty.
  await page.setViewportSize({ width: 420, height: content });
  const body = page.locator(".approval-body");
  expect(await body.evaluate((el) => el.scrollHeight - el.clientHeight)).toBe(0);
  expect(await body.evaluate((el) => el.clientHeight - (el.firstElementChild as HTMLElement).offsetHeight)).toBeLessThan(2);

  await expect(card.getByRole("button", { name: "Allow once" })).toBeEnabled();
  const before = await card.getByRole("button", { name: "Allow once" }).boundingBox();
  const fits = (await calls(page, "ApprovalService.FitWindow")).length;
  await onlyApprovals(page, Array(5).fill(requests.network));
  await expect(page.getByTestId("approval-limit")).toHaveText("Sandpit denies more requests of this sandbox until you answer.");
  expect(await card.getByRole("button", { name: "Allow once" }).boundingBox()).toEqual(before);
  await expect(card.getByRole("button", { name: "Allow once" })).toBeEnabled();
  expect((await calls(page, "ApprovalService.FitWindow")).length).toBe(fits);
});

test("the Approvals view answers the requests of one sandbox together", async ({ page }) => {
  await page.goto("/#/approvals");
  await expect(page.getByTestId("approval-item")).toHaveCount(3);
  await onlyApprovals(page, [
    { kind: "network", host: "registry.npmjs.org", port: 443, process: { pid: 10, command: "npm install", user: "agent" } },
    { kind: "network", host: "github.com", port: 443, sandbox: "codex-webapp", process: { pid: 11, command: "git fetch", user: "agent" } },
    { kind: "network", host: "nodejs.org", port: 443, process: { pid: 10, command: "npm install", user: "agent" } },
    { kind: "network", host: "codeload.github.com", port: 443, process: { pid: 10, command: "npm install", user: "agent" } },
    { kind: "network", host: "objects.example.net", port: 443, process: { pid: 10, command: "npm install", user: "agent" } },
    { kind: "network", host: "telemetry.example.net", port: 443, process: { pid: 10, command: "npm install", user: "agent" } },
  ]);
  const group = page.locator('[data-testid="approval-group"][data-sandbox="claude-sandpit"]');
  await expect(group.getByTestId("approval-item")).toHaveCount(5);
  await expect(group.getByTestId("approvals-limit")).toContainText("5 requests of this sandbox wait.");
  await expect(group.getByRole("button", { name: "Allow all 5 connections for this sandbox" })).toBeEnabled();
  await page.screenshot({ path: "test-results/screens/approvals-groups.png" });

  // The first card goes away. The others move, and their buttons wait.
  await group.getByTestId("approval-item").first().getByRole("button", { name: "Deny" }).click();
  await expect(group.getByTestId("approval-item")).toHaveCount(4);
  await expect(group.getByTestId("approvals-limit")).toHaveCount(0);
  await group.getByRole("button", { name: "Allow all 4 connections for this sandbox" }).click();
  await expect(page.getByTestId("approval-item")).toHaveCount(1);
  const list = await calls(page, "ApprovalService.Answer");
  expect(list[0]).toEqual(["ap-0", "deny", "once"]);
  expect(list.slice(1).sort()).toEqual([
    ["ap-2", "allow", "sandbox"],
    ["ap-3", "allow", "sandbox"],
    ["ap-4", "allow", "sandbox"],
    ["ap-5", "allow", "sandbox"],
  ]);
});

test("the buttons of a card that is higher than the window stay in view", async ({ page }) => {
  await page.setViewportSize({ width: 1000, height: 560 });
  await page.goto("/#/approvals");
  await expect(page.getByTestId("approval-item")).toHaveCount(3);
  await onlyApprovals(page, []);
  await page.evaluate(() => window.__sandpitMock!.addKitApproval());
  const card = page.locator('[data-kind="kit"]');
  await expect(card).toBeVisible();
  const height = await card.evaluate((el) => el.getBoundingClientRect().height);
  expect(height).toBeGreaterThan(420);
  for (const b of await answers(card).all()) {
    await expect(b).toBeInViewport({ ratio: 1 });
  }
});
