# SPDX-License-Identifier: Apache-2.0
# Copyright 2026 the Conductor Authors and RockSolid Labs, Inc.
"""Tests for update_check.py: what it reads of the releases, of a page and of a server's log. The servers themselves run in CI's updates job."""

import json
import unittest

import update_check


def release(tag, published, *assets, draft=False):
    return {"tag_name": tag, "published_at": published, "draft": draft, "assets": [{"name": a, "url": f"https://example.com/{tag}/{a}"} for a in assets]}


class NewestTest(unittest.TestCase):
    deb = "conductor-desktop_1_amd64.deb"

    def test_the_newest_published(self):
        releases = [
            release("v3", None, self.deb, draft=True),
            release("v1", "2026-11-01T00:00:00Z", self.deb),
            release("v2", "2026-12-01T00:00:00Z", "conductor-desktop_1_arm64.deb", self.deb),
        ]
        self.assertEqual(update_check.newest(releases), ("v2", f"https://example.com/v2/{self.deb}"))

    def test_without_its_package_it_is_an_error_and_never_an_older_one(self):
        with self.assertRaisesRegex(RuntimeError, "v2"):
            update_check.newest([release("v2", "2026-12-01T00:00:00Z", "Conductor-Setup.exe"), release("v1", "2026-11-01T00:00:00Z", self.deb)])
        with self.assertRaises(RuntimeError):
            update_check.newest([release("v1", None, self.deb, draft=True)])


class PagesTest(unittest.TestCase):
    page = {"run": {"tasks": [{"id": "build"}, {"id": "check", "result": {"lines": [{"n": 1, "how": "tried"}]}}]}, "labels": [{"name": "one"}, {}, "two"]}

    def test_pick(self):
        self.assertEqual(update_check.pick(self.page, "run.tasks.1.result.lines.0.how"), "tried")
        for path in ("run.tasks.2.id", "run.tasks.first", "run.none.id", "labels.0.name.x"):
            self.assertIsNone(update_check.pick(self.page, path), path)


class LostTest(unittest.TestCase):
    was = {"comments": [{"id": "c1", "body": "one"}, {"id": "c2", "body": "two"}], "agent": {"name": "Mine", "vendor": "Me", "allowArgs": False, "width": 0, "questions": [{"prompt": "a"}, {"prompt": "b", "inTerminal": True}]}, "tags": ["x", "y"], "rev": 3}

    def lost(self, change):
        now = json.loads(json.dumps(self.was))
        change(now)
        return update_check.lost(self.was, now)

    def test_the_same_or_more_is_no_loss(self):
        def more(now):
            now["comments"].insert(0, {"id": "c3", "body": "three"})
            now["agent"]["new"] = 1
            now["next"] = 9

        self.assertEqual(self.lost(more), [])

    def test_a_loss_is_found_wherever_it_is(self):
        for what, change in {
            ".comments[c2].body was": lambda now: now["comments"][1].update(body=""),  # its id still there
            ".comments[c1].body": lambda now: now["comments"][0].pop("body"),
            ".comments c2": lambda now: now["comments"].pop(),
            ".agent.vendor": lambda now: now["agent"].pop("vendor"),
            ".tags": lambda now: now["tags"].reverse(),  # a command's words, in their order
            ".agent.allowArgs": lambda now: now["agent"].update(allowArgs=True),
            ".agent.width": lambda now: now["agent"].update(width=1),
        }.items():
            found = self.lost(change)
            self.assertEqual(len(found), 1, found)
            self.assertTrue(found[0].startswith(what), found)
        self.assertTrue(self.lost(lambda now: now["agent"]["questions"].pop()))
        # What a restart moves is a count and a flag, never the session's own record.
        self.assertTrue(update_check.lost({"record": {"entries": [{"message": "launched"}]}}, {"record": {"entries": []}}))
        self.assertEqual(update_check.lost({"entries": [{"run": {"id": "r", "record": False}}]}, {"entries": [{"run": {"id": "r", "record": True}}]}), [])
        # Two entries with nothing that names them are not both the one left.
        self.assertTrue(update_check.lost({"findings": [{"text": "a"}, {"text": "a"}]}, {"findings": [{"text": "a"}]}))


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
