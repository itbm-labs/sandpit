import { defineConfig } from "vitest/config";

// The e2e tests use a real daemon (SANDPIT_HOST). npm run test:e2e runs
// them; npm test does not. The first sandbox can pull its template, so the
// time limits are long.
export default defineConfig({
  test: {
    include: ["e2e/**/*.e2e.ts"],
    testTimeout: 300_000,
    hookTimeout: 900_000,
    fileParallelism: false,
  },
});
