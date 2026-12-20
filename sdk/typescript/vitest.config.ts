import { defineConfig } from "vitest/config";

// The tests start bin/sandpit-sdk-fake (SANDPIT_SDK_FAKE). make sdk-test
// sets the variable.
export default defineConfig({
  test: {
    include: ["test/**/*.test.ts"],
    testTimeout: 30_000,
    hookTimeout: 30_000,
  },
});
