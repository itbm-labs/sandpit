// The changes of the demo sandbox in review mode, with their patches as
// the daemon writes them (internal/review/patch.go). The number of lines
// of a change comes from its patch.

import type { api } from "../lib/services.ts";

/** ReviewData is the diff of a sandbox and the patch of each path. */
export interface ReviewData {
  diff: api.ReviewDiff;
  patches: Record<string, string>;
}

const file = "file" as api.ReviewSideType;
const dir = "dir" as api.ReviewSideType;

/** totalsOf counts the changes, as the daemon does. */
export function totalsOf(changes: readonly api.ReviewChange[]): api.ReviewTotals {
  const n = (kind: string) => changes.filter((c) => c.kind === (kind as api.ReviewChangeKind)).length;
  const sum = (key: "lines_added" | "lines_deleted") => changes.reduce((s, c) => s + (c[key] ?? 0), 0);
  return {
    files: changes.length,
    added: n("added"),
    modified: n("modified"),
    deleted: n("deleted"),
    type_changed: n("type_changed"),
    conflicts: changes.filter((c) => !!c.conflict).length,
    refused: changes.filter((c) => !!c.refused).length,
    lines_added: sum("lines_added"),
    lines_deleted: sum("lines_deleted"),
  };
}

/** isFolder tells if a change is a folder, and not a file. */
export function isFolder(c: api.ReviewChange): boolean {
  return (c.new ?? c.old)?.type === dir;
}

/** filesOf returns the number of the changes without the folders that only hold other changes, as the daemon does. */
export function filesOf(changes: readonly api.ReviewChange[]): number {
  return changes.filter((c) => !isFolder(c) || !changes.some((x) => x.path.startsWith(`${c.path}/`))).length;
}

const patches: Record<string, string> = {
  Makefile: `diff --git a/Makefile b/Makefile
old mode 100644
new mode 100644
--- a/Makefile
+++ b/Makefile
@@ -1,7 +1,8 @@
 .PHONY: build test
 
 build:
-	node build.js
+	npm ci
+	node build.js --minify
 
 test:
 	node --test
`,
  "assets/logo.png": `diff --git a/assets/logo.png b/assets/logo.png
new file mode 100644
Binary files /dev/null and b/assets/logo.png differ
`,
  "old/legacy.js": `diff --git a/old/legacy.js b/old/legacy.js
deleted file mode 100644
--- a/old/legacy.js
+++ /dev/null
@@ -1,9 +0,0 @@
-// The server before the move to TypeScript.
-var http = require("http");
-
-http
-  .createServer(function (req, res) {
-    res.end("hello");
-  })
-  .listen(80);
-
`,
  "src/app.ts": `diff --git a/src/app.ts b/src/app.ts
--- a/src/app.ts
+++ b/src/app.ts
@@ -1,9 +1,15 @@
 import { createServer } from "node:http";
-import { route } from "./route";
+import { Limits, route } from "./route";
+import { limiter } from "./new-feature";
 
 // The server of the web shop.
-const port = 80;
+const port = Number(process.env.PORT ?? 8080);
+const limit = limiter({ perMinute: Limits.requests });
 
 const server = createServer((req, res) => {
+  if (!limit.take(req.socket.remoteAddress ?? "")) {
+    res.writeHead(429).end("Too many requests");
+    return;
+  }
   route(req, res);
 });
@@ -31,6 +37,7 @@ export function close(): Promise<void> {
 
 server.on("error", (err) => {
   console.error(\`cannot listen on port \${port}\`, err);
+  process.exitCode = 1;
 });
 
 server.listen(port);
`,
  "src/new-feature.ts": `diff --git a/src/new-feature.ts b/src/new-feature.ts
new file mode 100644
--- /dev/null
+++ b/src/new-feature.ts
@@ -0,0 +1,24 @@
+/* A limiter counts the requests of each address.
+   It forgets an address after one minute. */
+
+export interface Options {
+  perMinute: number;
+}
+
+const minute = 60_000;
+
+export function limiter({ perMinute }: Options) {
+  const seen = new Map<string, number[]>();
+  return {
+    take(address: string): boolean {
+      const now = Date.now();
+      const recent = (seen.get(address) ?? []).filter((t) => now - t < minute);
+      if (recent.length >= perMinute) {
+        return false;
+      }
+      recent.push(now);
+      seen.set(address, recent);
+      return true;
+    },
+  };
+}
`,
};

function change(c: Omit<api.ReviewChange, "kind"> & { kind: "added" | "modified" | "deleted" }): api.ReviewChange {
  const lines = (patches[c.path] ?? "").split("\n").filter((l) => !/^(\+\+\+|---) /.test(l));
  const count = (sign: string) => lines.filter((l) => l.startsWith(sign)).length;
  const text = !c.binary && (c.new ?? c.old)?.type === file;
  return {
    ...c,
    kind: c.kind as api.ReviewChangeKind,
    ...(text ? { lines_added: count("+"), lines_deleted: count("-") } : {}),
  };
}

/** demoReview returns the changes of the demo sandbox in review mode. */
export function demoReview(sandbox: string, workspace: string): ReviewData {
  const changes = [
    change({
      path: "Makefile",
      kind: "modified",
      old: { type: file, size: 64, mode: 0o644 },
      new: { type: file, size: 84, mode: 0o644 },
      old_digest: "sha256:ee05",
      new_digest: "sha256:ee06",
      notes: ["host-code"],
    }),
    change({ path: "assets", kind: "added", new: { type: dir, mode: 0o755 }, old_digest: "absent", new_digest: "sha256:f007" }),
    change({
      path: "assets/logo.png",
      kind: "added",
      binary: true,
      new: { type: file, size: 18_432, mode: 0o644 },
      new_digest: "sha256:f008",
    }),
    change({ path: "old/legacy.js", kind: "deleted", old: { type: file, size: 212, mode: 0o644 }, old_digest: "sha256:dd04" }),
    change({
      path: "src/app.ts",
      kind: "modified",
      old: { type: file, size: 902, mode: 0o644 },
      new: { type: file, size: 1204, mode: 0o644 },
      old_digest: "sha256:aa01",
      new_digest: "sha256:bb02",
    }),
    change({ path: "src/new-feature.ts", kind: "added", new: { type: file, size: 581, mode: 0o644 }, new_digest: "sha256:cc03" }),
  ];
  return { diff: { sandbox, workspace, changes, totals: totalsOf(changes) }, patches: { ...patches } };
}
