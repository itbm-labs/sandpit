// The Display tab in the mock build: the real noVNC client connects to the
// fake RFB server of the mock (src/mock/rfb.ts) through DisplayChannel and
// the mock display stream. The tests draw the screen, type keys, click,
// send Ctrl+Alt+Del and type text. The screenshots (at twice the pixel
// density) go to test-results/screens/display-*.png.

import { expect, type Page, test } from "@playwright/test";
import { probes } from "../src/mock/probes.ts";

// The test looks for the characters that the app must not show.
// eslint-disable-next-line no-control-regex
const unsafe = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f\u061C\u200B-\u200F\u2028-\u202E\u2060-\u206F\uFEFF]/;

test.use({ deviceScaleFactor: 2 });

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

interface Input {
  keys: Array<{ keysym: number; down: boolean }>;
  clicks: Array<{ x: number; y: number }>;
  cutText: number;
}

async function input(page: Page): Promise<Input> {
  return page.evaluate(() => JSON.parse(JSON.stringify(window.__sandpitMock!.state().displayInput)) as Input);
}

async function calls(page: Page, method: string): Promise<unknown[][]> {
  return page.evaluate((m) => window.__sandpitMock!.calls(m).map((c) => c.args), method);
}

function pressed(i: Input): number[] {
  return i.keys.filter((k) => k.down).map((k) => k.keysym);
}

/** pixel returns the colour of a pixel of the noVNC canvas, in canvas pixels. */
async function pixel(page: Page, x: number, y: number): Promise<number[]> {
  return page.locator("[data-testid=display-screen] canvas").evaluate(
    (c: HTMLCanvasElement, p) => Array.from(c.getContext("2d")!.getImageData(p.x, p.y, 1, 1).data.slice(0, 3)),
    { x, y },
  );
}

async function openDisplay(page: Page, url = "/#/sandboxes/sb-7f3a9c/display") {
  await page.goto(url);
  await expect(page.getByTestId("display-status")).toHaveAttribute("data-state", "connected");
  // The fake server draws the desktop in the first update.
  await expect.poll(() => pixel(page, 2, 2)).toEqual([0x1f, 0x4e, 0x79]);
}

test("noVNC shows the screen of the sandbox and takes keys and clicks", async ({ page }) => {
  await openDisplay(page);
  await expect(page.getByTestId("sandbox-tabs").getByRole("link")).toHaveText(["Terminal", "Overview", "Display", "Network", "Checkpoints", "Logs", "Settings"]);
  await expect(page.getByTestId("display-status")).toHaveText("Connected to the display.");
  await expect(page.getByTestId("display-size")).toHaveText("1280 × 800");
  await expect(page.getByTestId("display-name")).toHaveText("Desktop: claude-sandpit:99 (sandpit)");
  expect(await calls(page, "DisplayService.Open")).toEqual([["sb-7f3a9c"]]);

  const canvas = page.locator("[data-testid=display-screen] canvas");
  await expect(canvas).toHaveCount(1);
  const size = await canvas.evaluate((c: HTMLCanvasElement) => [c.width, c.height]);
  expect(size).toEqual([1280, 800]);
  // The title bar of the window of the fake desktop.
  expect(await pixel(page, Math.round(1280 * 0.08) + 4, Math.round(800 * 0.1) + 4)).toEqual([0x33, 0x40, 0x4d]);

  // Scale to fit: the canvas fits the box.
  const box = await canvas.boundingBox();
  const screenBox = await page.getByTestId("display-screen").boundingBox();
  expect(box && screenBox && box.width <= screenBox.width + 1 && box.height <= screenBox.height + 1).toBe(true);

  // A click focuses the screen and goes to the sandbox.
  await canvas.click({ position: { x: box!.width / 2, y: box!.height / 2 } });
  await expect.poll(async () => (await input(page)).clicks.length).toBe(1);
  const click = (await input(page)).clicks[0];
  expect(Math.abs(click.x - 640)).toBeLessThan(8);
  expect(Math.abs(click.y - 400)).toBeLessThan(8);
  await expect.poll(() => pixel(page, 640, 400)).toEqual([0xf0, 0x8a, 0x24]);

  // Keys go to the sandbox, and the fake server draws them.
  await page.keyboard.type("hi");
  await page.keyboard.press("Enter");
  await expect.poll(async () => pressed(await input(page))).toEqual([0x68, 0x69, 0xff0d]);
  await page.screenshot({ path: "test-results/screens/display.png" });
});

test("Send Ctrl+Alt+Del sends the three keys", async ({ page }) => {
  await openDisplay(page);
  await page.getByTestId("display-cad").click();
  await expect.poll(async () => (await input(page)).keys).toEqual([
    { keysym: 0xffe3, down: true },
    { keysym: 0xffe9, down: true },
    { keysym: 0xffff, down: true },
    { keysym: 0xffff, down: false },
    { keysym: 0xffe9, down: false },
    { keysym: 0xffe3, down: false },
  ]);
});

test("scale to fit can show the screen at its full size", async ({ page }) => {
  await openDisplay(page);
  const canvas = page.locator("[data-testid=display-screen] canvas");
  const fitted = await canvas.boundingBox();
  expect(fitted!.width).toBeLessThan(1280);
  await page.getByTestId("display-scale").uncheck();
  await expect(page.getByTestId("display-screen")).toHaveAttribute("data-scale", "full");
  await expect.poll(async () => (await canvas.boundingBox())!.width).toBe(1280);
  await page.getByTestId("display-scale").check();
  await expect.poll(async () => (await canvas.boundingBox())!.width).toBe(fitted!.width);
});

test("Copy text to the sandbox types the text with keys, and never uses the clipboard", async ({ page }) => {
  await openDisplay(page);
  await page.getByTestId("display-text").fill("Hello, wörld €\nok");
  await page.getByTestId("display-type").click();
  await expect(page.getByTestId("display-typed")).toHaveText("Typed 17 characters into the sandbox.");
  await expect
    .poll(async () => pressed(await input(page)))
    .toEqual([0x48, 0x65, 0x6c, 0x6c, 0x6f, 0x2c, 0x20, 0x77, 0xf6, 0x72, 0x6c, 0x64, 0x20, 0x010020ac, 0xff0d, 0x6f, 0x6b]);
  // Each key goes down and up.
  expect((await input(page)).keys.length).toBe(34);
  // Text copied on this computer does not go to the sandbox.
  await page.evaluate(() => document.dispatchEvent(new Event("copy")));
  await page.getByTestId("display-screen").locator("canvas").click();
  await page.waitForTimeout(200);
  expect((await input(page)).cutText).toBe(0);
  await page.screenshot({ path: "test-results/screens/display-type.png" });
});

test("Disconnect closes the display session, and Connect again opens a new one", async ({ page }) => {
  await openDisplay(page);
  await page.getByTestId("display-disconnect").click();
  await expect(page.getByTestId("display-status")).toHaveAttribute("data-state", "closed");
  await expect(page.getByTestId("display-connect")).toHaveText("Connect again");
  await expect.poll(async () => (await calls(page, "DisplayService.Close")).length).toBe(1);
  await expect.poll(() => page.evaluate(() => Object.keys(window.__sandpitMock!.state().displays).length)).toBe(0);
  await page.getByTestId("display-connect").click();
  await expect(page.getByTestId("display-status")).toHaveAttribute("data-state", "connected");
  expect((await calls(page, "DisplayService.Open")).length).toBe(2);
  // Another tab closes the session.
  await page.getByTestId("tab-settings").click();
  await expect.poll(() => page.evaluate(() => Object.keys(window.__sandpitMock!.state().displays).length)).toBe(0);
});

test("the Display tab tells why a display does not work", async ({ page }) => {
  await page.goto("/#/sandboxes/sb-2b81d0/display");
  await expect(page.getByTestId("display-none")).toBeVisible();
  await page.goto("/#/sandboxes/sb-7f3a9c/settings");
  await page.evaluate(() => {
    window.__sandpitMock!.state().displayState["sb-7f3a9c"] = { state: "failed", error: "Xvnc: command not found" };
  });
  await page.getByTestId("tab-display").click();
  await expect(page.getByTestId("display-failed")).toContainText("Xvnc: command not found");
  await expect(page.getByTestId("display-status")).toHaveText("The display does not work.");
  await page.screenshot({ path: "test-results/screens/display-failed.png" });
  await page.evaluate(() => {
    delete window.__sandpitMock!.state().displayState["sb-7f3a9c"];
  });
  // The tab looks at the state again, and connects.
  await expect(page.getByTestId("display-status")).toHaveAttribute("data-state", "connected", { timeout: 10_000 });
});

test("New sandbox can make a sandbox with a display", async ({ page }) => {
  await page.goto("/#/sandboxes");
  await page.getByRole("button", { name: "New sandbox" }).click();
  const dialog = page.getByTestId("new-sandbox");
  await dialog.getByLabel("Mode", { exact: true }).selectOption("mountless");
  await dialog.getByLabel("Name").fill("desktop-scratch");
  await expect(dialog.getByLabel("Display")).toHaveValue("");
  await dialog.getByLabel("Display").selectOption("1024x768");
  await dialog.getByRole("button", { name: "Create" }).click();
  await expect(dialog).toHaveCount(0);
  expect(await calls(page, "JobService.CreateSandbox")).toEqual([
    [{ agent: "claude", mode: "mountless", start: true, name: "desktop-scratch", display: { width: 1024, height: 768 } }, ""],
  ]);
  // The app opens the terminal when the sandbox runs.
  await expect(page).toHaveURL(/#\/sandboxes\/sb-[0-9]+\/terminal$/);
  const id = await page.evaluate(() => window.__sandpitMock!.state().sandboxes.find((s) => s.name === "desktop-scratch")!.id);
  await page.goto(`/#/sandboxes/${id}/display`);
  await expect(page.getByTestId("display-status")).toHaveAttribute("data-state", "connected", { timeout: 10_000 });
  await expect(page.getByTestId("display-size")).toHaveText("1024 × 768");
});

test("the desktop name and the errors of the guest show as text", async ({ page }) => {
  await page.goto("/?mock=xss#/sandboxes/sb-7f3a9c/display");
  await expect(page.getByTestId("display-status")).toHaveAttribute("data-state", "connected");
  await expect(page.getByTestId("display-name")).toContainText("Desktop: ");
  await expect(page.getByTestId("display-name")).toContainText(probes.img.slice(0, 10));
  await page.goto("/?mock=xss#/sandboxes/sb-2b81d0/display");
  await expect(page.getByTestId("display-failed")).toBeVisible();
  await page.waitForTimeout(300);
  await expect(page.locator("iframe, frame, embed, object, img, svg, video, audio, portal")).toHaveCount(0);
  expect(await page.evaluate(() => window.__xss)).toBeUndefined();
  const text = await page.evaluate(() => document.body.innerText);
  expect(text, "no bidi control or control character on the screen").not.toMatch(unsafe);
  await page.screenshot({ path: "test-results/screens/display-xss.png" });
});
