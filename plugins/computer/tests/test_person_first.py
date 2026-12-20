"""The person always wins (Link automations step 2, 2026-12-05): input on the person's own screen waits until they have
been still for person_quiet_ms, gives up with not_ready after person_wait_s, and its own last input is not theirs."""
import os
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer  # noqa: E402
from openvibe_plugin import Fault  # noqa: E402


class Clock:
    def __init__(self):
        self.t = 1000.0

    def __call__(self):
        return self.t


class PersonFirstTest(unittest.TestCase):
    def setUp(self):
        self.p = Computer(env={"DISPLAY": ":0"}, platform="linux", which=lambda n: "/usr/bin/" + n)
        self.clock = Clock()
        self.p.clock = self.clock
        self.sleeps = []

        def fake_sleep(s):
            self.sleeps.append(s)
            self.clock.t += s
        self.sleep = mock.patch("time.sleep", side_effect=fake_sleep)
        self.sleep.start()

    def tearDown(self):
        self.sleep.stop()

    def test_waits_while_the_person_types_then_goes(self):
        idles = iter([100, 300, 2000])
        with mock.patch.object(self.p, "_person_idle_ms", side_effect=lambda: next(idles)):
            self.p._person_first()
        self.assertEqual(len(self.sleeps), 2, "it waited twice, then the person had been still long enough")

    def test_gives_up_when_the_person_keeps_using_it(self):
        self.p.person_wait_s = 2
        with mock.patch.object(self.p, "_person_idle_ms", return_value=50):
            with self.assertRaises(Fault) as e:
                self.p._person_first()
        self.assertIn("using the computer", str(e.exception))

    def test_our_own_last_input_is_not_the_persons(self):
        self.p.input_ended = self.clock.t - 0.2   # we typed 200 ms ago; the idle time says 150 ms
        with mock.patch.object(self.p, "_person_idle_ms", return_value=150):
            self.p._person_first()
        self.assertEqual(self.sleeps, [], "no wait: the activity was ours")

    def test_a_machine_that_cannot_tell_does_not_block(self):
        with mock.patch.object(self.p, "_person_idle_ms", return_value=None):
            self.p._person_first()
        self.assertEqual(self.sleeps, [])

    def test_off(self):
        self.p.person_quiet_ms = 0
        with mock.patch.object(self.p, "_person_idle_ms", side_effect=AssertionError("not asked")):
            self.p._person_first()


class PersonActiveNowTest(unittest.TestCase):
    """Item 23 (18.1#7): the curtain's accessibility walk stops while the person types, by the same stillness
    test _person_first uses; our own input is not the person's, and a machine that cannot tell answers False."""

    def setUp(self):
        self.p = Computer(env={"DISPLAY": ":0"}, platform="linux", which=lambda n: "/usr/bin/" + n)
        self.clock = Clock()
        self.p.clock = self.clock

    def test_active_while_the_person_types(self):
        with mock.patch.object(self.p, "_person_idle_ms", return_value=100):
            self.assertTrue(self.p._person_active_now())

    def test_still_is_not_active(self):
        with mock.patch.object(self.p, "_person_idle_ms", return_value=60_000):
            self.assertFalse(self.p._person_active_now())

    def test_our_own_last_input_is_not_the_persons(self):
        self.p.input_ended = self.clock.t - 0.2
        with mock.patch.object(self.p, "_person_idle_ms", return_value=150):
            self.assertFalse(self.p._person_active_now())

    def test_cannot_tell_is_not_active(self):
        with mock.patch.object(self.p, "_person_idle_ms", return_value=None):
            self.assertFalse(self.p._person_active_now())

    def test_off_is_not_active(self):
        self.p.person_quiet_ms = 0
        with mock.patch.object(self.p, "_person_idle_ms", side_effect=AssertionError("not asked")):
            self.assertFalse(self.p._person_active_now())

    def test_stream_detector_is_wired_to_the_guard(self):
        detector = self.p._desk_stream_detectors([])["password_field"]
        with mock.patch.object(self.p, "_person_idle_ms", return_value=100):
            self.assertEqual(detector.poll(), "password_field",
                             "while the person types the detector is unsure (curtain up) without walking")


if __name__ == "__main__":
    unittest.main()
