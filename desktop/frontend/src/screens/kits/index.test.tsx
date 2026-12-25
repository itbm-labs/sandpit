// The Kits screen against the mock services: each action calls the right binding with the right arguments, an argument
// value never shows, and kit data shows only as text.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startEvents } from "../../lib/events.ts";
import { KitTypePrefix } from "../../lib/kits.ts";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import KitsScreen from "./index.tsx";
import { KitInspectPanel } from "./KitInspect.tsx";

const node = "ghcr.io/acme/kits/node-tools:1.4";
const docker = "ghcr.io/acme/kits/docker:2";
const gh = "ghcr.io/acme/kits/gh-cli:1";

function renderScreen() {
  return render(<KitsScreen />);
}

async function loaded(n = 3): Promise<void> {
  await waitFor(() => expect(screen.getAllByTestId("kit-row").length).toBe(n));
}

function kitRow(ref: string): HTMLElement {
  const el = screen.getAllByTestId("kit-row").find((r) => r.dataset.ref === ref);
  if (!el) {
    throw new Error(`no row ${ref}`);
  }
  return el;
}

function panel(): HTMLElement {
  return screen.getByTestId("kit-inspect");
}

function noteText(): string {
  return screen.getByTestId("kits-note").querySelector("p")?.textContent ?? "";
}

function confirm(label: string): void {
  fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: label }));
}

describe("Kits screen", () => {
  it("lists the kits, grants, volumes and host folders", async () => {
    renderScreen();
    await loaded();
    expect(screen.getByTestId("screen-kits")).toBeTruthy();
    expect(screen.getByText("3 kits, 1 grant, 2 volumes")).toBeTruthy();
    expect(screen.getByRole("heading", { level: 1 }).textContent).toBe("Kits");
    expect(within(kitRow(node)).getByText("Node tools")).toBeTruthy();
    expect(within(kitRow(node)).getByText("volume@1, network-policy@2, lifecycle@1")).toBeTruthy();
    // A kit that a sandbox uses cannot be removed.
    expect((within(kitRow(node)).getByRole("button", { name: `Remove ${node}` }) as HTMLButtonElement).disabled).toBe(true);
    expect((within(kitRow(gh)).getByRole("button", { name: `Remove ${gh}` }) as HTMLButtonElement).disabled).toBe(false);
    const grant = screen.getByTestId("grant-row");
    const names = (row: HTMLElement) => within(row).getAllByTestId("ref-name").map((e) => e.textContent);
    expect(names(kitRow(node))).toEqual(["node-tools:1.4ghcr.io/acme/kits"]);
    // The grant has a line for each kit, and each one starts with its name.
    expect(names(grant)).toEqual(["docker@a91f03d4c2b7ghcr.io/acme/kits", "node-tools@4b8e2f1c9a7dghcr.io/acme/kits"]);
    expect(grant.textContent).toContain("port@1");
    expect(Array.from(grant.querySelectorAll("li"), (li) => li.textContent)).toEqual([
      "network.runtime.allow: registry.npmjs.org:443",
      "privileged: true",
      "storage: /home/agent/.npm, /var/lib/docker",
    ]);
    const volumes = screen.getAllByTestId("volume-row");
    expect(volumes).toHaveLength(2);
    expect((within(volumes[0]).getByRole("button", { name: "Remove the volume 0123456789abcdef" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getAllByTestId("mount-row")[0].textContent).toContain("/home/agent/.config/gh");
    expect(names(screen.getAllByTestId("mount-row")[0])).toEqual(["gh-clighcr.io/acme/kits"]);
    expect(screen.getByTestId("kit-builds-empty")).toBeTruthy();
    expect(mockCalls("KitService.Volumes").map((c) => c.args)).toEqual([[""]]);
    expect(mockCalls("KitService.HostMounts").map((c) => c.args)).toEqual([[""]]);
  });

  it("shows the empty lists", async () => {
    resetMock("empty", { opDelay: 0 });
    renderScreen();
    await waitFor(() => expect(screen.getByTestId("kits-empty").textContent).toContain("There are no kits"));
    expect(screen.getByTestId("grants-empty")).toBeTruthy();
    expect(screen.getByTestId("volumes-empty")).toBeTruthy();
    expect(screen.getByTestId("mounts-empty")).toBeTruthy();
  });

  it("inspects a kit, turns off an optional capability and stores a grant", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(kitRow(gh)).getByRole("button", { name: `Inspect ${gh}` }));
    await waitFor(() => expect(within(panel()).getAllByTestId("kit-widening")).toHaveLength(2));
    expect(mockCalls("KitService.Inspect").map((c) => c.args)).toEqual([[{ kits: [{ ref: gh }], reject_capabilities: [] }]]);
    expect(within(panel()).getAllByTestId("kit-widening").map((w) => w.textContent)).toEqual([
      "credential (credential@1): GitHub token",
      "open-url (open-url@1): browser",
    ]);
    expect(within(panel()).getByTestId("kit-inspect-surface").textContent).toContain("credential@1: GitHub token");
    // Turn off the optional open-url@1.
    const openURL = `${KitTypePrefix}open-url@1`;
    const box = within(panel()).getByTestId("kit-optional-box") as HTMLInputElement;
    expect(box.checked).toBe(true);
    fireEvent.click(box);
    await waitFor(() => expect(within(panel()).getAllByTestId("kit-widening")).toHaveLength(1));
    expect(mockCalls("KitService.Inspect")[1].args).toEqual([{ kits: [{ ref: gh }], reject_capabilities: [openURL] }]);
    expect(within(within(panel()).getByTestId("kit-inspect-capabilities")).getByText("Turned off")).toBeTruthy();
    expect((within(panel()).getByTestId("kit-optional-box") as HTMLInputElement).checked).toBe(false);
    // Store a grant after a confirmation.
    fireEvent.click(within(panel()).getByTestId("kit-grant-button"));
    expect(mockCalls("KitService.Grant")).toHaveLength(0);
    confirm("Store the grant");
    await waitFor(() => expect(screen.getAllByTestId("grant-row")).toHaveLength(2));
    expect(mockCalls("KitService.Grant").map((c) => c.args)).toEqual([
      [{ kits: [{ ref: gh }], accept: [`${KitTypePrefix}credential@1`], reject_capabilities: [openURL] }],
    ]);
    expect(noteText()).toBe("Stored a grant for the kits.");
    // The panel inspects again: the grant covers the kit now.
    await waitFor(() => expect(within(panel()).getByTestId("kit-inspect-covered")).toBeTruthy());
    fireEvent.click(within(panel()).getByRole("button", { name: "Close" }));
    expect(screen.queryByTestId("kit-inspect")).toBeNull();
  });

  it("inspects a composition with arguments and never shows a value", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Inspect kits" }));
    const dialog = screen.getByTestId("kit-inspect-dialog");
    const input = within(dialog).getByTestId("kit-inspect-input");
    fireEvent.change(input, { target: { value: `${node},A=1,A=2` } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Inspect" }));
    expect(within(dialog).getByRole("alert").textContent).toBe("Line 1: The argument A is there two times.");
    fireEvent.change(input, { target: { value: `${node}\n\n${docker},VERSION=27,TOKEN=hunter2-secret\n` } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Inspect" }));
    await waitFor(() => expect(screen.queryByTestId("kit-inspect-dialog")).toBeNull());
    expect(mockCalls("KitService.Inspect").map((c) => c.args)).toEqual([
      [{ kits: [{ ref: node }, { ref: docker, args: { VERSION: "27", TOKEN: "hunter2-secret" } }], reject_capabilities: [] }],
    ]);
    // The stored grant turned off port@1: that is the only new permission.
    await waitFor(() => expect(within(panel()).getAllByTestId("kit-widening")).toHaveLength(1));
    expect(within(panel()).getByTestId("kit-widening").textContent).toBe("port (port@1): registry port");
    expect(within(panel()).getByTestId("kit-inspect-refs").textContent).toContain(`${docker} (arguments: TOKEN, VERSION)`);
    expect(document.body.textContent).not.toContain("hunter2");
    // Turn off port@1: the grant covers the composition.
    fireEvent.click(within(panel()).getByTestId("kit-optional-box"));
    await waitFor(() => expect(within(panel()).getByTestId("kit-inspect-covered")).toBeTruthy());
    // "Change the kits" opens the dialog with the kit lines.
    fireEvent.click(within(panel()).getByRole("button", { name: "Change the kits" }));
    const again = screen.getByTestId("kit-inspect-dialog");
    expect((within(again).getByTestId("kit-inspect-input") as HTMLTextAreaElement).value).toBe(`${node}\n${docker},TOKEN=hunter2-secret,VERSION=27`);
  });

  it("shows the error of an inspection", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Inspect kits" }));
    const dialog = screen.getByTestId("kit-inspect-dialog");
    fireEvent.change(within(dialog).getByTestId("kit-inspect-input"), { target: { value: "ghcr.io/acme/kits/missing:1" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Inspect" }));
    await waitFor(() => expect(within(panel()).getByTestId("error-note").dataset.code).toBe("not_found"));
    expect(within(panel()).getByTestId("error-note").textContent).toContain("Cannot inspect the kits");
    expect(screen.queryByTestId("kit-grant-button")).toBeNull();
  });

  it("removes a kit after a confirmation", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(kitRow(gh)).getByRole("button", { name: `Remove ${gh}` }));
    expect(mockCalls("KitService.Remove")).toHaveLength(0);
    confirm("Remove");
    await loaded(2);
    expect(mockCalls("KitService.Remove").map((c) => c.args)).toEqual([["kit-3"]]);
    expect(noteText()).toBe(`Removed the kit ${gh}.`);
  });

  it("revokes a grant", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Revoke the grant grant-1" }));
    confirm("Revoke");
    await waitFor(() => expect(screen.getByTestId("grants-empty")).toBeTruthy());
    expect(mockCalls("KitService.Revoke").map((c) => c.args)).toEqual([["grant-1"]]);
    expect(noteText()).toBe("Revoked the grant.");
  });

  it("removes a volume and a host folder", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Remove the volume fedcba9876543210" }));
    confirm("Remove");
    await waitFor(() => expect(screen.getAllByTestId("volume-row")).toHaveLength(1));
    expect(mockCalls("KitService.RemoveVolume").map((c) => c.args)).toEqual([["fedcba9876543210", "old-builder"]]);
    expect(noteText()).toBe("Removed the volume fedcba9876543210 of old-builder.");
    fireEvent.click(screen.getByRole("button", { name: "Remove the host folder /home/agent/.config/gh" }));
    confirm("Remove");
    await waitFor(() => expect(screen.getByTestId("mounts-empty")).toBeTruthy());
    expect(mockCalls("KitService.RemoveHostMount").map((c) => c.args)).toEqual([["hm-1"]]);
  });

  it("shows the error of a remove that the daemon refuses", async () => {
    renderScreen();
    await loaded();
    // The volume is in use now, but the list does not know it yet.
    mockState().volumes[1].in_use = true;
    fireEvent.click(screen.getByRole("button", { name: "Remove the volume fedcba9876543210" }));
    confirm("Remove");
    await waitFor(() => expect(screen.getByTestId("error-note").dataset.code).toBe("conflict"));
    expect(screen.getByTestId("error-note").textContent).toContain("Cannot remove the volume");
  });

  it("pulls a kit and shows its progress", async () => {
    resetMock("demo", { opDelay: 400 });
    startEvents();
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Pull a kit" }));
    const dialog = screen.getByTestId("kit-pull-dialog");
    fireEvent.change(within(dialog).getByTestId("kit-pull-ref"), { target: { value: "bad ref" } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Pull" }));
    expect(within(dialog).getByRole("alert")).toBeTruthy();
    expect(mockCalls("KitService.Pull")).toHaveLength(0);
    fireEvent.change(within(dialog).getByTestId("kit-pull-ref"), { target: { value: "  ghcr.io/acme/kits/rust:1 " } });
    fireEvent.click(within(dialog).getByRole("button", { name: "Pull" }));
    await waitFor(() => expect(screen.queryByTestId("kit-pull-dialog")).toBeNull());
    expect(mockCalls("KitService.Pull").map((c) => c.args)).toEqual([["ghcr.io/acme/kits/rust:1"]]);
    expect(screen.getByTestId("kit-op").textContent).toContain("ghcr.io/acme/kits/rust:1");
    await waitFor(() => expect(screen.getAllByTestId("kit-row")).toHaveLength(4), { timeout: 3000 });
    await waitFor(() => expect(screen.queryByTestId("kit-op")).toBeNull());
    expect(noteText()).toBe("Pulled the kit ghcr.io/acme/kits/rust:1.");
  });

  it("builds a kit and shows the output, with no argument value", async () => {
    startEvents();
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Build a kit" }));
    const dialog = screen.getByTestId("kit-build-dialog");
    const build = within(dialog).getByRole("button", { name: "Build" }) as HTMLButtonElement;
    expect(build.disabled).toBe(true);
    fireEvent.click(within(dialog).getByTestId("kit-build-pick-folder"));
    await waitFor(() => expect(within(dialog).getByTestId("kit-build-folder").textContent).toBe("/home/dev/src/new-project"));
    fireEvent.change(within(dialog).getByTestId("kit-build-tag"), { target: { value: "my-kit:1" } });
    fireEvent.change(within(dialog).getByTestId("kit-build-args"), { target: { value: "BUILDKIT_X=1" } });
    expect(build.disabled).toBe(true);
    expect(within(dialog).getByRole("alert").textContent).toContain("BUILDKIT_");
    fireEvent.change(within(dialog).getByTestId("kit-build-args"), { target: { value: "VERSION=1\nTOKEN=hunter2-secret\n" } });
    fireEvent.click(within(dialog).getByTestId("kit-build-no-cache"));
    expect(build.disabled).toBe(false);
    fireEvent.click(build);
    await waitFor(() => expect(screen.queryByTestId("kit-build-dialog")).toBeNull());
    expect(mockCalls("AppService.PickFolder").map((c) => c.args)).toEqual([["Select the kit folder"]]);
    expect(mockCalls("KitService.Build").map((c) => c.args)).toEqual([
      [{ folder: "/home/dev/src/new-project", tag: "my-kit:1", build_args: ["VERSION=1", "TOKEN=hunter2-secret"], no_cache: true }],
    ]);
    const out = screen.getByTestId("build-log");
    await waitFor(() => expect(within(out).getByTestId("build-log-text").textContent).toContain("Built my-kit:1"), { timeout: 3000 });
    expect(within(out).getByTestId("build-log-text").textContent).toBe(
      ["Reading the kit descriptor", "Building the kit image", "Checking the kit layout", "Built my-kit:1"].join("\n"),
    );
    await waitFor(() => expect(screen.getByTestId("kit-build-row").dataset.state).toBe("succeeded"));
    // The build adds the kit, and the list loads again.
    await waitFor(() => expect(screen.getAllByTestId("kit-row")).toHaveLength(4));
    expect(document.body.textContent).not.toContain("hunter2");
  });

  it("cancels a kit build", async () => {
    startEvents();
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Build a kit" }));
    const dialog = screen.getByTestId("kit-build-dialog");
    fireEvent.click(within(dialog).getByTestId("kit-build-pick-file"));
    await waitFor(() => expect(within(dialog).getByTestId("kit-build-folder").textContent).toBe("/home/dev/src/new-project/Dockerfile"));
    fireEvent.click(within(dialog).getByRole("button", { name: "Build" }));
    await waitFor(() => expect(screen.getByTestId("kit-build-row").dataset.state).toBe("running"));
    fireEvent.click(screen.getByRole("button", { name: "Cancel the build of /home/dev/src/new-project/Dockerfile" }));
    await waitFor(() => expect(screen.getByTestId("kit-build-row").dataset.state).toBe("cancelled"));
    expect(mockCalls("KitService.CancelBuild")).toHaveLength(1);
  });

  it("shows the probes as text", async () => {
    resetMock("xss", { opDelay: 0 });
    renderScreen();
    await loaded();
    const text = screen.getByTestId("screen-kits").textContent ?? "";
    expect(text).toContain(probes.img.slice(0, 20));
    expect(text).toContain(probes.iframe.slice(0, 20));
    fireEvent.click(within(screen.getAllByTestId("kit-row")[0]).getByRole("button", { name: /^Inspect / }));
    await waitFor(() => expect(within(panel()).getByTestId("kit-inspect-capabilities")).toBeTruthy());
    expect(document.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    expect(window.__xss).toBeUndefined();
  });

  it("shows the error when the daemon does not answer", async () => {
    renderScreen();
    await loaded();
    mockState().daemonUp = false;
    fireEvent.click(within(kitRow(gh)).getByRole("button", { name: `Inspect ${gh}` }));
    await waitFor(() => expect(within(panel()).getByTestId("error-note").dataset.code).toBe("unavailable"));
    expect(within(panel()).getByTestId("error-note").textContent).toContain("Cannot inspect the kits");
  });
});

describe("KitInspectPanel", () => {
  it("counts the rows that it does not show", () => {
    const surface = Array.from({ length: 300 }, (_, i) => `network: host-${i}.example.com`);
    const noop = () => {};
    render(
      <KitInspectPanel
        kits={[{ ref: node }]}
        inspection={{ kits: [], capabilities: [], widenings: [], unsupported: [], warnings: [], surface, more: 2 }}
        loading={false}
        error={null}
        off={[]}
        offline={false}
        onToggle={noop}
        onGrant={noop}
        onEdit={noop}
        onClose={noop}
      />,
    );
    expect(within(screen.getByTestId("kit-inspect-surface")).getAllByRole("listitem").length).toBe(256);
    expect(screen.getByTestId("kit-inspect-more").textContent).toContain("46 more entries are not shown");
  });
});
