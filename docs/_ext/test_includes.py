"""Tests of the page assembly (python -m unittest discover -s docs/_ext)."""

import os
import re
import runpy
import tempfile
import textwrap
import unittest

from includes import (IncludeError, Site, Source, commands, commands_page, toctrees)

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
            with open(os.path.join(self.root, name), "w", encoding="utf-8") as f:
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
        self.repo = Repo(self, {"GUIDE.md": GUIDE, "OTHER.md": OTHER})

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
