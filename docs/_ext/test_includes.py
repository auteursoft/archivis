"""Tests of the page assembly (python -m unittest discover -s docs/_ext)."""

import os
import re
import runpy
import tempfile
import textwrap
import unittest

from includes import (IncludeError, Site, Source, assemble, commands, commands_page, toctrees)

REPO = "https://github.com/example/repo"


def md(s: str) -> str:
    return textwrap.dedent(s).lstrip("\n")


GUIDE = md("""
    # Guide

    Intro, see [Setup](#setup) and [the end](#the-end).

    ## Setup

    Text with a [link to the
    end](#the-end) and `[code](#the-end)` and [a tool](tools/x.sh).

    ```sh
    # not a heading
    see [this](#the-end)
    ```

    ### Details

    - a list

      ~~~
      ## also not a heading
      ~~~

    ## Same name

    ## Same name

    ## The end

    Back to [Setup](#setup), [other](OTHER.md), [web](https://example.com/x#y).
    """)

OTHER = md("""
    # Other

    Read [GUIDE.md](GUIDE.md#setup) and [GUIDE.md](GUIDE.md).
    """)


class Repo:
    """A temporary repository with guides, and a Site over it."""

    def __init__(self, test, files):
        tmp = tempfile.TemporaryDirectory()
        test.addCleanup(tmp.cleanup)
        self.root = os.path.join(tmp.name, "repo")
        os.mkdir(self.root)
        with open(os.path.join(tmp.name, "OUTSIDE.md"), "w", encoding="utf-8") as f:
            f.write("# Outside\n")
        for name, text in files.items():
            path = os.path.join(self.root, *name.split("/"))
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, "w", encoding="utf-8") as f:
                f.write(text)
        self.site = Site(self.root, REPO, "main")

    def build(self, pages):
        for uri, text in pages.items():
            self.site.assemble(uri, md(text))
        self.site.index()
        self.site.check_coverage()
        return self.site


def page(spec: str, fallback: str = "fallback text") -> str:
    return f"<!-- include: {spec} -->\n{fallback}\n<!-- end include -->\n"


FULL = {
    "a/guide.md": page("GUIDE.md#guide intro") + page("GUIDE.md#setup"),
    "b/rest.md": page("GUIDE.md#same-name") + page("GUIDE.md#same-name-1") + page("GUIDE.md#the-end"),
    "other.md": page("OTHER.md"),
}


class SourceTest(unittest.TestCase):
    def test_headings_skip_code_and_take_github_anchors(self):
        s = Source("GUIDE.md", GUIDE)
        self.assertEqual([(h.level, h.slug) for h in s.headings],
                         [(1, "guide"), (2, "setup"), (3, "details"), (2, "same-name"),
                          (2, "same-name-1"), (2, "the-end")])

    def test_emphasis_is_not_part_of_an_anchor(self):
        # GitHub and MyST make the anchor from the words as shown: _so_ and __so__ are emphasis,
        # an underscore inside a word or in code is a letter
        s = Source("G.md", md("""
            # The _best_ way
            ## A __bold__ *move*
            ## snake_case names and _two words_
            ## `_private` and `__init__.py`
            ## trailing_ and _leading
            """))
        self.assertEqual([h.slug for h in s.headings],
                         ["the-best-way", "a-bold-move", "snake_case-names-and-two-words",
                          "_private-and-__init__py", "trailing_-and-_leading"])
        self.assertEqual(s.headings[0].text, "The best way")
        self.assertEqual(s.headings[3].text, "_private and __init__.py")

    def test_html_anchors(self):
        s = Source("G.md", md("""
            # G <a id="top"></a>

            <a name="old-name"></a> <span id='span'>x</span> `<a id="in-code"></a>`

            ```html
            <a id="fenced"></a>
            ```
            <a href="#top" title="no id=here">up</a> <div class="x" id="div">
            """))
        self.assertEqual(sorted(s.anchors), ["div", "old-name", "span", "top"])

    def test_underlined_headings_count(self):
        s = Source("G.md", md("""
            Guide title
            ===========

            Intro.

            Part *one*
            ---

            - a list
            ---

            > a quote
            ===

            | a | b |
            |---|---|

              indented
              ---

            Text, then a rule after an empty line.

            ---

            ```text
            Not a heading
            -------------
            ```
            # Marked
            Straight under it
            -----------------
            """))
        self.assertEqual([(h.level, h.slug, h.text) for h in s.headings],
                         [(1, "guide-title", "Guide title"), (2, "part-one", "Part one"), (1, "marked", "Marked"),
                          (2, "straight-under-it", "Straight under it")])
        with self.assertRaisesRegex(IncludeError, r"G.md, line 3: [\s\S]*more than one line"):
            Source("G.md", "# G\n\nA heading over\ntwo lines\n---\n")

    def test_span(self):
        s = Source("GUIDE.md", GUIDE)
        start, end, inside = s.span("setup", False)
        self.assertEqual([h.slug for h in inside], ["setup", "details"])  # to the next ##, with its ###
        self.assertEqual(s.lines[end], "## Same name")
        _, _, inside = s.span("guide", True)
        self.assertEqual([h.slug for h in inside], ["guide"])  # intro: up to the first heading below
        _, end, inside = s.span(None, False)
        self.assertEqual((end, len(inside)), (len(s.lines), 6))  # the whole file
        with self.assertRaisesRegex(IncludeError, "no heading with the anchor #nope"):
            s.span("nope", False)
        with self.assertRaisesRegex(IncludeError, "needs an anchor"):
            s.span(None, True)


class AssembleTest(unittest.TestCase):
    def setUp(self):
        self.repo = Repo(self, {"GUIDE.md": GUIDE, "OTHER.md": OTHER, "tools/x.sh": ""})

    def test_headings_shift_to_the_page(self):
        site = self.repo.build(FULL)
        out = site.render("a/guide.md")
        self.assertIn("# Guide\n", out)
        self.assertIn("\n## Setup\n", out)  # a second include, with no heading of the page's own, is H2
        self.assertIn("\n### Details\n", out)
        self.assertNotIn("fallback text", out)
        rest = site.render("b/rest.md")
        self.assertTrue(rest.startswith("# Same name\n"), rest)  # a section's heading becomes the title
        self.assertIn("\n## Same name\n", rest)
        self.assertIn("\n## The end\n", rest)
        self.assertEqual(site.pages["b/rest.md"].title, "Same name")

    def test_under_the_pages_own_heading(self):
        site = self.repo.build({
            "x.md": "# Mine\n\n## Part\n\n" + page("GUIDE.md#setup"),
            "y.md": page("GUIDE.md#guide intro") + page("GUIDE.md#same-name") + page("GUIDE.md#same-name-1")
                    + page("GUIDE.md#the-end") + page("OTHER.md"),
        })
        out = site.render("x.md")
        self.assertTrue(out.startswith("# Mine\n"))
        self.assertIn("\n### Setup\n", out)  # one level below the page's own last heading
        self.assertIn("\n#### Details\n", out)

    def test_code_is_left_alone(self):
        out = self.repo.build(FULL).render("a/guide.md")
        self.assertIn("\n# not a heading\n", out)
        self.assertIn("see [this](#the-end)\n", out)  # links in fenced code are not rewritten
        self.assertIn("## also not a heading", out)
        self.assertIn("`[code](#the-end)`", out)  # nor in inline code

    def test_links(self):
        site = self.repo.build(FULL)
        guide = site.render("a/guide.md")
        self.assertIn("see [Setup](#setup) and [the end](../b/rest.md#the-end)", guide)
        self.assertIn("[link to the\nend](../b/rest.md#the-end)", guide)  # link text over two lines
        self.assertIn(f"[a tool]({REPO}/blob/main/tools/x.sh)", guide)  # other files: on GitHub
        rest = site.render("b/rest.md")
        self.assertIn("Back to [Setup](../a/guide.md#setup)", rest)
        self.assertIn("[other](../other.md)", rest)  # a whole page, without an anchor
        self.assertIn("[web](https://example.com/x#y)", rest)
        other = site.render("other.md")
        # a link named after the file reads as the page it now is
        self.assertIn("Read [Setup](a/guide.md#setup) and [Guide](a/guide.md).", other)

    def test_duplicate_headings_land_on_their_pages(self):
        site = self.repo.build(FULL)
        self.assertEqual(site.where[("GUIDE.md", "same-name")], ("b/rest.md", "same-name"))
        self.assertEqual(site.where[("GUIDE.md", "same-name-1")], ("b/rest.md", "same-name-1"))

    def test_a_section_on_no_page_stops_the_build(self):
        pages = dict(FULL, **{"b/rest.md": page("GUIDE.md#same-name") + page("GUIDE.md#the-end")})
        with self.assertRaisesRegex(IncludeError, r"on no page[\s\S]*GUIDE.md#same-name-1 \(## Same name\)"):
            self.repo.build(pages)

    def test_a_section_on_two_pages_stops_the_build(self):
        pages = dict(FULL, **{"c.md": page("GUIDE.md#details")})
        with self.assertRaisesRegex(IncludeError, "GUIDE.md#details is on two pages"):
            self.repo.build(pages)

    def test_bad_directives(self):
        with self.assertRaisesRegex(IncludeError, "has no <!-- end include -->"):
            self.repo.site.assemble("p.md", "<!-- include: GUIDE.md -->\ntext\n")
        with self.assertRaisesRegex(IncludeError, "no file MISSING.md"):
            self.repo.site.assemble("p.md", page("MISSING.md"))
        with self.assertRaisesRegex(IncludeError, "no file ../OUTSIDE.md"):  # it exists, but not in the repository
            self.repo.site.assemble("p.md", page("../OUTSIDE.md"))

    def test_nothing_from_outside_the_repository(self):
        os.mkdir(os.path.join(self.repo.root, "docs"))
        outside = os.path.join(os.path.dirname(self.repo.root), "OUTSIDE.md")
        for name in ["docs/../../OUTSIDE.md", outside, "docs/../GUIDE.md", "./GUIDE.md"]:
            # the last two are in it, but by another name than their own
            with self.subTest(name), self.assertRaisesRegex(IncludeError, "no file "):
                self.repo.site.assemble("p.md", page(name))
        try:
            os.symlink(outside, os.path.join(self.repo.root, "LINK.md"))
            os.symlink(os.path.dirname(outside), os.path.join(self.repo.root, "up"))
        except OSError:
            self.skipTest("no symbolic links here")
        for name in ["LINK.md", "up/OUTSIDE.md"]:
            with self.subTest(name), self.assertRaisesRegex(IncludeError, "no file "):
                self.repo.site.assemble("p.md", page(name))

    def test_only_guides_are_included_never_the_checkout_itself(self):
        # .git/config of a CI checkout holds its credential, and is a file in the repository:
        # only Markdown is included, and nothing under a name that starts with a dot
        secret = "[http]\n\textraheader = AUTHORIZATION: basic c2VjcmV0\n"
        for name, text in {".git/config": secret, ".git/NOTES.md": "# N\n\n" + secret,
                           ".github/workflows/ci.yml": "on: push\n", ".hidden.md": "# H\n",
                           "tools/.env.md": "# E\n", "tools/notes.txt": "notes\n", "Makefile": "all:\n"}.items():
            path = os.path.join(self.repo.root, *name.split("/"))
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, "w", encoding="utf-8") as f:
                f.write(text)
            with self.subTest(name):
                with self.assertRaisesRegex(IncludeError, "no file |only Markdown|a dot") as raised:
                    self.repo.site.assemble("p.md", page(name))
                self.assertNotIn("c2VjcmV0", str(raised.exception))
                self.assertNotIn(name, self.repo.site.sources)
        # nor through a link with an innocent name
        try:
            os.symlink(os.path.join(self.repo.root, ".git", "config"), os.path.join(self.repo.root, "SETUP.md"))
            os.symlink(os.path.join(self.repo.root, ".git"), os.path.join(self.repo.root, "meta"))
        except OSError:
            self.skipTest("no symbolic links here")
        for name in ["SETUP.md", "meta/NOTES.md"]:
            with self.subTest(name), self.assertRaisesRegex(IncludeError, "no file |only Markdown|a dot"):
                self.repo.site.assemble("p.md", page(name))
            self.assertNotIn(name, self.repo.site.sources)
        # a guide in a folder is still one (tools/musiq/FIT.md is, in this repository)
        os.makedirs(os.path.join(self.repo.root, "tools", "sub"))
        with open(os.path.join(self.repo.root, "tools", "sub", "FIT.md"), "w", encoding="utf-8") as f:
            f.write("# Fit\n\nText.\n")
        self.assertIn("Text.", "\n".join(l.text for l in self.repo.site.assemble("q.md", page("tools/sub/FIT.md")).lines))

    def test_a_directive_in_code_is_text(self):
        text = "# Page\n\n```markdown\n" + page("GUIDE.md#setup") + "```\n"
        p = self.repo.site.assemble("p.md", text)
        self.assertEqual(p.sources, set())
        self.assertEqual("\n".join(l.text for l in p.lines), text)

    def test_a_link_to_a_missing_heading_stops_the_build(self):
        repo = Repo(self, {"G.md": "# G\n\nSee [x](#nowhere).\n"})
        site = repo.build({"g.md": page("G.md")})
        with self.assertRaisesRegex(IncludeError, "has no heading #nowhere"):
            site.render("g.md")

    def test_a_link_to_a_heading_with_emphasis(self):
        repo = Repo(self, {"G.md": "# G\n\nSee [the way](#the-best-way).\n\n## The _best_ way\n",
                           "H.md": "# H\n\nSee [G.md](G.md#the-best-way).\n"})
        site = repo.build({"g.md": page("G.md"), "h.md": page("H.md")})
        self.assertIn("See [the way](#the-best-way).", site.render("g.md"))
        self.assertIn("\n## The _best_ way\n", site.render("g.md"))  # the heading itself is as written
        self.assertIn("See [The best way](g.md#the-best-way).", site.render("h.md"))

    def test_a_link_to_an_html_anchor(self):
        # GitHub follows a link to <a id="note">; MyST knows only headings, so the link is written
        # as HTML too, to the page the anchor's line is on
        repo = Repo(self, {
            "G.md": md("""
                # G

                See [the *note*](#note), [again](#note "Why") and `[code](#note)`.

                ## Part

                <a id="note"></a>A note, see [G](#g).
                """),
            "H.md": "# H\n\nSee [the note](G.md#note) and [nothing](G.md#nowhere-else).\n",
        })
        site = repo.build({"g.md": page("G.md#g intro"), "sub/part.md": page("G.md#part"), "h.md": page("H.md")})
        g = site.render("g.md")
        self.assertIn('See <a href="sub/part.html#note">the *note*</a>, '
                      '<a href="sub/part.html#note" title="Why">again</a> and `[code](#note)`.', g)
        part = site.render("sub/part.md")
        self.assertIn('<a id="note"></a>A note, see [G](../g.md#g).', part)  # the anchor stays as written
        with self.assertRaisesRegex(IncludeError, "G.md has no heading #nowhere-else"):
            site.render("h.md")
        repo = Repo(self, {"G.md": "# G\n\n<a id='here'></a>\n\nBack [here](#here).\n"})
        site = repo.build({"x/g.md": page("G.md")})
        self.assertIn('Back <a href="#here">here</a>.', site.render("x/g.md"))  # on its own page

    def test_a_skipped_heading_level_is_named(self):
        # MyST refuses "####" directly under "##" with a warning about the page; name the guide
        repo = Repo(self, {"G.md": "# G\n\n## Part\n\n#### Deep\n\n## Next\n"})
        with self.assertRaisesRegex(IncludeError, r'G.md: "#### Deep" comes directly under "## Part"'):
            repo.build({"g.md": page("G.md")})
        repo = Repo(self, {"G.md": "# G\n\n## Part\n"})  # a page's own headings: named as the page's
        with self.assertRaisesRegex(IncludeError, r'docs/g.md: "### Deep own" comes directly under "# Mine"'):
            repo.build({"g.md": "# Mine\n\n### Deep own\n\n" + page("G.md")})

    def test_an_underlined_heading_is_a_section(self):
        guide = "Guide\n=====\n\nIntro, see [one](#part-one).\n\nPart one\n--------\n\nText.\n\n### Below\n"
        repo = Repo(self, {"G.md": guide})
        with self.assertRaisesRegex(IncludeError, r"on no page[\s\S]*G.md#part-one \(## Part one\)"):
            repo.build({"g.md": page("G.md#guide intro")})
        repo = Repo(self, {"G.md": guide})
        site = repo.build({"g.md": page("G.md#guide intro"), "one.md": "# Mine\n\n" + page("G.md#part-one")})
        self.assertEqual(site.render("g.md"), "# Guide\n\nIntro, see [one](one.md#part-one).\n\n")
        # written the one way a level can be shifted: with "#"
        self.assertEqual(site.render("one.md"), "# Mine\n\n## Part one\n\nText.\n\n### Below\n\n")

    def test_a_link_to_a_file_that_is_not_there_stops_the_build(self):
        files = {"tools/x.sh": "", "docs/img/shot one.png": "", "sub/S.md": "# S\n\nSee [up](../G.md) and [x](x.txt).\n",
                 "sub/x.txt": ""}
        for link, name in [("[gone](tools/gone.sh)", "tools/gone.sh"), ("[gone](tools/x.sh/y)", "tools/x.sh/y"),
                           ("![shot](docs/img/none.png)", "docs/img/none.png"), ("[S](sub/Other.md#s)", "sub/Other.md")]:
            repo = Repo(self, dict(files, **{"G.md": f"# G\n\nSee {link}.\n"}))
            site = repo.build({"g.md": page("G.md")})
            with self.subTest(link), self.assertRaisesRegex(
                    IncludeError, f"G.md: a link to {re.escape(link[link.index('(') + 1:-1])}, but the repository "
                                  f"has no {name}"):
                site.render("g.md")
        # what is there, by its own name: files, folders, a name with %20, a file beside a guide in a folder
        repo = Repo(self, dict(files, **{"G.md": "# G\n\n[a](tools/x.sh#L1) [b](tools/) [c](docs) "
                                                 "[d](docs/img/shot%20one.png) [e](.) [f](../elsewhere.md)\n"}))
        site = repo.build({"g.md": page("G.md"), "s.md": page("sub/S.md")})
        self.assertIn(f"[a]({REPO}/blob/main/tools/x.sh#L1) [b]({REPO}/blob/main/tools) [c]({REPO}/blob/main/docs) "
                      f"[d]({REPO}/blob/main/docs/img/shot%20one.png) [e]({REPO}/blob/main/.) [f](../elsewhere.md)",
                      site.render("g.md"))
        self.assertIn(f"See [up](g.md) and [x]({REPO}/blob/main/sub/x.txt).", site.render("s.md"))
        # as GitHub reads them: "/x" is from the top of the repository, "?..." is not part of the name
        repo = Repo(self, dict(files, **{"G.md": "# G\n\n## Part\n", "sub/S.md": "# S\n\n[a](/tools/x.sh) "
                                         "[b](/G.md#part) [c](x.txt?plain=1) [d](/sub/x.txt?plain=1#L2) [e](/)\n"}))
        site = repo.build({"g.md": page("G.md"), "sub/s.md": page("sub/S.md")})
        self.assertIn(f"[a]({REPO}/blob/main/tools/x.sh) [b](../g.md#part) [c]({REPO}/blob/main/sub/x.txt?plain=1) "
                      f"[d]({REPO}/blob/main/sub/x.txt?plain=1#L2) [e]({REPO}/blob/main/.)", site.render("sub/s.md"))
        repo = Repo(self, dict(files, **{"G.md": "# G\n\n[x](/sub/gone.txt?plain=1)\n"}))
        with self.assertRaisesRegex(IncludeError, r"a link to /sub/gone.txt\?plain=1, but the repository has no "
                                                  r"sub/gone.txt"):
            repo.build({"g.md": page("G.md")}).render("g.md")
        repo = Repo(self, dict(files, **{"G.md": "# G\n\n[x](Tools/x.sh)\n"}))  # GitHub tells the two apart
        with self.assertRaisesRegex(IncludeError, "the repository has no Tools/x.sh"):
            repo.build({"g.md": page("G.md")}).render("g.md")

    def test_an_image_is_the_file_itself(self):
        # github.com/.../blob/... is a page about the file; /raw/ is the file
        repo = Repo(self, {"docs/img/shot.png": "", "G.md": "# G\n\n![a shot](docs/img/shot.png \"Shot\") and "
                                                             "[![small](docs/img/shot.png)](docs/img/shot.png) and "
                                                             "![far](https://example.com/far.png)\n"})
        out = repo.build({"g.md": page("G.md")}).render("g.md")
        self.assertIn(f'![a shot]({REPO}/raw/main/docs/img/shot.png "Shot") and '
                      f"[![small]({REPO}/raw/main/docs/img/shot.png)]({REPO}/blob/main/docs/img/shot.png) and "
                      "![far](https://example.com/far.png)", out)
        # code before it on the line is no reason to leave the image in a link's text alone,
        # and code in a link's text stays code
        repo = Repo(self, {"docs/img/shot.png": "", "G.md": "# G\n\n`some code` [![small](docs/img/shot.png)](docs) "
                                                             "[`![no](none.png)` in](docs)\n"})
        out = repo.build({"g.md": page("G.md")}).render("g.md")
        self.assertIn(f"`some code` [![small]({REPO}/raw/main/docs/img/shot.png)]({REPO}/blob/main/docs) "
                      f"[`![no](none.png)` in]({REPO}/blob/main/docs)", out)

    def test_the_guides_are_the_ones_named(self):
        files = {"GUIDE.md": GUIDE, "OTHER.md": OTHER, "tools/x.sh": "", "SECURITY.md": "# Not ours yet\n",
                 "notes.MD": "", "tools/DEEPER.md": "", "docs/index.md": ""}
        left_out = {"SECURITY.md": "another project's", "notes.MD": "notes"}
        site = Repo(self, files).build(FULL)
        site.check_guides(["GUIDE.md", "OTHER.md"], left_out)  # only the top of the repository is looked at
        for guides, out, message in [
            (["GUIDE.md"], left_out, "OTHER.md is included by a page but is not in archivis_guides"),
            (["GUIDE.md", "OTHER.md", "MORE.md"], left_out, "MORE.md is in archivis_guides but no page includes it"),
            (["GUIDE.md", "OTHER.md"], {"notes.MD": "notes"}, r"SECURITY.md is at the top of the repository[\s\S]*"
                                                             "archivis_guides[\s\S]*archivis_left_out"),
            (["GUIDE.md", "OTHER.md"], dict(left_out, **{"GONE.md": "x"}), "archivis_left_out names GONE.md, which "
                                                                          "is not at the top of the repository"),
            (["GUIDE.md", "OTHER.md"], dict(left_out, **{"OTHER.md": "x"}), "OTHER.md is in both"),
        ]:
            with self.subTest(message), self.assertRaisesRegex(IncludeError, message):
                site.check_guides(guides, out)

    def test_edit_links(self):
        site = self.repo.build(dict(FULL, **{"other.md": "# Mine\n\n" + page("OTHER.md")}))
        self.assertEqual(site.edit_url("a/guide.md"), f"{REPO}/edit/main/GUIDE.md")
        # a title for a guide without one (LICENSE.md): the words are the guide's
        self.assertEqual(site.edit_url("other.md"), f"{REPO}/edit/main/OTHER.md")
        repo = Repo(self, {"OTHER.md": OTHER})
        site = repo.build({"other.md": "# Mine\n\nSome words.\n\n" + page("OTHER.md")})
        self.assertIsNone(site.edit_url("other.md"))  # it has words of its own: edit the page
        self.assertIsNone(site.edit_url("none.md"))


USAGE = md("""
    Archivis — test

    Usage: archivis <command> [flags]

    Commands:
      index        catalogue photos
      version      which build this is

    Global flags (all commands):
      --data DIR   data directory
      --threads    threads per model
    """)


class CommandsTest(unittest.TestCase):
    def test_commands(self):
        self.assertEqual(commands(USAGE), [("index", "catalogue photos"), ("version", "which build this is")])
        with self.assertRaises(IncludeError):
            commands("no commands here")

    def test_a_line_that_is_no_command_stops_the_build(self):
        # a summary wrapped onto a second line: the commands after it must not be dropped
        wrapped = USAGE.replace("  version  ", "               (incremental, resumable)\n  version  ")
        with self.assertRaisesRegex(IncludeError, r"line 7[\s\S]*\(incremental, resumable\)"):
            commands(wrapped)
        for bad in ["  index catalogue photos\n", "index        catalogue photos\n", "  index        \n"]:
            with self.subTest(bad), self.assertRaisesRegex(IncludeError, "line 6"):
                commands(USAGE.replace("  index        catalogue photos\n", bad))

    def test_the_commands_end_at_the_global_flags(self):
        # the list is whole only if it ends where the program's usage ends it
        with self.assertRaisesRegex(IncludeError, "Global flags"):
            commands(USAGE.replace("Global flags (all commands):", "Examples:"))
        with self.assertRaisesRegex(IncludeError, "Global flags"):
            commands(USAGE.partition("\nGlobal flags")[0])  # cut short, with or without the empty line
        with self.assertRaisesRegex(IncludeError, "Global flags"):
            commands(USAGE.partition("\n\nGlobal flags")[0])
        with self.assertRaisesRegex(IncludeError, "twice"):
            commands(USAGE.replace("  version  ", "  index        again\n  version  "))

    def test_a_command_without_its_help_stops_the_build(self):
        helps = {"index": "Usage of index:\n  -workers int\n"}  # not "archivis index — ..."
        with self.assertRaisesRegex(IncludeError, 'archivis index -h does not start with "archivis index — "'):
            commands_page(USAGE, helps)
        with self.assertRaisesRegex(IncludeError, "archivis index -h"):
            commands_page(USAGE, {})
        # version prints itself, with or without -h
        self.assertIn("## archivis version\n", commands_page(USAGE, {"index": "archivis index — Catalogue.\n"}))

    def test_page(self):
        usage = USAGE.replace("  version  ", "  quality      score photos\n  version  ")
        helps = {"quality": "archivis quality — Score.\n\nFlags:\n  -workers int\n    \tphotos at once (default 6)\n",
                 "index": "archivis index — Catalogue.\n\nFlags:\n  -workers int\n    \tparallel photos (default 12)\n"
                          "  -min-bytes int\n    \tskip small files (default 4096)\n",
                 "version": "archivis 2fea0f4, committed 2026-12-13\n"}  # version prints itself, not help
        out = commands_page(usage, helps)
        self.assertIn("## archivis index\n\nCatalogue photos.\n\n```text\narchivis index — Catalogue.", out)
        # all the cores for one, half of them for another: said of neither
        self.assertIn("parallel photos (default: depends on the computer)", out)
        self.assertIn("photos at once (default: depends on the computer)", out)
        self.assertIn("skip small files (default 4096)", out)  # other defaults stay
        self.assertIn("## archivis version\n\nWhich build this is.\n", out)  # no flags: no block
        self.assertNotIn("## archivis version\n\nWhich build this is.\n\n```", out)


class NavTest(unittest.TestCase):
    def test_toctrees(self):
        out = toctrees([("Start", ["a", "B <b>"])])
        self.assertEqual(out, "\n```{toctree}\n:hidden:\n:caption: Start\n\na\nB <b>\n```\n")


DOCS = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


class ConfTest(unittest.TestCase):
    """docs/conf.py itself: what the pages are built with."""

    @classmethod
    def setUpClass(cls):
        cls.conf = runpy.run_path(os.path.join(DOCS, "conf.py"))

    def test_the_pages_assemble(self):
        # the real pages from the real guides, as a build starts: every section on one page, every
        # link to something that is there, and every Markdown file at the top a guide or left out
        conf = self.conf
        site, pages = self.real()
        self.assertEqual(sorted(site.sources), sorted(conf["archivis_guides"]))
        self.assertNotIn("SECURITY.md", conf["archivis_left_out"])  # Archivis's own policy now: a page
        nav = [d.split("<")[-1].rstrip(">").strip() + ".md" for _, docs in conf["archivis_nav"] for d in docs]
        self.assertEqual(sorted(set(pages) - {"index.md"} - set(nav)), [])  # each assembled page is in the menu

    def real(self):
        conf = self.conf
        return assemble(DOCS, os.path.abspath(os.path.join(DOCS, conf["archivis_root"])), conf["archivis_repo"],
                        conf["archivis_branch"], conf["archivis_guides"], conf["archivis_left_out"])

    def test_the_security_policy_is_a_page(self):
        # SECURITY.md is Archivis's own policy: the site has it, in the menu, and the page on how
        # the site is made lists it with the other guides
        conf = self.conf
        site, pages = self.real()
        self.assertIn("SECURITY.md", conf["archivis_guides"])
        self.assertEqual(site.where[("SECURITY.md", "security-policy")][0], "project/security.md")
        self.assertIn("## Reporting a vulnerability", pages["project/security.md"])
        # its links into DEPLOY.md lead to the pages those sections are on
        self.assertIn("(../using/accounts.md#accounts)", pages["project/security.md"])
        nav = [d for _, docs in conf["archivis_nav"] for d in docs]
        self.assertIn("project/security", nav)
        with open(os.path.join(DOCS, "project", "these-pages.md"), encoding="utf-8") as f:
            these = f.read()
        for guide in conf["archivis_guides"]:
            self.assertIn(f"`{guide}`", these.split("## Previewing")[0], f"these-pages.md does not name {guide}")
        self.assertNotIn("until it is Archivis's own policy", these)

    def test_the_guide_lists_every_section_at_its_top(self):
        # DEPLOY.md opens with a list of its sections: each "##" section is in it, in order
        site, _ = self.real()
        deploy = site.source("DEPLOY.md")
        sections = [h.slug for h in deploy.headings if h.level == 2]
        first = min(h.line for h in deploy.headings if h.level == 2)
        with open(os.path.join(DOCS, "..", "DEPLOY.md"), encoding="utf-8") as f:
            opening = "".join(f.readlines()[:first])
        listed = re.findall(r"^\* \[[^\]]+\]\(#([^)]+)\)$", opening, re.M)
        self.assertGreater(len(sections), 8)
        self.assertEqual(listed, sections)

    def test_the_install_page_starts_with_the_clone(self):
        # README.md's Install is read on GitHub, in the clone; the site's reader has none yet
        _, pages = self.real()
        install = pages["getting-started/install.md"]
        clone = install.find(f"git clone {self.conf['archivis_repo']}.git\n")
        self.assertNotEqual(clone, -1, install[:400])
        for later in ["go build -o archivis ./cmd/archivis", "from this folder", "skip the clone"]:
            self.assertLess(clone, install.index(later), later)

    def test_the_home_page_says_when_a_photo_is_moved(self):
        site, _ = self.real()
        own = " ".join(" ".join(l.text for l in site.pages["index.md"].lines if not l.source).split())
        self.assertNotIn("only ever read", own)  # flagged photos are moved (flags apply, index --apply-flags)
        self.assertIn("moves one only", own)
        # and its link to how lands on the section
        self.assertIn("(using/settings.md#flags-and-slow-storage)", own)
        self.assertEqual(site.where[("DEPLOY.md", "flags-and-slow-storage")],
                         ("using/settings.md", "flags-and-slow-storage"))

    def test_dashes_stay_as_written(self):
        # a command's summary is prose: "--face IMAGE" must not become an en dash
        self.assertIs(self.conf.get("smartquotes"), False)

    def test_the_footer_names_the_copyright_holder(self):
        with open(os.path.join(DOCS, "..", "LICENSE.md"), encoding="utf-8") as f:
            m = re.search(r"^Copyright \(c\) (\d{4} .+?)\s*$", f.read(), re.M)
        self.assertIsNotNone(m, "LICENSE.md: no Copyright (c) line")
        # Sphinx writes "Copyright" and the sign before it
        self.assertTrue(self.conf["copyright"].startswith(m.group(1) + ". "), self.conf["copyright"])

    def test_the_preview_asks_for_the_python_the_site_is_built_with(self):
        def found(path, pattern):
            with open(os.path.join(DOCS, *path), encoding="utf-8") as f:
                m = re.search(pattern, f.read(), re.M)
            self.assertIsNotNone(m, f"{'/'.join(path)}: no {pattern}")
            return m.group(1)

        built = found(["..", ".readthedocs.yaml"], r'^\s*python:\s*"(\d+\.\d+)"\s*$')
        ci = found(["..", ".github", "workflows", "ci.yml"], r'^\s*python-version:\s*"(\d+\.\d+)"\s*$')
        asked = found(["project", "these-pages.md"], r"You need Python (\d+\.\d+) or later")
        self.assertEqual((ci, asked), (built, built))


if __name__ == "__main__":
    unittest.main()
