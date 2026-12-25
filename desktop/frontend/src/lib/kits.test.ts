// @vitest-environment node
// The kit helpers: the lines of a kit approval as the CLI shows them, the
// groups of optional capabilities, and the checks of the kit forms. A
// problem text never holds the value of an argument.

import { describe, expect, it } from "vitest";
import {
  acceptedTypes,
  formatKitLine,
  keptVolumeText,
  identityParts,
  kitName,
  kitRefProblem,
  MaxKitArgs,
  MaxKitRefs,
  optionalGroups,
  parseKitBuildArgs,
  parseKitLine,
  parseKitLines,
  phaseText,
  shortType,
  sortKits,
  wideningText,
} from "./kits.ts";
import type { api } from "./services.ts";

const secret = "s3cr3t-value";

describe("kit lines", () => {
  it("removes the namespace of the kit format from a type", () => {
    expect(shortType("com.docker.sandbox/volume@1")).toBe("volume@1");
    expect(shortType("volume@1")).toBe("volume@1");
    expect(shortType("example.com/volume@1")).toBe("example.com/volume@1");
    expect(shortType(null)).toBe("");
  });

  it("shows a widening as KIND (TYPE): DETAIL", () => {
    expect(wideningText({ kind: "storage", type: "volume@1", detail: "/home/agent/.npm" })).toBe("storage (volume@1): /home/agent/.npm");
    expect(wideningText({ kind: "privileged", type: "com.docker.sandbox/dockerd@1" })).toBe("privileged (dockerd@1)");
    expect(wideningText({ kind: "network.runtime.allow", type: "" })).toBe("network.runtime.allow");
  });

  it("shows a kept volume as the CLI does", () => {
    expect(keptVolumeText({ name: "0123456789abcdef", path: "/home/agent/.npm", used_bytes: 1.5 * 1024 * 1024 * 1024 })).toBe(
      "Kept volume: /home/agent/.npm (volume 0123456789abcdef, 1.50 GiB)",
    );
    expect(keptVolumeText({ name: "v", path: "/data" })).toBe("Kept volume: /data (volume v)");
    expect(keptVolumeText({ name: "v", path: "/data", used_bytes: -1 })).toBe("Kept volume: /data (volume v)");
    expect(keptVolumeText({ name: "v", path: "/data", used_bytes: 0 })).toBe("Kept volume: /data (volume v, 0 B)");
  });

  it("groups the optional capabilities by type, with no duplicate names", () => {
    const caps: api.KitCapability[] = [
      { claimed: true, type: "com.docker.sandbox/port@1", name: "web", description: "Port 3000." },
      { claimed: true, type: "com.docker.sandbox/volume@1", name: "cache" },
      { claimed: true, type: "com.docker.sandbox/port@1", name: "api", description: "Port 3000." },
      { claimed: true, type: "com.docker.sandbox/port@1", name: "web" },
      { claimed: true, type: "" },
    ];
    expect(optionalGroups(caps)).toEqual([
      { type: "com.docker.sandbox/port@1", short: "port@1", names: ["web", "api"], descriptions: ["Port 3000."] },
      { type: "com.docker.sandbox/volume@1", short: "volume@1", names: ["cache"], descriptions: [] },
    ]);
    expect(optionalGroups(null)).toEqual([]);
  });

  it("lists the accepted types once, less the types that are off", () => {
    const caps: api.KitCapability[] = [
      { claimed: true, type: "a@1" },
      { claimed: true, type: "b@1" },
      { claimed: true, type: "a@1" },
      { claimed: true, type: "c@1" },
    ];
    expect(acceptedTypes(caps, ["b@1"])).toEqual(["a@1", "c@1"]);
    expect(acceptedTypes(undefined, [])).toEqual([]);
  });

  it("names and sorts kits", () => {
    const k = (ref: string, display?: string) => ({ ref, display_name: display }) as api.Kit;
    expect(kitName(k("r:1", "Tools"))).toBe("Tools");
    expect(kitName(k("r:1"))).toBe("r:1");
    expect(sortKits([k("b:1"), k("a:1")]).map((x) => x.ref)).toEqual(["a:1", "b:1"]);
  });

  it("has a label for each kit phase", () => {
    expect(phaseText("install")).toBe("Installing the kits");
    expect(phaseText("runtime")).toBe("Kits ready");
    expect(phaseText("other")).toBe("");
  });
});

describe("identityParts", () => {
  it("gives the reference of each kit of an identity", () => {
    expect(identityParts("ghcr.io/a/docker@sha256:1 + oci-layout:/home/a b/kit")).toEqual(["ghcr.io/a/docker@sha256:1", "oci-layout:/home/a b/kit"]);
    expect(identityParts("one")).toEqual(["one"]);
    for (const none of ["", " + ", null, undefined, 7, {}]) {
      expect(identityParts(none)).toEqual([]);
    }
  });
});

describe("kit forms", () => {
  it("checks a kit reference", () => {
    expect(kitRefProblem("ghcr.io/acme/kits/node:1")).toBe("");
    expect(kitRefProblem(" ")).toContain("Type a kit reference");
    expect(kitRefProblem("a b")).toContain("spaces");
    expect(kitRefProblem("-x")).toContain("hyphen");
    expect(kitRefProblem("a\u202Eb")).toContain("control characters");
    expect(kitRefProblem("x".repeat(5000))).toContain("too long");
  });

  it("reads REF[,NAME=VALUE...] as the CLI does", () => {
    expect(parseKitLine("ghcr.io/acme/kit:1")).toEqual({ kit: { ref: "ghcr.io/acme/kit:1" }, problem: "" });
    expect(parseKitLine("kit:1,A=1,B=x,y,C=")).toEqual({ kit: { ref: "kit:1", args: { A: "1", B: "x,y", C: "" } }, problem: "" });
    expect(parseKitLine(",A=1").problem).toContain("no reference");
    expect(parseKitLine("A=1").problem).toContain("start with the kit reference");
    expect(parseKitLine("kit:1,oops").problem).toContain("NAME=VALUE");
    expect(parseKitLine("kit:1,A=1,A=2").problem).toContain("two times");
    expect(parseKitLine("kit:1,1A=2").problem).toContain("name is not valid");
  });

  it("never puts the value of an argument into a problem", () => {
    const bad = [
      `kit:1,A=${secret}\u0000`,
      `kit:1,A=${secret}${"x".repeat(5000)}`,
      `kit:1,${secret}`,
      `kit:1,A=${secret},A=${secret}`,
    ];
    for (const l of bad) {
      const r = parseKitLine(l);
      expect(r.kit).toBeNull();
      expect(r.problem).not.toContain(secret);
    }
    expect(parseKitBuildArgs(`TOKEN=${secret}\u0000`).problem).not.toContain(secret);
    expect(parseKitBuildArgs(`${secret}`).problem).not.toContain(secret);
  });

  it("reads the kits of a composition, one on each line", () => {
    expect(parseKitLines("a:1\n\n  b:2,X=1  \n")).toEqual({ kits: [{ ref: "a:1" }, { ref: "b:2", args: { X: "1" } }], problem: "" });
    expect(parseKitLines(" \n").problem).toContain("at least one");
    expect(parseKitLines(Array.from({ length: MaxKitRefs + 1 }, (_, i) => `k${i}:1`).join("\n")).problem).toContain(`at most ${MaxKitRefs}`);
    expect(parseKitLines("a:1\nb c").problem).toMatch(/^Line 2: /);
  });

  it("writes a kit line that reads back the same", () => {
    const k: api.KitRefArgs = { ref: "kit:1", args: { B: "2", A: "x,y" } };
    expect(formatKitLine(k)).toBe("kit:1,A=x,y,B=2");
    expect(parseKitLine(formatKitLine(k)).kit).toEqual({ ref: "kit:1", args: { A: "x,y", B: "2" } });
    expect(formatKitLine({ ref: "kit:1" })).toBe("kit:1");
  });

  it("checks the build arguments of a kit build", () => {
    expect(parseKitBuildArgs("A=1\n\nB_2=x=y\n")).toEqual({ args: ["A=1", "B_2=x=y"], problem: "" });
    expect(parseKitBuildArgs("A").problem).toContain("NAME=VALUE");
    expect(parseKitBuildArgs("BUILDKIT_SYNTAX=x").problem).toContain("BUILDKIT_");
    expect(parseKitBuildArgs("buildkit_x=1").problem).toContain("BUILDKIT_");
    expect(parseKitBuildArgs("A=1\nA=2").problem).toContain("two times");
    expect(parseKitBuildArgs(`${"A".repeat(129)}=1`).problem).toContain("name is not valid");
    expect(parseKitBuildArgs(Array.from({ length: MaxKitArgs + 1 }, (_, i) => `A${i}=1`).join("\n")).problem).toContain(`at most ${MaxKitArgs}`);
  });
});
