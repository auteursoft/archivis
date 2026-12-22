"""The site's dependencies are locked: docs/requirements.txt names every
package at one version with the hashes of its files, and holds what
docs/requirements.in asks for."""

import pathlib
import re
import unittest

DOCS = pathlib.Path(__file__).resolve().parent.parent


def entries(text):
    """The requirement entries of a pip requirements file: each a line and
    its continuation lines, comments left out."""
    out, cur = [], ""
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        cur += " " + line.rstrip("\\").strip()
        if not line.endswith("\\"):
            out.append(cur.strip())
            cur = ""
    if cur:
        out.append(cur.strip())
    return out


def name(entry):
    return re.match(r"[A-Za-z0-9._-]+", entry).group(0).lower().replace("_", "-")


class Locked(unittest.TestCase):
    def setUp(self):
        self.lock = entries((DOCS / "requirements.txt").read_text())
        self.asked = entries((DOCS / "requirements.in").read_text())

    def test_every_package_is_pinned_with_hashes(self):
        self.assertTrue(self.lock)
        for e in self.lock:
            with self.subTest(e.split()[0]):
                self.assertRegex(e, r"^[A-Za-z0-9._-]+==[^\s;]+")
                self.assertIn("--hash=sha256:", e)

    def test_what_is_asked_for_is_locked_at_that_version(self):
        locked = {name(e): re.match(r"[^=]+==([^\s;]+)", e).group(1) for e in self.lock}
        self.assertTrue(self.asked)
        for e in self.asked:
            m = re.match(r"([A-Za-z0-9._-]+)(\[[^\]]*\])?==(\S+)$", e)
            self.assertIsNotNone(m, e)
            self.assertEqual(locked.get(m.group(1).lower().replace("_", "-")), m.group(3), e)

    def test_more_than_what_is_asked_for_is_locked(self):
        # the packages those pull in are what a bare list leaves open
        self.assertGreater(len(self.lock), len(self.asked))


if __name__ == "__main__":
    unittest.main()
