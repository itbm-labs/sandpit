// <PathText> shows the full path in two parts, as clean text.

import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { probes } from "../mock/probes.ts";
import { PathText } from "./PathText.tsx";

function cell(value: unknown, empty?: string): HTMLElement {
  return render(<PathText value={value} empty={empty} />).container.firstElementChild as HTMLElement;
}

describe("<PathText>", () => {
  it("shows the start and the last part of a path", () => {
    const el = cell("/home/dev/src/web");
    expect([...el.children].map((e) => e.textContent)).toEqual(["/home/dev/src/", "web"]);
    expect(el.textContent).toBe("/home/dev/src/web");
    expect(el.title).toBe("/home/dev/src/web");
  });

  it("tells the style sheet the width of the last part", () => {
    const width = (path: string) => cell(path).style.getPropertyValue("--tail");
    expect(width("/home/dev/web")).toBe("3");
    expect(width("/home/dev/設計")).toBe("4");
  });

  it("shows a text for no path", () => {
    const el = cell("", "No folder");
    expect(el.textContent).toBe("No folder");
    expect(el.hasAttribute("title")).toBe(false);
    expect(cell(undefined).textContent).toBe("");
  });

  it("shows untrusted text as clean text", () => {
    const el = cell("/home/dev/" + probes.bidi);
    expect(el.textContent).toBe("/home/dev/invoice-\uFFFDfdp.exe");
    expect(el.title).toBe("/home/dev/invoice-\uFFFDfdp.exe");
    expect(cell("/home/" + probes.img).querySelector("img")).toBeNull();
  });
});
