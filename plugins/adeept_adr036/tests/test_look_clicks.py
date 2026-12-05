import io
import os
import sys
import unittest
from contextlib import redirect_stdout

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(os.path.dirname(HERE), "tools"))

import look_sim  # noqa: E402


class LookClicksTest(unittest.TestCase):
    """The owner, 2026-12-05: a click on the look pad must land on its spot, every time, without wiggling there. The
    pad's spots (sent as Bot's panel sends them now) over Wi-Fi-like delivery into the real driver on fake hardware."""

    def test_every_click_lands_exactly_and_settles(self):
        for seed in (1, 2, 3, 4, 5):
            with redirect_stdout(io.StringIO()):
                results = look_sim.main(["--seed", str(seed)])
            for (name, _, _), r in zip(look_sim.SCENARIOS, results):
                with self.subTest(seed=seed, scenario=name):
                    self.assertAlmostEqual(r["end"], r["goal"], delta=0.01, msg="it ends on the spot")
                    self.assertLessEqual(r["overshoot"], 0.5, "it does not swing past the spot")
                    self.assertIsNotNone(r["settle"], "it settles")
                    # 60 deg/s at most (servo_speed_dps, the owner 12-01): a reversal mid-swing takes up to ~1.7 s.
                    self.assertLess(r["settle"], 2.0, "within two seconds of the last click")


if __name__ == "__main__":
    unittest.main()
