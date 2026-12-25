// The dialog for a pull request against the mock services.

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Toasts } from "../../components/Toasts.tsx";
import { mockCalls, mockState } from "../../mock/index.ts";
import { PullRequestDialog } from "./PullRequestDialog.tsx";

const attempt = { id: "sb-task03", name: "fix-login-3" };
const type = (id: string, value: string) => fireEvent.change(document.getElementById(id) as HTMLElement, { target: { value } });
const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));

describe("PullRequestDialog", () => {
  it("shows the work, and pushes only after a yes", async () => {
    const onClose = vi.fn();
    render(<PullRequestDialog sandbox={attempt} saved onClose={onClose} />);
    type("pr-branch", "fix login");
    expect(screen.getByRole("button", { name: "Show the changes" })).toHaveProperty("disabled", true);
    type("pr-branch", "fix-login");
    click("Show the changes");
    await screen.findByTestId("pr-files");
    expect(mockCalls("SandboxService.PreparePullRequest").map((c) => c.args)).toEqual([["sb-task03", { branch: "fix-login", base: "", message: "", from: "result" }]]);
    expect(screen.getByTestId("pr-facts").textContent).toContain("fix-login into main");
    expect(screen.getByTestId("pr-warning").textContent).toContain("test.yml");
    expect(screen.getByTestId("pr-commits").children.length).toBe(2);
    expect(mockCalls("SandboxService.OpenPullRequest")).toEqual([]);

    // The user says no in the native dialog: the texts stay.
    mockState().tasks.agree = false;
    type("pr-title", "Accept a space in the password");
    click("Push and open…");
    await waitFor(() => expect(mockCalls("SandboxService.OpenPullRequest").length).toBe(1));
    await waitFor(() => expect(screen.getByRole("button", { name: "Push and open…" })).toHaveProperty("disabled", false));
    expect(document.querySelector<HTMLInputElement>("#pr-title")?.value).toBe("Accept a space in the password");

    mockState().tasks.agree = true;
    fireEvent.click(screen.getByRole("checkbox", { name: "Open it as a draft" }));
    click("Push and open…");
    expect((await screen.findByTestId("pr-done")).textContent).toContain("https://github.com/acme/webapp/pull/128");
    expect(mockCalls("SandboxService.OpenPullRequest")[1].args[1]).toMatchObject({ title: "Accept a space in the password", draft: true });
    click("Open the page");
    await waitFor(() => expect(mockCalls("AppService.OpenURL").map((c) => c.args)).toEqual([["https://github.com/acme/webapp/pull/128"]]));
  });

  it("asks for a title when the agent made no commit", async () => {
    render(<PullRequestDialog sandbox={{ id: "sb-7f3a9c", name: "claude-sandpit" }} onClose={() => undefined} />);
    // Only an attempt has a saved result.
    expect(document.getElementById("pr-from")).toBeNull();
    click("Show the changes");
    await screen.findByTestId("pr-files");
    click("Push and open…");
    expect(await screen.findByText("Type a title that tells what the changes do.")).toBeTruthy();
    expect(mockCalls("SandboxService.OpenPullRequest")).toEqual([]);
  });

  it("gives a commit message only for the files of the sandbox", async () => {
    render(<PullRequestDialog sandbox={attempt} saved onClose={() => undefined} />);
    // The commits of a saved result do not change, and the CLI refuses a message.
    expect(document.getElementById("pr-message")).toBeNull();
    type("pr-from", "sandbox");
    type("pr-message", "Work");
    type("pr-from", "result");
    click("Show the changes");
    await screen.findByTestId("pr-files");
    click("Back");
    type("pr-from", "sandbox");
    click("Show the changes");
    await screen.findByTestId("pr-files");
    expect(mockCalls("SandboxService.PreparePullRequest").map((c) => c.args[1])).toMatchObject([
      { from: "result", message: "" },
      { from: "sandbox", message: "Work" },
    ]);
  });

  it("tells the end of a push after the user closed the dialog", async () => {
    const page = render(
      <>
        <PullRequestDialog sandbox={attempt} saved onClose={() => undefined} />
        <Toasts />
      </>,
    );
    click("Show the changes");
    await screen.findByTestId("pr-files");
    click("Push and open…");
    page.rerender(
      <>
        {null}
        <Toasts />
      </>,
    );
    expect(await screen.findByText("The pull request is open")).toBeTruthy();
    expect(screen.queryByTestId("pull-request")).toBeNull();
    click("Open the page");
    await waitFor(() => expect(mockCalls("AppService.OpenURL").length).toBe(1));
  });

  it("tells why the branch cannot go to a remote", async () => {
    render(<PullRequestDialog sandbox={attempt} saved onClose={() => undefined} />);
    click("Show the changes");
    await screen.findByTestId("pr-files");
    click("Back");
    mockState().tasks.problem = "the repository has no remote";
    click("Show the changes");
    expect((await screen.findByTestId("pr-problem")).textContent).toContain("the repository has no remote");
    expect(screen.getByRole("button", { name: "Push and open…" })).toHaveProperty("disabled", true);
  });
});
