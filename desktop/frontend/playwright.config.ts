// Playwright runs the e2e/ tests in Chromium against the mock build
// (vite build --mode mock), which vite preview serves on 127.0.0.1. Set
// PLAYWRIGHT_BROWSERS_PATH when the browsers are not in the default folder.
// The screenshots go to test-results/screens/.
import { defineConfig } from "@playwright/test";

const port = 4173;

export default defineConfig({
  testDir: "e2e",
  outputDir: "test-results/output",
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: 0,
  workers: process.env.CI ? 2 : 1,
  reporter: [["list"]],
  timeout: 30_000,
  use: {
    baseURL: `http://127.0.0.1:${port}`,
    browserName: "chromium",
    viewport: { width: 1200, height: 800 },
    colorScheme: "light",
    locale: "en-GB",
    trace: "off",
  },
  webServer: {
    command: "npm run build:mock && npm run preview:mock",
    url: `http://127.0.0.1:${port}/`,
    reuseExistingServer: false,
    timeout: 120_000,
    stdout: "ignore",
    stderr: "pipe",
  },
});
