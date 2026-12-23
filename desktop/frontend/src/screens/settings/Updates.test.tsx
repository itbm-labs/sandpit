// The Updates part of the Settings screen against the mock services: each
// state of the updater, the buttons of each state, and the calls of the
// bindings. The version, the release notes and the messages show only as
// text.

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import SettingsScreen from "./index.tsx";
import { channelLabel, isBusy, progressText } from "./Updates.tsx";

function renderUpdates() {
  return render(<SettingsScreen params={{ section: "updates" }} path="/settings/updates" />);
}

async function part(): Promise<HTMLElement> {
  return screen.findByTestId("settings-updates");
}

async function stateOf(): Promise<string | undefined> {
  return (await part()).dataset.state;
}

describe("Updates part", () => {
  it("is a tab after App", async () => {
    renderUpdates();
    const tabs = screen.getAllByTestId(/^settings-tab-/).map((a) => a.textContent);
    expect(tabs.indexOf("Updates")).toBe(tabs.indexOf("App") + 1);
    expect(screen.getByTestId("settings-tab-updates").getAttribute("aria-current")).toBe("page");
    expect(screen.getByTestId("settings-tab-updates").getAttribute("href")).toBe("#/settings/updates");
  });

  it("shows an update and its release notes as text", async () => {
    renderUpdates();
    await waitFor(async () => expect(await stateOf()).toBe("available"));
    expect(screen.getByTestId("updates-current").textContent).toBe("0.3.0");
    expect(screen.getByTestId("updates-channel").textContent).toBe("Stable");
    expect(screen.getByTestId("updates-state").textContent).toBe("Sandpit 0.4.0 is available.");
    const notes = screen.getByTestId("updates-notes");
    expect(notes.textContent).toContain("- The app can install its own updates.\n");
    expect(screen.getByTestId("updates-release").textContent).toContain("48.0 MiB");
    expect(screen.queryByTestId("updates-manual")).toBeNull();
    expect(screen.queryByTestId("updates-releases")).toBeNull();
  });

  it("installs only after a click, then restarts", async () => {
    renderUpdates();
    const install = await screen.findByTestId("updates-install");
    expect(mockCalls("UpdateService.Install").length).toBe(0);
    fireEvent.click(install);
    await waitFor(async () => expect(await stateOf()).toBe("ready"), { timeout: 4000 });
    expect(mockCalls("UpdateService.Install").length).toBe(1);
    expect(screen.getByTestId("updates-state").textContent).toContain("Sandpit 0.4.0 is installed. Restart the app");
    expect(screen.queryByTestId("updates-install")).toBeNull();
    expect(screen.queryByTestId("updates-check")).toBeNull();
    fireEvent.click(screen.getByTestId("updates-restart"));
    await waitFor(() => expect(mockCalls("UpdateService.Restart").length).toBe(1));
    expect(screen.queryByTestId("error-note")).toBeNull();
  });

  it("shows the progress of the download", async () => {
    resetMock("demo", { opDelay: 60_000 });
    renderUpdates();
    fireEvent.click(await screen.findByTestId("updates-install"));
    await waitFor(async () => expect(await stateOf()).toBe("downloading"));
    expect(screen.getByTestId("updates-state").textContent).toBe("The app downloads Sandpit 0.4.0…");
    expect(screen.getByTestId("updates-progress").textContent).toContain("0 B of 48.0 MiB (0 %)");
    expect((screen.getByTestId("updates-check") as HTMLButtonElement).disabled).toBe(true);
    expect(screen.queryByTestId("updates-install")).toBeNull();
  });

  it("checks for updates", async () => {
    const st = mockState();
    st.update = { ...st.update, state: "idle", release: undefined, checked_at: undefined };
    renderUpdates();
    await waitFor(async () => expect(await stateOf()).toBe("idle"));
    expect(screen.getByTestId("updates-checked").textContent).toBe("Not yet");
    expect(screen.queryByTestId("updates-release")).toBeNull();
    fireEvent.click(screen.getByTestId("updates-check"));
    await waitFor(async () => expect(await stateOf()).toBe("up-to-date"));
    expect(mockCalls("UpdateService.Check").length).toBe(1);
    expect(screen.getByTestId("updates-state").textContent).toBe("This is the newest version on the Stable channel.");
    expect(screen.getByTestId("updates-checked").textContent).not.toBe("Not yet");
  });

  it("tells that a build with no release key does not look for updates", async () => {
    const st = mockState();
    st.update = {
      ...st.update,
      enabled: false,
      state: "off",
      release: undefined,
      message: "This build has no release key, so the app does not look for updates.",
    };
    renderUpdates();
    await waitFor(async () => expect(await stateOf()).toBe("off"));
    expect(screen.getByTestId("updates-off").textContent).toContain("no release key");
    expect(screen.queryByTestId("updates-check")).toBeNull();
    expect(screen.queryByTestId("updates-install")).toBeNull();
    expect(screen.queryByTestId("updates-checked")).toBeNull();
    fireEvent.click(screen.getByTestId("updates-releases"));
    await waitFor(() => expect(mockCalls("AppService.OpenURL").map((c) => c.args)).toEqual([["https://github.com/itbm-labs/sandpit/releases"]]));
  });

  it("tells that the channel is off", async () => {
    const st = mockState();
    st.prefs = { ...st.prefs, update_channel: "off" };
    renderUpdates();
    await waitFor(async () => expect(await stateOf()).toBe("off"));
    expect(screen.getByTestId("updates-channel").textContent).toBe("Off");
    expect(screen.getByTestId("updates-off").textContent).toContain("The update channel is off");
    expect(screen.queryByTestId("updates-release")).toBeNull();
    expect(screen.queryByTestId("updates-check")).toBeNull();
  });

  it("keeps Restart when the channel goes off after the install", async () => {
    const st = mockState();
    st.prefs = { ...st.prefs, update_channel: "off" };
    st.update = { ...st.update, state: "ready" };
    renderUpdates();
    await waitFor(async () => expect(await stateOf()).toBe("ready"));
    expect(screen.getByTestId("updates-channel").textContent).toBe("Off");
    expect(screen.queryByTestId("updates-off")).toBeNull();
    expect(screen.queryByTestId("updates-check")).toBeNull();
    fireEvent.click(screen.getByTestId("updates-restart"));
    await waitFor(() => expect(mockCalls("UpdateService.Restart").length).toBe(1));
  });

  it("only shows an update that the app cannot install", async () => {
    const st = mockState();
    st.update = { ...st.update, can_install: false, install_note: "If a package manager installed the app, update it with the package manager." };
    renderUpdates();
    await waitFor(async () => expect(await stateOf()).toBe("available"));
    expect(screen.queryByTestId("updates-install")).toBeNull();
    expect(screen.getByTestId("updates-manual").textContent).toContain("package manager");
    fireEvent.click(screen.getByTestId("updates-releases"));
    await waitFor(() => expect(mockCalls("AppService.OpenURL").length).toBe(1));
  });

  it("shows a failed step and an error of a call", async () => {
    const st = mockState();
    st.update = { ...st.update, state: "error", message: "The install of the update failed: the artefact signature does not agree." };
    renderUpdates();
    await waitFor(async () => expect(await stateOf()).toBe("error"));
    expect(screen.getByTestId("updates-error").textContent).toContain("signature does not agree");
    expect(screen.getByTestId("updates-install").textContent).toBe("Try the install again");
    st.update.can_install = false;
    st.update.state = "available";
    // The page still shows the old state: the Go side refuses the install.
    fireEvent.click(screen.getByTestId("updates-install"));
    await waitFor(() => expect(screen.getByTestId("error-note").textContent).toContain("Cannot install the update"));
    expect(screen.getByTestId("error-note").dataset.code).toBe("forbidden");
  });

  it("shows the probes as text", async () => {
    resetMock("xss", { opDelay: 0 });
    renderUpdates();
    const p = await part();
    await waitFor(() => expect(screen.getByTestId("updates-notes")).toBeTruthy());
    expect(p.textContent).toContain(probes.img);
    expect(screen.getByTestId("updates-notes").textContent).toContain(probes.iframe);
    expect(screen.getByTestId("updates-manual").textContent).toContain("invoice-\uFFFDfdp.exe");
    expect(document.querySelector("img, iframe, script, svg")).toBeNull();
    expect(p.querySelectorAll("a").length).toBe(1);
    expect(p.querySelector("a")?.getAttribute("href")).toBe("#/settings/app");
    fireEvent.click(screen.getByTestId("updates-releases"));
    await waitFor(() => expect(screen.getByTestId("error-note").dataset.code).toBe("invalid_argument"));
  });
});

describe("Updates helpers", () => {
  it("formats the progress", () => {
    expect(progressText(null)).toBe("");
    expect(progressText({ written: 512, total: 0 })).toBe("512 B");
    expect(progressText({ written: 1024 * 1024, total: 4 * 1024 * 1024 })).toBe("1.00 MiB of 4.00 MiB (25 %)");
    expect(progressText({ written: 9, total: 4 })).toBe("4 B of 4 B (100 %)");
    expect(progressText({ written: -1, total: 4 })).toBe("");
  });

  it("names the channels and the busy states", () => {
    expect(channelLabel("beta")).toBe("Beta");
    expect(channelLabel(probes.img)).toBe("");
    expect(isBusy(null)).toBe(false);
    expect(isBusy({ enabled: true, state: "verifying", channel: "stable", current: "1.0.0", can_install: true, releases_url: "" })).toBe(true);
    expect(isBusy({ enabled: true, state: "ready", channel: "stable", current: "1.0.0", can_install: true, releases_url: "" })).toBe(false);
  });
});
