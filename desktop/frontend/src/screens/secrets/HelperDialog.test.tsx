// The "Use a credential helper" dialog of the Secrets screen against the
// mock services: it links a service, a custom secret or a new custom
// secret to a key of a helper, it lists the keys of a helper, and a
// secret of a helper takes no value.

import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { mockCalls, mockState, resetMock } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import SecretsScreen from "./index.tsx";
import { HelperValueBlock } from "./model.ts";

function renderScreen() {
  return render(<SecretsScreen />);
}

async function loaded(): Promise<void> {
  await waitFor(() => expect(screen.getAllByTestId("service-row").length).toBe(3));
}

function serviceRow(name: string): HTMLElement {
  const el = screen.getAllByTestId("service-row").find((r) => r.dataset.name === name);
  if (!el) {
    throw new Error(`no row ${name}`);
  }
  return el;
}

function customRow(name: string): HTMLElement {
  const el = screen.getAllByTestId("custom-row").find((r) => r.dataset.name === name);
  if (!el) {
    throw new Error(`no custom row ${name}`);
  }
  return el;
}

/** helpersLoaded waits for the helper list of the dialog. */
async function helpersLoaded(dialog: HTMLElement, names: string[]): Promise<void> {
  await waitFor(() =>
    expect(Array.from((within(dialog).getByTestId("helper-name") as HTMLSelectElement).options).map((o) => o.value)).toEqual(names),
  );
}

describe("Use a credential helper", () => {
  it("links a service to a key of the first helper", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("github")).getByRole("button", { name: "Use a helper for github" }));
    const dialog = screen.getByTestId("helper-dialog");
    expect(within(dialog).getByTestId("helper-target").textContent).toContain("github");
    expect(within(dialog).queryByTestId("helper-secret")).toBeNull();
    await helpersLoaded(dialog, ["1password", "pass", "vault"]);
    expect(dialog.textContent).toContain("/usr/local/bin/sandpit-credential-1password");
    fireEvent.change(within(dialog).getByTestId("helper-key"), { target: { value: "op://Work/GitHub/token" } });
    fireEvent.click(within(dialog).getByTestId("helper-save"));
    await waitFor(() => expect(screen.queryByTestId("helper-dialog")).toBeNull());
    expect(mockCalls("SecretService.UseHelper").map((c) => c.args)).toEqual([
      ["global", "github", { helper: "1password", key: "op://Work/GitHub/token" }],
    ]);
    expect(screen.getByTestId("secrets-note").textContent).toContain("The secret github now gets its value from the helper 1password. Scope: All sandboxes.");
    await waitFor(() => expect(within(serviceRow("github")).getByTestId("helper-badge").textContent).toContain("1password"));
    const set = within(serviceRow("github")).getByRole("button", { name: "Set key of github" }) as HTMLButtonElement;
    expect(set.disabled).toBe(true);
    expect(set.title).toBe(HelperValueBlock);
  });

  it("tells why the daemon does not run a helper", async () => {
    const why = "the group or other users can write to the helper program /opt/sandpit-credential-bad (mode 0775)";
    mockState().helpers = [
      { name: "bad", path: "/opt/sandpit-credential-bad", problem: why },
      { name: "pass", path: "/opt/sandpit-credential-pass", version: "1.0" },
    ];
    renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("github")).getByRole("button", { name: "Use a helper for github" }));
    const dialog = screen.getByTestId("helper-dialog");
    await helpersLoaded(dialog, ["bad", "pass"]);
    expect(within(dialog).getByTestId("helper-problem").textContent).toBe(`The daemon does not run this helper: ${why}`);
    fireEvent.change(within(dialog).getByTestId("helper-name"), { target: { value: "pass" } });
    expect(within(dialog).queryByTestId("helper-problem")).toBeNull();
  });

  it("makes a new custom secret with a key from the list of the helper", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByTestId("use-helper"));
    const dialog = screen.getByTestId("helper-dialog");
    await helpersLoaded(dialog, ["1password", "pass", "vault"]);
    fireEvent.change(within(dialog).getByTestId("helper-secret"), { target: { value: "new" } });
    const fields = within(dialog).getByTestId("helper-new");
    fireEvent.change(within(fields).getByLabelText("Name"), { target: { value: "jira" } });
    fireEvent.change(within(fields).getByLabelText("Host"), { target: { value: "jira.example.com" } });
    fireEvent.change(within(fields).getByLabelText("Variables"), { target: { value: "JIRA_TOKEN" } });
    fireEvent.change(within(dialog).getByTestId("helper-name"), { target: { value: "vault" } });
    fireEvent.click(within(dialog).getByTestId("helper-list-keys"));
    await waitFor(() => expect(within(dialog).getAllByTestId("helper-key-item").length).toBe(2));
    expect(mockCalls("SecretService.HelperKeys").map((c) => c.args)).toEqual([["vault"]]);
    const item = within(dialog).getAllByTestId("helper-key-item")[1];
    expect(item.textContent).toContain("Jira token");
    fireEvent.click(item);
    expect((within(dialog).getByTestId("helper-key") as HTMLInputElement).value).toBe("secret/data/jira#token");
    fireEvent.change(within(dialog).getByTestId("helper-cache"), { target: { value: "300" } });
    fireEvent.click(within(dialog).getByTestId("helper-save"));
    await waitFor(() => expect(screen.queryByTestId("helper-dialog")).toBeNull());
    expect(mockCalls("SecretService.SetCustomHelper").map((c) => c.args)).toEqual([
      ["global", "jira", { host: "jira.example.com", env: ["JIRA_TOKEN"] }, { helper: "vault", key: "secret/data/jira#token", cache_seconds: 300 }],
    ]);
    expect(mockCalls("SecretService.UseHelper")).toEqual([]);
    await waitFor(() => expect(within(customRow("jira")).getByTestId("helper-badge").textContent).toContain("vault"));
    const change = within(customRow("jira")).getByRole("button", { name: "Change the value of jira" }) as HTMLButtonElement;
    expect(change.disabled).toBe(true);
  });

  it("links a custom secret that exists", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(customRow("internal-api")).getByRole("button", { name: "Use a helper for internal-api" }));
    const dialog = screen.getByTestId("helper-dialog");
    await helpersLoaded(dialog, ["1password", "pass", "vault"]);
    // The scope of the secret is fixed.
    expect(within(dialog).queryByLabelText("Scope")).toBeNull();
    fireEvent.change(within(dialog).getByTestId("helper-name"), { target: { value: "pass" } });
    fireEvent.change(within(dialog).getByTestId("helper-key"), { target: { value: "work/internal" } });
    fireEvent.click(within(dialog).getByTestId("helper-save"));
    await waitFor(() => expect(screen.queryByTestId("helper-dialog")).toBeNull());
    expect(mockCalls("SecretService.UseHelper").map((c) => c.args)).toEqual([["global", "internal-api", { helper: "pass", key: "work/internal" }]]);
  });

  it("tells when a helper cannot list its keys", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("anthropic")).getByRole("button", { name: "Use a helper for anthropic" }));
    const dialog = screen.getByTestId("helper-dialog");
    await helpersLoaded(dialog, ["1password", "pass", "vault"]);
    fireEvent.click(within(dialog).getByTestId("helper-list-keys"));
    const box = await within(dialog).findByTestId("helper-keys-error");
    expect(within(box).getByTestId("error-note").dataset.code).toBe("invalid_argument");
    expect(box.textContent).toContain("The helper cannot list its keys");
    expect(box.textContent).toContain("Type the key in the field.");
    expect(within(dialog).queryByTestId("helper-keys")).toBeNull();
  });

  it("checks the key and the cache time before it sends", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("github")).getByRole("button", { name: "Use a helper for github" }));
    const dialog = screen.getByTestId("helper-dialog");
    await helpersLoaded(dialog, ["1password", "pass", "vault"]);
    fireEvent.click(within(dialog).getByTestId("helper-save"));
    expect(within(dialog).getByTestId("helper-problem").textContent).toBe("Type the key of the value in the helper, or select one from the list.");
    fireEvent.change(within(dialog).getByTestId("helper-key"), { target: { value: "bell\u0007key" } });
    expect(within(dialog).getByTestId("helper-problem").textContent).toContain("printable characters");
    fireEvent.change(within(dialog).getByTestId("helper-key"), { target: { value: "work/github" } });
    fireEvent.change(within(dialog).getByTestId("helper-cache"), { target: { value: "5" } });
    fireEvent.click(within(dialog).getByTestId("helper-save"));
    expect(within(dialog).getByTestId("helper-problem").textContent).toBe("The cache time must be empty, or from 10 to 86400 seconds.");
    expect(mockCalls("SecretService.UseHelper")).toEqual([]);
  });

  it("shows the error of the daemon", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("github")).getByRole("button", { name: "Use a helper for github" }));
    const dialog = screen.getByTestId("helper-dialog");
    await helpersLoaded(dialog, ["1password", "pass", "vault"]);
    // The helper went away after the dialog listed it.
    mockState().helpers = mockState().helpers.filter((h) => h.name !== "1password");
    fireEvent.change(within(dialog).getByTestId("helper-key"), { target: { value: "op://Work/GitHub/token" } });
    fireEvent.click(within(dialog).getByTestId("helper-save"));
    await waitFor(() => expect(within(dialog).getByTestId("error-note").dataset.code).toBe("not_found"));
    expect(within(dialog).getByTestId("error-note").textContent).toContain("sandpit-credential-1password");
  });

  it("tells when the daemon finds no helper", async () => {
    mockState().helpers = [];
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByTestId("use-helper"));
    const dialog = screen.getByTestId("helper-dialog");
    await within(dialog).findByTestId("helper-none");
    expect((within(dialog).getByTestId("helper-save") as HTMLButtonElement).disabled).toBe(true);
    expect((within(dialog).getByTestId("helper-list-keys") as HTMLButtonElement).disabled).toBe(true);
  });

  it("offers only the helpers that the organisation allows", async () => {
    resetMock("org", { opDelay: 0 });
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByTestId("use-helper"));
    const dialog = screen.getByTestId("helper-dialog");
    await helpersLoaded(dialog, ["pass", "vault"]);
  });

  it("refuses a value for a secret of a helper, and tells about the link when it removes it", async () => {
    const st = mockState();
    st.secrets.push({
      scope: "global",
      name: "github",
      kind: "service" as never,
      helper: "pass",
      store: "helper:pass",
      env: ["GITHUB_TOKEN"],
      hosts: ["api.github.com"],
    });
    renderScreen();
    await loaded();
    expect(serviceRow("github").dataset.state).toBe("set");
    expect((within(serviceRow("github")).getByRole("button", { name: "Set key of github" }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.click(within(serviceRow("github")).getByRole("button", { name: "Remove the secret of github" }));
    const confirm = screen.getByTestId("confirm-dialog");
    expect(confirm.textContent).toContain("This removes the link to the credential helper. The value in the helper stays.");
  });

  it("shows the keys and the paths of the helpers of the xss scenario as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderScreen();
    await waitFor(() => expect(screen.getAllByTestId("service-row").length).toBeGreaterThan(0));
    fireEvent.click(screen.getByTestId("use-helper"));
    const dialog = screen.getByTestId("helper-dialog");
    await waitFor(() => expect((within(dialog).getByTestId("helper-name") as HTMLSelectElement).options.length).toBe(3));
    fireEvent.change(within(dialog).getByTestId("helper-name"), { target: { value: "pass" } });
    fireEvent.click(within(dialog).getByTestId("helper-list-keys"));
    await waitFor(() => expect(within(dialog).getAllByTestId("helper-key-item").length).toBe(2));
    expect(dialog.textContent).toContain(probes.img);
    expect(dialog.textContent).not.toContain("\u2067");
    expect(container.ownerDocument.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    fireEvent.click(within(dialog).getAllByTestId("helper-key-item")[0]);
    expect((within(dialog).getByTestId("helper-key") as HTMLInputElement).value).toBe(probes.img);
    expect((window as unknown as { __xss?: number }).__xss).toBeUndefined();
  });
});
