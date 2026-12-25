// The rules of the daemon for the name of a sandbox (internal/sandbox/names.go).

/** NameLimits are the lengths of a sandbox name. */
export const NameLimits = { min: 2, max: 63 } as const;

// suffix is the length of the suffix that the daemon adds to a default name
// that another sandbox has.
const suffix = 5;

const part = /^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$/;
const reserved = new Set(["default", "global", "system"]);

/** nameProblem returns why a name is not valid, or "". An empty name gives the default name, so it is valid. */
export function nameProblem(name: string): string {
  if (name === "") {
    return "";
  }
  if (!/^[A-Za-z0-9.-]+$/.test(name)) {
    return "Use only letters, digits, hyphens and periods.";
  }
  if (name.length < NameLimits.min || name.length > NameLimits.max) {
    return `The name must have ${NameLimits.min} to ${NameLimits.max} characters.`;
  }
  if (!name.split(".").every((p) => part.test(p))) {
    return "Start and end the name, and each part between periods, with a letter or a digit.";
  }
  if (reserved.has(name.toLowerCase())) {
    return `The name ${name} is reserved. Use another name.`;
  }
  if (/^[0-9a-f]{12}$/.test(name)) {
    return "The name looks like a sandbox ID. Use another name.";
  }
  return "";
}

/** sanitizeName changes a text into a name of at most max characters, or returns "" when nothing is left. */
function sanitizeName(s: string, max: number): string {
  const clean = (v: string) =>
    v
      .split(".")
      .map((p) => p.replace(/-{2,}/g, "-").replace(/^-|-$/g, ""))
      .filter((p) => p !== "")
      .join(".");
  const out = clean(s.replace(/[A-Z]/g, (c) => c.toLowerCase()).replace(/[^a-z0-9.]/gu, "-"));
  return out.length > max ? clean(out.slice(0, max)) : out;
}

/**
 * defaultName returns the name that the daemon gives a sandbox with no name:
 * the agent and the name of the folder. The daemon adds a suffix when
 * another sandbox has the name.
 */
export function defaultName(agent: string, workspace: string): string {
  const max = NameLimits.max - suffix;
  const valid = (n: string) => n !== "" && nameProblem(n) === "";
  const base = workspace === "" ? "mountless" : (workspace.split(/[\\/]/).filter(Boolean).pop() ?? "");
  const name = sanitizeName(`${agent}-${base}`, max);
  if (valid(name)) {
    return name;
  }
  const other = sanitizeName(`${agent}-workspace`, max);
  return valid(other) ? other : "sandbox";
}
