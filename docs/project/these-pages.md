# About these pages

These pages are built with [Sphinx](https://www.sphinx-doc.org/), reading
Markdown through [MyST](https://myst-parser.readthedocs.io/), with the
[Furo](https://pradyunsg.me/furo/) theme, and hosted on
[Read the Docs](https://about.readthedocs.com/).

## Where the words live

Most pages are not written here. They bring in sections of the guides at the
top of the repository, which stay the one place each thing is written:
GitHub shows them, CI runs the shell blocks `DEPLOY.md` marks exactly as
written, and the code cites `VALIDATION.md`.

| Guide | Pages |
|---|---|
| `README.md` | Home, Getting started, How it works, How well it works |
| `DEPLOY.md` | Setting it up for good, Using Archivis, Dependencies, Neural Engine, GPU and CPU |
| `VALIDATION.md` | Validation report |
| `CONTRIBUTING.md`, `CODE_OF_CONDUCT.md`, `LICENSE.md` | Project |

So to change what a page says, edit the guide: each page's edit button opens
it. A page in `docs/` brings a section in like this:

```markdown
<!-- include: DEPLOY.md#macos -->
See [macOS in DEPLOY.md](../../DEPLOY.md#macos).
<!-- end include -->
```

`#macos` is the anchor GitHub gives the heading. The section runs to the next
heading of the same or a higher level. Without an anchor the whole file comes
in, and `intro` after the anchor stops at the first heading below it. The
lines between the markers are what GitHub shows for the page. Links in the
guides are pointed at the pages their sections are on. Only Markdown files
(`.md`) of the repository are included, and none whose name, or a folder's
above it, starts with a dot: the checkout's own files (`.git`) are no guides.

The build stops, and lists what is missing, if a section of an included
guide is on no page. So a new `##` section in `DEPLOY.md` needs a page here,
added to `archivis_nav` in `docs/conf.py`; a new `###` section comes in with
the section it is under. The build also stops at a link in a guide to a
heading or a file that is not there. The
[command reference](../reference/commands.md) is generated from the
program's own help each time the pages are built.

`docs/conf.py` names the guides (`archivis_guides`), and each must be
included by a page. Every other Markdown file at the top of the repository
is named there too, as left out and why (`archivis_left_out`): `SECURITY.md`
is, until it is Archivis's own policy. A new file there stops the build
until it is in one of the two lists.

The rules are in `docs/_ext/includes.py`, with tests beside it.

## Previewing

You need Python 3.13 or later, and Go, because the command reference builds
Archivis:

```sh
python3 -m venv .venv && . .venv/bin/activate
pip install --require-hashes -r docs/requirements.txt
sphinx-build -W --keep-going docs docs/_build/html   # as CI and Read the Docs build it
open docs/_build/html/index.html                     # Ubuntu: xdg-open
python -m unittest discover -s docs/_ext             # the tests of the page assembly
```

## Publishing on Read the Docs

Read the Docs builds from `.readthedocs.yaml` at the top of the repository:

1. Sign in at [readthedocs.org](https://readthedocs.org/) with GitHub.
2. Choose **Add project**, pick the repository, and keep the defaults.
3. The first build starts by itself, and every push to `main` rebuilds the
   site. Under **Settings**, pull request builds can also preview the pages
   of each pull request.
