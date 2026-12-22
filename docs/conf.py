# Sphinx configuration for the documentation site, built by Read the Docs
# (.readthedocs.yaml). Preview: see docs/project/these-pages.md.
#
# Most pages bring in sections of README.md, DEPLOY.md and VALIDATION.md,
# which stay where they are; _ext/includes.py explains how.

import os
import sys

sys.path.insert(0, os.path.join(os.path.dirname(__file__), "_ext"))

project = "Archivis"
copyright = "2026 Sean P. Goggins, Edward McCain, and The University of Missouri. Released under the MIT licence"  # as LICENSE.md
language = "en"

extensions = ["myst_parser", "sphinx_copybutton", "includes"]
source_suffix = {".md": "markdown"}
root_doc = "index"
exclude_patterns = ["_build", "_ext"]

# Markdown as GitHub reads it, with GitHub's anchors for every heading, so
# links into README.md and DEPLOY.md work the same here.
myst_heading_anchors = 6
myst_heading_slug_func = "github"
myst_enable_extensions = ["linkify", "strikethrough", "tasklist"]
myst_linkify_fuzzy_links = False

# Quotes and dashes stay as the guides and the program's help write them:
# "--face IMAGE" in a command's summary is a flag, not an en dash.
smartquotes = False

# The navigation (left sidebar), added to the home page by _ext/includes.py.
archivis_nav = [
    ("Getting started", ["Install <getting-started/install>", "First steps <getting-started/first-steps>",
                         "getting-started/hardware"]),
    ("Setting it up for good", ["Overview <deploy/index>", "deploy/macos", "deploy/ubuntu",
                                "deploy/other-devices", "deploy/backups", "deploy/updating",
                                "deploy/troubleshooting"]),
    ("Using Archivis", ["using/accounts", "Settings and features <using/settings>", "using/taste"]),
    ("Reference", ["Commands <reference/commands>", "reference/dependencies",
                   "Neural Engine, GPU and CPU <reference/providers>"]),
    ("Inside Archivis", ["about/how-it-works", "about/how-well", "Validation report <about/validation>"]),
    ("Project", ["project/contributing", "project/code-of-conduct", "project/license",
                 "project/these-pages"]),
]
# The guides the pages are made from. Each must be included by a page, and
# every section of each must be on one.
archivis_guides = ["README.md", "DEPLOY.md", "VALIDATION.md", "CONTRIBUTING.md", "CODE_OF_CONDUCT.md",
                   "LICENSE.md"]
# The other Markdown files at the top of the repository, left out on purpose,
# and why. The build stops at a file there that is in neither list.
archivis_left_out = {
    "SECURITY.md": "still the policy of another project (Aveloxis), with its versions, logins and database",
    "20261026-release.md": "the steps of one upgrade, kept as notes",
    "ROADMAP.md": "a dated list of tasks ahead and their order, kept as working notes",
    "osx-index-nightly-agent.md": "a launch agent as one shell command, kept as notes; DEPLOY.md has the steps",
    "osx-make-launch-agent.md": "a launch agent as one shell command, kept as notes; DEPLOY.md has the steps",
}
archivis_root = ".."  # the repository, relative to this folder
archivis_repo = "https://github.com/auteursoft/archivis"
archivis_branch = "main"

html_theme = "furo"
html_title = "Archivis"
html_baseurl = os.environ.get("READTHEDOCS_CANONICAL_URL", "")
html_theme_options = {
    "source_repository": archivis_repo,
    "source_branch": archivis_branch,
    "source_directory": "docs/",
    "top_of_page_buttons": ["edit"],
}
html_copy_source = False
html_show_sourcelink = False
pygments_style = "friendly"
pygments_dark_style = "monokai"

copybutton_exclude = ".linenos, .gp, .go"
