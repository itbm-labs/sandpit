// The History screen against the mock services.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Toasts } from "../../components/Toasts.tsx";
import { continues, continueTaken } from "../../lib/continue.ts";
import type { api, TranscriptItem } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import HistoryScreen from "./index.tsx";
import { canStartNew, filterHistory, partsOf, shortText, targetsOf } from "./model.ts";

const show = (id?: string) =>
  render(
    <>
      <HistoryScreen params={id ? { id } : {}} path={id ? `/history/${id}` : "/history"} />
      <Toasts />
    </>,
  );
const rows = () => screen.getAllByTestId("history-row").map((r) => r.dataset.id);
const rowOf = (id: string) => screen.getAllByTestId("history-row").find((r) => r.dataset.id === id) as HTMLElement;

describe("History screen", () => {
  it("lists the conversations, and finds them by title, folder and agent", async () => {
    show();
    await screen.findByTestId("history-table");
    expect(rows().length).toBe(7);
    fireEvent.change(screen.getByTestId("history-search"), { target: { value: "SRC/api retry" } });
    expect(rows()).toEqual(["e2b9550cd178"]);
    fireEvent.change(screen.getByTestId("history-search"), { target: { value: "" } });
    fireEvent.change(screen.getByTestId("history-agent"), { target: { value: "codex" } });
    expect(rows()).toEqual(["a81c07be5520", "17ab8841f03c"]);
    fireEvent.change(screen.getByTestId("history-search"), { target: { value: "nothing" } });
    expect(screen.getByText("No conversation has this text.")).toBeTruthy();
  });

  it("deletes the selected conversations that show, after a question", async () => {
    show();
    await screen.findByTestId("history-table");
    fireEvent.click(within(rowOf("3f9a2c41d0be")).getByRole("checkbox"));
    fireEvent.click(within(rowOf("e2b9550cd178")).getByRole("checkbox"));
    fireEvent.click(within(rowOf("a81c07be5520")).getByRole("checkbox"));
    // A conversation that the filter hides stays.
    fireEvent.change(screen.getByTestId("history-agent"), { target: { value: "claude" } });
    fireEvent.click(screen.getByTestId("history-remove"));
    const dialog = screen.getByRole("dialog");
    expect(dialog.textContent).toContain("Delete 2 conversations?");
    expect(dialog.textContent).toContain("Its next stop copies the conversation again.");
    expect(mockCalls("HistoryService.Remove")).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(mockCalls("HistoryService.Remove").map((c) => c.args)).toEqual([[["3f9a2c41d0be", "e2b9550cd178"]]]));
    await waitFor(() => expect(rows()).toEqual(["c07713aa9e64"]));
    expect(mockState().history.length).toBe(5);
  });

  it("shows a conversation, with the tool calls closed and a long output cut", async () => {
    show("3f9a2c41d0be");
    await screen.findByTestId("talk");
    expect((await screen.findAllByTestId("talk-user"))[0].textContent).toContain("The test TestLogFilter fails");
    const tools = screen.getAllByTestId("talk-tool") as HTMLDetailsElement[];
    expect(tools.length).toBe(4);
    expect(tools[0].open).toBe(false);
    expect(tools[0].querySelector("summary")?.textContent).toBe("Bash go test ./internal/policy -run TestLogFilterFailed");
    expect(tools[0].textContent).not.toContain("exit status 1");
    fireEvent.click(within(tools[0]).getByText("Show more"));
    expect(tools[0].textContent).toContain("exit status 1");
    expect(screen.getByTestId("talk-note").textContent).toBe("The user stopped the agent.");
  });

  it("exports a conversation, and a cancel shows no message", async () => {
    show("3f9a2c41d0be");
    fireEvent.click(await screen.findByRole("button", { name: "Export the conversation" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Export as Markdown…" }));
    expect(await screen.findByText(/conversation-3f9a2c41d0be\.md\. It can have secrets/)).toBeTruthy();
    mockState().saveFolder = "";
    fireEvent.click(screen.getByRole("button", { name: "Export the conversation" }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Export the files of the agent…" }));
    await waitFor(() => expect(mockCalls("HistoryService.Export").map((c) => c.args[1])).toEqual(["markdown", "files"]));
    expect(screen.queryByText(/\.tar/)).toBeNull();
  });

  it("copies a conversation, and tells when the app cannot", async () => {
    show("3f9a2c41d0be");
    fireEvent.click(await screen.findByRole("button", { name: "Copy" }));
    expect(await screen.findByText("The conversation is in the clipboard.")).toBeTruthy();
    expect(mockCalls("HistoryService.Copy").map((c) => c.args)).toEqual([["3f9a2c41d0be"]]);
    mockState().history = [];
    fireEvent.click(screen.getByRole("button", { name: "Copy" }));
    expect(await screen.findByText("Cannot copy the conversation")).toBeTruthy();
  });

  it("tells that Sandpit cannot read the conversations of an agent", async () => {
    show("5d20e4f7a913");
    expect((await screen.findByTestId("talk-none")).textContent).toContain("gemini");
    expect(mockCalls("HistoryService.Transcript")).toEqual([]);
    expect((screen.getByRole("button", { name: "Copy" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("continues in a stopped sandbox: its terminal goes on with the conversation", async () => {
    show();
    await screen.findByTestId("history-table");
    fireEvent.click(within(rowOf("5d20e4f7a913")).getByRole("button", { name: /^Continue/ }));
    fireEvent.click(screen.getByLabelText(/^A sandbox that exists/));
    fireEvent.click(screen.getByTestId("continue-go"));
    await waitFor(() => expect(window.location.hash).toBe("#/sandboxes/sb-c4e512/terminal"));
    expect(mockCalls("HistoryService.ContinueIn").map((c) => c.args)).toEqual([["5d20e4f7a913", "sb-c4e512"]]);
    expect(continues("sb-c4e512")).toBe(true);
    continueTaken("sb-c4e512");
  });

  it("does not open the conversation in a sandbox whose agent works", async () => {
    show("a81c07be5520");
    fireEvent.click(await screen.findByRole("button", { name: "Continue in a sandbox" }));
    const dialog = screen.getByTestId("continue-dialog");
    fireEvent.click(within(dialog).getByLabelText(/^A sandbox that exists/));
    expect(dialog.textContent).toContain("for example /resume");
    fireEvent.click(screen.getByTestId("continue-go"));
    // The conversation is from this sandbox, so there was nothing to copy.
    expect(await screen.findByText("The sandbox codex-webapp has this conversation already.")).toBeTruthy();
    expect(continues("sb-2b81d0")).toBe(false);
  });

  it("makes a new sandbox, and goes to the page of its job", async () => {
    show("c07713aa9e64");
    fireEvent.click(await screen.findByRole("button", { name: "Continue in a sandbox" }));
    fireEvent.change(screen.getByLabelText("Name (optional)"), { target: { value: "api-2" } });
    fireEvent.click(screen.getByTestId("continue-go"));
    await waitFor(() => expect(window.location.hash).toMatch(/^#\/jobs\//));
    expect(mockCalls("HistoryService.ContinueInNew").map((c) => c.args)).toEqual([["c07713aa9e64", "api-2"]]);
  });

  it("tells about an empty history, a history that is off, and an old daemon", async () => {
    resetMock("empty");
    mockState().settingKeys = mockState().settingKeys.map((s) => (s.key === "history.keep" ? { ...s, text: "false" } : s));
    const first = show();
    expect(await screen.findByTestId("history-empty")).toBeTruthy();
    expect(screen.getByTestId("history-off")).toBeTruthy();
    first.unmount();
    mockState().historyOld = true;
    show();
    expect((await screen.findByTestId("error-note")).textContent).toContain("this version of the daemon keeps no history");
  });

  it("shows the text of a sandbox only as text", async () => {
    resetMock("xss");
    const list = show();
    await screen.findByTestId("history-table");
    expect(list.container.querySelector("img, iframe, script")).toBeNull();
    list.unmount();
    const page = show(mockState().history[0].id);
    await waitFor(() => expect(screen.getAllByTestId("talk-tool").length).toBeGreaterThan(0));
    expect(page.container.textContent).toContain(probes.img);
    expect(page.container.querySelector("img, iframe, script")).toBeNull();
    expect(page.container.textContent).not.toContain("\u202e");
  });
});

describe("the rules of the history", () => {
  const e = (over: Partial<api.HistoryEntry>) => ({ id: "aaaa", agent: "claude", can_continue: true, workspace: "/src/app", ...over }) as api.HistoryEntry;

  it("joins a result to its tool call", () => {
    const items = [
      { kind: "result", text: "lost" },
      { kind: "tool", tool: "Bash", text: "a" },
      { kind: "tool", tool: "Bash", text: "b" },
      { kind: "result", text: "of b" },
      { kind: "result", text: "of a" },
      { kind: "new-kind", text: "x" },
    ] as TranscriptItem[];
    expect(partsOf(items).map((p) => `${p.kind}:${p.text}:${p.result?.text ?? ""}`)).toEqual(["tool::lost", "tool:a:", "tool:b:of b", "tool::of a", "note:x:"]);
  });

  it("cuts a long text at a line or at a length", () => {
    expect(shortText("short")).toBeNull();
    expect(shortText("x".repeat(1600))).toBeNull();
    expect(shortText("x".repeat(5000))?.length).toBe(1500);
    expect(shortText("line\n".repeat(26))).toBeNull();
    expect(shortText("line\n".repeat(100))?.split("\n").length).toBe(24);
  });

  it("selects the sandboxes that can get a conversation", () => {
    const sb = (name: string, over: Record<string, unknown> = {}) => ({ id: name, name, agent: "claude", state: "stopped", ...over }) as unknown as api.Sandbox;
    const all = [sb("b"), sb("near", { workspace: "/src/app" }), sb("kits", { kit: {} }), sb("codex", { agent: "codex" }), sb("new", { state: "creating" }), sb("a", { state: "running" })];
    expect(targetsOf(e({}), all).map((s) => s.name)).toEqual(["near", "a", "b"]);
    expect([canStartNew(e({})), canStartNew(e({ workspace: undefined })), canStartNew(e({ can_continue: false }))]).toEqual([true, false, false]);
    expect(filterHistory([e({}), e({ title: "Fix" })], "fix APP", "claude").length).toBe(1);
  });
});
