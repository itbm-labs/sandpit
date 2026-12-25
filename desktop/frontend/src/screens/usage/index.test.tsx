// The Usage screen against the mock services.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock, servicesPkg } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { MockError, registerMethod } from "../../mock/runtime.ts";
import UsageScreen from "./index.tsx";
import { chartTop, inPeriod, sinceOf } from "./model.ts";

const show = (sandbox?: string) => render(<UsageScreen params={sandbox ? { sandbox } : {}} path="/usage" />);
const table = () => screen.findByTestId("usage-table");
const lastReport = () => mockCalls("UsageService.Report").map((c) => c.args[0] as api.GetUsageParams).filter((p) => p.since || p.by !== ("day" as api.UsageGroup)).at(-1);

describe("Usage screen", () => {
  it("shows the periods, the chart and the lines, and the total is the number of the tile", async () => {
    show();
    const t = await table();
    const month = screen.getByTestId("usage-month");
    expect(month.getAttribute("aria-pressed")).toBe("true");
    const total = within(screen.getByTestId("usage-total")).getAllByRole("cell").map((c) => c.textContent);
    expect(total[0]).toBe("Total");
    expect(month.textContent).toContain(`${total[6]} tokens`);
    expect(month.textContent).toContain(total[7]);
    expect(total[7]).toMatch(/^\$\d+\.\d\d \+ \?$/);
    expect(within(t).getByRole("link", { name: "claude-sandpit" }).getAttribute("href")).toBe("#/sandboxes/sb-7f3a9c/overview");
    // The numbers of a removed sandbox stay, with no link.
    expect(within(t).getByText("claude-api")).toBeTruthy();
    expect(within(t).queryByRole("link", { name: "claude-api" })).toBeNull();
    expect(screen.getByRole("img", { name: /^Tokens of each day in the last 30 days: .* in total, the most on / })).toBeTruthy();
    // The demo has an API key with a model that has no price.
    expect(screen.getByTestId("usage-notes").textContent).toContain("Sandpit has no price for example-fast.");
    expect(screen.getByTestId("usage-prices").textContent).toContain("sandpit settings edit");
  });

  it("loads the lines of another period and group", async () => {
    show();
    await table();
    fireEvent.click(screen.getByTestId("usage-week"));
    await waitFor(() => expect(lastReport()?.since).toBe(sinceOf("week", Date.now())));
    fireEvent.click(screen.getByTestId("usage-by-model"));
    await waitFor(() => expect(lastReport()?.by).toBe("model"));
    await waitFor(() => expect(screen.getAllByRole("columnheader")[0].textContent).toBe("Model"));
    fireEvent.click(screen.getByTestId("usage-all"));
    await waitFor(() => expect(lastReport()).toEqual({ by: "model" }));
  });

  it("shows only one sandbox", async () => {
    show("sb-2b81d0");
    await table();
    expect(screen.getAllByTestId("usage-row").length).toBe(1);
    expect((screen.getByTestId("usage-sandbox") as HTMLSelectElement).value).toBe("sb-2b81d0");
    await waitFor(() => expect(screen.getAllByTestId("budget-row").map((r) => r.dataset.name)).toEqual(["codex-webapp"]));
    // Each request of this sandbox has a price.
    expect(screen.queryByTestId("usage-prices")).toBeNull();
  });

  it("sets, checks and removes a budget", async () => {
    show();
    const row = () => screen.getAllByTestId("budget-row").find((r) => r.dataset.name === "gemini-docs") as HTMLElement;
    await waitFor(() => expect(row().textContent).toContain("No budget"));
    fireEvent.click(within(row()).getByRole("button", { name: "Set the budget of gemini-docs" }));
    const dialog = screen.getByTestId("budget-dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(dialog.textContent).toContain("Give a number of tokens or a cost.");
    fireEvent.change(within(dialog).getByLabelText("Tokens"), { target: { value: "20 million" } });
    expect(dialog.textContent).toContain("for example 500k or 20M");
    fireEvent.change(within(dialog).getByLabelText("Tokens"), { target: { value: "20M" } });
    fireEvent.change(within(dialog).getByLabelText("Period"), { target: { value: "day" } });
    fireEvent.change(within(dialog).getByLabelText("When the budget is used up"), { target: { value: "block" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(row().textContent).toContain("of 20M tokens"));
    expect(mockCalls("UsageService.SetBudget").at(-1)?.args).toEqual(["sb-c4e512", { tokens: 20_000_000, period: "day", action: "block" }]);
    expect(row().textContent).toContain("Refuse requests");
    fireEvent.click(within(row()).getByRole("button", { name: "Change the budget of gemini-docs" }));
    fireEvent.click(screen.getByRole("button", { name: "Use the settings" }));
    await waitFor(() => expect(row().textContent).toContain("No budget"));
    expect(mockState().budgets["sb-c4e512"]).toBeUndefined();
  });

  it("tells about an old daemon, and about no tokens", async () => {
    resetMock("empty");
    const first = show();
    expect((await screen.findByTestId("usage-empty")).textContent).toContain("No tokens yet.");
    first.unmount();
    const restore = registerMethod(`${servicesPkg}.UsageService.Report`, () => {
      throw new MockError("not_implemented", "this version of the daemon counts no tokens", "Update the daemon, and start it again.");
    });
    try {
      show();
      expect((await screen.findByTestId("error-note")).textContent).toContain("Update the daemon");
    } finally {
      restore();
    }
  });

  it("shows the names as text", async () => {
    resetMock("xss");
    const { container } = show();
    await table();
    expect(screen.getByTestId("usage-table").textContent).toContain(probes.img);
    expect(container.querySelector("img, iframe, script")).toBeNull();
  });
});

describe("the periods", () => {
  it("count whole days, with today", () => {
    const now = new Date(2026, 11, 25, 15).getTime();
    expect(sinceOf("today", now)).toBe(new Date(2026, 11, 25).toISOString());
    expect(sinceOf("week", now)).toBe(new Date(2026, 11, 19).toISOString());
    expect(sinceOf("all", now)).toBeUndefined();
    const days = ["2026-11-25", "2026-11-26", "2026-12-19", "2026-12-25"].map((day) => ({ day }) as api.UsageItem);
    expect(["today", "week", "month", "all"].map((p) => inPeriod(days, p as "today", now).length)).toEqual([1, 2, 3, 4]);
    expect([[], [3], [1001], [6_200_000]].map(chartTop)).toEqual([1, 5, 2000, 10_000_000]);
  });
});
