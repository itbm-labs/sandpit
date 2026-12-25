// The Logs tab against the mock services.

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { Toasts } from "../../components/Toasts.tsx";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock, servicesPkg } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { MockError, registerMethod } from "../../mock/runtime.ts";
import { LogsInterval, LogsTab } from "./LogsTab.tsx";

function sandbox(id: string): api.Sandbox {
  return structuredClone(mockState().sandboxes.find((s) => s.id === id) as api.Sandbox);
}

const lines = () => screen.queryAllByTestId("logs-line").map((l) => l.textContent ?? "");

describe("Logs tab", () => {
  it("shows the lines of the agent and the helper, and searches in them", async () => {
    render(<LogsTab sandbox={sandbox("sb-09aa41")} />);
    await waitFor(() => expect(lines().length).toBe(5));
    fireEvent.change(screen.getByTestId("logs-search"), { target: { value: "GUEST agent" } });
    expect(lines().length).toBe(2);
    expect(screen.getByTestId("logs-count").textContent).toContain("2 of 5 lines.");
    fireEvent.change(screen.getByTestId("logs-search"), { target: { value: "" } });
    fireEvent.click(screen.getByTestId("logs-agent"));
    expect(await screen.findByTestId("logs-empty")).toBeTruthy();
    expect(mockCalls("SandboxService.Logs").at(-1)?.args).toEqual(["sb-09aa41", "agent", 1000]);
  });

  it("follows a sandbox that runs: the last lines change", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      render(<LogsTab sandbox={sandbox("sb-7f3a9c")} />);
      await waitFor(() => expect(lines().at(-1)).toContain("2. No"));
      const all = mockState().sandboxLogs["sb-7f3a9c"];
      all[all.length - 1] = { ...all[all.length - 1], message: "  2. No, and tell the agent what to do" };
      await vi.advanceTimersByTimeAsync(LogsInterval + 100);
      await waitFor(() => expect(lines().at(-1)).toContain("tell the agent what to do"));
      expect(lines().length).toBe(all.length);
      fireEvent.click(screen.getByTestId("logs-follow"));
      const calls = mockCalls("SandboxService.Logs").length;
      await vi.advanceTimersByTimeAsync(LogsInterval * 5);
      // One read at the change, and then none.
      expect(mockCalls("SandboxService.Logs").length).toBeLessThanOrEqual(calls + 1);
    } finally {
      vi.useRealTimers();
    }
  });

  it("saves the lines, and tells about an old daemon", async () => {
    const first = render(
      <>
        <LogsTab sandbox={sandbox("sb-09aa41")} />
        <Toasts />
      </>,
    );
    await waitFor(() => expect(lines().length).toBe(5));
    fireEvent.click(screen.getByRole("button", { name: "Save…" }));
    expect(await screen.findByText(/shell-scratch\.log\. They can have secrets/)).toBeTruthy();
    first.unmount();
    const restore = registerMethod(`${servicesPkg}.SandboxService.Logs`, () => {
      throw new MockError("not_implemented", "this version of the daemon keeps no logs of the sandboxes", "Update the daemon, and start it again.");
    });
    try {
      render(<LogsTab sandbox={sandbox("sb-09aa41")} />);
      expect((await screen.findByTestId("error-note")).textContent).toContain("Update the daemon");
    } finally {
      restore();
    }
  });

  it("shows the output as text", async () => {
    resetMock("xss");
    const { container } = render(<LogsTab sandbox={sandbox("sb-7f3a9c")} />);
    await waitFor(() => expect(lines().length).toBeGreaterThan(3));
    expect(container.textContent).toContain(probes.img);
    expect(container.querySelector("img, iframe, script")).toBeNull();
  });
});
