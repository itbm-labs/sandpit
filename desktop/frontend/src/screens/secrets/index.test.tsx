// The Secrets screen against the mock services: each action calls the
// right binding, and a secret value or a login code is gone from the state
// of the page after the submit.

import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { startEvents } from "../../lib/events.ts";
import { type api } from "../../lib/services.ts";
import { mockCalls, mockState, resetMock, sendEvents } from "../../mock/index.ts";
import { probes } from "../../mock/probes.ts";
import SecretsScreen from "./index.tsx";
import { pageHas, reactStateHas } from "./testutil.ts";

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

/** typeSecret puts a value into a password field as a user does. */
function typeSecret(input: HTMLElement, value: string): void {
  fireEvent.input(input, { target: { value } });
}

function expectGone(container: HTMLElement, value: string): void {
  expect(reactStateHas(container, value), "the value is in the React state").toBe(false);
  expect(pageHas(value), "the value is on the page").toBe(false);
}

describe("Secrets screen", () => {
  it("lists the services, their state and the custom secrets", async () => {
    renderScreen();
    await loaded();
    expect(serviceRow("anthropic").dataset.state).toBe("set");
    expect(serviceRow("openai").dataset.state).toBe("signed-in");
    expect(within(serviceRow("openai")).getByTestId("service-state").textContent).toContain("dev@example.com");
    expect(serviceRow("github").dataset.state).toBe("unset");
    expect(within(serviceRow("github")).queryByRole("button", { name: "Sign in to github" })).toBeNull();
    expect(within(serviceRow("anthropic")).getByRole("button", { name: "Sign in to anthropic" })).toBeTruthy();
    const custom = screen.getAllByTestId("custom-row");
    expect(custom.map((r) => r.dataset.name)).toEqual(["internal-api"]);
    expect(custom[0].textContent).toContain("api.internal.example");
    expect(screen.getByText("2 of 3 services set, 1 custom secret")).toBeTruthy();
    expect(mockCalls("SecretService.Services").length).toBe(1);
    expect(mockCalls("SecretService.List").length).toBe(1);
  });

  it("gives all hosts of a custom secret in a tooltip, because the cell cuts a long list", async () => {
    const hosts = ["api.one.example", "api.two.example", "api.three.example", "api.four.example"];
    mockState().secrets.find((s) => s.name === "internal-api")!.hosts = hosts;
    renderScreen();
    await loaded();
    expect(within(screen.getByTestId("custom-row")).getByTitle(hosts.join(", "))).toBeTruthy();
  });

  it("marks a secret that a server refused, and shows the account of a secret", async () => {
    const status = (host: string) => ({
      state: "rejected" as api.SecretStatusState,
      message: `${host} refused the credential with HTTP 401.`,
      hint: "Make a new key, then set it again.",
    });
    renderScreen();
    await loaded();
    expect(screen.queryByTestId("secret-problem")).toBeNull();
    const secrets = mockState().secrets;
    const anthropic = secrets.find((s) => s.name === "anthropic");
    const custom = secrets.find((s) => s.kind === "custom");
    if (!anthropic || !custom) {
      throw new Error("the demo has no secrets");
    }
    anthropic.status = status("api.anthropic.com");
    custom.status = { state: "helper_failed" as api.SecretStatusState, message: "The helper needs a login." };
    // The name of the host can come from a sandbox.
    secrets.push({ scope: "account_work", name: "github", kind: "service" as api.SecretKind, status: status("evil\u202Egithub.com") });
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    await waitFor(() => expect(screen.getAllByTestId("secret-problem").length).toBe(3));
    expect(within(serviceRow("anthropic")).getByTestId("secret-problem").textContent).toBe(
      "Refused by the serverapi.anthropic.com refused the credential with HTTP 401. Make a new key, then set it again.",
    );
    expect(within(screen.getByTestId("custom-row")).getByTestId("secret-problem").textContent).toContain("Helper failed");
    const row = screen.getByTestId("sandbox-secret-row");
    expect(row.textContent).toContain("Account work");
    expect(row.textContent).not.toContain("\u202E");
  });

  it("sets an API key and keeps no value in the state", async () => {
    const { container } = renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("github")).getByRole("button", { name: "Set key of github" }));
    const dialog = screen.getByTestId("set-secret");
    const field = within(dialog).getByTestId("secret-value") as HTMLInputElement;
    expect(field.type).toBe("password");
    const value = "ghp_DoNotShowThis_0123456789";
    typeSecret(field, value);
    const save = within(dialog).getByRole("button", { name: "Save" }) as HTMLButtonElement;
    expect(save.disabled).toBe(false);
    // The value is only in the input element until the submit.
    expect(reactStateHas(container, value)).toBe(false);
    fireEvent.click(save);
    // The field is empty at once, before the call returns.
    expect(field.value).toBe("");
    expectGone(container, value);
    await waitFor(() => expect(screen.queryByTestId("set-secret")).toBeNull());
    expect(mockCalls("SecretService.Set").map((c) => c.args)).toEqual([["global", "github", value]]);
    await waitFor(() => expect(serviceRow("github").dataset.state).toBe("set"));
    expect(screen.getByTestId("secrets-note").textContent).toContain("Set the secret of github");
    expectGone(container, value);
  });

  it("sets a key for one sandbox", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("anthropic")).getByRole("button", { name: "Set key of anthropic" }));
    const dialog = screen.getByTestId("set-secret");
    const scope = within(dialog).getByLabelText("Scope") as HTMLSelectElement;
    await waitFor(() => expect(Array.from(scope.options).map((o) => o.value)).toContain("claude-sandpit"));
    expect(scope.options[0].textContent).toBe("All sandboxes");
    fireEvent.change(scope, { target: { value: "claude-sandpit" } });
    typeSecret(within(dialog).getByTestId("secret-value"), "sk-ant-value-for-one-sandbox");
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByTestId("set-secret")).toBeNull());
    expect(mockCalls("SecretService.Set").map((c) => c.args)).toEqual([["claude-sandpit", "anthropic", "sk-ant-value-for-one-sandbox"]]);
    await waitFor(() => expect(screen.getAllByTestId("sandbox-secret-row").length).toBe(1));
  });

  it("clears the field when the daemon refuses the value", async () => {
    const { container } = renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("github")).getByRole("button", { name: "Set key of github" }));
    const dialog = screen.getByTestId("set-secret");
    const field = within(dialog).getByTestId("secret-value") as HTMLInputElement;
    const value = "ghp_RefusedValue_987654321";
    typeSecret(field, value);
    mockState().daemonUp = false;
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(field.value).toBe("");
    const note = await within(dialog).findByTestId("error-note");
    expect(note.textContent).toContain("Cannot set the secret");
    expect(note.dataset.code).toBe("unavailable");
    expect(mockCalls("SecretService.Set").length).toBe(1);
    expectGone(container, value);
  });

  it("does not send an empty value", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("github")).getByRole("button", { name: "Set key of github" }));
    const dialog = screen.getByTestId("set-secret");
    const field = within(dialog).getByTestId("secret-value");
    typeSecret(field, "   ");
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    expect(within(dialog).getByRole("alert").textContent).toBe("Type or paste the value.");
    expect(mockCalls("SecretService.Set")).toEqual([]);
  });

  it("adds a custom secret and keeps no value in the state", async () => {
    const { container } = renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Add a custom secret" }));
    const dialog = screen.getByTestId("custom-secret");
    const add = within(dialog).getByRole("button", { name: "Add" }) as HTMLButtonElement;
    expect(add.disabled).toBe(true);
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "stripe" } });
    fireEvent.change(within(dialog).getByLabelText("Host"), { target: { value: "api.stripe.com" } });
    fireEvent.change(within(dialog).getByLabelText("Variables"), { target: { value: "STRIPE_API_KEY, STRIPE_KEY" } });
    fireEvent.change(within(dialog).getByLabelText("Placeholder prefix"), { target: { value: "sk_live_" } });
    const value = "sk_live_CustomValueNeverShown";
    typeSecret(within(dialog).getByTestId("secret-value"), value);
    expect(add.disabled).toBe(false);
    fireEvent.click(add);
    expectGone(container, value);
    await waitFor(() => expect(screen.queryByTestId("custom-secret")).toBeNull());
    expect(mockCalls("SecretService.SetCustom").map((c) => c.args)).toEqual([
      ["global", "stripe", value, { host: "api.stripe.com", env: ["STRIPE_API_KEY", "STRIPE_KEY"], prefix: "sk_live_" }],
    ]);
    await waitFor(() => expect(screen.getAllByTestId("custom-row").map((r) => r.dataset.name)).toEqual(["internal-api", "stripe"]));
    expectGone(container, value);
  });

  it("refuses the name of a built-in service for a custom secret", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Add a custom secret" }));
    const dialog = screen.getByTestId("custom-secret");
    fireEvent.change(within(dialog).getByLabelText("Name"), { target: { value: "github" } });
    fireEvent.change(within(dialog).getByLabelText("Host"), { target: { value: "api.github.com" } });
    typeSecret(within(dialog).getByTestId("secret-value"), "a-long-enough-value");
    expect((within(dialog).getByRole("button", { name: "Add" }) as HTMLButtonElement).disabled).toBe(true);
    expect(dialog.textContent).toContain("built-in service");
  });

  it("changes the value of a custom secret", async () => {
    const { container } = renderScreen();
    await loaded();
    fireEvent.click(screen.getByRole("button", { name: "Change the value of internal-api" }));
    const dialog = screen.getByTestId("set-secret");
    expect(within(dialog).queryByLabelText("Scope")).toBeNull();
    const value = "internal-NewValue-0042";
    typeSecret(within(dialog).getByTestId("secret-value"), value);
    fireEvent.click(within(dialog).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.queryByTestId("set-secret")).toBeNull());
    expect(mockCalls("SecretService.Set").map((c) => c.args)).toEqual([["global", "internal-api", value]]);
    expect(mockCalls("SecretService.SetCustom")).toEqual([]);
    expectGone(container, value);
  });

  it("removes a secret after the user agrees", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("anthropic")).getByRole("button", { name: "Remove the secret of anthropic" }));
    const dialog = screen.getByTestId("confirm-dialog");
    expect(dialog.textContent).toContain("anthropic");
    expect(mockCalls("SecretService.Remove")).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Remove" }));
    await waitFor(() => expect(serviceRow("anthropic").dataset.state).toBe("unset"));
    expect(mockCalls("SecretService.Remove").map((c) => c.args)).toEqual([["global", "anthropic"]]);
  });

  it("signs in with the browser through AppService.OpenURL", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("anthropic")).getByRole("button", { name: "Sign in to anthropic" }));
    const dialog = screen.getByTestId("login-dialog");
    expect((within(dialog).getByLabelText("Sign in with the browser", { exact: false }) as HTMLInputElement).checked).toBe(true);
    fireEvent.click(within(dialog).getByRole("button", { name: "Sign in" }));
    await within(dialog).findByTestId("login-running");
    expect(mockCalls("SecretService.Login").map((c) => c.args)).toEqual([["global", "anthropic", "browser"]]);
    // A click beside the dialog does not cancel the sign-in.
    fireEvent.mouseDown(dialog.parentElement as HTMLElement);
    expect(screen.getByTestId("login-dialog")).toBeTruthy();
    await waitFor(() => expect(mockCalls("AppService.OpenURL").length).toBe(1));
    const url = mockCalls("AppService.OpenURL")[0].args[0] as string;
    expect(url).toMatch(/^https:\/\/auth\.example\.com\/oauth\/authorize\?/);
    expect(within(dialog).getByTestId("login-url").textContent).toBe(url);
    const opID = (mockCalls("SecretService.Login").length && mockState().operations.at(-1)?.id) as string;
    expect(mockCalls("SandboxService.Wait").map((c) => c.args)).toEqual([[opID]]);
    // The mock ends a browser login after 1.5 s.
    const done = await within(dialog).findByTestId("login-done", {}, { timeout: 5000 });
    expect(done.textContent).toContain("dev@example.com");
    // "Open the sign-in page" opens the page again.
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(screen.queryByTestId("login-dialog")).toBeNull();
    expect(mockCalls("SecretService.CancelLogin")).toEqual([]);
  });

  it("signs in with a code and keeps no code in the state", async () => {
    const { container } = renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("anthropic")).getByRole("button", { name: "Sign in to anthropic" }));
    const dialog = screen.getByTestId("login-dialog");
    fireEvent.click(within(dialog).getByLabelText("Copy a code from the browser", { exact: false }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Sign in" }));
    const running = await within(dialog).findByTestId("login-running");
    expect(running.dataset.method).toBe("manual");
    expect(mockCalls("SecretService.Login").map((c) => c.args)).toEqual([["global", "anthropic", "manual"]]);
    await waitFor(() => expect(mockCalls("AppService.OpenURL").length).toBe(1));
    const code = "AuthCode#NeverKept-5150";
    const field = within(dialog).getByTestId("login-code") as HTMLInputElement;
    typeSecret(field, code);
    fireEvent.click(within(dialog).getByRole("button", { name: "Send the code" }));
    expect(field.value).toBe("");
    expectGone(container, code);
    await within(dialog).findByTestId("login-done");
    const opID = mockState().operations.at(-1)?.id;
    expect(mockCalls("SecretService.SubmitLoginCode").map((c) => c.args)).toEqual([[opID, code]]);
    expectGone(container, code);
  });

  it("shows the device code and cancels the sign-in", async () => {
    renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("openai")).getByRole("button", { name: "Sign in to openai" }));
    const dialog = screen.getByTestId("login-dialog");
    fireEvent.click(within(dialog).getByLabelText("Type a code on the page of the provider", { exact: false }));
    fireEvent.click(within(dialog).getByRole("button", { name: "Sign in" }));
    expect((await within(dialog).findByTestId("login-user-code")).textContent).toBe("WDJB-MJHT");
    // A device login does not open a page by itself.
    expect(mockCalls("AppService.OpenURL")).toEqual([]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Open the page" }));
    await waitFor(() => expect(mockCalls("AppService.OpenURL").map((c) => c.args)).toEqual([["https://auth.example.com/device"]]));
    const opID = mockState().operations.at(-1)?.id;
    fireEvent.click(within(dialog).getByTestId("login-cancel"));
    expect(screen.queryByTestId("login-dialog")).toBeNull();
    await waitFor(() => expect(mockCalls("SecretService.CancelLogin").map((c) => c.args)).toEqual([[opID]]));
    expect(mockState().operations.at(-1)?.state).toBe("failed");
  });

  it("cancels a running sign-in when the screen goes away", async () => {
    const view = renderScreen();
    await loaded();
    fireEvent.click(within(serviceRow("anthropic")).getByRole("button", { name: "Sign in to anthropic" }));
    fireEvent.click(within(screen.getByTestId("login-dialog")).getByLabelText("Copy a code from the browser", { exact: false }));
    fireEvent.click(within(screen.getByTestId("login-dialog")).getByRole("button", { name: "Sign in" }));
    await screen.findByTestId("login-running");
    const opID = mockState().operations.at(-1)?.id;
    view.unmount();
    await waitFor(() => expect(mockCalls("SecretService.CancelLogin").map((c) => c.args)).toEqual([[opID]]));
  });

  it("shows the error of a login that cannot start", async () => {
    renderScreen();
    await loaded();
    mockState().services.find((s) => s.name === "anthropic")!.login_methods = ["device" as never];
    fireEvent.click(within(serviceRow("anthropic")).getByRole("button", { name: "Sign in to anthropic" }));
    const dialog = screen.getByTestId("login-dialog");
    fireEvent.click(within(dialog).getByRole("button", { name: "Sign in" }));
    const note = await within(dialog).findByTestId("error-note");
    expect(note.dataset.code).toBe("invalid_argument");
    expect(within(dialog).getByRole("button", { name: "Sign in" })).toBeTruthy();
  });

  it("lists again after a login event", async () => {
    startEvents();
    renderScreen();
    await loaded();
    const before = mockCalls("SecretService.List").length;
    act(() => sendEvents([{ type: "oauth.login", data: { state: "succeeded", service: "anthropic" } }]));
    await waitFor(() => expect(mockCalls("SecretService.List").length).toBeGreaterThan(before));
  });

  it("shows hostile texts as text", async () => {
    resetMock("xss", { opDelay: 0 });
    const { container } = renderScreen();
    await loaded();
    expect(container.querySelector("img, iframe, script, svg, object, embed")).toBeNull();
    expect(container.textContent).toContain(probes.iframe.slice(0, 20));
    expect(container.textContent).not.toMatch(/[\u202a-\u202e\u2066-\u2069\u200b]/);
  });
});
