#!/usr/bin/env python3
"""Check the built documentation site.

With no option, the script checks these rules, and opens no connection:

- Each internal link leads to a page or a file, and its anchor exists.
- Each heading of docs/ has the anchor that GitHub gives it, and docs/cli.md
  keeps the anchors of its commands.
- No page loads a script, a style, a font or a picture from another host.
- Each page has a title and a description.

With --external, it opens each link to another site and writes a report. That
job runs on a schedule, because another site can fail at any time.
"""

from __future__ import annotations

import argparse
import concurrent.futures
import http.client
import json
import re
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from dataclasses import dataclass, field
from html.parser import HTMLParser
from pathlib import Path

# The attributes that load a file when the browser opens the page.
LOADS = {
    ("script", "src"), ("img", "src"), ("img", "srcset"), ("source", "src"), ("source", "srcset"),
    ("iframe", "src"), ("video", "src"), ("audio", "src"), ("object", "data"), ("embed", "src"),
}  # fmt: skip
# The relations of <link> that load nothing.
QUIET = {"canonical", "alternate", "prev", "next", "author", "license"}
# The files that a style sheet loads, when the address has a host.
CSS_LOAD = re.compile(r"""(?:url\(|@import)\s*["']?((?:https?:)?//[^"')\s;]+)""", re.I)
# The addresses of examples in the texts, and the files of the repository:
# build.py looks for them on the disk.
SKIP = re.compile(
    r"https?://(localhost|127\.|\[|[A-Z]+/|[^/]*\bexample\b|[^/]*\.(internal|invalid|local|test)\b"
    r"|github\.com/itbm-labs/sandpit/(blob|tree)/)"
)
AGENT = "Mozilla/5.0 (compatible; docs-link-check)"
# A host that answers these codes has the page, but refuses programs.
REFUSED = {401, 403, 405, 429, 999}


@dataclass
class PageInfo:
    """The parts of an HTML page that the checks need."""

    ids: set[str] = field(default_factory=set)
    links: list[str] = field(default_factory=list)
    loads: list[str] = field(default_factory=list)
    title: str = ""
    description: str = ""


class Reader(HTMLParser):
    """Read a page of the site."""

    def __init__(self) -> None:
        super().__init__()
        self.page = PageInfo()
        self.in_title = False

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        a = {k: v or "" for k, v in attrs}
        if a.get("id"):
            self.page.ids.add(a["id"])
        if tag == "a" and a.get("name"):
            self.page.ids.add(a["name"])
        if tag == "a" and "href" in a:
            self.page.links.append(a["href"])
        if tag == "link" and "href" in a and not QUIET & set(a.get("rel", "").split()):
            self.page.loads.append(a["href"])
        self.page.loads += [v for k, v in a.items() if (tag, k) in LOADS]
        if tag == "meta" and a.get("name") == "description":
            self.page.description = a.get("content", "")
        self.in_title = tag == "title" and not self.page.title

    def handle_endtag(self, tag: str) -> None:
        if tag == "title":
            self.in_title = False

    def handle_data(self, data: str) -> None:
        if self.in_title:
            self.page.title += data


def read_site(site: Path) -> dict[str, PageInfo]:
    """Return the pages of the site by their path."""
    pages = {}
    for file in sorted(site.rglob("*.html")):
        reader = Reader()
        reader.feed(file.read_text(encoding="utf-8"))
        pages[file.relative_to(site).as_posix()] = reader.page
    return pages


def external(url: str) -> bool:
    return bool(re.match(r"^(https?:)?//", url, re.I))


def check(site: Path, anchors: dict[str, list[str]], base: str) -> list[str]:
    """Return the problems of the site. base is the URL of the site."""
    pages = read_site(site)
    problems = []
    root = urllib.parse.urlsplit(base)
    for path, page in pages.items():
        here = urllib.parse.urljoin(base, path.removesuffix("index.html"))
        if not page.title.strip():
            problems.append(f"{path}: the page has no title")
        if not page.description.strip():
            problems.append(f"{path}: the page has no description")
        for url in page.loads:
            full = urllib.parse.urlsplit(urllib.parse.urljoin(here, url))
            if full.scheme != "data" and full.netloc != root.netloc:
                problems.append(f"{path}: the page loads {url} from another host")
        for url in [*page.links, *page.loads]:
            full = urllib.parse.urlsplit(urllib.parse.urljoin(here, url))
            if full.netloc != root.netloc or full.scheme not in ("http", "https"):
                continue
            if not full.path.startswith(root.path):
                problems.append(f"{path}: the link {url} leaves the site")
                continue
            target = urllib.parse.unquote(full.path.removeprefix(root.path))
            if target == "" or target.endswith("/"):
                target += "index.html"
            if not (site / target).is_file():
                problems.append(f"{path}: the link {url} leads to no page")
                continue
            anchor = urllib.parse.unquote(full.fragment)
            if anchor and target in pages and anchor not in pages[target].ids:
                problems.append(f"{path}: the link {url} has an anchor that does not exist")
    for source, names in anchors.items():
        path = re.sub(r"(^|/)index/index\.html$", r"\1index.html", source.removesuffix(".md") + "/index.html")
        if path not in pages:
            problems.append(f"{source}: the site does not have this page")
            continue
        for name in names:
            if name not in pages[path].ids:
                problems.append(f"{source}: the page does not have the GitHub anchor #{name}")
    for file in sorted(site.rglob("*.css")):
        for url in CSS_LOAD.findall(file.read_text(encoding="utf-8")):
            if urllib.parse.urlsplit(urllib.parse.urljoin(base, url)).netloc != root.netloc:
                problems.append(f"{file.relative_to(site).as_posix()}: the style sheet loads {url} from another host")
    if "404.html" not in pages:
        problems.append("the site has no 404 page")
    return problems


def open_url(url: str, timeout: float = 20) -> str:
    """Return "" when the URL works, else the reason."""
    reason = ""
    for attempt in range(3):
        if attempt:
            time.sleep(5 * attempt)
        request = urllib.request.Request(url, headers={"User-Agent": AGENT, "Accept": "*/*"})
        try:
            with urllib.request.urlopen(request, timeout=timeout) as answer:
                answer.read(1)
            return ""
        except urllib.error.HTTPError as err:
            if err.code in REFUSED:
                return ""
            reason = f"HTTP {err.code}"
            if err.code in (404, 410):
                break
        except (OSError, ValueError, http.client.HTTPException) as err:
            reason = str(getattr(err, "reason", err))
    return " ".join(reason.split())[:200] or "no answer"


def external_report(site: Path, skip: str) -> tuple[str, int]:
    """Open each external link, and return a report in Markdown."""
    where: dict[str, list[str]] = {}
    for path, page in read_site(site).items():
        for url in page.links:
            url = url.partition("#")[0]
            if external(url) and not url.startswith(skip) and not SKIP.match(url):
                where.setdefault(url, []).append(path)
    with concurrent.futures.ThreadPoolExecutor(max_workers=8) as pool:
        results = dict(zip(where, pool.map(open_url, where), strict=True))
    bad = {url: reason for url, reason in results.items() if reason}
    lines = [
        "# External links of the documentation",
        "",
        f"{len(where)} links, {len(bad)} with a problem.",
        "",
    ]
    if bad:
        lines += ["| Link | Problem | First page |", "| --- | --- | --- |"]
        lines += [f"| {u} | {r.replace('|', ' ')} | {where[u][0]} |" for u, r in sorted(bad.items())]
    return "\n".join(lines) + "\n", len(bad)


def main() -> int:
    parser = argparse.ArgumentParser(description="Check the built documentation site.")
    parser.add_argument("out", type=Path, help="the build folder, for example .cache/docs-site")
    parser.add_argument(
        "--external", type=Path, metavar="REPORT", help="open the external links, and write a report"
    )
    args = parser.parse_args()
    config = (args.out / "mkdocs.yml").read_text(encoding="utf-8")
    base = re.search(r"^site_url: (\S+)$", config, re.M)[1]
    site = args.out / "site"
    if args.external:
        report, bad = external_report(site, base)
        args.external.write_text(report, encoding="utf-8")
        print(report)
        return 0
    anchors = json.loads((args.out / "anchors.json").read_text(encoding="utf-8"))
    problems = check(site, anchors, base)
    for problem in problems:
        print(f"error: {problem}", file=sys.stderr)
    if not problems:
        print("The site is good: all internal links and anchors work.")
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
