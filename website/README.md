# The documentation site

This folder makes a static site from the pages in `docs/`. It is for
contributors. The project has not published the site yet. See
[Turn on the documentation site](../docs/dev/releasing.md#turn-on-the-documentation-site).

To build the site, you need Python 3.11 or later:

```console
$ make docs-site
```

The site is in `.cache/docs-site/site`. To read it on this computer, run:

```console
$ make docs-serve
```

Then open the address that the command shows. After a change of a page, stop the
command and run it again.

## The files

| File | Use |
| --- | --- |
| `build.py` | Copies `docs/` to `.cache/docs-site`, and changes the copy for the generator. |
| `check.py` | Checks the links, the anchors and the pages of the built site. With `--external REPORT`, it opens the links to other sites. |
| `test_site.py` | The tests of the two scripts: `python3 website/test_site.py`. |
| `home.md` | The home page. |
| `mkdocs.yml` | The configuration of the generator. `build.py` adds the navigation. |
| `overrides/404.html`, `assets/site.css` | The page for a wrong address, and the styles. |
| `requirements.in`, `requirements.txt` | The generator, [Zensical](https://zensical.org/) (MIT licence), and its dependencies with their hashes. |

## The rules

- The pages in `docs/` are for GitHub first. Do not change a page for the site:
  change `build.py`.
- The navigation comes from `docs/index.md`. A heading is a section, and a short
  line that ends with a colon is a part of a section.
- `docs/cli.md` becomes one page for each group of commands. An old link such as
  `cli/#sandpit-run` still leads to its command.
- Each anchor is the one that GitHub makes.
- The site sends no request to another host. It has no analytics, no fonts and
  no scripts of other sites. `check.py` fails when a page has one.
