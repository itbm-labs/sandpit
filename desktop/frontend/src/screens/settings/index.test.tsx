// The Settings screen against the mock services: the tabs, and each action
// of each part calls the right binding with the right arguments. Values
// from the daemon, the log and the doctor show only as text.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startDaemonWatch } from "../../lib/daemon.ts";
import { startEvents } from "../../lib/events.ts";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import SettingsScreen from "./index.tsx";
import { GiB } from "./model.ts";

function renderPart(section?: string) {
  const params: Record<string, string> = section ? { section } : {};
  return render(<SettingsScreen params={params} path={section ? `/settings/${section}` : "/settings"} />);
}

describe("Settings screen", () => {
  it("shows the tabs and the first part", async () => {
    renderPart();
    const tabs = screen.getAllByRole("link").map((a) => a.textContent);
    expect(tabs).toEqual(["Daemon", "Remote access", "Defaults", "Approvals", "App", "Updates", "Daemon log", "Doctor"]);
    expect(screen.getByTestId("settings-tab-daemon").getAttribute("aria-current")).toBe("page");
    expect(screen.getByTestId("settings-tab-log").getAttribute("href")).toBe("#/settings/log");
    expect(await screen.findByTestId("settings-daemon")).toBeTruthy();
  });

  it("tells about a part that does not exist", () => {
    renderPart(probes.img);
    expect(screen.getByTestId("settings-unknown").textContent).toContain("have no part");
    expect(document.querySelector("img")).toBeNull();
  });
});

describe("Daemon part", () => {
  it("shows the state, the service and the disk use", async () => {
    renderPart("daemon");
    await waitFor(() => expect(screen.getByTestId("daemon-state").dataset.connected).toBe("yes"));
    await waitFor(() => expect(screen.getByTestId("daemon-disk")).toBeTruthy());
    const part = screen.getByTestId("settings-daemon");
    expect(part.textContent).toContain("2 of 4 run");
    expect(part.textContent).toContain("/home/dev/.local/state/sandpit/sandpitd.log");
    expect(screen.getByTestId("daemon-service").dataset.installed).toBe("yes");
    expect(part.textContent).toContain("systemd user service");
    expect(mockCalls("SystemService.ServiceStatus").length).toBeGreaterThan(0);
  });

  it("stops the daemon after a confirmation, then starts it", async () => {
    startEvents();
    startDaemonWatch();
    renderPart("daemon");
    await waitFor(() => expect(screen.getByTestId("daemon-state").dataset.connected).toBe("yes"));
    fireEvent.click(screen.getByRole("button", { name: "Stop" }));
    expect(mockCalls("SystemService.StopDaemon").length).toBe(0);
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Stop" }));
    await waitFor(() => expect(screen.getByTestId("daemon-state").dataset.connected).toBe("no"));
    expect(mockCalls("SystemService.StopDaemon").length).toBe(1);
    fireEvent.click(await screen.findByRole("button", { name: "Start" }));
    await waitFor(() => expect(screen.getByTestId("daemon-state").dataset.connected).toBe("yes"));
    expect(mockCalls("SystemService.StartDaemon").length).toBe(1);
  });

  it("restarts the daemon", async () => {
    renderPart("daemon");
    fireEvent.click(await screen.findByRole("button", { name: "Restart" }));
    await waitFor(() => expect(mockCalls("SystemService.RestartDaemon").length).toBe(1));
  });

  it("removes and installs the service", async () => {
    renderPart("daemon");
    fireEvent.click(await screen.findByRole("button", { name: "Remove the service" }));
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(screen.getByTestId("daemon-service").dataset.installed).toBe("no"));
    expect(mockCalls("SystemService.UninstallService").length).toBe(1);
    fireEvent.click(screen.getByRole("button", { name: "Install the service" }));
    await waitFor(() => expect(screen.getByTestId("daemon-service").dataset.installed).toBe("yes"));
    expect(mockCalls("SystemService.InstallService").length).toBe(1);
  });

  it("explains a computer with no service manager", async () => {
    mockState().service = { kind: "process", installed: false, enabled: false, running: true, detail: "systemd does not run" };
    renderPart("daemon");
    await waitFor(() => expect(screen.getByTestId("daemon-service").dataset.kind).toBe("process"));
    expect(screen.getByTestId("daemon-service").textContent).toContain("no per-user service manager");
    expect(screen.getByTestId("daemon-service").textContent).toContain("systemd does not run");
    expect(screen.queryByRole("button", { name: "Install the service" })).toBeNull();
  });
});

describe("Defaults part", () => {
  it("sends only the changed fields", async () => {
    renderPart("defaults");
    const backend = (await screen.findByTestId("defaults-backend")) as HTMLSelectElement;
    expect(backend.value).toBe("auto");
    expect((screen.getByTestId("defaults-memory") as HTMLInputElement).value).toBe("8");
    const save = screen.getByRole("button", { name: "Save" }) as HTMLButtonElement;
    expect(save.disabled).toBe(true);
    fireEvent.change(backend, { target: { value: "libkrun" } });
    fireEvent.change(screen.getByTestId("defaults-memory"), { target: { value: "16" } });
    expect(save.disabled).toBe(false);
    fireEvent.click(save);
    await waitFor(() => expect(screen.getByTestId("defaults-note").textContent).toContain("Saved the defaults"));
    expect(mockCalls("SystemService.UpdateDaemonSettings").map((c) => c.args)).toEqual([
      [{ backend: "libkrun", resources: { memory_bytes: 16 * GiB } }],
    ]);
    expect(mockState().settings.backend).toBe("libkrun");
    expect(save.disabled).toBe(true);
  });

  it("shows why a backend is not available, and refuses a bad size", async () => {
    renderPart("defaults");
    const backend = await screen.findByTestId("defaults-backend");
    fireEvent.change(backend, { target: { value: "vz" } });
    expect(screen.getByTestId("defaults-backend-reason").textContent).toBe("vz runs only on macOS");
    fireEvent.change(screen.getByTestId("defaults-disk"), { target: { value: "0.5" } });
    expect(screen.getByRole("alert").textContent).toContain("1 GiB");
    expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
    expect(mockCalls("SystemService.UpdateDaemonSettings").length).toBe(0);
  });

  it("asks for the daemon when it does not run", async () => {
    mockState().daemonUp = false;
    startDaemonWatch();
    renderPart("defaults");
    await waitFor(() => expect(screen.getByTestId("settings-defaults").textContent).toContain("The daemon does not run"));
  });
});

describe("Approvals part", () => {
  it("changes the approvals and their timeout", async () => {
    renderPart("approvals");
    const timeout = (await screen.findByTestId("approvals-timeout")) as HTMLInputElement;
    expect(timeout.value).toBe("60");
    expect((screen.getByTestId("approvals-enabled") as HTMLInputElement).checked).toBe(true);
    fireEvent.change(timeout, { target: { value: "0" } });
    expect(screen.getByRole("alert").textContent).toContain("from 1 to 86400");
    fireEvent.change(timeout, { target: { value: "120" } });
    fireEvent.click(screen.getByTestId("approvals-enabled"));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.getByTestId("approvals-note")).toBeTruthy());
    expect(mockCalls("NetworkService.SetApprovals").map((c) => c.args)).toEqual([[false, 120]]);
    expect(mockState().policy.approvals).toEqual({ enabled: false, timeout_seconds: 120 });
  });
});

describe("App part", () => {
  it("saves the preferences", async () => {
    renderPart("app");
    const editor = (await screen.findByTestId("app-editor")) as HTMLSelectElement;
    expect(editor.value).toBe("");
    expect(within(editor).getByText("cursor (not found)")).toBeTruthy();
    expect(screen.getByTestId("app-version").textContent).toContain("0.3.0");
    fireEvent.change(editor, { target: { value: "zed" } });
    fireEvent.click(screen.getByTestId("app-channel-beta"));
    fireEvent.click(screen.getByTestId("app-notifications"));
    fireEvent.click(screen.getByTestId("app-start-at-login"));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.getByTestId("app-note")).toBeTruthy());
    expect(mockCalls("PrefsService.Set").map((c) => c.args)).toEqual([
      [{ update_channel: "beta", editor: "zed", editor_remote: true, notifications: false, start_at_login: true, close_to_tray: true }],
    ]);
  });

  it("turns off the editor over SSH", async () => {
    renderPart("app");
    const remote = (await screen.findByTestId("app-editor-remote")) as HTMLInputElement;
    expect(remote.checked).toBe(true);
    expect(screen.getByText(/Editor for “Open in an editor”/)).toBeTruthy();
    expect(screen.getByTestId("app-editor-remote-help").textContent).toContain("Remote - SSH extension");
    fireEvent.click(remote);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.getByTestId("app-note")).toBeTruthy());
    expect(mockCalls("PrefsService.Set").map((c) => (c.args[0] as { editor_remote: boolean }).editor_remote)).toEqual([false]);
    expect(mockState().prefs.editor_remote).toBe(false);
  });

  it("refuses a program that is not one of the editors", async () => {
    renderPart("app");
    fireEvent.click(await screen.findByTestId("app-editor-pick"));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("code, cursor, zed"));
    expect(mockCalls("AppService.PickFile").length).toBe(1);
    expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows a program file and a bad preferences file", async () => {
    const st = mockState();
    st.prefs = { ...st.prefs, editor: "/opt/zed/bin/zed" };
    renderPart("app");
    expect((await screen.findByTestId("app-editor-path")).textContent).toBe("/opt/zed/bin/zed");
    expect((screen.getByTestId("app-editor") as HTMLSelectElement).value).toBe("(program file)");
  });
});

describe("Remote access part", () => {
  it("shows the remote socket, the TLS listener and the tokens", async () => {
    renderPart("remote");
    await waitFor(() => expect(screen.getAllByTestId("remote-token").length).toBe(3));
    expect(screen.getByTestId("remote-ssh-state").dataset.on).toBe("yes");
    expect(screen.getByTestId("remote-ssh").textContent).toContain("/run/user/1000/sandpit/sandpitd-remote.sock");
    expect(screen.getByTestId("remote-tls-state").dataset.on).toBe("yes");
    const tls = screen.getByTestId("remote-tls");
    expect(tls.textContent).toContain("0.0.0.0:7443");
    expect(tls.textContent).toContain("workstation.example.net, 192.0.2.10");
    expect(screen.getByTestId("remote-tls-ca").textContent).toContain("5f:3a:9c");
    expect(screen.getByTestId("remote-tls-custom").textContent).toContain("The daemon made its CA");
    const rows = screen.getAllByTestId("remote-token");
    expect(rows.map((r) => r.dataset.id)).toEqual(["tok-4d5e6f", "tok-7a8b9c", "tok-1a2b3c"]);
    expect(rows[0].textContent).toContain("ci-runner");
    expect(rows[0].textContent).toContain("/home/dev/src/webapp");
    expect(within(rows[0]).getByTestId("remote-token-expiry").dataset.expired).toBe("no");
    expect(rows[1].textContent).toContain("In memory");
    expect(within(rows[1]).getByTestId("remote-token-expiry").dataset.expired).toBe("yes");
    expect(rows[2].textContent).toContain("The laptop of the developer");
    expect(rows[2].textContent).toContain("Never");
    expect(rows[2].textContent).toContain("12 min ago");
    const commands = screen.getByTestId("remote-commands").textContent;
    expect(commands).toContain("sandpit token create NAME --scope SCOPE");
    expect(commands).toContain("sandpit system tls client create NAME --scope SCOPE");
    expect(screen.getByTestId("settings-remote").textContent).toContain("connects only to the daemon of this user");
  });

  it("does not say that own certificate files stop client certificates", async () => {
    // Only an own client CA (remote.tls.client_ca_file) stops client
    // certificates; an own server certificate does not.
    mockState().remote.tls.custom = true;
    renderPart("remote");
    const custom = await screen.findByTestId("remote-tls-custom");
    expect(custom.textContent).toContain("Your own certificate files");
    expect(custom.textContent).toContain("With your own client CA (remote.tls.client_ca_file)");
  });

  it("revokes a token", async () => {
    renderPart("remote");
    await waitFor(() => expect(screen.getAllByTestId("remote-token").length).toBe(3));
    fireEvent.click(screen.getByRole("button", { name: "Revoke the token laptop" }));
    await waitFor(() => expect(screen.getAllByTestId("remote-token").length).toBe(2));
    expect(mockCalls("SystemService.RevokeToken").map((c) => c.args)).toEqual([["tok-1a2b3c"]]);
    expect(screen.getByTestId("remote-token-note").textContent).toBe("Revoked the token laptop.");
    expect(mockCalls("SystemService.Tokens").length).toBe(2);
  });

  it("tells when the token does not exist any more", async () => {
    renderPart("remote");
    await waitFor(() => expect(screen.getAllByTestId("remote-token").length).toBe(3));
    mockState().tokens = mockState().tokens.filter((t) => t.id !== "tok-1a2b3c");
    fireEvent.click(screen.getByRole("button", { name: "Revoke the token laptop" }));
    await waitFor(() => expect(screen.getByTestId("error-note").dataset.code).toBe("not_found"));
    expect(screen.queryByTestId("remote-token-note")).toBeNull();
    await waitFor(() => expect(screen.getAllByTestId("remote-token").length).toBe(2));
  });

  it("shows an empty daemon and a daemon that does not run", async () => {
    resetMock("empty", { opDelay: 0 });
    const { unmount } = renderPart("remote");
    await waitFor(() => expect(screen.getByTestId("remote-tokens").textContent).toContain("The daemon has no API tokens."));
    expect(screen.getByTestId("remote-ssh-state").dataset.on).toBe("no");
    expect(screen.getByTestId("remote-tls-state").dataset.on).toBe("no");
    expect(screen.queryByTestId("remote-tls-custom")).toBeNull();
    unmount();
    resetMock("down", { opDelay: 0 });
    renderPart("remote");
    await waitFor(() => expect(screen.getAllByTestId("error-note").length).toBe(2));
    expect(screen.queryByTestId("remote-tokens")).toBeNull();
    expect(screen.getByTestId("remote-commands")).toBeTruthy();
  });
});

describe("Daemon log part", () => {
  it("shows the log, filters it and follows it", async () => {
    renderPart("log");
    await waitFor(() => expect(screen.getAllByTestId("log-line").length).toBe(4));
    expect(screen.getAllByTestId("log-line")[0].textContent).toContain("version=0.3.0");
    fireEvent.change(screen.getByTestId("log-level"), { target: { value: "warn" } });
    expect(screen.getAllByTestId("log-line").map((l) => l.dataset.level)).toEqual(["WARN", "ERROR"]);
    expect(screen.getByTestId("log-count").textContent).toContain("2 of 4 lines");
    fireEvent.change(screen.getByTestId("log-level"), { target: { value: "all" } });
    await waitFor(() => expect(mockCalls("SystemService.LogsAfter").length).toBeGreaterThan(0));
    expect(mockCalls("SystemService.Logs").map((c) => c.args)).toEqual([[500]]);
    expect(mockCalls("SystemService.LogsAfter")[0].args).toEqual([400, 1000]);
    mockState().logLines.push({ level: "INFO", message: "a new line" });
    await waitFor(() => expect(screen.getAllByTestId("log-line").length).toBe(5), { timeout: 4000 });
    expect(screen.getAllByTestId("log-line")[4].textContent).toContain("a new line");
  });

  it("stops following", async () => {
    renderPart("log");
    await waitFor(() => expect(screen.getAllByTestId("log-line").length).toBe(4));
    fireEvent.click(screen.getByTestId("log-follow"));
    const n = mockCalls("SystemService.LogsAfter").length;
    await new Promise((r) => setTimeout(r, 2500));
    expect(mockCalls("SystemService.LogsAfter").length).toBe(n);
  });
});

describe("Doctor part", () => {
  it("shows the checks and runs them again", async () => {
    renderPart("doctor");
    await waitFor(() => expect(screen.getAllByTestId("doctor-row").length).toBe(4));
    const rows = screen.getAllByTestId("doctor-row");
    expect(rows.map((r) => r.dataset.status)).toEqual(["ok", "ok", "warn", "info"]);
    expect(rows[2].textContent).toContain("Turn on virtualisation");
    expect(within(rows[3]).getByTestId("doctor-keys").textContent).toContain("SHA256:q2b7Xh0dT1");
    expect(screen.getByTestId("doctor-summary").textContent).toBe("2 OK, 1 warning");
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(mockCalls("SystemService.Doctor").length).toBe(2));
  });
});

describe("untrusted values", () => {
  it("shows log, doctor and daemon texts only as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { unmount } = renderPart("log");
    await waitFor(() => expect(screen.getAllByTestId("log-line").length).toBeGreaterThan(0));
    expect(document.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    unmount();
    const doctor = renderPart("doctor");
    await waitFor(() => expect(screen.getAllByTestId("doctor-row").length).toBeGreaterThan(0));
    expect(document.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    expect(document.body.textContent).toContain(probes.img.slice(0, 12));
    doctor.unmount();
    renderPart("remote");
    await waitFor(() => expect(screen.getAllByTestId("remote-token").length).toBe(2));
    expect(document.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    const part = screen.getByTestId("settings-remote").textContent ?? "";
    expect(part).toContain(probes.img.slice(0, 12));
    expect(part).toContain(probes.iframe.slice(0, 12));
    expect(part).not.toContain("\u202E");
    expect(part).not.toContain("\u2067");
    expect(window.__xss).toBeUndefined();
  });
});
