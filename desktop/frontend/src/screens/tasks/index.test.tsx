// The Tasks screen against the mock services.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Toasts } from "../../components/Toasts.tsx";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import TasksScreen from "./index.tsx";
import { FilePage } from "./PatchView.tsx";

const login = "a1f09c22d3e4";
const show = (params: Record<string, string> = {}) =>
  render(
    <>
      <TasksScreen params={params} path="/tasks" />
      <Toasts />
    </>,
  );
const row = (n: number) => screen.getAllByTestId("attempt-row").find((r) => r.dataset.number === String(n)) as HTMLElement;
const attemptOf = (n: number) => mockState().tasks.list[0].attempts!.find((a) => a.number === n) as api.TaskAttempt;
const type = (id: string, value: string) => fireEvent.change(document.getElementById(id) as HTMLElement, { target: { value } });

describe("Tasks screen", () => {
  it("lists the tasks, and stops and removes one after a question", async () => {
    show();
    const rows = await screen.findAllByTestId("task-row");
    expect(rows.map((r) => within(r).getByTestId("task-state").textContent)).toEqual(["Running", "1 of 2 succeeded"]);
    expect(rows[0].textContent).toContain("3 succeeded, 1 running");
    fireEvent.click(screen.getByRole("button", { name: "More actions for fix-login" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Remove…" }));
    const dialog = screen.getByRole("dialog");
    expect(dialog.textContent).toContain("4 sandboxes");
    expect(dialog.textContent).toContain("Sandpit stops them first.");
    expect(mockCalls("TaskService.Remove")).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Stop and remove" }));
    await waitFor(() => expect(mockCalls("TaskService.Remove").map((c) => c.args)).toEqual([[login, true]]));
    await waitFor(() => expect(screen.getAllByTestId("task-row").length).toBe(1));
  });

  it("starts a task with two agents", async () => {
    resetMock("empty");
    show();
    fireEvent.click(within(await screen.findByTestId("tasks-empty")).getByRole("button", { name: "New task" }));
    const dialog = screen.getByTestId("new-task");
    // The shell cannot do the work of a prompt.
    expect(within(dialog).queryByTestId("agent-shell")).toBeNull();
    fireEvent.click(within(dialog).getByRole("button", { name: /^Start/ }));
    expect(await within(dialog).findByText("Select a folder.")).toBeTruthy();
    expect(within(dialog).getByText("Type the work for the agents.")).toBeTruthy();
    expect(mockCalls("TaskService.Create")).toEqual([]);
    type("nt-folder", "/home/dev/src/webapp");
    type("nt-prompt", "Fix the login test.");
    fireEvent.click(within(within(dialog).getByTestId("agent-codex")).getByRole("checkbox"));
    type("nt-count", "2");
    type("nt-check", "npm test");
    fireEvent.click(within(dialog).getByRole("button", { name: "Start 4 attempts" }));
    await waitFor(() => expect(mockCalls("TaskService.Create").length).toBe(1));
    expect(mockCalls("TaskService.Create")[0].args[0]).toMatchObject({ prompt: "Fix the login test.", agents: ["claude", "codex"], count: 2, check: "npm test", timeout_s: 7200, sandbox: { workspace: "/home/dev/src/webapp", mode: "clone" } });
    await waitFor(() => expect(location.hash).toMatch(/^#\/tasks\/./));
  });

  it("compares the attempts, with the tokens of their sandboxes", async () => {
    show({ id: login });
    await screen.findByTestId("attempts-table");
    expect(row(1).textContent).toContain("SucceededPassed4 min 12 s2 files +18 -3");
    expect(row(2).textContent).toContain("Failed (1)");
    expect(row(4).textContent).toContain("Running");
    await waitFor(() => expect(row(1).textContent).toContain("318.1k"));
    expect(within(row(4)).getByRole("button", { name: "Pick attempt 4" })).toHaveProperty("disabled", true);
    expect(screen.getByTestId("attempt-warning").textContent).toContain("Attempt 3: A CI service can run");
    fireEvent.click(within(row(4)).getByRole("button", { name: "More actions for attempt 4" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Stop" }));
    await waitFor(() => expect(mockCalls("TaskService.Stop").map((c) => c.args)).toEqual([[login, 4]]));
    await waitFor(() => expect(row(4).textContent).toContain("Stopped"));
  });

  it("makes a branch from an attempt", async () => {
    show({ id: login });
    await screen.findByTestId("attempts-table");
    fireEvent.click(screen.getByRole("button", { name: "Pick attempt 1" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Make a branch…" }));
    type("pick-branch", "fix..login");
    expect(screen.getByRole("button", { name: "Make the branch" })).toHaveProperty("disabled", true);
    type("pick-branch", "fix-login");
    fireEvent.click(screen.getByRole("button", { name: "Make the branch" }));
    expect((await screen.findByTestId("pick-done")).textContent).toContain("git merge fix-login");
    expect(mockCalls("TaskService.Pick").map((c) => c.args)).toEqual([[login, 1, "fix-login"]]);
    expect(attemptOf(1).branch).toBe("fix-login");
  });

  it("shows the changes of an attempt, and the difference to another one", async () => {
    show({ id: login, attempt: "1", view: "changes" });
    const files = await screen.findAllByTestId("task-file");
    expect(files.map((f) => f.querySelector("summary")?.textContent)).toEqual(["src/login.js+6 -2", "test/login.test.js+8 -0"]);
    fireEvent.change(screen.getByTestId("compare"), { target: { value: "2" } });
    await waitFor(() => expect(mockCalls("TaskService.Diff").map((c) => c.args)).toEqual([[login, 1, 0], [login, 1, 2]]));
    await waitFor(() => expect(screen.getAllByTestId("task-file").length).toBe(1));
  });

  it("limits the files of a patch, and drops the old changes when the next ones fail", async () => {
    const texts = mockState().tasks.texts[`${login}/1`];
    texts.patch = Array.from({ length: FilePage + 5 }, (_, i) => `diff --git a/f${i} b/f${i}\nnew file mode 100644\nindex 0000000..e69de29\n`).join("");
    show({ id: login, attempt: "1", view: "changes" });
    expect((await screen.findAllByTestId("task-file")).length).toBe(FilePage);
    fireEvent.click(screen.getByTestId("patch-more-files"));
    expect(screen.getAllByTestId("task-file").length).toBe(FilePage + 5);
    attemptOf(2).result = undefined;
    fireEvent.change(screen.getByTestId("compare"), { target: { value: "2" } });
    expect(screen.queryAllByTestId("task-file")).toEqual([]);
    expect(await screen.findByText(/the attempt 2 of the task fix-login has no result/)).toBeTruthy();
    expect(screen.queryAllByTestId("task-file")).toEqual([]);
  });

  it("follows the output until the attempt ends", async () => {
    show({ id: login, attempt: "4", view: "output" });
    expect((await screen.findByTestId("output-text")).textContent).toContain("I read src/login.js");
    mockState().tasks.texts[`${login}/4`].log += "I changed login().\n";
    await waitFor(() => expect(screen.getByTestId("output-text").textContent).toContain("'a b'.\nI changed login().\n"), { timeout: 4000 });
    // Each call asks only for the new part.
    expect(mockCalls("TaskService.Log").slice(1).every((c) => (c.args[3] as number) > 0)).toBe(true);
  });

  it("tells that the daemon is too old, or that the task is gone", async () => {
    mockState().tasks.old = true;
    const { unmount } = show();
    expect((await screen.findByTestId("tasks-old")).textContent).toContain("cannot run tasks");
    expect(screen.queryByTestId("new-task-open")).toBeNull();
    unmount();
    mockState().tasks.old = false;
    show({ id: "0123456789ab" });
    expect(await screen.findByTestId("task-gone")).toBeTruthy();
  });

  it("shows hostile texts only as text", async () => {
    resetMock("xss");
    const { container, unmount } = show({ id: login });
    await screen.findByTestId("attempts-table");
    expect(container.querySelector("img, script, iframe, svg")).toBeNull();
    expect(container.textContent).not.toContain(probes.bidi);
    unmount();
    const page = show({ id: login, attempt: "1", view: "changes" });
    await screen.findAllByTestId("task-file");
    expect(page.container.querySelector("img, script, iframe, svg")).toBeNull();
  });
});
