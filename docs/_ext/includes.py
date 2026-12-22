"""Sphinx extension that builds the documentation site (docs/conf.py).

The guides at the top of the repository stay the one place each thing is
written: GitHub shows them, CI runs DEPLOY.md's marked shell blocks as
written, and the code cites VALIDATION.md. A page in docs/ brings a section
of one into the site with a directive:

    <!-- include: DEPLOY.md#macos -->
    See [macOS in DEPLOY.md](../../DEPLOY.md#macos).
    <!-- end include -->

The lines between the markers are what GitHub shows for the page; the site
replaces them with the section: its heading and everything under it, up to
the next heading of the same or a higher level. "#macos" is the anchor
GitHub gives the heading. Without it the whole file is included; "intro"
after it stops at the first heading below.

Headings are shifted so the first included heading is the page title (level
1), or sits one level below the page's own heading before the directive.
Links are rewritten: to a section on another page, to that page; to any
other file in the repository, to GitHub (an image to the file itself
there). A link to an <a id="..."> anchor is written as HTML, to the page
the anchor's line is on. A page made from one guide gets that guide's edit
link.

The build stops if a heading of an included guide is on no page (a section
added to DEPLOY.md can't go missing from the site), or on two, or skips a
level ("####" directly under "##"); if a guide links to a heading or a file
that is not there; and if the guides are not the ones conf.py names
(archivis_guides), or a Markdown file at the top of the repository is
neither one of them nor left out by name (archivis_left_out).

The command reference (reference/commands.md) is generated from the
program's own help, so it matches the code the pages were built from (the
build stops at a line of the command list it cannot read, or a command
whose help it does not recognise, rather than leave commands out), and the
navigation (archivis_nav in conf.py) is added to the home page as
toctrees, so the pages read cleanly on GitHub too.
"""

from __future__ import annotations

import html
import os
import posixpath
import re
import subprocess
import tempfile
import urllib.parse
from dataclasses import dataclass, field

from myst_parser.slugs import github_slugify, unique_slug

FENCE = re.compile(r"^\s*(`{3,}|~{3,})")
HEADING = re.compile(r"^(#{1,6})[ \t]+(.*?)(?:[ \t]+#+)?[ \t]*$")
# A heading can also be one line of text with === (level 1) or --- (level 2)
# under it. Only a paragraph of the guide itself is taken for one: under a
# list, a quote, a table or HTML, --- is a rule or part of that.
UNDERLINE = re.compile(r"^(=+|-+)[ \t]*$")
RULE = re.compile(r"^ {0,3}([-*_])([ \t]*\1){2,}[ \t]*$")
PARAGRAPH = re.compile(r"^(?![#>|<=]|[-*+][ \t]|\d+[.)][ \t]|\[[^\]]*\]:)\S")
INCLUDE = re.compile(r"^<!--\s*include:\s*([^\s#]+)(?:#(\S+))?(\s+intro)?\s*-->\s*$")
END = re.compile(r"^<!--\s*end include\s*-->\s*$")
LINK = re.compile(r"(!?)\[((?:[^\[\]]|\[[^\[\]]*\])*)\]\(([^()\s]+)((?:\s+\"[^\"]*\")?)\)")
CODE = re.compile(r"(`+).+?\1", re.S)
SCHEME = re.compile(r"^[a-zA-Z][a-zA-Z0-9+.-]*:|^//")
# _so_ and __so__, but not the underscores of snake_case: those are letters
EMPHASIS = re.compile(r"(?<![^\W_])(_{1,3})(?=\S)(.+?)(?<=\S)\1(?![^\W_])")
# <a id="x">, <a name="x">, or any other element with an id
HTML_ID = re.compile(r"""<(\w+)\s(?:[^<>]*?\s)?(id|name)\s*=\s*(?:"([^"\s]+)"|'([^'\s]+)')""")
COMMANDS = "reference/commands"


class IncludeError(Exception):
    """A page or guide the site can't be built from as it is."""


def heading_text(raw: str) -> str:
    """The words of a heading, as MyST and GitHub make its anchor from them:
    without the marks of links, code and emphasis. What is in code stays as
    written."""
    t = re.sub(r"!?\[([^\]]*)\]\([^)]*\)", r"\1", raw)
    out, at = [], 0
    for m in CODE.finditer(t):
        ticks = len(m.group(1))
        out += [_plain(t[at:m.start()]), m.group(0)[ticks:-ticks]]
        at = m.end()
    return "".join(out + [_plain(t[at:])]).strip()


def _plain(t: str) -> str:
    return EMPHASIS.sub(r"\2", re.sub(r"[`*]", "", t))


def slug(raw: str) -> str:
    return github_slugify(heading_text(raw))


def named(target: str, source: str) -> tuple[str, str, str]:
    """The file a link in a guide names, as GitHub reads it: beside the guide, or from the top of
    the repository ("/x"). With it, the "?..." and the anchor after the name."""
    path, _, frag = target.partition("#")
    path, mark, query = path.partition("?")
    if not path:
        name = source
    elif path.startswith("/"):
        name = posixpath.normpath(path.lstrip("/") or ".")
    else:
        name = posixpath.normpath(posixpath.join(posixpath.dirname(source), path))
    return name, mark + query, frag


class Fences:
    """Tracks whether successive lines are inside fenced code."""

    def __init__(self):
        self.open = None

    def inside(self, line: str) -> bool:
        """Whether this line is code (a fence line counts as code)."""
        m = FENCE.match(line)
        if self.open:
            if m and m.group(1)[0] == self.open[0] and len(m.group(1)) >= len(self.open) \
                    and not line.strip()[len(m.group(1)):].strip():
                self.open = None
            return True
        if m:
            self.open = m.group(1)
            return True
        return False


@dataclass
class Heading:
    line: int
    level: int
    text: str
    slug: str  # GitHub's anchor in the guide
    raw: str  # its words as written, without the marks that make it a heading
    underlined: bool = False  # written as a line of text with === or --- on the next


class Source:
    """A Markdown file of the repository, with GitHub's anchor for each heading."""

    def __init__(self, name: str, text: str):
        self.name = name
        self.lines = text.split("\n")
        self.headings: list[Heading] = []
        self.anchors: dict[str, int] = {}  # the id of each <a id="..."> and the like, and its line
        seen: set[str] = set()
        fences = Fences()
        para: list[int] = []  # the lines of the paragraph this line may be the underline of
        plain = True  # whether they are a paragraph of the guide itself

        def heading(i: int, level: int, raw: str, underlined: bool = False):
            s = unique_slug(slug(raw), seen)
            seen.add(s)
            self.headings.append(Heading(i, level, heading_text(raw), s, raw, underlined))

        for i, line in enumerate(self.lines):
            if fences.inside(line):
                para = []
                continue
            u = UNDERLINE.match(line)
            if u and para and plain:
                if len(para) > 1:
                    raise IncludeError(
                        f"{name}, line {para[0] + 1}: a heading underlined with {u.group(1)[0] * 3} runs over more "
                        f"than one line. Write it on one line, or leave an empty line above the "
                        f"{u.group(1)[0] * 3} if that is a rule and no heading.")
                heading(para[0], 1 if u.group(1)[0] == "=" else 2, self.lines[para[0]].strip(), True)
                para = []
                continue
            if not line.strip() or HEADING.match(line) or RULE.match(line):
                para = []
            else:
                plain = bool(PARAGRAPH.match(line)) and (plain or not para)
                para.append(i)
            code = [m.span() for m in CODE.finditer(line)]
            for m in HTML_ID.finditer(line):
                if (m.group(2) == "id" or m.group(1).lower() == "a") \
                        and not any(a <= m.start() < b for a, b in code):
                    self.anchors.setdefault(m.group(3) or m.group(4), i)
            h = HEADING.match(line)
            if h:
                heading(i, len(h.group(1)), h.group(2))
        self.by_slug = {h.slug: h for h in self.headings}

    def span(self, anchor: str | None, intro: bool) -> tuple[int, int, list[Heading]]:
        """The lines [start, end) of a section, and the headings in it."""
        if anchor is None:
            if intro:
                raise IncludeError(f'"intro" needs an anchor: include: {self.name}#ANCHOR intro')
            start, level = 0, 0
        else:
            h = self.by_slug.get(anchor)
            if h is None:
                raise IncludeError(f"{self.name} has no heading with the anchor #{anchor}")
            start, level = h.line, h.level
        end = len(self.lines)
        for h in self.headings:
            if h.line > start and (intro or h.level <= level):
                end = h.line
                break
        return start, end, [h for h in self.headings if start <= h.line < end]


@dataclass
class Line:
    text: str
    source: str | None = None  # the guide it came from; None for the page's own lines
    heading: Heading | None = None  # the guide's heading this line is
    is_heading: bool = False  # a heading on the page, not a "#" line in code


@dataclass
class Page:
    uri: str  # its path in docs/, e.g. "deploy/macos.md"
    lines: list[Line] = field(default_factory=list)
    sources: set[str] = field(default_factory=set)
    title: str = ""


class Site:
    """Every page with includes, assembled; and where each guide's heading went."""

    def __init__(self, root: str, repo_url: str, branch: str):
        self.root = root
        self.repo = repo_url.rstrip("/")
        self.branch = branch
        self.sources: dict[str, Source] = {}
        self.pages: dict[str, Page] = {}
        self.where: dict[tuple[str, str], tuple[str, str]] = {}  # (guide, GitHub anchor) -> (page, anchor)
        self.html_ids: dict[tuple[str, str], str] = {}  # (guide, the id of an <a id="...">) -> page

    def source(self, name: str) -> Source:
        if name not in self.sources:
            path = os.path.join(self.root, *name.split("/"))
            root = os.path.realpath(self.root)
            real = os.path.realpath(path)
            # in the repository, links followed, and by its one name there
            if (name.startswith("/") or posixpath.normpath(name) != name or not os.path.isfile(path)
                    or os.path.commonpath([root, real]) != root):
                raise IncludeError(f"include: no file {name} in the repository")
            # a guide: Markdown, and nothing whose name starts with a dot, by the name given or
            # by where a link leads. The checkout's own files are in the repository too, and
            # .git/config holds the credential a CI checkout was made with
            for as_named in (name, os.path.relpath(real, root).replace(os.sep, "/")):
                if not as_named.lower().endswith(".md"):
                    raise IncludeError(f"include: {name} is not a guide: only Markdown files (.md) are included")
                if any(part.startswith(".") for part in as_named.split("/")):
                    raise IncludeError(f"include: {name} is not a guide: nothing in a file or folder whose name "
                                       "starts with a dot is included")
            with open(path, encoding="utf-8") as f:
                self.sources[name] = Source(name, f.read())
        return self.sources[name]

    def assemble(self, uri: str, text: str) -> Page:
        page = Page(uri)
        own_level = 0  # the level of the page's own last heading
        skipping = False
        fences = Fences()
        for raw in text.split("\n"):
            if skipping:
                if END.match(raw):
                    skipping = False
                continue
            if fences.inside(raw):
                page.lines.append(Line(raw))
                continue
            m = INCLUDE.match(raw)
            if m:
                self.include(page, m.group(1), m.group(2), bool(m.group(3)), own_level)
                skipping = True
                continue
            h = HEADING.match(raw)
            if h:
                own_level = len(h.group(1))
            page.lines.append(Line(raw, is_heading=bool(h)))
        if skipping:
            raise IncludeError(f"docs/{uri}: an include has no <!-- end include -->")
        self.pages[uri] = page
        return page

    def include(self, page: Page, name: str, anchor: str | None, intro: bool, own_level: int):
        src = self.source(name)
        start, end, inside = src.span(anchor, intro)
        has_heading = any(l.is_heading for l in page.lines)
        base = own_level + 1 if own_level else (2 if has_heading else 1)
        shift = base - min((h.level for h in inside), default=base)
        by_line = {h.line: h for h in inside}
        page.sources.add(name)
        for a, i in src.anchors.items():
            if start <= i < end:
                self.html_ids.setdefault((name, a), page.uri)
        underlines = {h.line + 1 for h in inside if h.underlined}
        for i in range(start, end):
            if i in underlines:
                continue  # the heading is written with "#", the one way its level can be shifted
            text, h = src.lines[i], by_line.get(i)
            if h:
                text = "#" * min(6, max(1, h.level + shift)) + " " + h.raw
            page.lines.append(Line(text, name, h, is_heading=h is not None))

    def index(self):
        """Give each page's headings their anchors on the site, and record where each went."""
        for page in self.pages.values():
            ids: set[str] = set()
            above = None  # the heading before this one, and its level on the page
            for line in page.lines:
                if not line.is_heading:
                    continue
                marks, raw = HEADING.match(line.text).group(1, 2)
                if above and len(marks) > above[1] + 1:
                    self.skipped_level(page, above[0], line)
                above = (line, len(marks))
                anchor = unique_slug(slug(raw), ids)
                ids.add(anchor)
                if not page.title:
                    page.title = heading_text(raw)
                if line.heading:
                    key = (line.source, line.heading.slug)
                    if key in self.where:
                        raise IncludeError(f"{key[0]}#{key[1]} is on two pages: docs/{self.where[key][0]} "
                                           f"and docs/{page.uri}")
                    self.where[key] = (page.uri, anchor)

    def skipped_level(self, page: Page, above: Line, line: Line):
        """MyST refuses "####" directly under "##", and says so of the page; say it of the guide."""
        def shown(l: Line, in_guide: bool) -> str:
            marks, raw = HEADING.match(l.text).group(1, 2)
            return f'"{"#" * l.heading.level if in_guide else marks} {raw}"'

        in_guide = bool(line.heading and above.heading and line.source == above.source)
        raise IncludeError(f"{line.source if in_guide else 'docs/' + page.uri}: {shown(line, in_guide)} comes "
                           f"directly under {shown(above, in_guide)}: a heading level is skipped, which the "
                           "site cannot be built with. Put it one level below the heading above it.")

    def check_coverage(self):
        """Every heading of a guide the site includes must be on a page."""
        missing = [f"{s.name}#{h.slug} ({'#' * h.level} {h.text})"
                   for s in self.sources.values() for h in s.headings if (s.name, h.slug) not in self.where]
        if missing:
            raise IncludeError("these sections are on no page of the site; include them from a page in docs/ "
                               "and add it to archivis_nav in docs/conf.py:\n  " + "\n  ".join(missing))

    def check_guides(self, guides: list[str], left_out: dict[str, str]):
        """The guides the pages are made from are the ones named (archivis_guides in docs/conf.py),
        and every other Markdown file at the top of the repository is left out by name
        (archivis_left_out, with why): a new guide can't stay off the site unnoticed."""
        top = sorted(f for f in os.listdir(self.root)
                     if f.lower().endswith(".md") and os.path.isfile(os.path.join(self.root, f)))
        wrong = [f"{g} is in both archivis_guides and archivis_left_out" for g in guides if g in left_out]
        wrong += [f"{g} is in archivis_guides but no page includes it" for g in guides if g not in self.sources]
        wrong += [f"{g} is included by a page but is not in archivis_guides" for g in sorted(self.sources)
                  if g not in guides]
        wrong += [f"{f} is at the top of the repository but is neither in archivis_guides (and included by a "
                  f"page) nor in archivis_left_out (with why)" for f in top
                  if f not in guides and f not in left_out]
        wrong += [f"archivis_left_out names {f}, which is not at the top of the repository" for f in left_out
                  if f not in top]
        if wrong:
            raise IncludeError("the guides of the site and the lists in docs/conf.py differ:\n  "
                               + "\n  ".join(wrong))

    def github(self, path: str, frag: str = "", raw: bool = False) -> str:
        """A file of the repository on GitHub: its page there, or (raw) the file itself."""
        return f"{self.repo}/{'raw' if raw else 'blob'}/{self.branch}/{path}" + (f"#{frag}" if frag else "")

    def has(self, name: str) -> bool:
        """Whether the repository has this file or folder, by exactly this name (as GitHub reads it,
        also where the file system here does not tell upper from lower case)."""
        at = self.root
        for part in urllib.parse.unquote(name).split("/"):
            if part == ".":
                continue
            if not os.path.isdir(at) or part not in os.listdir(at):
                return False
            at = os.path.join(at, part)
        return True

    def resolve(self, target: str, source: str, page: Page, image: bool = False) -> tuple[str, str | None]:
        """Where a link in a guide goes from this page, and the title of what it lands on."""
        if SCHEME.match(target):
            return target, None
        name, query, frag = named(target, source)
        if name == ".." or name.startswith("../"):
            return target, None
        if name in self.sources:
            src = self.sources[name]
            h = src.by_slug.get(frag) if frag else (src.headings[0] if src.headings else None)
            if frag and h is None and frag not in src.anchors:
                raise IncludeError(f"{source}: a link to {target}, but {name} has no heading #{frag}")
            dest = self.where.get((name, h.slug)) if h else None
            if dest:
                uri, anchor = dest
                title = h.text if frag else self.pages[uri].title
                if uri == page.uri:
                    return f"#{anchor}", title
                rel = posixpath.relpath(uri, posixpath.dirname(page.uri) or ".")
                return rel + (f"#{anchor}" if frag else ""), title
        if not self.has(name):
            raise IncludeError(f"{source}: a link to {target}, but the repository has no {name}")
        return self.github(name + query, frag, raw=image), None

    def html_anchor(self, target: str, source: str, page: Page) -> str | None:
        """The address from this page of the <a id="..."> a guide's link names, if it names one
        and not a heading. MyST links only to headings, so such a link is written as HTML, like
        the anchor: to the page the anchor's line is on, as the HTML file it is built as."""
        name, _, frag = named(target, source)
        if not frag or SCHEME.match(target):
            return None
        uri = self.html_ids.get((name, frag))
        if uri is None or frag in self.sources[name].by_slug:
            return None
        if uri == page.uri:
            return f"#{frag}"
        return posixpath.relpath(uri[:-len(".md")] + ".html", posixpath.dirname(page.uri) or ".") + f"#{frag}"

    def render(self, uri: str) -> str:
        """The page's Markdown, with the guides' links rewritten paragraph by paragraph
        (a link's text can run onto the next line)."""
        page = self.pages[uri]
        fences = Fences()
        out: list[str] = []
        para: list[str] = []
        para_source = None

        def flush():
            if para:
                out.extend(self.relink("\n".join(para), para_source, page).split("\n"))
                para.clear()

        for line in page.lines:
            text = line.text
            if fences.inside(text) or not line.source or not text.strip() or line.source != para_source:
                flush()
            if line.source and text.strip() and not fences.open and not FENCE.match(text):
                para_source = line.source
                para.append(text)
            else:
                para_source = None
                out.append(text)
        flush()
        return "\n".join(out)

    def relink(self, text: str, source: str, page: Page) -> str:
        code = [m.span() for m in CODE.finditer(text)]

        def sub(m: re.Match) -> str:
            if any(a <= m.start() < b for a, b in code):
                return m.group(0)
            bang, label, target, title = m.groups()
            label = self.relink(label, source, page)  # an image that is a link's text
            href = None if bang else self.html_anchor(target, source, page)
            if href:
                title = f" title={title.strip()}" if title else ""
                return f'<a href="{html.escape(href)}"{title}>{label}</a>'
            new, dest_title = self.resolve(target, source, page, image=bool(bang))
            if dest_title and label == posixpath.basename(target.partition("#")[0]):
                label = dest_title  # "[DEPLOY.md](DEPLOY.md)" reads as the page it now is
            return f"{bang}[{label}]({new}{title})"

        return LINK.sub(sub, text)

    def edit_url(self, uri: str) -> str | None:
        """The guide to edit for a page made from one guide, with no more of its own than headings."""
        page = self.pages.get(uri)
        if page and len(page.sources) == 1 and not any(
                l.text.strip() for l in page.lines if not l.source and not l.is_heading):
            return f"{self.repo}/edit/{self.branch}/{next(iter(page.sources))}"
        return None


# ---- the command reference ------------------------------------------------

WORKERS = re.compile(r"(\n  -workers int\n[^\n]*?) \(default \d+\)")


def run(args: list[str], cwd: str, env: dict | None = None) -> str:
    try:
        p = subprocess.run(args, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    except FileNotFoundError as e:
        raise IncludeError(f"{args[0]} not found: the command reference needs Go to build Archivis") from e
    if p.returncode != 0:
        raise IncludeError(f"{' '.join(args)} failed ({p.returncode}):\n{p.stdout}")
    return p.stdout


def commands(usage: str) -> list[tuple[str, str]]:
    """The (command, summary) pairs under "Commands:" in the program's usage.

    Every line from "Commands:" to the empty line before "Global flags" must
    be one command, or the reference would be missing some and still build."""
    lines = usage.splitlines()
    out: list[tuple[str, str]] = []
    end = next((i for i, line in enumerate(lines) if line.strip() == "Commands:"), len(lines)) + 1
    while end < len(lines) and lines[end].strip():
        m = re.match(r"^  (\S+)\s{2,}(\S.*)$", lines[end])
        if not m:
            raise IncludeError(f'line {end + 1} of the output of archivis help is under "Commands:" but is not '
                               f'"  NAME  summary" on one line:\n{lines[end]}')
        if m.group(1) in dict(out):
            raise IncludeError(f"archivis help lists the command {m.group(1)} twice")
        out.append((m.group(1), m.group(2).strip()))
        end += 1
    if not out:
        raise IncludeError("found no commands in the output of archivis help")
    if not "".join(lines[end + 1:end + 2]).startswith("Global flags"):
        raise IncludeError('the commands in the output of archivis help do not end with an empty line and '
                           '"Global flags": the command reference could be missing some')
    return out


def commands_page(usage: str, helps: dict[str, str]) -> str:
    """The command reference, from the usage and each command's -h output."""
    md = [
        "# Command reference",
        "",
        "Generated from the program's own help (`archivis help` and `archivis COMMAND -h`) when these "
        "pages were built, so it matches that version of Archivis. Defaults that depend on the computer "
        "are described rather than shown.",
        "",
        "```text",
        usage.rstrip(),
        "```",
    ]
    for name, summary in commands(usage):
        md += ["", f"## archivis {name}", "", summary[0].upper() + summary[1:] + "."]
        text = helps.get(name, "")
        if text.startswith(f"archivis {name} — "):
            text = WORKERS.sub(r"\1 (default: depends on the computer)", text)
            md += ["", "```text", text.rstrip(), "```"]
        elif name != "version":  # which prints itself, with or without -h
            raise IncludeError(f'archivis {name} -h does not start with "archivis {name} — ": the command '
                               f"reference would show the command without its flags. It printed:\n{text}")
    return "\n".join(md) + "\n"


def build_commands(root: str) -> str:
    with tempfile.TemporaryDirectory() as tmp:
        exe = os.path.join(tmp, "archivis.exe" if os.name == "nt" else "archivis")
        run(["go", "build", "-o", exe, "./cmd/archivis"], root)
        env = {k: v for k, v in os.environ.items() if k not in ("ARCHIVIS_DATA", "PHOTODEX_DATA")}
        env["ARCHIVIS_DATA"] = "~/.archivis"  # shown as the default, whoever builds the pages
        usage = run([exe, "help"], tmp, env)
        helps = {name: run([exe, name, "-h"], tmp, env) for name, _ in commands(usage) if name != "version"}
        return commands_page(usage, helps)


def toctrees(nav: list[tuple[str, list[str]]]) -> str:
    """The navigation, as hidden toctrees for the home page."""
    out = []
    for caption, docs in nav:
        out += ["", "```{toctree}", ":hidden:", f":caption: {caption}", "", *docs, "```"]
    return "\n".join(out) + "\n"


def assemble(srcdir: str, root: str, repo_url: str, branch: str, guides: list[str],
             left_out: dict[str, str]) -> tuple[Site, dict[str, str]]:
    """Every page of srcdir (docs/) that has includes, assembled and checked: the site, and
    each page's Markdown."""
    site = Site(root, repo_url, branch)
    for dirpath, dirs, files in os.walk(srcdir):
        dirs[:] = sorted(d for d in dirs if not d.startswith(("_", ".")))
        for f in sorted(files):
            if not f.endswith(".md"):
                continue
            path = os.path.join(dirpath, f)
            uri = os.path.relpath(path, srcdir).replace(os.sep, "/")
            with open(path, encoding="utf-8") as fh:
                text = fh.read()
            if re.search(r"^<!--\s*include:", text, re.M):
                site.assemble(uri, text)
    site.index()
    site.check_coverage()
    site.check_guides(guides, left_out)
    return site, {uri: site.render(uri) for uri in site.pages}


# ---- Sphinx ---------------------------------------------------------------

def _builder_inited(app):
    from sphinx.errors import ExtensionError

    cfg = app.config
    root = os.path.abspath(os.path.join(app.srcdir, cfg.archivis_root))
    try:
        site, pages = assemble(app.srcdir, root, cfg.archivis_repo, cfg.archivis_branch,
                               cfg.archivis_guides, cfg.archivis_left_out)
        pages[COMMANDS + ".md"] = build_commands(root)
    except IncludeError as e:
        raise ExtensionError(str(e)) from e
    app.archivis = (site, pages)  # on the app, not the saved environment: rebuilt each build


def _source_read(app, docname, source):
    _, pages = app.archivis
    if docname + ".md" in pages:
        source[0] = pages[docname + ".md"]
    if docname == app.config.root_doc:
        source[0] += toctrees(app.config.archivis_nav)


def _env_get_outdated(app, env, added, changed, removed):
    """Read assembled pages every build: what they show lives in other files."""
    _, pages = app.archivis
    return [u[:-3] for u in pages] + [app.config.root_doc]


def _page_context(app, pagename, templatename, context, doctree):
    site, _ = app.archivis
    url = site.edit_url(pagename + ".md")
    if pagename == COMMANDS:
        url = f"{site.repo}/tree/{site.branch}/cmd/archivis"
    if url:
        context["theme_source_edit_link"] = url


def setup(app):
    app.add_config_value("archivis_root", "..", "env")
    app.add_config_value("archivis_repo", "", "env")
    app.add_config_value("archivis_branch", "main", "env")
    app.add_config_value("archivis_nav", [], "env")
    app.add_config_value("archivis_guides", [], "env")
    app.add_config_value("archivis_left_out", {}, "env")
    app.connect("builder-inited", _builder_inited)
    app.connect("source-read", _source_read)
    app.connect("env-get-outdated", _env_get_outdated)
    app.connect("html-page-context", _page_context)
    return {"version": "1", "parallel_read_safe": True, "parallel_write_safe": True}
