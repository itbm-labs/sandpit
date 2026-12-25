#!/usr/bin/env python3
"""Prepare the sources of the documentation site.

The pages of the repository are GitHub Markdown, and they must stay readable
on GitHub. This script copies docs/ to a temporary folder and changes only the
copy, so that the site generator (Zensical, which reads Python-Markdown) shows
the same page:

- docs/index.md becomes the page "All pages", and its order is the navigation
  of the site. website/home.md is the home page.
- Each heading gets the anchor that GitHub gives it.
- A link to a file outside docs/ becomes a link to the repository.
- docs/cli.md becomes one page for each command group. The page cli.md keeps
  the old anchors, and leads to the new pages.
- The items of the lists get the indentation that Python-Markdown needs.

The script uses only the standard library. "make docs-site" runs it.
"""

from __future__ import annotations

import argparse
import json
import posixpath
import re
import shutil
import sys
from dataclasses import dataclass, field
from pathlib import Path

REPO = "https://github.com/itbm-labs/sandpit"
INDEX = "all-pages.md"  # docs/index.md on the site
MARKER = ".sandpit-docs-site"  # the script made the folder that has this file

FENCE = re.compile(r"^(\s*)(`{3,}|~{3,})(.*)$")
HEADING = re.compile(r"^(#{1,6})\s+(.+?)\s*#*$")
ITEM = re.compile(r"^( {0,3})([-*+]|\d{1,9}[.)])( +)(?=\S)")
LINK = re.compile(r"(\]\(<?)([^)\s>]+)(>?(?:\s+\"[^\"]*\")?\))")
REF_LINK = re.compile(r"^(\[[^\]^][^\]]*\]:\s+<?)(\S+?)(>?\s*)$")
CODE_SPAN = re.compile(r"(`+)(?:(?!\1).|(?<!`)\1`+)*?\1")


class SiteError(Exception):
    """A problem in a page. The message names the page."""


def slug(text: str) -> str:
    """Return the anchor that GitHub gives to a heading with this text."""
    text = re.sub(r"!?\[([^\]]*)\]\([^)]*\)", r"\1", text)
    out = []
    for char in text.lower():
        if char == " ":
            out.append("-")
        elif char in "-_" or char.isalpha() or char.isdigit():
            out.append(char)
    return "".join(out)


def split_fences(text: str):
    """Yield (line, in_code) for each line. A fence line is in the code."""
    fence = ""
    for line in text.split("\n"):
        match = FENCE.match(line)
        if fence:
            yield line, True
            if match and match[2].startswith(fence) and not match[3].strip():
                fence = ""
        elif match and "`" not in match[3]:
            fence = match[2]
            yield line, True
        else:
            yield line, False


@dataclass
class Heading:
    """A heading of a page with its GitHub anchor."""

    level: int
    text: str
    anchor: str


def headings(text: str) -> list[Heading]:
    """Return the headings of a page. A second equal anchor gets -1."""
    out: list[Heading] = []
    count: dict[str, int] = {}
    for line, code in split_fences(text):
        match = None if code else HEADING.match(line)
        if not match:
            continue
        name = slug(match[2])
        n = count.get(name, 0)
        count[name] = n + 1
        out.append(Heading(len(match[1]), match[2], f"{name}-{n}" if n else name))
    return out


def outside_code(line: str, change) -> str:
    """Call change for the parts of a line that are not in a code span."""
    out, last = [], 0
    for match in CODE_SPAN.finditer(line):
        out += [change(line[last : match.start()]), match[0]]
        last = match.end()
    # A link text can have a code span, so a link is in more than one part.
    # The target of a link never has a code span, and LINK needs only "](".
    return "".join([*out, change(line[last:])])


def first_paragraph(text: str) -> str:
    """Return the text of the first paragraph with no markup."""
    lines: list[str] = []
    for line, code in split_fences(text):
        if code or HEADING.match(line) or not line.strip():
            if lines:
                break
            continue
        lines.append(line.strip())
    plain = re.sub(r"!?\[([^\]]*)\]\([^)]*\)", r"\1", " ".join(lines))
    plain = re.sub(r"[`*]", "", plain)
    if plain.endswith(":") and ". " in plain:
        plain = plain[: plain.rfind(". ") + 1]  # the list after it is missing
    if len(plain) > 200:
        cut = plain.rfind(". ", 0, 200)
        plain = plain[: cut + 1] if cut > 40 else plain[:197].rsplit(" ", 1)[0] + "..."
    return plain


def indent_lists(text: str) -> str:
    """Give the content of each list item an indentation of 4 spaces.

    GitHub needs only the width of the marker, for example 2 spaces after
    "- ". Python-Markdown needs 4 spaces for each level. It also needs an empty
    line before a list, and after an item with more than one paragraph.
    """
    out: list[str] = []
    items: list[int] = []  # the content column of each open item
    loose: list[bool] = []  # an open item has an empty line
    previous, fence_indent, fence_level = "", 0, 0
    for line, code in split_fences(text):
        column = len(line) - len(line.lstrip(" "))
        if code:
            if previous != "code":
                fence_indent = column
                fence_level = sum(1 for i in items if i <= column)
                items, loose = items[:fence_level], loose[:fence_level]
            body = line[min(fence_indent, column) :]
            out.append(" " * (4 * fence_level) + body if body else "")
            previous = "code"
            continue
        if not line.strip():
            out.append("")
            loose = [True] * len(items)
            previous = ""
            continue
        level = sum(1 for i in items if i <= column)
        rest = line[items[level - 1] :] if level else line
        marker = ITEM.match(rest)
        opens = len(items) > level  # the line is after an item of this level
        if marker and marker[2][0].isdigit() and previous == "text" and not opens and marker[2][:-1] != "1":
            # On GitHub, only "1." starts a list in a paragraph.
            marker = None
            rest = re.sub(r"^( *\d+)", r"\1\\", rest)
        if not marker and previous == "text" and opens and not HEADING.match(line):
            level, rest = len(items), rest.lstrip(" ")  # the rest of a paragraph
        if marker:
            if previous and (any(loose[level:]) or not opens and not at_item_start(out, level)):
                out.append("")
            start = items[level - 1] if level else 0
            out.append(" " * (4 * level) + rest[len(marker[1]) :])
            items, loose = [*items[:level], start + marker.end()], [*loose[:level], False]
        else:
            items, loose = items[:level], loose[:level]
            out.append(" " * (4 * level) + (rest.lstrip(" ") if level else rest))
        previous = "text"
    return "\n".join(out)


def at_item_start(out: list[str], level: int) -> bool:
    """Tell if the last line is the text of the item that holds the level."""
    return level > 0 and bool(out) and bool(ITEM.match(out[-1][4 * (level - 1) :]))


@dataclass
class Page:
    """A page of the site: its path, its text and where its links start."""

    path: str
    text: str
    source: str  # the path of the page of the repository
    meta: dict = field(default_factory=dict)  # for the generator


@dataclass
class Site:
    """The pages of docs/ and the navigation."""

    root: Path
    branch: str = "main"
    pages: dict[str, Page] = field(default_factory=dict)
    cli: dict[str, str] = field(default_factory=dict)  # anchor -> page of cli/
    groups: list[tuple[str, str]] = field(default_factory=list)

    def load(self) -> None:
        home = (self.root / "website/home.md").read_text(encoding="utf-8")
        meta = {"title": "Documentation", "hide": ["toc"]}
        self.pages["index.md"] = Page("index.md", with_anchors(home), "website/home.md", meta)
        docs = self.root / "docs"
        for file in sorted(docs.rglob("*.md")):
            path = file.relative_to(docs).as_posix()
            text = file.read_text(encoding="utf-8")
            if path == "cli.md":
                self.split_cli(text)
            else:
                name = INDEX if path == "index.md" else path
                self.pages[name] = Page(name, with_anchors(text), f"docs/{path}")

    def split_cli(self, text: str) -> None:
        """Make one page for each group of commands of docs/cli.md."""
        anchored = with_anchors(text)
        parts = split_sections(anchored, 2)
        overview = [parts[0][1]]
        for title, body in parts[1:]:
            commands = split_sections(body, 3)
            if not any(name.startswith("sandpit ") for name, _ in commands[1:]):
                overview.append(body)
                continue
            path = f"cli/{slug(title)}.md"
            self.groups.append((title, path))
            intro = commands[0][1].split("\n", 1)[1].strip("\n")
            rows = [f"## {title} {{#{slug(title)}}}", "", intro, ""]
            new = [f"# {title}: commands {{#{slug(title)}}}", "", intro, ""]
            for name, command in commands[1:]:
                ids = re.findall(r"^#{3,6} .*\{#([^}]+)\}$", command, re.M)
                spans = "".join(f'<span id="{i}"></span>' for i in ids)
                what = first_paragraph(command).split("\n")[0]
                rows.append(f"- {spans}[`{name}`]({path}#{ids[0]}): {what}")
                for i in ids:
                    self.cli[i] = path
                lines = split_fences(command)
                new.append("\n".join(x if code else re.sub(r"^#(#{2,5} )", r"\1", x) for x, code in lines))
            overview.append("\n".join([*rows, ""]))
            what = f"{title}: the commands " + ", ".join(name for name, _ in commands[1:]) + "."
            if len(what) > 200:
                what = what[:200].rsplit(",", 1)[0] + " and more."
            self.pages[path] = Page(path, "\n".join(new), "docs/cli.md", {"description": what})
        self.pages["cli.md"] = Page("cli.md", "\n".join(overview), "docs/cli.md")

    def link(self, page: Page, target: str) -> str:
        """Return the target of a link of page on the site."""
        if re.match(r"^[a-z][a-z0-9+.-]*:|^//", target, re.I):
            return target
        path, _, anchor = target.partition("#")
        if page.path == "cli.md" and path.startswith("cli/"):
            return target  # made by split_cli
        path = posixpath.normpath(
            posixpath.join(posixpath.dirname(page.source), path) if path else page.source
        )
        file = self.root / path
        if path.startswith("../") or not file.exists():
            raise SiteError(f"{page.source}: the link {target} names no file of the repository")
        tail = f"#{anchor}" if anchor else ""
        if not path.startswith("docs/") or file.is_dir():
            kind = "tree" if file.is_dir() else "blob"
            return f"{REPO}/{kind}/{self.branch}/{path}{tail}"
        name = path.removeprefix("docs/")
        if not name.endswith(".md"):
            pass  # a picture or a schema, at the same place as in docs/
        elif name == "index.md":
            name = INDEX
        elif name == "cli.md":
            name = self.cli.get(anchor, name)
        if name == page.path and anchor:
            return tail
        return posixpath.relpath(name, posixpath.dirname(page.path) or ".") + tail

    def render(self, page: Page) -> str:
        """Return the text of a page for the generator."""

        def links(part: str) -> str:
            return LINK.sub(lambda m: m[1] + self.link(page, m[2]) + m[3], part)

        out = []
        for line, code in split_fences(page.text):
            if not code:
                line = outside_code(line, links)
                line = REF_LINK.sub(lambda m: m[1] + self.link(page, m[2]) + m[3], line)
                if line.lstrip().startswith("|"):
                    # Python-Markdown shows the "\" of "\|" in a code span.
                    line = CODE_SPAN.sub(lambda m: m[0].replace("\\|", "|"), line)
            out.append(line)
        meta = json.dumps({"description": first_paragraph(page.text), **page.meta}, ensure_ascii=False)
        return f"---\n{meta}\n---\n\n" + indent_lists("\n".join(out))

    def nav(self) -> list:
        """Return the navigation: the links of docs/index.md in their order.

        A heading is a section. A short line that ends with ":" is a part of
        the section, for example "Work with sandboxes:".
        """
        nav: list = [{"Home": "index.md"}]
        section: list = nav
        part: list = nav
        seen = {"index.md", INDEX}
        page = self.pages[INDEX]
        for line, code in split_fences(page.text):
            if code:
                continue
            heading = HEADING.match(line)
            if heading and len(heading[1]) == 2:
                section = part = []
                nav.append({re.sub(r"\s*\{#.*\}$", "", heading[2]): section})
                continue
            label = re.fullmatch(r"([A-Z][^.:\[\]]{2,60}):", line)
            if label and section is not nav:
                part = []
                section.append({label[1]: part})
                continue
            if line.strip() and not line.startswith(" ") and not ITEM.match(line):
                part = section  # a paragraph after the list of the part
            for title, target in re.findall(r"\[([^\]]+)\]\(([^)\s]+)\)", line):
                path = self.link(page, target).partition("#")[0]
                if path in seen or section is nav:
                    continue
                seen.add(path)
                title = title[0].upper() + title[1:]
                if path == "cli.md":
                    seen.update(p for _, p in self.groups)
                    part.append({title: [{"Overview": path}, *({t: p} for t, p in self.groups)]})
                else:
                    part.append({title: path})
        missing = sorted(set(self.pages) - seen)
        if missing:
            raise SiteError(f"docs/index.md has no link to {', '.join(missing)}")
        nav.append({"All pages": INDEX})
        return prune(nav)


def prune(nav: list) -> list:
    """Remove the parts of the navigation that have no page."""
    out = []
    for entry in nav:
        if isinstance(entry, dict):
            title, value = next(iter(entry.items()))
            if isinstance(value, list):
                value = prune(value)
                if not value:
                    continue
            entry = {title: value}
        out.append(entry)
    return out


def with_anchors(text: str) -> str:
    """Write the GitHub anchor of each heading into the text."""
    anchors = iter(headings(text))
    out = []
    for line, code in split_fences(text):
        match = None if code else HEADING.match(line)
        out.append(f"{match[1]} {match[2]} {{#{next(anchors).anchor}}}" if match else line)
    return "\n".join(out)


def split_sections(text: str, level: int) -> list[tuple[str, str]]:
    """Split a text at the headings of a level. The first part has no title."""
    parts: list[tuple[str, list[str]]] = [("", [])]
    for line, code in split_fences(text):
        match = None if code else HEADING.match(line)
        if match and len(match[1]) == level:
            parts.append((re.sub(r"\s*\{#.*\}$", "", match[2]), []))
        parts[-1][1].append(line)
    return [(title, "\n".join(lines)) for title, lines in parts]


def build(root: Path, out: Path, branch: str) -> Site:
    """Write the sources of the site to the folder out."""
    here = root / "website"
    site = Site(root, branch)
    site.load()
    docs = out / "docs"
    # The script deletes the old copy. It must never delete the documents of a
    # project, for example with the folder "." of this repository.
    if out.resolve().is_relative_to((root / "docs").resolve()):
        raise SiteError(f"{out} is in docs/; give a folder outside docs/")
    if docs.exists() and not (out / MARKER).is_file():
        raise SiteError(f"{docs} exists, and this script did not make it; give an empty folder")
    out.mkdir(parents=True, exist_ok=True)
    (out / MARKER).touch()
    if docs.exists():
        shutil.rmtree(docs)
    shutil.copytree(root / "docs", docs, ignore=shutil.ignore_patterns("*.md"))
    for page in site.pages.values():
        file = docs / page.path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(site.render(page), encoding="utf-8")
    shutil.copytree(here / "assets", docs / "assets", dirs_exist_ok=True)
    shutil.copytree(here / "overrides", out / "overrides", dirs_exist_ok=True)
    # JSON is YAML, so the script needs no YAML library.
    config = (here / "mkdocs.yml").read_text(encoding="utf-8")
    config += "\n# From docs/index.md.\nnav: " + json.dumps(site.nav(), ensure_ascii=False) + "\n"
    (out / "mkdocs.yml").write_text(config, encoding="utf-8")
    # check.py compares the site with these anchors.
    anchors = {p.path: re.findall(r"^#{1,6} .*\{#([^}]+)\}$", p.text, re.M) for p in site.pages.values()}
    old = [h.anchor for h in headings((root / "docs/cli.md").read_text(encoding="utf-8"))]
    anchors["cli.md"] = sorted({*anchors["cli.md"], *old})
    (out / "anchors.json").write_text(json.dumps(anchors, indent=1), encoding="utf-8")
    return site


def main() -> int:
    parser = argparse.ArgumentParser(description="Prepare the sources of the documentation site.")
    parser.add_argument("out", type=Path, help="folder for the sources, for example .cache/docs-site")
    parser.add_argument("--branch", default="main", help="branch of the links to the repository")
    args = parser.parse_args()
    try:
        site = build(Path(__file__).resolve().parent.parent, args.out, args.branch)
    except SiteError as err:
        print(f"error: {err}", file=sys.stderr)
        return 1
    print(f"Wrote {len(site.pages)} pages to {args.out}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
