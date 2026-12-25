// The parts History and Notifications of the Settings screen.

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { api } from "../../lib/services.ts";
import { mockCalls, mockState } from "../../mock/index.ts";
import SettingsScreen from "./index.tsx";
import { daysText, daysValue, sizeValue } from "./keys.ts";

const show = (section: string) => render(<SettingsScreen params={{ section }} path={`/settings/${section}`} />);
const changes = () => mockCalls("SystemService.ChangeSettings").map((c) => c.args[0]);

describe("History part", () => {
  it("saves only the values that changed", async () => {
    show("history");
    const days = (await screen.findByTestId("history-days")) as HTMLInputElement;
    expect(days.value).toBe("30");
    expect(screen.getByTestId("settings-history").textContent).toContain("they are not encrypted");
    const save = screen.getByTestId("history-save") as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.change(days, { target: { value: "ever" } });
    expect(screen.getByTestId("settings-history").textContent).toContain("Write a number of days");
    expect(save.disabled).toBe(true);
    fireEvent.change(days, { target: { value: "90" } });
    fireEvent.click(screen.getByTestId("history-keep"));
    fireEvent.click(save);
    await waitFor(() =>
      expect(changes()).toEqual([
        [
          { key: "history.keep", values: ["false"] },
          { key: "history.max_age", values: ["2160h"] },
        ],
      ]),
    );
    expect(await screen.findByText("Saved. The change applies now.")).toBeTruthy();
    expect(days.value).toBe("90");
  });

  it("does not change a value of the organisation", async () => {
    mockState().settingKeys = mockState().settingKeys.map((s) => ({ ...s, source: "organisation" as api.SettingSource }));
    show("history");
    expect(((await screen.findByTestId("history-keep")) as HTMLInputElement).disabled).toBe(true);
    expect(screen.getByTestId("settings-history").textContent).toContain("Your organisation sets this value.");
  });
});

describe("Notifications part", () => {
  it("selects the events, and an empty list is a value too", async () => {
    show("notifications");
    const box = async (event: string) => (await screen.findByTestId(`notify-${event}`)) as HTMLInputElement;
    expect((await box("finished")).checked).toBe(true);
    expect((await box("idle")).checked).toBe(false);
    fireEvent.click(await box("idle"));
    await waitFor(() => expect(changes().at(-1)).toEqual([{ key: "notifications.events", values: ["waiting-permission", "waiting-input", "finished", "failed", "approval", "idle"] }]));
    for (const e of ["waiting-permission", "waiting-input", "finished", "failed", "approval", "idle"]) {
      await waitFor(async () => expect((await box(e)).matches(":disabled")).toBe(false));
      fireEvent.click(await box(e));
    }
    await waitFor(() => expect(changes().at(-1)).toEqual([{ key: "notifications.events", values: ["[]"] }]));
    await waitFor(async () => expect((await box("idle")).checked).toBe(false));
  });
});

describe("the forms of the values", () => {
  it("change days and sizes", () => {
    expect(["720h", "36h", "0", "0s", "1h30m", "soon"].map(daysText)).toEqual(["30", "1.5", "0", "0", "0.06", "soon"]);
    expect(["30", "1.5", "0", "0.01", " 7 ", "", "-1", "1e3", "999999"].map(daysValue)).toEqual(["720h", "36h", "0", "14m", "168h", null, null, null, null]);
    expect(["2", "500MiB", "1.5 GiB", "0", "0GiB", "", "big", "-1"].map(sizeValue)).toEqual(["2GiB", "500MiB", "1.5GiB", "0", "0", null, null, null]);
  });
});
