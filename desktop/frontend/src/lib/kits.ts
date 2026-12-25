// The logic of the kit screens that needs no React: the lines of a kit
// approval, the groups of optional capabilities, and the checks of the
// kit forms. Kit names, descriptions, types and paths come from the kits
// and from the daemon: show them only through cleanText or <Untrusted>.

import { formatBytes } from "./format.ts";
import type { api } from "./services.ts";

/** KitTypePrefix is the namespace of the capability types of the kit format. */
export const KitTypePrefix = "com.docker.sandbox/";

/** MaxKitRefs is the most kits of one composition (services.MaxKitRefs). */
export const MaxKitRefs = 32;

/** MaxKitArgs is the most arguments of one kit, and the most build arguments of one kit build. */
export const MaxKitArgs = 128;

/** MaxKitRef is the longest kit reference. */
export const MaxKitRef = 4096;

const maxKitArgName = 128;
const maxKitArgValue = 4096;
const kitArgName = /^[A-Za-z_][A-Za-z0-9_]*$/;
// Control characters, white space and format characters cannot be in a
// kit reference.
const badRefChar = /[\s\p{Cc}\p{Cf}]/u;

/** shortType returns a capability type with no kit-format namespace, for example volume@1. */
export function shortType(t: string | null | undefined): string {
  const s = t ?? "";
  return s.startsWith(KitTypePrefix) ? s.slice(KitTypePrefix.length) : s;
}

/**
 * wideningText returns the line of a widening, as the CLI shows it:
 * "KIND (TYPE): DETAIL". The text is untrusted.
 */
export function wideningText(w: api.KitWidening): string {
  let line = w.kind ?? "";
  const t = shortType(w.type);
  if (t !== "") {
    line += ` (${t})`;
  }
  if (w.detail) {
    line += `: ${w.detail}`;
  }
  return line;
}

/**
 * keptVolumeText returns the line of a kept volume, as the CLI shows it:
 * "Kept volume: PATH (volume NAME, SIZE)". The size is not there when the
 * daemon does not know it. The text is untrusted.
 */
export function keptVolumeText(v: api.KitRetainedVolume): string {
  let line = `${v.path} (volume ${v.name}`;
  if (typeof v.used_bytes === "number" && Number.isFinite(v.used_bytes) && v.used_bytes >= 0) {
    line += `, ${formatBytes(v.used_bytes)}`;
  }
  return `Kept volume: ${line})`;
}

/** OptionalGroup is the optional capabilities of one type. The user turns a type on or off. */
export interface OptionalGroup {
  /** type is the capability type as the daemon gives it. A reject list holds it. */
  type: string;
  /** short is the type with no namespace, for the screen. */
  short: string;
  /** names are the names of the capabilities of this type, with no duplicates. */
  names: string[];
  /** descriptions are the descriptions of the capabilities, with no duplicates. */
  descriptions: string[];
}

/** optionalGroups groups the optional capabilities by type, in the order of the list. */
export function optionalGroups(list: readonly api.KitCapability[] | null | undefined): OptionalGroup[] {
  const out: OptionalGroup[] = [];
  const byType = new Map<string, OptionalGroup>();
  for (const c of list ?? []) {
    const t = typeof c.type === "string" ? c.type : "";
    if (t === "") {
      continue;
    }
    let g = byType.get(t);
    if (!g) {
      g = { type: t, short: shortType(t), names: [], descriptions: [] };
      byType.set(t, g);
      out.push(g);
    }
    if (c.name && !g.names.includes(c.name)) {
      g.names.push(c.name);
    }
    if (c.description && !g.descriptions.includes(c.description)) {
      g.descriptions.push(c.description);
    }
  }
  return out;
}

/** kitName returns the name of a kit for the screen: its display name, or its reference. */
export function kitName(k: api.Kit): string {
  return k.display_name || k.ref;
}

/**
 * identityParts returns the reference of each kit of an identity. The
 * daemon joins them with " + " (DisplayIdentity in internal/kits/grants.go).
 */
export function identityParts(identity: unknown): string[] {
  return typeof identity === "string" ? identity.split(" + ").filter((p) => p.trim() !== "") : [];
}

/** sortKits sorts kits by reference. */
export function sortKits(list: readonly api.Kit[]): api.Kit[] {
  return [...list].sort((a, b) => a.ref.localeCompare(b.ref, "en"));
}

/**
 * kitRefProblem returns why a kit reference is not valid, or "". The
 * daemon checks the full grammar: this check finds only the common
 * mistakes.
 */
export function kitRefProblem(ref: string): string {
  const r = ref.trim();
  if (r === "") {
    return "Type a kit reference, for example ghcr.io/acme/kits/node:1.";
  }
  if (r.length > MaxKitRef) {
    return "The kit reference is too long.";
  }
  if (badRefChar.test(r)) {
    return "The kit reference must not have spaces or control characters.";
  }
  if (r.startsWith("-")) {
    return "The kit reference must not start with a hyphen.";
  }
  return "";
}

function argProblem(name: string, value: string): string {
  if (name.length > maxKitArgName || !kitArgName.test(name)) {
    return "An argument name is not valid. Use letters, digits and underscores, and start with a letter or an underscore.";
  }
  if (value.length > maxKitArgValue || value.includes("\u0000")) {
    return `The value of the argument ${name} is not valid.`;
  }
  return "";
}

/**
 * parseKitLine reads one kit as the CLI does: REF[,NAME=VALUE...]. Each
 * comma that comes before NAME= starts a new argument. Another comma is
 * part of the value before it. A problem never has a part of a value,
 * because a value can be private.
 */
export function parseKitLine(line: string): { kit: api.KitRefArgs | null; problem: string } {
  const parts = line.split(",");
  const ref = parts[0].trim();
  if (ref === "") {
    return { kit: null, problem: "A kit line has no reference." };
  }
  if (ref.includes("=")) {
    return { kit: null, problem: "Each line must start with the kit reference, before the arguments." };
  }
  const refProblem = kitRefProblem(ref);
  if (refProblem) {
    return { kit: null, problem: refProblem };
  }
  const names: string[] = [];
  const values: string[] = [];
  for (const p of parts.slice(1)) {
    const eq = p.indexOf("=");
    if (eq < 0) {
      if (names.length === 0) {
        return { kit: null, problem: "The text after the reference must be NAME=VALUE." };
      }
      values[values.length - 1] += "," + p;
      continue;
    }
    const name = p.slice(0, eq).trim();
    if (names.includes(name)) {
      return { kit: null, problem: `The argument ${name} is there two times.` };
    }
    names.push(name);
    values.push(p.slice(eq + 1));
  }
  if (names.length > MaxKitArgs) {
    return { kit: null, problem: `Give at most ${MaxKitArgs} arguments for a kit.` };
  }
  const args: Record<string, string> = {};
  for (let i = 0; i < names.length; i++) {
    const p = argProblem(names[i], values[i]);
    if (p) {
      return { kit: null, problem: p };
    }
    args[names[i]] = values[i];
  }
  return { kit: names.length > 0 ? { ref, args } : { ref }, problem: "" };
}

/** formatKitLine returns a kit as parseKitLine reads it: REF[,NAME=VALUE...], with the names sorted. */
export function formatKitLine(k: api.KitRefArgs): string {
  const args = k.args ?? {};
  const names = Object.keys(args).sort();
  return [k.ref, ...names.map((n) => `${n}=${args[n] ?? ""}`)].join(",");
}

/**
 * parseKitLines reads the kits of a composition, one REF[,NAME=VALUE...]
 * on each line: the workload kit first, then the mixin kits. Empty lines
 * do not count.
 */
export function parseKitLines(text: string): { kits: api.KitRefArgs[]; problem: string } {
  const lines = text
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== "");
  if (lines.length === 0) {
    return { kits: [], problem: "Type at least one kit reference." };
  }
  if (lines.length > MaxKitRefs) {
    return { kits: [], problem: `Give at most ${MaxKitRefs} kits.` };
  }
  const kits: api.KitRefArgs[] = [];
  for (const [i, l] of lines.entries()) {
    const r = parseKitLine(l);
    if (!r.kit) {
      return { kits: [], problem: `Line ${i + 1}: ${r.problem}` };
    }
    kits.push(r.kit);
  }
  return { kits, problem: "" };
}

/**
 * parseKitBuildArgs reads the build arguments of a kit build, one
 * NAME=VALUE on each line, with the rules of "sandpit kit build --arg". A
 * problem never has a part of a value.
 */
export function parseKitBuildArgs(text: string): { args: string[]; problem: string } {
  const args = text
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter((l) => l !== "");
  if (args.length > MaxKitArgs) {
    return { args: [], problem: `Give at most ${MaxKitArgs} build arguments.` };
  }
  const seen = new Set<string>();
  for (const a of args) {
    const eq = a.indexOf("=");
    if (eq < 0) {
      return { args: [], problem: "Write each build argument as NAME=VALUE." };
    }
    const name = a.slice(0, eq);
    const p = argProblem(name, a.slice(eq + 1));
    if (p) {
      return { args: [], problem: p };
    }
    if (name.toUpperCase().startsWith("BUILDKIT_")) {
      return { args: [], problem: `The build argument ${name} is not allowed: the names that start with BUILDKIT_ change the build.` };
    }
    if (seen.has(name)) {
      return { args: [], problem: `The build argument ${name} is there two times.` };
    }
    seen.add(name);
  }
  return { args, problem: "" };
}

/** acceptedTypes returns the capability types of an inspection, with no duplicates, less the types to turn off. */
export function acceptedTypes(caps: readonly api.KitCapability[] | null | undefined, off: readonly string[]): string[] {
  const out: string[] = [];
  for (const c of caps ?? []) {
    if (c.type && !out.includes(c.type) && !off.includes(c.type)) {
      out.push(c.type);
    }
  }
  return out;
}

/** phaseText returns the label of the kit phase of a sandbox. */
export function phaseText(phase: string | null | undefined): string {
  switch (phase) {
    case "install":
      return "Installing the kits";
    case "runtime":
      return "Kits ready";
    default:
      return "";
  }
}
