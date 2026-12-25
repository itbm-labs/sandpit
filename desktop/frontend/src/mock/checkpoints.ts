// The checkpoints and the package caches of the demo: SandboxService.Checkpoints,
// DiffCheckpoint and SystemService.PackageCaches.

import type { api } from "../lib/services.ts";
import { probes } from "./probes.ts";

const MiB = 1024 * 1024;

/** demoCheckpoints returns the checkpoints of the demo sandboxes, by sandbox ID, the oldest first. */
export function demoCheckpoints(now: number): Record<string, api.Checkpoint[]> {
  const cp = (sandbox: string, id: string, reason: string, minutes: number, more: Partial<api.Checkpoint>): api.Checkpoint => ({
    id,
    reason: reason as api.CheckpointReason,
    created_at: new Date(now - minutes * 60_000).toISOString(),
    sandbox: sandbox === "sb-7f3a9c" ? "claude-sandpit" : "codex-webapp",
    sandbox_id: sandbox,
    ...more,
  });
  const files = (path: string, n: number): api.CheckpointWorkspace => ({ path, files: n, bytes: n * 14_200, branch: "main", head: "a2d2618c4f7e" });
  const sandpit = "/home/dev/src/sandpit";
  const webapp = "/home/dev/src/webapp";
  return {
    "sb-7f3a9c": [
      cp("sb-7f3a9c", "cp-91c3d4e0", "run", 1510, { disk: { bytes: 38 * MiB, shared: true }, workspace: files(sandpit, 1204) }),
      cp("sb-7f3a9c", "cp-5b1f0a72", "manual", 128, { name: "before-refactor", disk: { bytes: 50.4 * MiB, shared: true, paused_ms: 12 }, workspace: files(sandpit, 1212) }),
      cp("sb-7f3a9c", "cp-2c9e7d10", "manual", 35, {
        name: "tests-green",
        disk: { bytes: 61.8 * MiB, shared: true, paused_ms: 9 },
        workspace: files(sandpit, 1219),
        warnings: ["The checkpoint does not have the repository vendor/tools, because it is a Git repository in the workspace."],
      }),
    ],
    "sb-2b81d0": [
      cp("sb-2b81d0", "cp-0cd5a6e8", "manual", 190, { name: "first-draft", disk: { bytes: 212 * MiB }, workspace: files(webapp, 418) }),
      cp("sb-2b81d0", "cp-77ab01f2", "apply", 14, { workspace: files(webapp, 421) }),
    ],
  };
}

type Change = api.CheckpointChange;

const change = (kind: string, path: string, more: Partial<Change> = {}): Change => ({ kind: kind as api.CheckpointChangeKind, path, ...more });

const patch = `diff --git a/internal/policy/log.go b/internal/policy/log.go
index 5d1c2e0..8a4b7f1 100644
--- a/internal/policy/log.go
+++ b/internal/policy/log.go
@@ -41,9 +41,10 @@ func Filter(records []Record, decision string) []Record {
 	var out []Record
 	for _, r := range records {
-		if decision == "" || r.Decision == decision || r.Decision == "" {
+		// A record with no decision is not a match.
+		if decision == "" || r.Decision == decision {
 			out = append(out, r)
 		}
 	}
 	return out
 }
diff --git a/internal/policy/log_test.go b/internal/policy/log_test.go
new file mode 100644
index 0000000..3b18e51
--- /dev/null
+++ b/internal/policy/log_test.go
@@ -0,0 +1,8 @@
+package policy
+
+import "testing"
+
+func TestLogFilter(t *testing.T) {
+	if got := Filter(sample, "deny"); len(got) != 2 {
+		t.Errorf("Filter returned %d records, want 2", len(got))
+	}
diff --git "a/docs/\\303\\251tat.md" "b/docs/\\303\\251tat.md"
deleted file mode 100644
index 9daeafb..0000000
--- "a/docs/\\303\\251tat.md"
+++ /dev/null
@@ -1,2 +0,0 @@
-# État
-Notes of the first draft.
`;

/** demoCheckpointDiff returns the changes from a checkpoint to another state. */
export function demoCheckpointDiff(opts: { disk: boolean; workspace: boolean; review: boolean; patch: boolean; xss: boolean }): Omit<api.CheckpointDiff, "from" | "to"> {
  const d: Omit<api.CheckpointDiff, "from" | "to"> = { notes: ["The comparison does not have the Docker data and the shadow folders."] };
  if (opts.disk) {
    d.disk = {
      changes: [
        change("added", "/home/agent/.cache/go-build/trim.txt", { new_size: 11 }),
        change("modified", "/home/agent/.claude/settings.json", { old_size: 412, new_size: 498 }),
        change("added", "/usr/local/bin/golangci-lint", { new_size: 41 * MiB }),
        change("deleted", "/var/tmp/build", { dir: true }),
      ],
    };
  }
  if (opts.workspace) {
    d.workspace = {
      changes: [
        change("deleted", "docs/état.md", { old_size: 34, lines_added: 0, lines_deleted: 2 }),
        change("modified", "internal/policy/log.go", { old_size: 2210, new_size: 2238, lines_added: 2, lines_deleted: 1 }),
        change("added", "internal/policy/log_test.go", { new_size: 187, lines_added: 8, lines_deleted: 0 }),
        change("modified", "website/logo.png", { old_size: 9120, new_size: 8804, binary: true }),
      ],
    };
    if (opts.patch) {
      d.patch = patch;
    }
  }
  if (opts.review) {
    d.review = { changes: [change("modified", "src/app.ts", { old_size: 1204, new_size: 1377 })] };
  }
  if (opts.xss) {
    for (const part of [d.disk, d.workspace, d.review]) {
      part?.changes?.unshift(...Object.values(probes).map((p, i) => change("added", `${i}/${p}`, { new_size: 1 })));
    }
  }
  return d;
}

/** demoCaches returns the package caches of the demo. */
export function demoCaches(now: number): api.PackageCache[] {
  const cache = (name: string, id: string, size: number, days: number, more: Partial<api.PackageCache>): api.PackageCache => ({
    id: `${name}-${id}`,
    name: name as api.PackageCacheName,
    scope: "project" as api.PackageCacheScope,
    size_bytes: size * MiB,
    created_at: new Date(now - 40 * 86_400_000).toISOString(),
    used_at: new Date(now - days * 86_400_000).toISOString(),
    sandboxes: [],
    in_use: false,
    ...more,
  });
  return [
    cache("go", "4be1c2f09a7d6e35", 412, 0.1, { project: "/home/dev/src/sandpit", sandboxes: ["claude-sandpit"], in_use: true }),
    cache("npm", "77d0e91b3c5a2f46", 96.3, 3, { project: "/home/dev/src/webapp", sandboxes: ["codex-webapp"] }),
    cache("cargo", "0a93be7714cd5520", 1240, 26, { project: "/home/dev/src/old-parser" }),
    cache("pip", "b1546ef20d98c37a", 188, 31, { scope: "all" as api.PackageCacheScope }),
  ];
}
