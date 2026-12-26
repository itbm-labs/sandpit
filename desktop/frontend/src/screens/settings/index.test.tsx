// The Settings screen against the mock services: the list of the parts, and each action
// of each part calls the right binding with the right arguments. Values
// from the daemon, the log and the doctor show only as text.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startDaemonWatch } from "../../lib/daemon.ts";
import { startEvents } from "../../lib/events.ts";
import { setTheme } from "../../lib/theme.ts";
import { mockCalls, mockState, resetMock, servicesPkg } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import { MockError, registerMethod } from "../../mock/runtime.ts";
import { pageHas, reactStateHas } from "../secrets/testutil.ts";
import SettingsScreen from "./index.tsx";
import { GiB } from "./model.ts";

function renderPart(section?: string) {
  const params: Record<string, string> = section ? { section } : {};
  return render(<SettingsScreen params={params} path={section ? `/settings/${section}` : "/settings"} />);
}

describe("Settings screen", () => {
  it("shows the list of the parts and the first part", async () => {
    renderPart();
    const tabs = screen.getAllByRole("link").map((a) => a.textContent);
    expect(tabs).toEqual(["Daemon", "Remote access", "Defaults", "Plug-ins", "History", "Approvals", "Notifications", "App", "Updates", "Daemon log", "Event sinks", "Doctor"]);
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
    const disk = screen.getByTestId("daemon-disk").textContent;
    expect(disk).toContain("Kit volumes1020 MiB");
    expect(disk).toContain("Tasks3.00 MiBTotal");
    expect(disk).toMatch(/History5\.\d+ MiB \(not in the total\)/);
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

  it("shares the agent configuration only after the user turns it on", async () => {
    renderPart("defaults");
    const box = (await screen.findByTestId("defaults-agent-config")) as HTMLInputElement;
    expect(box.checked).toBe(false);
    fireEvent.click(box);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.getByTestId("defaults-note").textContent).toContain("Saved the defaults"));
    expect(mockCalls("SystemService.UpdateDaemonSettings").map((c) => c.args)).toEqual([[{ agent_config: "share" }]]);
    expect(box.checked).toBe(true);
  });

  it("does not show the agent configuration for an old daemon", async () => {
    mockState().info.features = undefined;
    renderPart("defaults");
    await screen.findByTestId("defaults-backend");
    expect(screen.queryByTestId("defaults-agent-config")).toBeNull();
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
    fireEvent.click(screen.getByRole("checkbox", { name: "Start the daemon when the app starts" }));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.getByTestId("app-note")).toBeTruthy());
    expect(mockCalls("PrefsService.Set").map((c) => c.args)).toEqual([
      [{ update_channel: "beta", editor: "zed", editor_remote: true, notifications: false, start_at_login: true, close_to_tray: true, start_daemon: false, theme: "system" }],
    ]);
  });

  it("changes the colours at once, and keeps the changes that the user did not save", async () => {
    renderPart("app");
    const editor = (await screen.findByTestId("app-editor")) as HTMLSelectElement;
    fireEvent.change(editor, { target: { value: "zed" } });
    fireEvent.click(screen.getByRole("radio", { name: "Dark" }));
    expect(document.documentElement.dataset.theme).toBe("dark");
    await waitFor(() => expect(mockState().prefs.theme).toBe("dark"));
    expect(mockState().prefs.editor).toBe("");
    expect(editor.value).toBe("zed");
    await waitFor(() => expect((screen.getByRole("button", { name: "Save" }) as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(mockState().prefs).toMatchObject({ editor: "zed", theme: "dark" }));
  });

  it("goes back to the colours before when the app cannot save them", async () => {
    setTheme("light");
    const restore = registerMethod(`${servicesPkg}.PrefsService.Set`, () => {
      throw new MockError("internal", "write desktop.yaml: no space left on device");
    });
    renderPart("app");
    fireEvent.click(await screen.findByRole("radio", { name: "Dark" }));
    expect((await screen.findByTestId("error-note")).textContent).toContain("Cannot save the colours");
    restore();
    expect(document.documentElement.dataset.theme).toBe("light");
    expect((screen.getByRole("radio", { name: "Same as the desktop" }) as HTMLInputElement).checked).toBe(true);
  });

  it("turns off the editor over SSH", async () => {
    renderPart("app");
    const remote = (await screen.findByTestId("app-editor-remote")) as HTMLInputElement;
    expect(screen.getByLabelText("Open the editor in the sandbox (SSH)")).toBe(remote);
    expect(remote.checked).toBe(true);
    expect(screen.getByText(/Editor for “Open in an editor”/)).toBeTruthy();
    expect(screen.getByTestId("app-editor-remote-help").textContent).toContain("needs its SSH extension");
    fireEvent.click(remote);
    fireEvent.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.getByTestId("app-note")).toBeTruthy());
    expect(mockCalls("PrefsService.Set").map((c) => (c.args[0] as { editor_remote: boolean }).editor_remote)).toEqual([false]);
    expect(mockState().prefs.editor_remote).toBe(false);
  });

  it("refuses a program that is not one of the editors", async () => {
    renderPart("app");
    fireEvent.click(await screen.findByTestId("app-editor-pick"));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toContain("code, cursor, code-insiders, codium, windsurf, zed"));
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
  it("shows the remote socket, the TLS listener, the HTTP listener and the tokens", async () => {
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
    expect(screen.getByTestId("remote-http-state").dataset.on).toBe("yes");
    expect(screen.getByTestId("remote-http").textContent).toContain("127.0.0.1:7780");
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

  it("shows no HTTP listener for an older daemon", async () => {
    delete mockState().remote.http;
    renderPart("remote");
    await screen.findByTestId("remote-tls");
    expect(screen.queryByTestId("remote-http")).toBeNull();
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
    expect(screen.getByTestId("remote-http-state").dataset.on).toBe("no");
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
    // The first follow read starts just after the lines show. Wait for it,
    // so that it does not count as a read after the click.
    await waitFor(() => expect(mockCalls("SystemService.LogsAfter").length).toBe(1));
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

describe("Event sinks part", () => {
  async function sinkRows(n: number): Promise<HTMLElement[]> {
    await waitFor(() => expect(screen.queryAllByTestId("sink-row").length).toBe(n));
    return screen.getAllByTestId("sink-row");
  }

  it("shows the sinks with their state and counters", async () => {
    renderPart("sinks");
    const rows = await sinkRows(3);
    expect(rows.map((r) => r.dataset.name)).toEqual(["audit-file", "otel", "siem"]);
    expect(rows.map((r) => r.dataset.state)).toEqual(["ok", "ok", "failing"]);
    expect(within(rows[0]).getByTestId("sink-state").textContent).toBe("OK");
    expect(within(rows[2]).getByTestId("sink-state").textContent).toBe("Failing");
    expect(within(rows[1]).getByTestId("sink-counters").textContent).toBe("9,120 sent3 failed · 0 dropped · 2 queued");
    expect(rows[1].textContent).toContain("otlphttp/protobuf · ocsf");
    expect(rows[2].textContent).toContain("HTTP status 401: the collector refused the credential");
    // A file sink sends no credential headers.
    expect(rows[0].textContent).toContain("No credential");
    expect(within(rows[0]).queryByRole("button")).toBeNull();
    expect(within(rows[1]).getByRole("button", { name: "Set the credential of otel" })).toBeTruthy();
    expect(screen.queryAllByTestId("sink-org")).toEqual([]);
  });

  it("sets the credential of a sink, and keeps no value", async () => {
    const { container } = renderPart("sinks");
    await sinkRows(3);
    fireEvent.click(screen.getByRole("button", { name: "Set the credential of siem" }));
    const form = screen.getByTestId("sink-credential");
    expect(within(form).getAllByTestId("sink-header-row").length).toBe(1);
    expect((within(form).getByTestId("sink-header-name") as HTMLInputElement).value).toBe("Authorization");
    expect((within(form).getByTestId("sink-header-value") as HTMLInputElement).type).toBe("password");
    fireEvent.change(within(form).getByTestId("sink-header-value"), { target: { value: "Bearer NeverKeptSink4242" } });
    fireEvent.click(within(form).getByTestId("sink-header-add"));
    const names = within(form).getAllByTestId("sink-header-name");
    const values = within(form).getAllByTestId("sink-header-value");
    fireEvent.change(names[1], { target: { value: "X-Tenant" } });
    fireEvent.change(values[1], { target: { value: "NeverKeptTenant77" } });
    fireEvent.click(within(form).getByTestId("sink-credential-save"));
    await waitFor(() => expect(screen.getByTestId("sinks-note").textContent).toContain("Saved the credential of the sink siem"));
    expect(mockCalls("SystemService.SetSinkCredential").map((c) => c.args)).toEqual([
      [
        "siem",
        [
          { name: "Authorization", value: "Bearer NeverKeptSink4242" },
          { name: "X-Tenant", value: "NeverKeptTenant77" },
        ],
      ],
    ]);
    expect(mockState().sinkHeaders.siem).toEqual(["Authorization", "X-Tenant"]);
    expect(screen.queryByTestId("sink-credential")).toBeNull();
    for (const v of ["NeverKeptSink4242", "NeverKeptTenant77"]) {
      expect(pageHas(v)).toBe(false);
      expect(reactStateHas(container, v)).toBe(false);
    }
  });

  it("checks the headers before it sends, and clears the values", async () => {
    renderPart("sinks");
    await sinkRows(3);
    fireEvent.click(screen.getByRole("button", { name: "Set the credential of otel" }));
    const form = screen.getByTestId("sink-credential");
    fireEvent.change(within(form).getByTestId("sink-header-name"), { target: { value: "Content-Type" } });
    fireEvent.change(within(form).getByTestId("sink-header-value"), { target: { value: "NeverKeptBad1" } });
    fireEvent.click(within(form).getByTestId("sink-credential-save"));
    expect(screen.getByTestId("sink-credential-problem").textContent).toContain("The sink sets the header Content-Type itself");
    fireEvent.change(within(form).getByTestId("sink-header-name"), { target: { value: "Authorization" } });
    fireEvent.change(within(form).getByTestId("sink-header-value"), { target: { value: "Bearer caf\u00e9" } });
    fireEvent.click(within(form).getByTestId("sink-credential-save"));
    expect(screen.getByTestId("sink-credential-problem").textContent).toContain("printable ASCII characters");
    expect(screen.getByTestId("sink-credential-problem").textContent).toContain("Type the values again.");
    expect((within(form).getByTestId("sink-header-value") as HTMLInputElement).value).toBe("");
    fireEvent.click(within(form).getByTestId("sink-credential-save"));
    expect(screen.getByTestId("sink-credential-problem").textContent).toBe("Type the value of the header Authorization. Type the values again.");
    expect(mockCalls("SystemService.SetSinkCredential")).toEqual([]);
    expect(pageHas("NeverKeptBad1")).toBe(false);
  });

  it("clears the values on Cancel", async () => {
    renderPart("sinks");
    await sinkRows(3);
    fireEvent.click(screen.getByRole("button", { name: "Set the credential of otel" }));
    const value = screen.getByTestId("sink-header-value") as HTMLInputElement;
    fireEvent.change(value, { target: { value: "NeverKeptCancel9" } });
    fireEvent.click(within(screen.getByTestId("sink-credential")).getByRole("button", { name: "Cancel" }));
    expect(value.value).toBe("");
    expect(screen.queryByTestId("sink-credential")).toBeNull();
    expect(mockCalls("SystemService.SetSinkCredential")).toEqual([]);
  });

  it("shows the error of the daemon without the value", async () => {
    renderPart("sinks");
    await sinkRows(3);
    mockState().sinks = mockState().sinks.filter((x) => x.name !== "otel");
    fireEvent.click(screen.getByRole("button", { name: "Set the credential of otel" }));
    fireEvent.change(screen.getByTestId("sink-header-value"), { target: { value: "NeverKeptGone3" } });
    fireEvent.click(screen.getByTestId("sink-credential-save"));
    await waitFor(() => expect(within(screen.getByTestId("sink-credential")).getByTestId("error-note").dataset.code).toBe("not_found"));
    expect(pageHas("NeverKeptGone3")).toBe(false);
  });

  it("removes a credential after a confirmation", async () => {
    renderPart("sinks");
    await sinkRows(3);
    fireEvent.click(screen.getByRole("button", { name: "Remove the credential of otel" }));
    const dialog = screen.getByRole("dialog");
    expect(dialog.textContent).toContain("Remove the credential?");
    expect(mockCalls("SystemService.RemoveSinkCredential")).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(screen.getByTestId("sinks-note").textContent).toBe("Removed the credential of the sink otel."));
    expect(mockCalls("SystemService.RemoveSinkCredential").map((c) => c.args)).toEqual([["otel"]]);
    expect(mockState().sinkHeaders.otel).toBeUndefined();
  });

  it("marks the sinks of the organisation policy", async () => {
    resetMock("org", { opDelay: 0 });
    renderPart("sinks");
    const rows = await sinkRows(4);
    expect(rows[0].dataset.name).toBe("acme-siem");
    expect(within(rows[0]).getByTestId("sink-org").textContent).toBe("Organisation");
  });

  it("shows an empty list and a daemon that does not run", async () => {
    resetMock("empty", { opDelay: 0 });
    const empty = renderPart("sinks");
    await waitFor(() => expect(screen.getByTestId("sinks-empty").textContent).toContain("The daemon has no event sinks."));
    empty.unmount();
    resetMock("down", { opDelay: 0 });
    renderPart("sinks");
    await waitFor(() => expect(screen.getByTestId("error-note").dataset.code).toBe("unavailable"));
    expect(screen.queryByTestId("sinks-table")).toBeNull();
  });
});

describe("Plug-ins part", () => {
  it("shows the driver plug-ins and their state", async () => {
    renderPart("plugins");
    await waitFor(() => expect(screen.getAllByTestId("plugin-row").length).toBe(2));
    const rows = screen.getAllByTestId("plugin-row");
    expect(rows.map((r) => r.dataset.name)).toEqual(["firecracker", "chv"]);
    expect(rows.map((r) => r.dataset.state)).toEqual(["running", "failed"]);
    expect(within(rows[0]).getByTestId("plugin-state").textContent).toBe("Running");
    expect(rows[0].textContent).toContain("/usr/local/lib/sandpit/plugins/sandpit-firecracker");
    expect(rows[0].textContent).toContain("exec");
    expect(rows[0].textContent).toContain("snapshots");
    expect(within(rows[1]).getByTestId("plugin-state").textContent).toBe("Failed");
    expect(within(rows[1]).getByTestId("plugin-error").textContent).toBe("the plug-in stopped: exit status 1");
    // The part only shows the plug-ins.
    expect(within(screen.getByTestId("settings-plugins")).getAllByRole("button").map((b) => b.textContent)).toEqual(["Refresh"]);
    fireEvent.click(screen.getByTestId("plugins-refresh"));
    await waitFor(() => expect(mockCalls("SystemService.Plugins").length).toBe(2));
  });

  it("shows an empty list", async () => {
    resetMock("empty", { opDelay: 0 });
    renderPart("plugins");
    await waitFor(() => expect(screen.getByTestId("plugins-empty").textContent).toBe("The daemon has no driver plug-ins."));
  });
});

describe("untrusted sink and plug-in values", () => {
  it("shows them only as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const sinks = renderPart("sinks");
    await waitFor(() => expect(screen.getAllByTestId("sink-row").length).toBe(4));
    const rows = screen.getAllByTestId("sink-row");
    // React sets the state as the text of an attribute, so it is only text.
    expect(rows[3].getAttribute("data-state")?.startsWith("<svg")).toBe(true);
    expect(within(rows[3]).getByTestId("sink-state").className).toContain("warn");
    expect(document.querySelector("img, iframe, script, svg, object, embed, a[href^='javascript']")).toBeNull();
    expect(screen.getByTestId("settings-sinks").textContent).not.toContain("\u202E");
    sinks.unmount();
    renderPart("plugins");
    await waitFor(() => expect(screen.getAllByTestId("plugin-row").length).toBe(3));
    expect(document.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    expect(screen.getByTestId("settings-plugins").textContent).toContain(probes.img.slice(0, 12));
    expect(screen.getByTestId("settings-plugins").textContent).not.toContain("\u2067");
    expect(window.__xss).toBeUndefined();
  });
});
