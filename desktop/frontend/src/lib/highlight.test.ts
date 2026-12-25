// @vitest-environment node

import { describe, expect, it } from "vitest";
import { highlight, langOf, MaxLine, type Token } from "./highlight.ts";

/** code returns the tokens of a file as "kind:text", with no plain text. */
function code(path: string, ...lines: string[]): string[][] {
  return highlight(lines, langOf(path)).map((l) => l.filter((t) => t.kind !== "text").map((t) => `${t.kind}:${t.text}`));
}

const text = (l: Token[]) => l.map((t) => t.text).join("");

describe("highlight", () => {
  it("knows a language by the name of the file", () => {
    for (const p of ["src/a.ts", "A.GO", "x/Makefile", "Dockerfile", "Dockerfile.dev", ".envrc", "a.b.yml", "go.mod"]) {
      expect(langOf(p), p).not.toBeNull();
    }
    for (const p of ["LICENSE", "notes.txt", "ts", ".ts", "a.unknown", "", "__proto__", "a.constructor"]) {
      expect(langOf(p), p).toBeNull();
    }
  });

  it("colours code", () => {
    expect(code("a.ts", 'const Port: number = 80; // "no" text')).toEqual([
      ["keyword:const", "type:Port", "keyword:number", "number:80", 'comment:// "no" text'],
    ]);
    expect(code("a.ts", "x = 'it\\'s' + \"b\" // c")).toEqual([["string:'it\\'s'", 'string:"b"', "comment:// c"]]);
    expect(code("a.go", "var r rune = 'x' // \\n", "s := `a", "b` + \"c\"")).toEqual([
      ["keyword:var", "keyword:rune", "string:'x'", "comment:// \\n"],
      ["string:`a"],
      ["string:b`", 'string:"c"'],
    ]);
    expect(code("a.rs", "fn f<'a>(s: &'a str) -> char { 'z' }")).toEqual([["keyword:fn", "keyword:str", "keyword:char", "string:'z'"]]);
    expect(code("a.sql", "Select 'a' From t -- c")).toEqual([["keyword:Select", "string:'a'", "keyword:From", "comment:-- c"]]);
  });

  it("goes on with a comment or a text in the next line", () => {
    expect(code("a.css", "/* one", "two */ a { color: red; }")).toEqual([["comment:/* one"], ["comment:two */"]]);
    expect(code("a.py", 'def f():', '  """Doc', '  text""" + 1')).toEqual([["keyword:def"], ['string:"""Doc'], ['string:  text"""', "number:1"]]);
  });

  it("knows the names of a configuration file", () => {
    expect(code("a.yaml", "- name: \"x\" # note", "url: http://a/#b", "it's: a")).toEqual([
      ["name:- name", 'string:"x"', "comment:# note"],
      ["name:url"],
      [],
    ]);
    expect(code("a.toml", "[server.tls]", "port = 80")).toEqual([["name:[server.tls]"], ["name:port", "number:80"]]);
    expect(code("a.json", '  "a": "b",')).toEqual([['name:"a"', 'string:"b"']]);
    expect(code("Makefile", "build: test", "\tgo build $(FLAGS) # x")).toEqual([["name:build"], ["name:$(FLAGS)", "comment:# x"]]);
    expect(code("a.sh", 'export A="$B"', "echo ${A}#b")).toEqual([["keyword:export", 'string:"$B"'], ["name:${A}"]]);
  });

  it("knows tags and headings", () => {
    expect(code("a.html", '<!-- a --><a href="x">it\'s 1</a>')).toEqual([
      ["comment:<!-- a -->", "keyword:<a", "name:href", 'string:"x"', "keyword:>", "keyword:</a>"],
    ]);
    expect(code("a.md", "# Title", "text `code` don't")).toEqual([["keyword:# Title"], ["string:`code`"]]);
  });

  // The lines come from a guest: no line may lose a character, stop the
  // tokenizer or take a long time.
  it("keeps each character of random lines", () => {
    const parts = ["/*", "*/", "//", "#", "--", "<!--", "-->", "<a", ">", "/>", '"', "'", "`", '"""', "'''", "\\", "$", "${", "}", "$(", "@", "x", "If", "0x", "1e", ".", ":", "=", " ", "\t", "[", "]", "é", "\ufffd", "<", "&", "- "];
    const names = ["a.ts", "a.go", "a.rs", "a.c", "a.php", "a.py", "a.rb", "a.sh", "a.yaml", "a.toml", "a.tf", "a.json", "a.css", "a.sql", "a.lua", "a.html", "a.md", "a.txt"];
    let seed = 7;
    const rnd = (n: number) => {
      seed = (Math.imul(seed, 1103515245) + 12345) & 0x7fffffff;
      return seed % n;
    };
    for (let run = 0; run < 3000; run++) {
      const lines = Array.from({ length: 1 + rnd(4) }, () => Array.from({ length: rnd(14) }, () => parts[rnd(parts.length)]).join(""));
      const name = names[rnd(names.length)];
      const got = highlight(lines, langOf(name));
      expect(got.map(text), `${name} ${JSON.stringify(lines)}`).toEqual(lines);
      expect(got.flat().every((t) => t.text !== ""), name).toBe(true);
    }
  });

  it("reads long lines in a short time", () => {
    const long = ["a", "'", '"', "\\", "/", "/*", "<", "- ", "$(", "${", "1", "#", " ", "a:", "\"\\", "-"].map((s) => s.repeat(2000 / s.length));
    const start = performance.now();
    for (const name of ["a.ts", "a.rs", "a.yaml", "a.toml", "a.json", "a.html", "a.css", "a.sh", "a.md"]) {
      expect(highlight(long, langOf(name)).map(text)).toEqual(long);
    }
    expect(performance.now() - start).toBeLessThan(5000);
  });

  // Each of these marks opens a text or a variable that has no end. A
  // tokenizer that looks for the end again at each mark needs minutes for
  // these lines.
  it("looks for the end of a text one time", () => {
    const start = performance.now();
    for (const [name, mark] of [
      ["a.ts", '\\"'],
      ["a.ts", "\\'"],
      ["a.go", '\\"'],
      ["a.json", '\\"'],
      ["a.sql", "\\'"],
      ["a.sh", "${"],
      ["Dockerfile", "a${$"],
    ]) {
      const long = Array.from({ length: 4 }, () => mark.repeat(Math.floor(MaxLine / mark.length)));
      expect(highlight(long, langOf(name)).map(text), name).toEqual(long);
    }
    expect(performance.now() - start).toBeLessThan(5000);
  }, 120_000);

  it("knows a text and a variable after one with no end", () => {
    expect(code("a.ts", `\\"a\\" 'b'`)).toEqual([["string:'b'"]]);
    expect(code("a.sh", "echo ${A ${B}")).toEqual([["name:${B}"]]);
  });

  it("gives no colours to a very long line", () => {
    const long = "/* " + "x ".repeat(MaxLine);
    expect(highlight([long, "const a"], langOf("a.ts"))).toEqual([
      [{ kind: "text", text: long }],
      [
        { kind: "keyword", text: "const" },
        { kind: "text", text: " a" },
      ],
    ]);
  });
});
