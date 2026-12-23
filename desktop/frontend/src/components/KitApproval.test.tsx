// <KitApproval>: the widenings with their warnings, a box for each
// optional capability type, the kept volumes as the CLI shows them, the
// note on entries that are not shown, and the probes as plain text.

import { fireEvent, render, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { kitApproval } from "../mock/data.ts";
import { probes } from "../mock/probes.ts";
import { KitApproval, MaxShown } from "./KitApproval.tsx";

describe("KitApproval", () => {
  it("shows the new permissions, the optional types and the kept volumes", () => {
    const kit = kitApproval(Date.now()).kit;
    const onToggle = vi.fn();
    render(<KitApproval kit={kit} off={[]} onToggle={onToggle} />);
    const rows = screen.getAllByTestId("kit-widening");
    expect(rows.map((r) => r.firstChild?.textContent)).toEqual([
      "storage (volume@1): /home/agent/.npm",
      "network.runtime.allow (network-policy@2): registry.npmjs.org:443",
      "privileged (dockerd@1): Docker engine",
    ]);
    expect(within(rows[2]).getByTestId("kit-widening-warning").textContent).toContain("runs as root");
    const kept = screen.getAllByTestId("kit-kept-volume").map((r) => r.textContent);
    expect(kept).toEqual(["Kept volume: /home/agent/.npm (volume 0123456789abcdef, 1.50 GiB)", "Kept volume: /var/lib/docker (volume fedcba9876543210)"]);
    const box = screen.getByTestId("kit-optional-box") as HTMLInputElement;
    expect(box.checked).toBe(true);
    expect(screen.getByTestId("kit-optional-item").dataset.type).toBe("port@1");
    fireEvent.click(box);
    expect(onToggle).toHaveBeenCalledWith("com.docker.sandbox/port@1", false);
    expect(screen.queryByTestId("kit-more")).toBeNull();
  });

  it("shows a cleared box for a type that is off, and disables the boxes", () => {
    const kit = kitApproval(Date.now()).kit;
    render(<KitApproval kit={kit} off={["com.docker.sandbox/port@1"]} disabled onToggle={() => {}} />);
    const box = screen.getByTestId("kit-optional-box") as HTMLInputElement;
    expect(box.checked).toBe(false);
    expect((screen.getByTestId("kit-optional") as HTMLFieldSetElement).disabled).toBe(true);
  });

  it("tells how many entries it does not show", () => {
    const kit = kitApproval(Date.now()).kit!;
    kit.widenings = Array.from({ length: MaxShown + 5 }, (_, i) => ({ kind: "storage", type: "volume@1", detail: `/v${i}` }));
    render(<KitApproval kit={kit} more={3} off={[]} onToggle={() => {}} />);
    expect(screen.getAllByTestId("kit-widening").length).toBe(MaxShown);
    expect(screen.getByTestId("kit-more").textContent).toContain("8 more entries are not shown.");
  });

  it("says when the kits ask for nothing new", () => {
    render(<KitApproval kit={{ identity: "x", widenings: [] }} off={[]} onToggle={() => {}} />);
    expect(screen.getByText("The kits ask for no new permissions.")).toBeTruthy();
    expect(screen.queryByTestId("kit-optional")).toBeNull();
    expect(screen.queryByTestId("kit-kept")).toBeNull();
  });

  it("shows the probes only as text", () => {
    const kit = kitApproval(Date.now(), { xss: true }).kit;
    const { container } = render(<KitApproval kit={kit} off={[]} onToggle={() => {}} />);
    expect(container.querySelector("img, iframe, script, svg, a, object, embed")).toBeNull();
    expect(window.__xss).toBeUndefined();
    expect(container.textContent).toContain(probes.img.slice(0, 20));
    expect(container.textContent).not.toContain("\u202E");
    expect(container.textContent).not.toContain("\u0007");
  });
});
