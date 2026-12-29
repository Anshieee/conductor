"""Tests for speed_check.py: the judgement of made-up rounds, with no browser and no build."""
from __future__ import annotations

import contextlib
import io
from pathlib import Path
import sys
import unittest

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


if __name__ == "__main__":
    unittest.main()
