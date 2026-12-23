# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 the Conductor Authors and RockSolid Labs, Inc.
"""Tests for update_check.py: what it reads of the releases, of a page and of a server's log. Its sittings are CI's updates job."""

import unittest

import update_check


def release(tag, published, *assets, draft=False):
    return {"tag_name": tag, "published_at": published, "draft": draft, "assets": [{"name": a, "url": f"https://example.com/{tag}/{a}"} for a in assets]}


class NewestTest(unittest.TestCase):
    def test_the_newest_published_with_a_linux_package(self):
        deb = "conductor-desktop_1_amd64.deb"
        releases = [
            release("v4", None, deb, draft=True),
            release("v3", "2026-12-20T00:00:00Z", "Conductor-Setup.exe"),
            release("v1", "2026-11-01T00:00:00Z", deb),
            release("v2", "2026-12-01T00:00:00Z", "conductor-desktop_1_arm64.deb", deb),
        ]
        self.assertEqual(update_check.newest(releases), ("v2", f"https://example.com/v2/{deb}"))

    def test_none_is_an_error_and_never_a_pass(self):
        with self.assertRaises(RuntimeError):
            update_check.newest([release("v1", None, "conductor_amd64.deb", draft=True)])


class PagesTest(unittest.TestCase):
    page = {"run": {"tasks": [{"id": "build"}, {"id": "check", "result": {"lines": [{"n": 1, "how": "tried"}]}}]}, "labels": [{"name": "one"}, {}, "two"]}

    def test_pick(self):
        self.assertEqual(update_check.pick(self.page, "run.tasks.1.result.lines.0.how"), "tried")
        for path in ("run.tasks.2.id", "run.tasks.first", "run.none.id", "labels.0.name.x"):
            self.assertIsNone(update_check.pick(self.page, path), path)

    def test_entries_are_named_by_where_they_are(self):
        self.assertEqual(update_check.entries(self.page), {(".run.tasks", "build"), (".run.tasks", "check"), (".labels", "one")})


class ComplaintTest(unittest.TestCase):
    def test_what_a_server_says_of_something_it_cannot_read(self):
        for line in (
            'level=WARN msg="Dispatch is read-only: its writes are refused" why="…"',
            """level=WARN msg="a run's record could not be read for a ticket's runs" err="json: unknown field \\"doneLines\\"\"""",
            'level=ERROR msg="crew left out" err="…"',
            'level=WARN msg="the last launch does not read"',
        ):
            self.assertTrue(update_check.COMPLAINT.search(line), line)
        for line in ('level=INFO msg="listening"', 'level=WARN msg="web UI is not embedded; run `make web-build` before building, API only"', 'level=INFO msg="shutting down"'):
            self.assertFalse(update_check.COMPLAINT.search(line), line)


if __name__ == "__main__":
    unittest.main()
