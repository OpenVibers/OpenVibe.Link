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
        self.p.input_ended = self.p.screen_input_ended = self.clock.t - 0.2   # we typed 200 ms ago; the idle time says 190 ms
        with mock.patch.object(self.p, "_person_idle_ms", return_value=190):
            self.p._person_first()
        self.assertEqual(self.sleeps, [], "no wait: the activity was ours")

    def test_the_persons_input_after_ours_is_theirs(self):
        # Review of 2a98133d: we typed 200 ms ago, the person 100 ms ago; ours must not hide theirs.
        self.p.person_wait_s = 1
        self.p.input_ended = self.p.screen_input_ended = self.clock.t - 0.2
        with mock.patch.object(self.p, "_person_idle_ms", return_value=100):
            with self.assertRaises(Fault):
                self.p._person_first()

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
        self.p.input_ended = self.p.screen_input_ended = self.clock.t - 0.2
        with mock.patch.object(self.p, "_person_idle_ms", return_value=190):
            self.assertFalse(self.p._person_active_now())

    def test_typing_after_our_input_is_the_persons(self):
        # Review of 2a98133d: recent agent input masked newer human input (any input within 250 ms after ours).
        self.p.input_ended = self.p.screen_input_ended = self.clock.t - 0.2   # ours ended 200 ms ago
        with mock.patch.object(self.p, "_person_idle_ms", return_value=100):   # theirs, 100 ms ago
            self.assertTrue(self.p._person_active_now())

    def input_on(self, env, desk=None):
        """Run one real input command (a no-op program) the way the plugin does: on a desk's display, or on the
        person's own screen."""
        with mock.patch.object(self.p, "_input_argv", return_value=[sys.executable, "-c", ""]), \
                mock.patch.object(self.p, "_check_identity", return_value=None), \
                mock.patch.object(self.p, "_person_idle_ms", return_value=60_000):
            run, _ = self.p._input_op("xdotool", {"action": "type", "text": "hi"}, env=env, desk=desk)
            self.assertEqual(run(), {"done": True, "action": "type"})

    def test_agent_input_on_a_desk_does_not_hide_the_persons_typing(self):
        # A desk's display is not the person's: our typing there leaves their idle time alone and cannot excuse it.
        self.input_on({"DISPLAY": ":99"}, desk="d")
        with mock.patch.object(self.p, "_person_idle_ms", return_value=0):
            self.assertTrue(self.p._person_active_now(), "the person typed just now, on their own screen")
        self.assertIsNotNone(self.p.input_ended, "the approval guard still sees the agent's input")
        self.assertIsNone(self.p.screen_input_ended)

    def test_agent_input_on_the_persons_screen_is_ours(self):
        self.input_on(None)
        self.assertEqual(self.p.screen_input_ended, self.clock.t)
        with mock.patch.object(self.p, "_person_idle_ms", return_value=0):
            self.assertFalse(self.p._person_active_now(), "the only input since is the one we just ran")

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
