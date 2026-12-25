# Write documentation

This page is for contributors. It gives the rules for the pages in `docs/`,
the package documentation, and the texts that the programs show.

## Simplified Technical English

The user documentation in `docs/` and the package documentation follow
ASD-STE100 Simplified Technical English:

- Write short sentences: not more than 20 words in a procedure, and not more
  than 25 words in a description.
- Use the active voice.
- Write one instruction in each sentence.
- Use the approved words of ASD-STE100 where possible.
- Use one word for one meaning. For example, write "folder" each time, and
  do not also write "directory" for the same thing.
- Write procedures as numbered steps. Put the command of a step in a code
  block.
- Write headings that tell the reader what the section is about.
- Start each page with one short paragraph that tells what the page is for.

## Other rules

- Use British English spelling: "licence" (noun), "organisation",
  "behaviour", "virtualisation".
- Describe only features that work in this version. Do not describe a
  planned feature as available. Plans go into
  [ROADMAP.md](../../ROADMAP.md).
- Use the name Docker only to describe compatibility, for example "Sandpit
  runs images that you build with Docker". Do not use Docker logos.
- Do not put real secrets, API keys or tokens in examples.
- An error message tells what happened and what to do next.
- [Error messages](../error-messages.md) lists messages of the code. When you
  change one of them, change the page too. `go test ./test/errorindex`
  compares the page with the code.

## Add or move a page

1. Add the page to [the index of the documentation](../index.md).
2. Use relative links between the files of the repository.
3. When you change a heading, look for links to its anchor.
4. Check the links and the index:

   ```console
   $ go test ./test/repofiles
   ```

`make docs` writes `docs/cli.md` and `docs/api-scopes.md`. Change the help
text in the code, and not in these two pages.

## The documentation site

`website/` makes a static site from the same pages. The pages are for GitHub
first, so write them as GitHub Markdown. Then check the site:

```console
$ make docs-site
```

The navigation of the site comes from [the index](../index.md): a heading is a
section, and a short line that ends with a colon is a part of it. See
[website/README.md](../../website/README.md).
