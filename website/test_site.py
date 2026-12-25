"""Tests of the scripts of the documentation site. Run: python3 website/test_site.py"""

from __future__ import annotations

import http.client
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import build
import check

CLI = """# CLI reference

The commands.

## Exit codes

See [run](#sandpit-run).

## Sandboxes

About sandboxes.

### sandpit run

Start an agent. See [Workspaces](workspaces.md#two-1).

```text
# not a heading
### not a heading
```

#### Linux:

Text.

### sandpit rm

Remove `a|b`.
"""
INDEX = """# Documentation

All pages.

## Guides

Work with sandboxes:

1. [Workspaces](workspaces.md): the modes
   of a sandbox.

Read [the code](../code/x.go).

## Reference

- [CLI reference](cli.md) and [the build](dev/build.md).
"""
WORKSPACES = """# Workspaces

This page tells about the modes. It lists:

- **One.** See [run](cli.md#sandpit-run) and `[no](link.md)`.

  ```console
  $ sandpit run
  ```
- Two

## Two

## Two
"""


class BuildTest(unittest.TestCase):
    def test_slug_is_the_one_of_github(self) -> None:
        # The same cases as TestSlug in test/repofiles/links_test.go.
        for text, want in {
            "Install from the tarball": "install-from-the-tarball",
            "MCP server (`sandpit mcp serve`)": "mcp-server-sandpit-mcp-serve",
            "openvmm.exe for Windows": "openvmmexe-for-windows",
            "The `drivers.plugins` key": "the-driversplugins-key",
            "A [link](x.md) in a heading, for SDK_1": "a-link-in-a-heading-for-sdk_1",
        }.items():
            self.assertEqual(build.slug(text), want)
        text = "# One\n\n## Two\n\n```sh\n# no heading\n```\n\n## Two\n"
        self.assertEqual([h.anchor for h in build.headings(text)], ["one", "two", "two-1"])

    def test_indent_lists(self) -> None:
        for name, text, want in [
            ("bullet", "- a\n  b\n\n  c", "- a\n    b\n\n    c"),
            (
                "fence",
                "1. a\n\n   ```sh\n   x\n     y\n   ```\n2. b",
                "1. a\n\n    ```sh\n    x\n      y\n    ```\n\n2. b",
            ),
            ("nested", "- a\n  - b\n- c", "- a\n    - b\n- c"),
            ("list after a paragraph", "a\n- b", "a\n\n- b"),
            ("item after two paragraphs", "- a\n\n  b\n- c", "- a\n\n    b\n\n- c"),
            ("number at the start of a line", "The default is\n3. The end", "The default is\n3\\. The end"),
            ("paragraph after a list", "- a\n\nb", "- a\n\nb"),
            ("text with a smaller indentation", "- a\nb", "- a\n    b"),
        ]:
            with self.subTest(name):
                self.assertEqual(build.indent_lists(text), want)

    def test_first_paragraph(self) -> None:
        self.assertEqual(build.first_paragraph("# T\n\nA [b](c.md)\n`d`.\n\nE"), "A b d.")
        self.assertEqual(build.first_paragraph("One. Two:\n\n- a"), "One.")
        self.assertLessEqual(len(build.first_paragraph("word " * 90)), 200)


class SiteTest(unittest.TestCase):
    def setUp(self) -> None:
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.root = Path(folder.name)
        for name, text in {
            "website/home.md": "# Home\n\nSee [all](../docs/index.md).\n",
            "docs/index.md": INDEX,
            "docs/cli.md": CLI,
            "docs/workspaces.md": WORKSPACES,
            "docs/dev/build.md": "# Build\n\nSee [run](../cli.md#sandpit-run).\n",
            "code/x.go": "package x\n",
        }.items():
            self.write(name, text)

    def write(self, name: str, text: str) -> None:
        file = self.root / name
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text, encoding="utf-8")

    def load(self) -> build.Site:
        site = build.Site(self.root)
        site.load()
        return site

    def test_cli_has_a_page_for_each_group(self) -> None:
        site = self.load()
        overview = site.render(site.pages["cli.md"])
        self.assertIn('<span id="sandpit-run"></span><span id="linux"></span>[`sandpit run`]', overview)
        self.assertIn("(cli/sandboxes.md#sandpit-run): Start an agent.", overview)
        self.assertIn("See [run](cli/sandboxes.md#sandpit-run).", overview)
        group = site.render(site.pages["cli/sandboxes.md"])
        self.assertIn("\n## sandpit run {#sandpit-run}\n", group)
        self.assertIn("[Workspaces](../workspaces.md#two-1)", group)
        self.assertIn("\n# not a heading\n### not a heading\n", group)

    def test_links(self) -> None:
        site = self.load()
        page = site.render(site.pages["workspaces.md"])
        self.assertIn("[run](cli/sandboxes.md#sandpit-run) and `[no](link.md)`", page)
        self.assertIn("[run](../cli/sandboxes.md#sandpit-run)", site.render(site.pages["dev/build.md"]))
        self.assertIn("[all](all-pages.md)", site.render(site.pages["index.md"]))
        self.assertIn(f"({build.REPO}/blob/main/code/x.go)", site.render(site.pages["all-pages.md"]))
        self.write("docs/workspaces.md", "# W\n\n[a](gone.md)\n")
        site = self.load()
        with self.assertRaisesRegex(build.SiteError, "docs/workspaces.md: the link gone.md"):
            site.render(site.pages["workspaces.md"])

    def test_navigation_follows_the_index(self) -> None:
        cli = [{"Overview": "cli.md"}, {"Sandboxes": "cli/sandboxes.md"}]
        self.assertEqual(
            self.load().nav(),
            [
                {"Home": "index.md"},
                {
                    "Guides": [
                        {"Work with sandboxes": [{"Workspaces": "workspaces.md"}]},
                        {"The code": f"{build.REPO}/blob/main/code/x.go"},
                    ]
                },
                {"Reference": [{"CLI reference": cli}, {"The build": "dev/build.md"}]},
                {"All pages": "all-pages.md"},
            ],
        )
        self.write("docs/lost.md", "# Lost\n")
        with self.assertRaisesRegex(build.SiteError, "no link to lost.md"):
            self.load().nav()

    def test_build_deletes_only_its_own_folder(self) -> None:
        for name in ("assets", "overrides"):
            (self.root / "website" / name).mkdir()
        self.write("website/mkdocs.yml", "site_name: T\n")
        for out in (self.root, self.root / "docs/site"):
            with self.assertRaises(build.SiteError):
                build.build(self.root, out, "main")
            self.assertEqual((self.root / "docs/index.md").read_text(encoding="utf-8"), INDEX)
        out = self.root / ".cache/site"
        build.build(self.root, out, "main")
        self.write(".cache/site/docs/old.md", "# Old\n")
        build.build(self.root, out, "main")
        self.assertFalse((out / "docs/old.md").exists())


class CheckTest(unittest.TestCase):
    BASE = "https://docs.example.com/sandpit/"

    def problems(self, body: str, head: str = "", css: str = "") -> list[str]:
        head = head or '<title>T</title><meta name="description" content="d">'
        with tempfile.TemporaryDirectory() as folder:
            site = Path(folder)
            (site / "a").mkdir()
            good = '<title>T</title><meta name="description" content="d">'
            (site / "404.html").write_text(good)
            (site / "a/index.html").write_text(good + '<h1 id="one">One</h1>')
            (site / "index.html").write_text(head + body)
            (site / "site.css").write_text(css)
            return check.check(site, {"a.md": ["one"]}, self.BASE)

    def test_check(self) -> None:
        good = '<a href="a/#one">a</a><a href="/sandpit/a/">b</a><a href="https://example.org/x">c</a>'
        self.assertEqual(self.problems(good), [])
        for body, want in {
            '<a href="b/">b</a>': "leads to no page",
            '<a href="a/#two">b</a>': "an anchor that does not exist",
            '<a href="/a/">b</a>': "leaves the site",
            '<script src="https://cdn.example.org/x.js"></script>': "from another host",
            '<link rel="stylesheet" href="//fonts.example.org/x.css">': "from another host",
        }.items():
            with self.subTest(body):
                problems = self.problems(body)
                self.assertEqual(len(problems), 1, problems)
                self.assertIn(want, problems[0])
        self.assertEqual(len(self.problems("", "<p>no head</p>")), 2)

    def test_check_reads_the_style_sheets(self) -> None:
        self.assertEqual(self.problems("", css='a{src:url("a.woff2")} b{src:url(data:font/woff2;base64,A//B)}'), [])
        for css in ("@import '//fonts.example.org/x.css';", "a{src:url( https://fonts.example.org/x.woff2 )}"):
            with self.subTest(css):
                self.assertIn("from another host", " ".join(self.problems("", css=css)))

    def test_bad_answer_does_not_stop_the_report(self) -> None:
        bad = mock.Mock(side_effect=http.client.BadStatusLine("garbage"))
        with mock.patch("check.time.sleep"), mock.patch("check.urllib.request.urlopen", bad):
            self.assertIn("garbage", check.open_url("https://example.org/"))


if __name__ == "__main__":
    unittest.main()
