// The colours of code in the Changes tab: a small tokenizer for the common
// languages. It knows comments, texts, numbers, keywords and the names of
// types, and no grammar. A line that it does not understand shows with no
// colours, and no line loses a character: the tokens of a line always make
// the line again.
//
// The code comes from a guest. The tokens are text for React text nodes,
// and never HTML. No part below reads the rest of a line more than one time
// for the same mark, so that no line can make the tokenizer slow.

export type TokenKind = "text" | "comment" | "string" | "keyword" | "number" | "type" | "name";

export interface Token {
  kind: TokenKind;
  text: string;
}

interface Quote {
  open: string;
  close: string;
  /** multi tells that the text can go on in the next line. */
  multi?: boolean;
  /** raw tells that a backslash does not hide the end. */
  raw?: boolean;
}

/** Lang are the rules of a language. */
export interface Lang {
  /** line starts a comment that goes to the end of the line. */
  line: readonly string[];
  /** spaced tells that such a comment starts the line or comes after a space, as in a shell. */
  spaced?: boolean;
  block?: readonly [string, string];
  quotes: readonly Quote[];
  /** chars tells that '...' holds one character, and that a single ' has another use. */
  chars?: boolean;
  keywords: ReadonlySet<string>;
  /** anyCase tells that the keywords have no case, as in SQL. */
  anyCase?: boolean;
  /** types tells that a word with a first capital is a type. */
  types?: boolean;
  /** name finds a name at the start of a line, for example the key of a YAML line. */
  name?: RegExp;
  /** variable finds a variable, for example $HOME. */
  variable?: RegExp;
  /** markup has the comments and the tags of HTML. */
  markup?: boolean;
  /** heading tells that a line with # is a heading. */
  heading?: boolean;
}

const words = (s: string): ReadonlySet<string> => new Set(s.split(" "));
const none: ReadonlySet<string> = new Set();

const double: Quote = { open: '"', close: '"' };
const single: Quote = { open: "'", close: "'" };
const tick: Quote = { open: "`", close: "`", multi: true };
const block = ["/*", "*/"] as const;

const js: Lang = {
  line: ["//"],
  block,
  quotes: [double, single, tick],
  types: true,
  keywords: words(
    "abstract as async await break case catch class const continue debugger declare default delete do else enum export extends false finally for from function get if implements import in instanceof interface is keyof let namespace new null of private protected public readonly return satisfies set static super switch this throw true try type typeof undefined unknown var void while with yield any boolean never number object string",
  ),
};

const go: Lang = {
  line: ["//"],
  block,
  quotes: [double, { ...tick, raw: true }],
  chars: true,
  types: true,
  keywords: words(
    "break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var any bool byte error false float32 float64 int int16 int32 int64 int8 iota nil rune string true uint uint16 uint32 uint64 uint8 uintptr",
  ),
};

const rust: Lang = {
  line: ["//"],
  block,
  quotes: [{ ...double, multi: true }],
  chars: true,
  types: true,
  keywords: words(
    "as async await break const continue crate dyn else enum extern false fn for if impl in let loop match mod move mut pub ref return self static struct super trait true type unsafe use where while bool char f32 f64 i128 i16 i32 i64 i8 isize str u128 u16 u32 u64 u8 usize",
  ),
};

// The languages with the comments and the texts of C.
const c: Lang = {
  line: ["//"],
  block,
  quotes: [double],
  chars: true,
  types: true,
  keywords: words(
    "abstract auto bool boolean break byte case catch char class const constexpr continue default delete do double else enum explicit export extends extern false final finally float for foreach friend fun func goto guard if implements import in init inline int interface internal is let long mutable namespace new nil noexcept null nullptr object open operator optional out override package private protected protocol public readonly record ref register return sealed self short signed sizeof static string struct super switch synchronized template this throw throws trait true try typedef typename union unsigned using val var virtual void volatile when where while yield #define #elif #else #endif #error #if #ifdef #ifndef #include #pragma #undef",
  ),
};

const php: Lang = {
  ...c,
  line: ["//", "#"],
  quotes: [double, single],
  chars: false,
  variable: /\$[A-Za-z_]\w*/y,
  keywords: words(
    "abstract and array as break callable case catch class clone const continue declare default do echo else elseif enum extends false final finally fn for foreach function global if implements include instanceof interface isset match namespace new null or print private protected public readonly require require_once return static switch throw trait true try unset use var while yield",
  ),
};

const python: Lang = {
  line: ["#"],
  quotes: [{ open: '"""', close: '"""', multi: true }, { open: "'''", close: "'''", multi: true }, double, single],
  types: true,
  keywords: words(
    "False None True and as assert async await break case class continue def del elif else except finally for from global if import in is lambda match nonlocal not or pass raise return self try while with yield",
  ),
};

const ruby: Lang = {
  line: ["#"],
  quotes: [double, single],
  types: true,
  variable: /@{1,2}[A-Za-z_]\w*/y,
  keywords: words(
    "alias and begin break case class def defined? do else elsif end ensure false for if in module next nil not or redo require rescue retry return self super then true undef unless until when while yield",
  ),
};

const shell: Lang = {
  line: ["#"],
  spaced: true,
  quotes: [{ ...double, multi: true }, { ...single, multi: true, raw: true }],
  name: /^(?:[A-Za-z_]\w*(?==)|[\w./%$(){}-]+(?=\s*:(?:\s|$)))/,
  variable: /\$(?:\w+|\{[^{}]*\}|\([\w.-]+\)|[@*#?$!<^])/y,
  keywords: words(
    "break case continue do done elif else endif esac exit export fi for function if ifdef ifeq ifndef ifneq in include local return set shift then trap unset until while FROM RUN CMD LABEL MAINTAINER EXPOSE ENV ADD COPY ENTRYPOINT VOLUME USER WORKDIR ARG ONBUILD STOPSIGNAL HEALTHCHECK SHELL AS",
  ),
};

const config = words("true false null yes no on off");

const yaml: Lang = {
  line: ["#"],
  spaced: true,
  quotes: [double, single],
  name: /^\s*(?:- +)*[^\s:#"'{[&*!|>-][^:#"']*(?=:(?:\s|$))/,
  keywords: config,
};

const toml: Lang = {
  line: ["#", ";"],
  spaced: true,
  quotes: [{ open: '"""', close: '"""', multi: true }, { open: "'''", close: "'''", multi: true, raw: true }, double, single],
  name: /^\s*(?:\[[^\]]*\]+|[\w."-]+(?=\s*=))/,
  keywords: config,
};

const hcl: Lang = {
  line: ["#", "//"],
  block,
  quotes: [double],
  name: /^\s*[\w-]+(?=\s*=)/,
  keywords: words("data false for if in locals module null output provider resource terraform true variable"),
};

const json: Lang = { line: ["//"], block, quotes: [double], name: /^\s*"(?:[^"\\]|\\.)*"(?=\s*:)/, keywords: config };

const css: Lang = {
  line: [],
  block,
  quotes: [double, single],
  name: /^\s*[a-z-]+(?=\s*:\s)/,
  variable: /@[a-z-]+|--[\w-]+|#[\da-fA-F]{3,8}\b/y,
  keywords: words("important auto inherit initial none unset"),
};

const sql: Lang = {
  line: ["--"],
  block,
  quotes: [single, double],
  anyCase: true,
  keywords: words(
    "add all alter and as asc begin between by cascade case check column commit constraint create cross default delete desc distinct drop else end exists false foreign from full function group having if in index inner insert into is join key left like limit not null offset on or order outer primary references returning right rollback select set table then true union unique update using values view when where with",
  ),
};

const lua: Lang = {
  line: ["--"],
  quotes: [double, single],
  keywords: words("and break do else elseif end false for function goto if in local nil not or repeat return then true until while"),
};

const markup: Lang = { line: [], quotes: [double, single], keywords: none, markup: true };
const markdown: Lang = { line: [], quotes: [{ ...tick, multi: false, raw: true }], keywords: none, heading: true };

const byExtension = new Map<string, Lang>();
for (const [lang, exts] of [
  [js, "js jsx mjs cjs ts tsx mts cts"],
  [go, "go"],
  [rust, "rs"],
  [c, "c h cc cpp cxx hh hpp java kt kts cs swift scala dart proto groovy gradle m mm zig"],
  [php, "php"],
  [python, "py pyi"],
  [ruby, "rb rake gemspec"],
  [shell, "sh bash zsh fish mk dockerfile env"],
  [yaml, "yaml yml"],
  [toml, "toml ini cfg conf properties"],
  [hcl, "tf tfvars hcl"],
  [json, "json jsonc json5"],
  [css, "css scss less"],
  [sql, "sql"],
  [lua, "lua"],
  [markup, "html htm xml svg vue svelte xhtml plist"],
  [markdown, "md markdown mdx"],
] as const) {
  for (const e of exts.split(" ")) {
    byExtension.set(e, lang);
  }
}

const byName = new Map<string, Lang>([
  ["makefile", shell],
  ["gnumakefile", shell],
  ["dockerfile", shell],
  ["containerfile", shell],
  ["gemfile", ruby],
  ["rakefile", ruby],
  ["go.mod", go],
  [".bashrc", shell],
  [".zshrc", shell],
  [".profile", shell],
  [".envrc", shell],
  [".gitignore", shell],
  [".dockerignore", shell],
  [".editorconfig", toml],
  [".gitconfig", toml],
]);

/** langOf returns the rules for the name of a file, or null when the app does not know its language. */
export function langOf(path: string): Lang | null {
  const name = path.slice(path.lastIndexOf("/") + 1).toLowerCase();
  const dot = name.lastIndexOf(".");
  return byName.get(name) ?? (dot > 0 ? byExtension.get(name.slice(dot + 1)) : undefined) ?? (name.startsWith("dockerfile.") ? shell : null);
}

/**
 * MaxLine is the most characters of a line that gets colours. A longer line
 * is usually not written by a person, and each colour costs an element of
 * the page.
 */
export const MaxLine = 20_000;

/** Open is what a line leaves open for the next line. */
type Open = { kind: "string" | "comment"; close: string; raw: boolean } | { kind: "tag" } | null;

const word = /[A-Za-z_$\u0080-\uffff][\w$\u0080-\uffff]*|#[a-z]+/y;
const numeral = /0[xXbBoO][\da-fA-F_]+\w*|\d[\d_]*(?:\.\d[\d_]*)?(?:[eE][+-]?\d+)?[\w%]*/y;
const character = /'(?:\\[^']{1,9}|[^'\\]{1,2})'/y;
const tagName = /<[/!?]?[A-Za-z][\w:.-]*/y;
const attribute = /[A-Za-z_@:#][\w@:.-]*/y;

function at(re: RegExp, line: string, i: number): string {
  re.lastIndex = i;
  return re.exec(line)?.[0] ?? "";
}

/** endOf returns the place after the end of a text or a comment, or -1. */
function endOf(line: string, from: number, close: string, raw: boolean): number {
  for (let i = from; i < line.length; i++) {
    if (!raw && line[i] === "\\") {
      i++;
    } else if (line.startsWith(close, i)) {
      return i + close.length;
    }
  }
  return -1;
}

class Line {
  readonly tokens: Token[] = [];
  push(kind: TokenKind, text: string): void {
    const last = this.tokens.at(-1);
    if (text === "") {
      return;
    }
    if (last?.kind === kind) {
      last.text += text;
    } else {
      this.tokens.push({ kind, text });
    }
  }
}

function scan(line: string, lang: Lang, open: Open): { tokens: Token[]; open: Open } {
  const out = new Line();
  let i = 0;
  const take = (kind: TokenKind, n: number) => {
    out.push(kind, line.slice(i, i + n));
    i += n;
  };
  // endless are the closing marks that do not come again in this line. When
  // one text has no end, a later one with the same mark also has none: its
  // opening mark is the second character of an escape of the first text.
  const endless = new Set<string>();
  const quoted = (kind: "string" | "comment", from: number, close: string, raw: boolean, multi: boolean): boolean => {
    const end = endless.has(close) ? -1 : endOf(line, from, close, raw);
    if (end >= 0) {
      take(kind, end - i);
      return true;
    }
    if (multi) {
      take(kind, line.length - i);
      open = { kind, close, raw };
      return true;
    }
    endless.add(close);
    return false;
  };
  if (!open && lang.heading && /^#{1,6}\s/.test(line)) {
    take("keyword", line.length);
  } else if (!open && lang.name) {
    const name = lang.name.exec(line)?.[0] ?? "";
    const space = name.length - name.trimStart().length;
    take("text", space);
    take("name", name.length - space);
  }
  while (i < line.length) {
    if (open && open.kind !== "tag") {
      const was = open;
      open = null;
      quoted(was.kind, i, was.close, was.raw, true);
      continue;
    }
    const ch = line[i];
    if (lang.markup && !open) {
      if (line.startsWith("<!--", i)) {
        quoted("comment", i + 4, "-->", true, true);
        continue;
      }
      const tag = at(tagName, line, i);
      if (tag) {
        take("keyword", tag.length);
        open = { kind: "tag" };
      } else {
        const next = line.indexOf("<", i + 1);
        take("text", (next < 0 ? line.length : next) - i);
      }
      continue;
    }
    if (open && (ch === ">" || line.startsWith("/>", i) || line.startsWith("?>", i))) {
      take("keyword", ch === ">" ? 1 : 2);
      open = null;
      continue;
    }
    if (lang.line.some((s) => line.startsWith(s, i)) && (!lang.spaced || i === 0 || /\s/.test(line[i - 1]))) {
      take("comment", line.length - i);
      continue;
    }
    if (lang.block && line.startsWith(lang.block[0], i)) {
      quoted("comment", i + lang.block[0].length, lang.block[1], true, true);
      continue;
    }
    const q = lang.quotes.find((x) => line.startsWith(x.open, i));
    // Inside a tag, a text can go on in the next line, but the app then
    // shows only this line of it as a text.
    if (q && quoted("string", i + q.open.length, q.close, !!q.raw || !!open, !!q.multi && !open)) {
      continue;
    }
    if (lang.chars && ch === "'") {
      const lit = at(character, line, i);
      if (lit) {
        take("string", lit.length);
        continue;
      }
    }
    if (open) {
      const attr = at(attribute, line, i);
      take(attr ? "name" : "text", Math.max(1, attr.length));
      continue;
    }
    const variable = lang.variable ? at(lang.variable, line, i) : "";
    if (variable) {
      take("name", variable.length);
      continue;
    }
    const w = at(word, line, i);
    if (w) {
      const key = lang.keywords.has(lang.anyCase ? w.toLowerCase() : w);
      take(key ? "keyword" : lang.types && /^[A-Z]/.test(w) ? "type" : "text", w.length);
      continue;
    }
    const n = lang.heading || lang.markup ? "" : at(numeral, line, i);
    take(n ? "number" : "text", Math.max(1, n.length));
  }
  return { tokens: out.tokens, open };
}

/**
 * highlight returns the tokens of each line. A comment or a text can go
 * over more than one line. With no language, and for a line over MaxLine,
 * the line is one token.
 */
export function highlight(lines: readonly string[], lang: Lang | null): Token[][] {
  let open: Open = null;
  return lines.map((line) => {
    if (!lang || line.length > MaxLine) {
      open = null;
      return line === "" ? [] : [{ kind: "text", text: line }];
    }
    const r = scan(line, lang, open);
    open = r.open;
    return r.tokens;
  });
}
