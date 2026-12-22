// The mock terminal stream "sandpit.attach" speaks the frame format of
// the daemon, so that the terminal tab can run against it.

import { describe, expect, it } from "vitest";
import { TerminalService } from "../lib/services.ts";
import { Stream } from "./runtime.ts";

function frames(s: ReturnType<typeof Stream>) {
  const got: Array<{ type: number; text: string }> = [];
  s.onmessage = (e) => {
    const b = new Uint8Array(e.data as ArrayBuffer);
    got.push({ type: b[0], text: new TextDecoder().decode(b.slice(1)) });
  };
  return got;
}

const open = (s: ReturnType<typeof Stream>) => new Promise<void>((r) => (s.onopen = () => r()));
const wait = (ms: number) => new Promise((r) => setTimeout(r, ms));

describe("mock attach stream", () => {
  it("greets, echoes stdin and exits", async () => {
    const info = await TerminalService.Open("sb-7f3a9c", "shell", 80, 24);
    expect(info?.stream).toBe("sandpit.attach");
    const s = Stream(info!.stream);
    const got = frames(s);
    await open(s);
    s.send(JSON.stringify({ exec_id: info!.exec_id, cols: 80, rows: 24 }));
    await wait(10);
    expect(got[0]).toEqual({ type: 1, text: "hello from the sandbox\r\n$ " });
    s.send(new Uint8Array([0, ...new TextEncoder().encode("hi\r")]));
    await wait(10);
    expect(got.map((f) => f.text).join("")).toContain("hi\r\nhi\r\n$ ");
    s.send(new Uint8Array([0, ...new TextEncoder().encode("exit\r")]));
    await wait(10);
    expect(got.at(-1)).toEqual({ type: 4, text: '{"exit_code":0}' });
  });

  it("refuses an unknown session", async () => {
    const s = Stream("sandpit.attach");
    const got = frames(s);
    await open(s);
    s.send(JSON.stringify({ exec_id: "exec-nope", cols: 80, rows: 24 }));
    await wait(10);
    expect(got).toEqual([{ type: 9, text: "the terminal session is not known" }]);
  });

  it("refuses a terminal in a stopped sandbox", async () => {
    await expect(TerminalService.Open("sb-c4e512", "agent", 80, 24)).rejects.toMatchObject({ cause: { code: "conflict" } });
  });
});
