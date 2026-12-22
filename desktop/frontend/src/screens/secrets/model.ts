// Rules of the Secrets screen that do not need React. The daemon checks
// every value again; these checks give a quick answer in the dialogs.

import { type api } from "../../lib/services.ts";
import { hasUnsafe } from "../../lib/text.ts";

/** GlobalScope is the scope of the secrets that all sandboxes can use. */
export const GlobalScope = "global";

/** MaxValue is the largest secret value in bytes, as in the daemon. */
export const MaxValue = 64 * 1024;

/** MaxCode is the longest login code in bytes, as in the API. */
export const MaxCode = 4096;

/** MinCustomValue is the shortest value of a custom secret in bytes, as in the daemon. */
export const MinCustomValue = 8;

/** MaxCustomEnv is the largest number of guest variables of a custom secret. */
export const MaxCustomEnv = 32;

/** MaxPrefix is the longest placeholder prefix of a custom secret. */
export const MaxPrefix = 32;

/** DefaultPrefix is the placeholder prefix that the daemon uses when the prefix is empty. */
export const DefaultPrefix = "sandpit-cs-";

const namePattern = /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/;
const envPattern = /^[A-Za-z_][A-Za-z0-9_]{0,127}$/;
const prefixPattern = /^[A-Za-z0-9._~-]{0,32}$/;
const hostPattern = /^(\[[0-9A-Fa-f:.]+\]|[A-Za-z0-9.-]+|[0-9A-Fa-f:]+)(:[0-9]{1,5})?$/;

/** byteLength returns the number of UTF-8 bytes of a text. */
export function byteLength(s: string): number {
  return new TextEncoder().encode(s).length;
}

/** ServiceState is the state of the global secret of a service. */
export type ServiceState =
  | { kind: "unset" }
  | { kind: "set"; secret: api.Secret }
  | { kind: "signed-in"; secret: api.Secret; email: string; origin: string }
  | { kind: "needs-login"; secret: api.Secret };

/** findSecret returns the secret of a scope and a name, or undefined. */
export function findSecret(secrets: readonly api.Secret[], scope: string, name: string): api.Secret | undefined {
  return secrets.find((s) => s.scope === scope && s.name === name);
}

/** serviceState returns the state of the global secret of a service. */
export function serviceState(svc: api.Service, secrets: readonly api.Secret[]): ServiceState {
  const sec = findSecret(secrets, GlobalScope, svc.name);
  if (!sec) {
    return { kind: "unset" };
  }
  if (sec.oauth) {
    if (sec.oauth.needs_login) {
      return { kind: "needs-login", secret: sec };
    }
    return { kind: "signed-in", secret: sec, email: sec.oauth.account_email ?? "", origin: String(sec.oauth.origin ?? "") };
  }
  return { kind: "set", secret: sec };
}

/** loginMethods returns the OAuth login methods of a service. */
export function loginMethods(svc: api.Service): api.SecretLoginMethod[] {
  return (svc.login_methods ?? []).filter((m) => m === "browser" || m === "manual" || m === "device");
}

/** MethodText are the labels and help texts of the login methods. */
export const MethodText: Record<string, { label: string; help: string }> = {
  browser: {
    label: "Sign in with the browser",
    help: "The browser opens the sign-in page of the provider. After you sign in, the browser goes back to Sandpit.",
  },
  manual: {
    label: "Copy a code from the browser",
    help: "The browser opens the sign-in page. After you sign in, the page shows a code. Paste the code here.",
  },
  device: {
    label: "Type a code on the page of the provider",
    help: "Sandpit shows a code. Open the page of the provider on any device, and type the code.",
  },
};

/** customSecrets returns the custom secrets, sorted by scope and name. */
export function customSecrets(secrets: readonly api.Secret[]): api.Secret[] {
  return sortSecrets(secrets.filter((s) => s.kind === "custom"));
}

/**
 * sandboxServiceSecrets returns the service secrets of the sandbox scopes,
 * sorted by scope and name.
 */
export function sandboxServiceSecrets(secrets: readonly api.Secret[]): api.Secret[] {
  return sortSecrets(secrets.filter((s) => s.kind !== "custom" && s.scope !== GlobalScope));
}

/** sortSecrets sorts secrets: the global scope first, then by scope and name. */
export function sortSecrets(secrets: readonly api.Secret[]): api.Secret[] {
  return [...secrets].sort((a, b) => {
    if (a.scope !== b.scope) {
      if (a.scope === GlobalScope) {
        return -1;
      }
      if (b.scope === GlobalScope) {
        return 1;
      }
      return a.scope.localeCompare(b.scope, "en");
    }
    return a.name.localeCompare(b.name, "en");
  });
}

/** scopeLabel returns the text of a scope. */
export function scopeLabel(scope: string): string {
  return scope === GlobalScope ? "All sandboxes" : scope;
}

/**
 * scopeOptions returns the scopes for a dialog: the global scope, then the
 * sandbox names in order. A name that is not a valid scope is left out.
 */
export function scopeOptions(sandboxNames: readonly string[]): string[] {
  const names = [...new Set(sandboxNames)].filter((n) => n !== "" && n !== GlobalScope && n.length <= 256 && !hasUnsafe(n));
  names.sort((a, b) => a.localeCompare(b, "en"));
  return [GlobalScope, ...names];
}

/** splitList splits a list of names at commas and white space. */
export function splitList(s: string): string[] {
  return s
    .split(/[\s,]+/)
    .map((x) => x.trim())
    .filter(Boolean);
}

/** CustomForm is the form of the "Add custom secret" dialog, with no value. */
export interface CustomForm {
  name: string;
  host: string;
  env: string;
  prefix: string;
}

/**
 * customProblem returns why the form of a custom secret is not valid, or
 * "". The value is checked on its own.
 */
export function customProblem(f: CustomForm, serviceNames: readonly string[]): string {
  const name = f.name.trim();
  if (name === "") {
    return "Type a name.";
  }
  if (!namePattern.test(name)) {
    return "The name can have 1 to 128 letters, digits, '.', '_' and '-'. It must start with a letter or a digit.";
  }
  if (serviceNames.includes(name)) {
    return "This name is the name of a built-in service. Use the Services list for it.";
  }
  const host = f.host.trim();
  if (host === "") {
    return "Type the host that gets the value.";
  }
  if (host.includes("*") || host.length > 259 || !hostPattern.test(host)) {
    return "The host must be one host name or IP address, with an optional :port. Do not use '*'.";
  }
  const env = splitList(f.env);
  if (env.length > MaxCustomEnv) {
    return `A custom secret can have at most ${MaxCustomEnv} variables.`;
  }
  if (env.some((e) => !envPattern.test(e))) {
    return "A variable name has letters, digits and '_', and does not start with a digit.";
  }
  if (!prefixPattern.test(f.prefix.trim())) {
    return `The prefix can have at most ${MaxPrefix} letters, digits, '.', '_', '~' and '-'.`;
  }
  return "";
}

/** customSpec returns the definition of a custom secret from its form. */
export function customSpec(f: CustomForm): api.CustomSecretSpec {
  const env = splitList(f.env);
  const prefix = f.prefix.trim();
  return { host: f.host.trim(), env: env.length > 0 ? env : undefined, prefix: prefix === "" ? undefined : prefix };
}

/**
 * valueProblem returns why a secret value is not valid, or "". It reads
 * the value and keeps nothing.
 */
export function valueProblem(value: string, custom: boolean): string {
  if (value.trim() === "") {
    return "Type or paste the value.";
  }
  if (byteLength(value) > MaxValue) {
    return `The value can have at most ${MaxValue / 1024} KiB.`;
  }
  if (custom && byteLength(value.trim()) < MinCustomValue) {
    return `The value of a custom secret must have at least ${MinCustomValue} characters.`;
  }
  return "";
}

/** valueHelp returns a help text for the value of a service, or "". */
export function valueHelp(service: string): string {
  if (service === "aws") {
    return "Paste the output of: aws configure export-credentials --format process";
  }
  return "";
}

/** summary returns the line under the title. */
export function summary(services: readonly api.Service[], secrets: readonly api.Secret[]): string {
  const set = services.filter((s) => serviceState(s, secrets).kind !== "unset").length;
  const custom = secrets.filter((s) => s.kind === "custom").length;
  const svc = `${set} of ${services.length} ${services.length === 1 ? "service" : "services"} set`;
  return `${svc}, ${custom} custom ${custom === 1 ? "secret" : "secrets"}`;
}
