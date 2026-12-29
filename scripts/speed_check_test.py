"""Tests for speed_check.py: the judgement of made-up rounds, with no browser and no build."""
from __future__ import annotations

import contextlib
import io
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import speed_check  # noqa: E402
from speed_check import HOLDS, SLOWER, UNSURE  # noqa: E402


def rounds(base, head, act="open"):
    """Rounds of one place and act, from each side's times."""
    return [{side: {"chat": {act: {"ms": ms, "nodes": 10}}} for side, ms in (("base", b), ("head", h))} for b, h in zip(base, head)]


def answer(base, head):
    return speed_check.judge(rounds(base, head))[0]["answer"]


STEADY = [100, 104, 98, 101, 99, 103, 100, 102, 97, 100, 101, 99, 100, 103, 98]


class Judge(unittest.TestCase):
    def test_the_same_times_hold(self):
        self.assertEqual(answer(STEADY, STEADY[::-1]), HOLDS)

    def test_slower_by_ratio_and_floor(self):
        self.assertEqual(answer(STEADY, [x * 1.5 for x in STEADY]), SLOWER)

    def test_faster_holds(self):
        self.assertEqual(answer(STEADY, [x / 2 for x in STEADY]), HOLDS)

    def test_twice_as_long_within_a_frame_holds(self):
        self.assertEqual(answer([8] * 15, [16] * 15), HOLDS)

    def test_a_frame_more_within_the_threshold_holds(self):
        self.assertEqual(answer([200] * 15, [230] * 15), HOLDS)

    def test_a_few_slow_rounds_do_not_say_slower(self):
        self.assertEqual(answer(STEADY, [x * 9 if i < 5 else x for i, x in enumerate(STEADY)]), HOLDS)

    def test_a_load_that_meets_both_sides_holds(self):
        busy = [x * (1 + i / 4) for i, x in enumerate(STEADY)]
        self.assertEqual(answer(busy, busy), HOLDS)

    def test_a_base_unlike_itself_could_not_tell(self):
        for uneven in ([100, 200] * 7 + [100], [200, 100] * 7 + [200]):
            self.assertEqual(answer(uneven, [x * 3 for x in uneven]), UNSURE)
            self.assertEqual(answer(uneven, uneven), UNSURE)

    def test_noise_that_goes_both_ways_could_not_tell(self):
        self.assertEqual(answer([100, 200, 200, 100] * 3 + [150] * 3, [250, 150, 200, 250] * 3 + [150] * 3), UNSURE)
        stalls = [50, 500, 500, 50] * 3 + [500] * 3
        self.assertEqual(answer(stalls, [100, 550] * 6 + [550] * 3), UNSURE)
        self.assertEqual(answer(stalls, stalls), UNSURE)

    def test_a_noisy_head_could_not_tell(self):
        self.assertEqual(answer([100] * 15, [100, 300] * 7 + [100]), UNSURE)

    def test_a_lost_time_is_refused(self):
        for lost in (0, -5, None, "12", True, float("nan"), float("inf")):
            with self.assertRaises(ValueError, msg=repr(lost)):
                answer([100] * 15, [100] * 14 + [lost])
        gone = rounds([100] * 15, [100] * 15)
        del gone[3]["head"]["chat"]["open"]["ms"]
        with self.assertRaises(ValueError):
            speed_check.judge(gone)

    def test_the_figures(self):
        row = speed_check.judge(rounds([100] * 15, [150] * 15))[0]
        self.assertEqual((row["base"], row["head"], row["ratio"], row["noise"], row["counts"]), (100, 150, 1.5, 1, {"nodes": (10, 10)}))
        self.assertIn("nodes 10 > 10", speed_check.table([row]))


class Check(unittest.TestCase):
    def check(self, *measures):
        """The answer when each measure in turn is these times, and how many were taken."""
        left = list(measures)
        with contextlib.redirect_stdout(io.StringIO()):
            got = speed_check.check(lambda: left.pop(0))
        return got, len(measures) - len(left)

    SAME = rounds(STEADY, STEADY)
    SLOW = rounds(STEADY, [x * 2 for x in STEADY])
    UNEVEN = rounds([100, 200] * 7 + [100], [100] * 15)

    def test_slower_only_when_measured_twice(self):
        self.assertEqual(self.check(self.SLOW, self.SLOW), (SLOWER, 2))
        self.assertEqual(self.check(self.SLOW, self.SAME), (UNSURE, 2))
        self.assertEqual(self.check(self.SLOW, self.UNEVEN), (UNSURE, 2))

    def test_what_is_not_slower_is_measured_once(self):
        self.assertEqual(self.check(self.SAME, self.SLOW), (HOLDS, 1))
        self.assertEqual(self.check(self.UNEVEN, self.SLOW), (UNSURE, 1))

    def test_one_slower_act_decides(self):
        self.assertEqual(speed_check.verdict([HOLDS, UNSURE, SLOWER]), SLOWER)
        self.assertEqual(speed_check.verdict([HOLDS, UNSURE]), UNSURE)
        self.assertEqual(speed_check.verdict([HOLDS, HOLDS]), HOLDS)

    def test_a_lost_time_exits_2(self):
        with mock.patch.object(sys, "argv", ["speed_check.py", "--base", __file__, "--head", __file__]):
            with mock.patch.object(speed_check, "measured", return_value=rounds([100] * 15, [0] * 15)):
                with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as said:
                    self.assertEqual(speed_check.main(), 2)
        self.assertIn("a time was lost", said.getvalue())


class Build(unittest.TestCase):
    def test_the_page_is_built_before_the_binary_that_embeds_it(self):
        done = subprocess.CompletedProcess([], 0, stdout="")
        with mock.patch.object(speed_check.subprocess, "run", return_value=done) as run:
            speed_check.build(Path("tree"), "-o", "stamp")
        self.assertEqual([call.args[0] for call in run.call_args_list], [["make", "web-build", "-o", "stamp"], ["make", "build-go", "-o", "stamp"]])

    def test_a_page_that_does_not_build_stops_it(self):
        with mock.patch.object(speed_check.subprocess, "run", return_value=subprocess.CompletedProcess([], 2, stdout="why")) as run:
            with self.assertRaisesRegex(RuntimeError, "why"):
                speed_check.build(Path("tree"))
        self.assertEqual(run.call_count, 1)

    def test_what_was_not_used_for_three_days_goes(self):
        with tempfile.TemporaryDirectory() as tmp:
            old = time.time() - 4 * 24 * 3600
            for name in ("this", "recent", "old"):
                (Path(tmp) / name).mkdir()
                (Path(tmp) / name / "conductor").write_text(name)
            (Path(tmp) / "tree-now").mkdir()
            (Path(tmp) / "tree-cut-off").mkdir()
            for path in ("this/conductor", "old/conductor", "recent", "tree-cut-off"):
                os.utime(Path(tmp) / path, (old, old))
            kept = Path(tmp) / "this" / "conductor"
            speed_check.used(kept)
            self.assertEqual(sorted(p.name for p in Path(tmp).iterdir()), ["recent", "this", "tree-now"])
            self.assertGreater(kept.stat().st_mtime, old + 3600)


if __name__ == "__main__":
    unittest.main()
