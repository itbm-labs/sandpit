// The build of the front end. "vite build" writes the front end of the app
// to dist/, which the Go build embeds. "vite build --mode mock" writes a
// build to dist-mock/ that uses the mock runtime of src/mock/ instead of
// the Wails runtime, for Playwright and screenshots. Vitest also uses the
// mock runtime.
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import react from "@vitejs/plugin-react";
import type { Plugin } from "vite";
import { defineConfig } from "vitest/config";

const mockRuntime = fileURLToPath(new URL("./src/mock/runtime.ts", import.meta.url));

// CSP is the content security policy of the built page. The meta element
// protects the page in each build, also when a plain web server serves it.
// A meta element cannot set frame-ancestors, so a header of the asset
// server of the app must set that rule.
export const CSP = [
  "default-src 'self'",
  "script-src 'self'",
  "style-src 'self' 'unsafe-inline'",
  "img-src 'self' data:",
  "font-src 'self'",
  "connect-src 'self'",
  "frame-src 'none'",
  "child-src 'none'",
  "worker-src 'none'",
  "object-src 'none'",
  "base-uri 'none'",
  "form-action 'none'",
].join("; ");

// csp adds the policy to index.html in a build, right after the charset,
// so that it covers each script and style sheet of the page. The
// development server does not get it, because it runs inline scripts.
function csp(): Plugin {
  const marker = '<meta charset="utf-8" />';
  return {
    name: "sandpit-csp",
    apply: "build",
    transformIndexHtml(html) {
      if (!html.includes(marker)) {
        throw new Error(`index.html has no ${marker}`);
      }
      const attr = CSP.replace(/&/g, "&amp;").replace(/"/g, "&quot;");
      return html.replace(marker, `${marker}\n    <meta http-equiv="Content-Security-Policy" content="${attr}" />`);
    },
  };
}

// keepPlaceholder puts back dist/.gitkeep after the build empties dist/.
// Git keeps the folder through this empty file, so that "go:embed all:dist"
// compiles before the first build of the front end.
function keepPlaceholder(): Plugin {
  return {
    name: "sandpit-keep-placeholder",
    apply: "build",
    writeBundle(options) {
      if (options.dir) {
        writeFileSync(join(options.dir, ".gitkeep"), "");
      }
    },
  };
}

export default defineConfig(({ mode }) => {
  const mock = mode === "mock";
  return {
    plugins: mock ? [react(), csp()] : [react(), csp(), keepPlaceholder()],
    resolve: {
      alias: mock ? [{ find: /^@wailsio\/runtime$/, replacement: mockRuntime }] : [],
    },
    build: {
      outDir: mock ? "dist-mock" : "dist",
      emptyOutDir: true,
      target: "es2022",
      sourcemap: false,
      // Assets stay files: a data: URL of a font or a script breaks the
      // policy.
      assetsInlineLimit: 0,
      modulePreload: { polyfill: false },
      chunkSizeWarningLimit: 2000,
    },
    server: { host: "127.0.0.1", port: 5173, strictPort: true },
    preview: { host: "127.0.0.1", port: 4173, strictPort: true },
    test: {
      environment: "jsdom",
      include: ["src/**/*.test.{ts,tsx}"],
      setupFiles: ["src/mock/setup.ts"],
      alias: [{ find: /^@wailsio\/runtime$/, replacement: mockRuntime }],
      restoreMocks: true,
      testTimeout: 20000,
    },
  };
});
