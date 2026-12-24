import { chmodSync, chownSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import fc from "fast-check";
import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { UnsafeDirError } from "../src/errors.js";
import { PIPE_PREFIX } from "../src/host.js";
import {
  checkRuntimeDir,
  defaultSocket,
  goToLower,
  parseWhoami,
  pipeName,
  macRuntimeDir,
  runtimeDir,
  windowsClean,
  windowsRuntimeDir,
} from "../src/paths.js";
import { resolveHost } from "../src/transport.js";

// The SID and the names come from TestPipeName of the Go package
// internal/paths. The name must not change between versions: the CLI of
// one version finds the daemon of another version by it.
const testSID = "S-1-5-21-1004336348-1177238915-682003330-1001";

describe("pipeName", () => {
  it("gives the names of the Go package", () => {
    const want: Record<string, string> = {
      "C:\\Users\\me\\AppData\\Local\\sandpit\\run": `\\\\.\\pipe\\sandpitd-${testSID}-33262805`,
      "c:\\users\\ME\\appdata\\local\\SANDPIT\\run": `\\\\.\\pipe\\sandpitd-${testSID}-33262805`,
      "D:\\sandpit-run": `\\\\.\\pipe\\sandpitd-${testSID}-70b9d727`,
    };
    for (const [dir, name] of Object.entries(want)) {
      expect(pipeName(testSID, dir), dir).toBe(name);
    }
  });

  it("gives one pipe for each folder and each user", () => {
    const re = /^\\\\\.\\pipe\\sandpitd-S-1-5-21-[0-9-]+-[0-9a-f]{8}$/;
    const a = pipeName(testSID, "C:\\a\\run");
    const b = pipeName(testSID, "C:\\b\\run");
    expect(a).toMatch(re);
    expect(b).toMatch(re);
    expect(a).not.toBe(b);
    expect(pipeName("S-1-5-21-1-2-3-1002", "C:\\a\\run")).not.toBe(a);
    expect(a.startsWith(PIPE_PREFIX)).toBe(true);
    // Windows allows 256 characters in a pipe name.
    const long = pipeName("S-1-5-21-4294967295-4294967295-4294967295-4294967295", "C:\\a\\run");
    expect(Buffer.byteLength(long)).toBeLessThanOrEqual(256);
  });

  it("cleans the folder before the hash", () => {
    const want = pipeName(testSID, "C:\\Users\\me\\AppData\\Local\\sandpit\\run");
    expect(pipeName(testSID, "C:/Users/me/AppData/Local/sandpit/run/")).toBe(want);
    expect(pipeName(testSID, "C:\\Users\\me\\AppData\\Local\\.\\x\\..\\sandpit\\run")).toBe(want);
  });
});

describe("goToLower", () => {
  it("changes one character at a time", () => {
    expect(goToLower("ABC\\Ä")).toBe("abc\\ä");
    expect(goToLower("\u0130")).toBe("i");
    expect(goToLower("ΣΑΣ")).toBe("σασ");
  });
});

describe("windowsClean", () => {
  const data = JSON.parse(
    readFileSync(new URL("./testdata/windows-clean.json", import.meta.url), "utf8"),
  ) as { source: string; tests: [string, string][]; random: [string, string][] };

  it("gives the results of Go's filepath.Clean on Windows", () => {
    expect(data.tests.length).toBeGreaterThan(50);
    const bad: string[] = [];
    for (const [input, want] of data.tests) {
      const got = windowsClean(input);
      if (got !== want) {
        bad.push(`Clean(${JSON.stringify(input)}) = ${JSON.stringify(got)}, want ${JSON.stringify(want)}`);
      }
      const again = windowsClean(want);
      if (again !== want) {
        bad.push(`Clean(${JSON.stringify(want)}) = ${JSON.stringify(again)}, want ${JSON.stringify(want)}`);
      }
    }
    expect(bad).toEqual([]);
  });

  it("gives the results of Go's code for random paths", () => {
    // Go's Clean on Windows does not always give a clean result: for
    // example, Clean(`\:`) is `\:.`. So the test compares with Go, and
    // does not clean twice.
    expect(data.random.length).toBeGreaterThan(1000);
    const bad = data.random
      .filter(([input, want]) => windowsClean(input) !== want)
      .map(([input, want]) => `Clean(${JSON.stringify(input)}) = ${JSON.stringify(windowsClean(input))}, want ${JSON.stringify(want)}`);
    expect(bad).toEqual([]);
  });

  it("never gives an empty path", () => {
    const part = fc.constantFrom("a", ".", "..", "\\", "/", ":", "C:", "?", "UNC", "\\\\");
    fc.assert(
      fc.property(fc.array(part, { maxLength: 12 }), (parts) => {
        expect(windowsClean(parts.join(""))).not.toBe("");
      }),
    );
  });
});

describe("windowsRuntimeDir", () => {
  // These are the limits of the Go package: an AF_UNIX socket path has at
  // most 107 bytes, and a sandbox socket needs 41 bytes after the folder.
  const maxSocketPath = 107;
  const room = "\\sb\\".length + 12 + 1 + 24;

  it("uses sandpit\\run when it fits", () => {
    const short = "C:\\Users\\me\\AppData\\Local";
    expect(windowsRuntimeDir(short)).toBe(`${short}\\sandpit\\run`);
    expect(windowsRuntimeDir(`${short}\\`)).toBe(`${short}\\sandpit\\run`);
    expect(windowsRuntimeDir(`${short}/`)).toBe(`${short}\\sandpit\\run`);
  });

  it("uses sp for a long folder", () => {
    const limit = maxSocketPath - room - "\\sandpit\\run".length;
    const edge = "C:\\Users\\" + "u".repeat(limit - "C:\\Users\\".length);
    expect(edge.length).toBe(limit);
    expect(windowsRuntimeDir(edge)).toBe(`${edge}\\sandpit\\run`);
    expect(windowsRuntimeDir(`${edge}u`)).toBe(`${edge}u\\sp`);
    const sock = windowsRuntimeDir(edge) + "\\sb\\0123456789ab\\" + "s".repeat(24);
    expect(sock.length).toBeLessThanOrEqual(maxSocketPath);
  });
});

describe("runtimeDir", () => {
  it("reads SANDPIT_RUNTIME_DIR first", () => {
    expect(runtimeDir({ platform: "linux", env: { SANDPIT_RUNTIME_DIR: "/srv/sp", XDG_RUNTIME_DIR: "/run/user/7" } })).toBe(
      "/srv/sp",
    );
    expect(runtimeDir({ platform: "win32", env: { SANDPIT_RUNTIME_DIR: "D:\\run" } })).toBe("D:\\run");
  });

  it("uses XDG_RUNTIME_DIR, then TMPDIR", () => {
    expect(runtimeDir({ platform: "linux", env: { XDG_RUNTIME_DIR: "/run/user/7" }, uid: 7 })).toBe("/run/user/7/sandpit");
    // No /run/user/<uid> folder exists for this user ID.
    const uid = 4_000_000_001;
    expect(runtimeDir({ platform: "linux", env: { TMPDIR: "/var/tmp" }, uid })).toBe(`/var/tmp/sandpit-${uid}`);
    expect(runtimeDir({ platform: "darwin", env: {}, uid })).toBe(`/tmp/sandpit-${uid}`);
  });

  it("uses the home folder on macOS", () => {
    const uid = 4_000_000_001;
    const env = { HOME: "/Users/me", TMPDIR: "/var/tmp" };
    expect(runtimeDir({ platform: "darwin", env, uid })).toBe("/Users/me/.sandpit/run");
    expect(runtimeDir({ platform: "linux", env, uid })).toBe(`/var/tmp/sandpit-${uid}`);
    // The longest home folder: the socket paths of a sandbox fit in 103 bytes.
    const longest = `/Users/${"a".repeat(42)}`;
    expect(macRuntimeDir(longest)).toBe(`${longest}/.sandpit/run`);
    expect(macRuntimeDir(`${longest}a`)).toBe("");
    expect(runtimeDir({ platform: "darwin", env: { ...env, HOME: `${longest}a` }, uid })).toBe(`/var/tmp/sandpit-${uid}`);
  });

  it("uses LOCALAPPDATA on Windows", () => {
    const env = { LOCALAPPDATA: "C:\\Users\\me\\AppData\\Local" };
    expect(runtimeDir({ platform: "win32", env })).toBe("C:\\Users\\me\\AppData\\Local\\sandpit\\run");
    expect(() => runtimeDir({ platform: "win32", env: {} })).toThrow(/LOCALAPPDATA/);
    expect(() => runtimeDir({ platform: "win32", env: { LOCALAPPDATA: "relative" } })).toThrow(/SANDPIT_RUNTIME_DIR/);
  });
});

describe("defaultSocket", () => {
  it("is sandpitd.sock on Linux and macOS", () => {
    expect(defaultSocket({ platform: "linux", env: { SANDPIT_RUNTIME_DIR: "/srv/sp" } })).toBe("/srv/sp/sandpitd.sock");
  });

  it("is the pipe of the user on Windows", () => {
    const env = { LOCALAPPDATA: "C:\\Users\\me\\AppData\\Local" };
    expect(defaultSocket({ platform: "win32", env, sid: testSID })).toBe(`\\\\.\\pipe\\sandpitd-${testSID}-33262805`);
  });
});

describe("parseWhoami", () => {
  it("reads the SID", () => {
    expect(parseWhoami(`"host\\me","${testSID}"\r\n`)).toBe(testSID);
    expect(parseWhoami("")).toBe("unknown");
    expect(parseWhoami('"host\\me","not a sid"')).toBe("unknown");
    expect(parseWhoami('"host\\me","S-1-5-21-1-2;x"')).toBe("unknown");
  });
});

const uid = process.getuid?.() ?? -1;

describe.skipIf(process.platform === "win32")("checkRuntimeDir", () => {
  let root: string;

  beforeAll(() => {
    root = mkdtempSync(join(tmpdir(), "sandpit-ts-paths-"));
  });

  afterAll(() => {
    rmSync(root, { recursive: true, force: true });
  });

  function dir(name: string, mode = 0o700): string {
    const d = join(root, name);
    mkdirSync(d);
    chmodSync(d, mode);
    return d;
  }

  it("accepts a private folder and a missing folder", () => {
    expect(() => checkRuntimeDir(dir("good"))).not.toThrow();
    expect(() => checkRuntimeDir(dir("group-read", 0o750))).not.toThrow();
    expect(() => checkRuntimeDir(join(root, "missing"))).not.toThrow();
  });

  it("refuses a folder that other users can change", () => {
    const d = dir("open", 0o777);
    expect(() => checkRuntimeDir(d)).toThrow(UnsafeDirError);
    try {
      checkRuntimeDir(d);
    } catch (err) {
      expect((err as UnsafeDirError).why).toBe("can be changed by other users (mode 0777)");
      expect((err as UnsafeDirError).hint).toContain("SANDPIT_RUNTIME_DIR");
    }
    expect(() => checkRuntimeDir(dir("group-write", 0o770))).toThrow(/mode 0770/);
  });

  it("refuses a link and a file", () => {
    const target = dir("target");
    const link = join(root, "link");
    symlinkSync(target, link);
    expect(() => checkRuntimeDir(link)).toThrow(/is a symbolic link/);
    const file = join(root, "file");
    writeFileSync(file, "");
    expect(() => checkRuntimeDir(file)).toThrow(/is not a folder/);
  });

  it("refuses a folder of another user", () => {
    const d = dir("other");
    expect(() => checkRuntimeDir(d, { uid: uid + 1 })).toThrow(/belongs to another user/);
  });

  it.skipIf(uid !== 0)("refuses a folder that root gave to another user", () => {
    const d = dir("chowned");
    chownSync(d, 12345, 12345);
    expect(() => checkRuntimeDir(d)).toThrow(`runtime folder ${d} belongs to another user (uid 12345)`);
  });

  it("is run by resolveHost for the local daemon", () => {
    const good = dir("resolve");
    expect(resolveHost("", { platform: "linux", env: { SANDPIT_RUNTIME_DIR: good } })).toEqual({
      kind: "local",
      socket: join(good, "sandpitd.sock"),
      user: "",
      hostname: "",
      port: "",
    });
    const open = dir("resolve-open", 0o777);
    expect(() => resolveHost(" ", { platform: "linux", env: { SANDPIT_RUNTIME_DIR: open } })).toThrow(UnsafeDirError);
    // A host value does not use the runtime folder.
    expect(resolveHost("unix:///x.sock", { platform: "linux", env: { SANDPIT_RUNTIME_DIR: open } }).socket).toBe("/x.sock");
  });
});

describe("resolveHost on Windows", () => {
  it("selects the pipe of the user", () => {
    const h = resolveHost("", { platform: "win32", env: { LOCALAPPDATA: "C:\\Users\\me\\AppData\\Local" }, sid: testSID });
    expect(h.kind).toBe("local");
    expect(h.socket).toBe(`\\\\.\\pipe\\sandpitd-${testSID}-33262805`);
    expect(resolveHost("npipe:////./pipe/x", { platform: "win32" }).socket).toBe("\\\\.\\pipe\\x");
  });
});
