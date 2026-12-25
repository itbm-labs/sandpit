// The mock of TaskService, and of the pull requests of SandboxService: tasks
// with attempts in each state, their output and their patches.

import type { api, PullRequestPreview, PullRequestResult, PullRequestSource, PullRequestText } from "../lib/services.ts";
import { probes, probeText } from "./probes.ts";
import { MockError } from "./runtime.ts";

const Minute = 60_000;
const Hour = 60 * Minute;

/** TaskTexts are the output and the patch of an attempt. */
export interface TaskTexts {
  log: string;
  check: string;
  patch: string;
}

/** MockTasks are the tasks of the daemon, the newest first, and the texts of their attempts by "ID/number". */
export interface MockTasks {
  list: api.Task[];
  texts: Record<string, TaskTexts>;
  /** old makes the daemon an old one that has no tasks. */
  old: boolean;
  /** pulls are the previews of pull requests, by ID. */
  pulls: Record<string, PullRequestPreview>;
  /** agree is the answer of the user in the native dialog of a push. */
  agree: boolean;
  /** problem tells why a branch cannot go to a remote. */
  problem?: string;
}

const attemptsOf = (t: api.Task) => (t.attempts ??= []);
const commitOf = (s: string) => (s + "9b31c0de52e74a1f8d6b5c3e2a190f7d4c8b6a55").slice(0, 40);
const base = commitOf("4f2a9c1b7e");

const loginPatch = `diff --git a/src/login.js b/src/login.js
index 5a1c2d3..8e4f6a7 100644
--- a/src/login.js
+++ b/src/login.js
@@ -12,11 +12,14 @@ export function login(name, password) {
   if (!name || !password) {
     throw new Error("The name and the password are necessary");
   }
-  const body = "name=" + name + "&password=" + password;
+  // URLSearchParams also encodes a space.
+  const body = new URLSearchParams({ name, password });
   return fetch("/api/login", {
     method: "POST",
     headers: { "Content-Type": "application/x-www-form-urlencoded" },
-    body: body.trim(),
+    body: body.toString(),
   }).then((r) => {
+    if (r.status === 401) {
+      return { ok: false };
+    }
     return r.json();
   });
 }
diff --git a/test/login.test.js b/test/login.test.js
index 91f0c2e..c07d1ab 100644
--- a/test/login.test.js
+++ b/test/login.test.js
@@ -8,3 +8,11 @@ test("logs in", async () => {
   const r = await login("ada", "secret");
   expect(r.ok).toBe(true);
 });
+
+test("accepts a space in the password", async () => {
+  const r = await login("ada", "correct horse battery");
+  expect(r.ok).toBe(true);
+  expect(lastRequest().body).toContain(
+    "password=correct+horse+battery",
+  );
+});
`;

const shortPatch = `diff --git a/src/login.js b/src/login.js
index 5a1c2d3..77ab012 100644
--- a/src/login.js
+++ b/src/login.js
@@ -12,7 +12,8 @@ export function login(name, password) {
   if (!name || !password) {
     throw new Error("The name and the password are necessary");
   }
-  const body = "name=" + name + "&password=" + password;
+  const body =
+    "name=" + name + "&password=" + password.replace(" ", "+");
   return fetch("/api/login", {
     method: "POST",
     headers: { "Content-Type": "application/x-www-form-urlencoded" },
`;

const loginLog = `I look at the login test first.
The test fails for a password with a space, because login() does not encode the body.

I change login() to use URLSearchParams, and I add a test for a password with a space.
I also return { ok: false } for the status 401, because the server sends no JSON then.

$ npm test
  14 tests passed

I made one commit: "Accept a space in the password".
`;

const checkPassed = `> my-app@2.4.0 test
> node --test

ok 1 - logs in
ok 2 - accepts a space in the password
# tests 14
# pass 14
# fail 0
`;

const checkFailed = `> my-app@2.4.0 test
> node --test

ok 1 - logs in
not ok 2 - refuses a password with two spaces
  error: 'Expected "a++b", received "a+ b"'
# tests 14
# pass 13
# fail 1
`;

function work(repository: string, subject: string, id: string, count: number, uncommitted: number, warnings: string[] = []): api.SandboxWork {
  const commits = Array.from({ length: count }, (_, i) => ({
    id: commitOf(i === 0 ? id : `${id.slice(0, 9)}${i}`),
    author: "Sandpit Agent",
    subject: i === 0 ? subject : "Add a test for a space in the password",
    time: new Date().toISOString(),
  }));
  return { repository, base, commit: commits[0].id, commit_count: count, uncommitted, commits, warnings };
}

/** demoTasks returns the tasks of the demo. */
export function demoTasks(now: number): MockTasks {
  const at = (ms: number) => new Date(now - ms).toISOString();
  const st = (s: string) => s as api.TaskState;
  const webapp = "/home/dev/src/webapp";
  const login: api.Task = {
    id: "a1f09c22d3e4",
    name: "fix-login",
    prompt: "The login test fails when the password has a space. Find the cause, fix it, and add a test.",
    repository: webapp,
    base,
    mode: "clone" as api.WorkspaceMode,
    check: "npm ci && npm test",
    active: true,
    created_at: at(11 * Minute),
    timeout_s: 7200,
    attempts: [
      {
        number: 1,
        agent: "claude",
        sandbox: "fix-login-1",
        sandbox_id: "sb-task01",
        state: st("succeeded"),
        exit_code: 0,
        started_at: at(10.8 * Minute),
        ended_at: at(6.6 * Minute),
        finished_at: at(6.1 * Minute),
        result: { files: 2, lines_added: 18, lines_deleted: 3, work: work(webapp, "Accept a space in the password", "9b31c0de52", 1, 0) },
        check: { passed: true, exit_code: 0, duration_ms: 21_400 },
      },
      {
        number: 2,
        agent: "codex",
        sandbox: "fix-login-2",
        sandbox_id: "sb-task02",
        state: st("succeeded"),
        exit_code: 0,
        started_at: at(10.7 * Minute),
        ended_at: at(7.6 * Minute),
        finished_at: at(7.2 * Minute),
        result: { files: 1, lines_added: 2, lines_deleted: 1, work: work(webapp, "Encode the space of a password", "77ab0125c1", 1, 1) },
        check: { passed: false, exit_code: 1, duration_ms: 19_800 },
      },
      {
        number: 3,
        agent: "claude",
        sandbox: "fix-login-3",
        sandbox_id: "sb-task03",
        state: st("succeeded"),
        exit_code: 0,
        started_at: at(9.9 * Minute),
        ended_at: at(3.2 * Minute),
        finished_at: at(2.7 * Minute),
        result: {
          files: 5,
          lines_added: 97,
          lines_deleted: 41,
          work: work(webapp, "Move the encoding of the form to one function", "c2e8d91a04", 2, 0, ['A CI service can run ".github/workflows/test.yml" after a push. Read the changes of these files first.']),
        },
        check: { passed: true, exit_code: 0, duration_ms: 24_900 },
      },
      { number: 4, agent: "codex", sandbox: "fix-login-4", sandbox_id: "sb-task04", state: st("running"), started_at: at(2.8 * Minute) },
    ],
  };
  const dark: api.Task = {
    id: "7c0e55b1a9f2",
    name: "dark-mode",
    prompt: "Add a dark mode to the settings page. Use the colours of the design file docs/colours.md, and follow the theme of the system by default.",
    repository: "/home/dev/src/docs",
    base: commitOf("e07b1a33c9"),
    mode: "review" as api.WorkspaceMode,
    folder: "site",
    active: false,
    created_at: at(27 * Hour),
    timeout_s: 3600,
    parallel: 1,
    resources: { cpus: 2, memory_bytes: 1536 * 1024 ** 2 },
    keep_running: true,
    attempts: [
      {
        number: 1,
        agent: "gemini",
        sandbox: "dark-mode-1",
        sandbox_id: "sb-task11",
        state: st("succeeded"),
        exit_code: 0,
        branch: "sandpit/dark-mode-1",
        started_at: at(27 * Hour),
        ended_at: at(26.8 * Hour),
        finished_at: at(26.8 * Hour),
        result: { files: 2, lines_added: 18, lines_deleted: 3, work: work("/home/dev/src/docs", "Changes of sandbox dark-mode-1", "51d2aa7e0b", 1, 2) },
      },
      {
        number: 2,
        agent: "opencode",
        sandbox: "dark-mode-2",
        state: st("failed"),
        started_at: at(26.8 * Hour),
        ended_at: at(25.8 * Hour),
        finished_at: at(25.8 * Hour),
        error: "the agent did not end in 1h0m0s",
        hint: "Give the task more time with --timeout.",
      },
    ],
  };
  const texts: Record<string, TaskTexts> = {
    [`${login.id}/1`]: { log: loginLog, check: checkPassed, patch: loginPatch },
    [`${login.id}/2`]: { log: "I replace the space in the password with a plus sign.\n", check: checkFailed, patch: shortPatch },
    [`${login.id}/3`]: { log: loginLog, check: checkPassed, patch: loginPatch + shortPatch.replaceAll("src/login.js", "src/form.js") },
    [`${login.id}/4`]: { log: "I read src/login.js and test/login.test.js.\nThe test calls login() with the password 'a b'.\n", check: "", patch: "" },
    [`${dark.id}/1`]: { log: "The settings page has a dark mode now.\n", check: "", patch: loginPatch },
    [`${dark.id}/2`]: { log: "I wait for the answer of the model.\n", check: "", patch: "" },
  };
  return { list: [login, dark], texts, old: false, pulls: {}, agree: true };
}

/** xssTasks returns tasks with the probes in each text. */
export function xssTasks(now: number): MockTasks {
  const t = demoTasks(now);
  const login = t.list[0];
  Object.assign(login, { name: probes.bidi, prompt: probeText, repository: probes.iframe, check: probes.script, folder: probes.svg });
  attemptsOf(login).forEach((a, i) => {
    a.agent = i % 2 ? probes.svg : probes.control;
    a.sandbox = probes.img;
    a.error = probeText;
    a.hint = probes.link;
    a.branch = probes.isolate;
    if (a.result) {
      a.result.work.warnings = [probes.script];
    }
    t.texts[`${login.id}/${a.number}`] = { log: probeText, check: probeText, patch: `diff --git a/${probes.img} b/${probes.img}\n--- a\n+++ b\n@@ -1 +1 @@\n-${probes.iframe}\n+${probes.script}\n` };
  });
  return t;
}

/** TaskHost is the part of the mock that the tasks need. */
export interface TaskHost {
  state: () => { tasks: MockTasks; recentFolders: string[]; opDelay: number };
  needDaemon: () => void;
  findSandbox: (key: string) => api.Sandbox;
  nextID: (prefix: string) => string;
  expandHome: (path: string) => string;
  later: (ms: number, fn: () => void) => void;
}

const isFinal = (a: api.TaskAttempt) => ["succeeded", "failed", "stopped"].includes(String(a.state));

function finder(h: TaskHost) {
  const task = (key: string): api.Task => {
    h.needDaemon();
    if (h.state().tasks.old) {
      throw new MockError("not_implemented", "this version of the daemon cannot run tasks", "Update the daemon, and start it again.");
    }
    const t = h.state().tasks.list.find((x) => x.id === key || x.name === key);
    if (!t) {
      throw new MockError("not_found", `there is no task "${key}"`);
    }
    return t;
  };
  const attempt = (key: string, n: number) => {
    const t = task(key);
    const a = attemptsOf(t).find((x) => x.number === n);
    if (!a) {
      throw new MockError("not_found", `the task ${t.name} has no attempt ${n}`);
    }
    return { t, a, text: h.state().tasks.texts[`${t.id}/${n}`] ?? { log: "", check: "", patch: "" } };
  };
  return { task, attempt };
}

/** taskService returns the methods of TaskService. */
export function taskService(h: TaskHost): Record<string, (...args: never[]) => unknown> {
  const { task, attempt } = finder(h);
  const needResult = (key: string, n: number) => {
    const x = attempt(key, n);
    if (!x.a.result) {
      throw new MockError("conflict", `the attempt ${n} of the task ${x.t.name} has no result`, "Wait for its end.");
    }
    return x;
  };
  return {
    List: () => {
      h.needDaemon();
      if (h.state().tasks.old) {
        task("");
      }
      return h.state().tasks.list;
    },
    Get: (key: string) => task(key),
    Create: (req: api.TaskCreate) => {
      h.needDaemon();
      if (!req.prompt.trim()) {
        throw new MockError("invalid_argument", "type a prompt");
      }
      const repository = h.expandHome(req.sandbox.workspace ?? "");
      const agents = req.agents ?? [req.sandbox.agent];
      const name =
        req.name ||
        (req.prompt
          .toLowerCase()
          .match(/[a-z0-9]+/g)
          ?.slice(0, 4)
          .join("-") ??
          "task");
      if (h.state().tasks.list.some((t) => t.name === name)) {
        throw new MockError("conflict", `there is a task with the name ${name}`, "Use another name.");
      }
      const list = Array.from({ length: (req.count ?? 1) * agents.length }, (_, i): api.TaskAttempt => ({
        number: i + 1,
        agent: agents[i % agents.length],
        sandbox: `${name}-${i + 1}`,
        state: (i < 2 ? "starting" : "queued") as api.TaskState,
      }));
      const t: api.Task = {
        id: h.nextID("task"),
        name,
        prompt: req.prompt,
        repository,
        base,
        mode: (req.sandbox.mode ?? "clone") as api.WorkspaceMode,
        check: req.check,
        parallel: req.parallel,
        timeout_s: req.timeout_s,
        resources: req.sandbox.resources,
        keep_running: req.keep_running,
        active: true,
        created_at: new Date().toISOString(),
        attempts: list,
      };
      h.state().tasks.list.unshift(t);
      h.state().recentFolders = [repository, ...h.state().recentFolders.filter((f) => f !== repository)];
      return t;
    },
    Stop: (key: string, n: number) => {
      const t = task(key);
      for (const a of attemptsOf(t)) {
        if ((n === 0 || a.number === n) && !isFinal(a)) {
          a.state = "stopped" as api.TaskState;
          a.finished_at = new Date().toISOString();
        }
      }
      t.active = attemptsOf(t).some((a) => !isFinal(a));
      return t;
    },
    Remove: (key: string, force: boolean) => {
      const t = task(key);
      if (t.active && !force) {
        throw new MockError("conflict", `the task ${t.name} has attempts that did not end`, "Stop the task first.");
      }
      const tasks = h.state().tasks;
      tasks.list = tasks.list.filter((x) => x !== t);
    },
    Pick: (key: string, n: number, branch: string): api.SandboxBranch => {
      const { a } = needResult(key, n);
      const name = branch || `sandpit/${a.sandbox}`;
      const created = a.branch !== name;
      a.branch = name;
      return { branch: name, created, moved: false, work: a.result!.work };
    },
    Diff: (key: string, n: number, to: number) => {
      const { text } = needResult(key, n);
      return { text: to ? needResult(key, to).text.patch : text.patch, truncated: false };
    },
    Log: (key: string, n: number, check: boolean, offset: number) => {
      const { text } = attempt(key, n);
      const all = check ? text.check : text.log;
      return { text: all.slice(offset), next: all.length, skipped: 0 };
    },
  };
}

/** pullRequests returns the methods of SandboxService for pull requests. */
export function pullRequests(h: TaskHost) {
  return {
    PreparePullRequest: (id: string, src: PullRequestSource): PullRequestPreview => {
      h.needDaemon();
      const found = h
        .state()
        .tasks.list.flatMap((t) => attemptsOf(t).map((a) => ({ a, patch: h.state().tasks.texts[`${t.id}/${a.number}`]?.patch ?? "" })))
        .find((x) => x.a.sandbox_id === id);
      const sb = found ? null : h.findSandbox(id);
      const name = found?.a.sandbox ?? sb?.name ?? "";
      const w = found?.a.result?.work ?? work(sb?.workspace || sb?.clone?.source || "/home/dev/src/app", "Changes of sandbox " + name, "3d10c8f7e2", 1, 3);
      const commits = w.commits ?? [];
      const countOf = (patch: string, sign: RegExp) => patch.match(sign)?.length ?? 0;
      const files: PullRequestPreview["files"] = found
        ? found.patch
            .split(/^(?=diff --git )/m)
            .filter((p) => p !== "")
            .map((p) => ({ path: /^diff --git a\/(.+) b\//.exec(p)?.[1] ?? "", change: "modified", lines_added: countOf(p, /^\+(?!\+\+ )/gm), lines_deleted: countOf(p, /^-(?!-- )/gm) }))
        : [
            { path: "README.md", change: "modified", lines_added: 6, lines_deleted: 2 },
            { path: "src/index.ts", change: "added", lines_added: 18, lines_deleted: 0 },
          ];
      const sum = (key: "lines_added" | "lines_deleted") => (files ?? []).reduce((n, f) => n + f[key], 0);
      const preview: PullRequestPreview = {
        id: h.nextID("pr"),
        repository: w.repository,
        branch: src.branch || `sandpit/${name}`,
        base: src.base || "main",
        commit: w.commit,
        title: src.message || (commits.at(-1)?.subject ?? ""),
        title_is_default: !src.message && !found,
        body:
          commits.length > 1
            ? commits
                .map((c) => `- ${c.subject}\n`)
                .reverse()
                .join("")
            : "",
        remote: "origin",
        remote_url: "https://github.com/acme/webapp.git",
        commit_count: w.commit_count,
        commits: commits.map((c) => ({ id: c.id, subject: c.subject, author: c.author })),
        file_count: files.length,
        lines_added: sum("lines_added"),
        lines_deleted: sum("lines_deleted"),
        files,
        warnings: w.warnings,
        ...(h.state().tasks.problem ? { problem: h.state().tasks.problem, problem_hint: "Add a remote with git remote add." } : {}),
      };
      h.state().tasks.pulls[preview.id] = preview;
      return preview;
    },
    OpenPullRequest: (id: string, text: PullRequestText): PullRequestResult => {
      const p = h.state().tasks.pulls[id];
      if (!p) {
        throw new MockError("not_found", "the app does not have this preview any more", "Look at the changes again.");
      }
      if (!text.title.trim()) {
        throw new MockError("invalid_argument", "type a title");
      }
      return h.state().tasks.agree ? { pushed: true, opened: true, url: "https://github.com/acme/webapp/pull/128" } : { pushed: false, opened: false };
    },
  };
}
