"""Item 23 (plan 18.1#7): reading the screen can itself disturb. The AT-SPI walk behind the password-field
curtain detector has a time and a node budget and stops unsure (curtain up) instead of walking a huge tree
into a stalled app, and the detector does not walk at all while the person is typing."""
import os
import sys
import threading
import types
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import curtain  # noqa: E402
from openvibe_computer.curtain import (  # noqa: E402
    PasswordFieldDetector, WalkBudgetExceeded, _focused_accessible, _password_field_focused)

FAKE_ATSPI = types.SimpleNamespace(STATE_FOCUSED="focused", ROLE_PASSWORD_TEXT="password")


class State:
    def __init__(self, focused=False):
        self.focused = focused

    def contains(self, state):
        return self.focused and state == "focused"


class Node:
    def __init__(self, children=(), focused=False, role=""):
        self.children = list(children)
        self.state = State(focused)
        self.role = role

    def getState(self):
        return self.state

    def getRole(self):
        return self.role

    def __iter__(self):
        return iter(self.children)


def wide_tree(n, focused_at=None):
    kids = [Node(focused=(i == focused_at), role="password") for i in range(n)]
    return Node(children=[Node(children=kids)])


class TickClock:
    """A clock that advances on every read, so a budget expires after a fixed number of node visits."""

    def __init__(self, step=0.01):
        self.t = 0.0
        self.step = step

    def __call__(self):
        self.t += self.step
        return self.t


class WalkBudgetTest(unittest.TestCase):
    def test_focused_node_found_within_budget(self):
        tree = wide_tree(20, focused_at=7)
        got = _focused_accessible(tree, FAKE_ATSPI, 0, budget_s=5.0, max_nodes=1000, clock=TickClock())
        self.assertIsNotNone(got)
        self.assertEqual(got.getRole(), "password")

    def test_not_found_in_small_tree_is_none_not_budget(self):
        tree = wide_tree(20)
        got = _focused_accessible(tree, FAKE_ATSPI, 0, budget_s=5.0, max_nodes=1000, clock=TickClock())
        self.assertIsNone(got)

    def test_node_budget_stops_a_wide_walk(self):
        tree = wide_tree(5000)
        with self.assertRaises(WalkBudgetExceeded):
            _focused_accessible(tree, FAKE_ATSPI, 0, budget_s=3600.0, max_nodes=50, clock=lambda: 0.0)

    def test_time_budget_stops_a_slow_walk(self):
        tree = wide_tree(5000)
        with self.assertRaises(WalkBudgetExceeded):
            _focused_accessible(tree, FAKE_ATSPI, 0, budget_s=0.05, max_nodes=10_000_000, clock=TickClock(0.01))

    def test_budget_exhausted_at_the_top_level_is_unsure_not_clear(self):
        tree = wide_tree(5000)
        fake = types.SimpleNamespace(
            STATE_FOCUSED="focused", ROLE_PASSWORD_TEXT="password",
            Registry=types.SimpleNamespace(getDesktop=lambda _i: tree))
        # The Linux AT-SPI walk is the one under test: on a Windows or macOS runner the probe would otherwise ask that
        # platform's own accessibility API (PowerShell UI Automation answers "no" on a CI desktop) and never walk.
        with mock.patch.dict(sys.modules, {"pyatspi": fake}), mock.patch.object(curtain.sys, "platform", "linux"):
            got = _password_field_focused(budget_s=3600.0, max_nodes=10, clock=lambda: 0.0)
        self.assertIsNone(got, "ran out of budget must be unsure (None), never a false clear")


class PersonActiveGuardTest(unittest.TestCase):
    def test_detector_does_not_walk_while_the_person_is_active(self):
        def probe():
            raise AssertionError("the walk must not run while the person is typing")
        d = PasswordFieldDetector(probe=probe, person_active=lambda: True)
        self.assertEqual(d.poll(), "password_field", "not walking is unsure, and unsure raises the curtain")

    def test_detector_walks_when_the_person_is_still(self):
        calls = []
        d = PasswordFieldDetector(probe=lambda: calls.append(1) or False, person_active=lambda: False)
        self.assertIsNone(d.poll())
        self.assertEqual(len(calls), 1)

    def test_detector_without_a_guard_still_probes(self):
        d = PasswordFieldDetector(probe=lambda: True)
        self.assertEqual(d.poll(), "password_field")


class FakeClock:
    """A clock that only moves when a fake read says it took time."""

    def __init__(self):
        self.t = 0.0

    def __call__(self):
        return self.t


def atspi(desktop, get_desktop=None):
    return types.SimpleNamespace(
        STATE_FOCUSED="focused", ROLE_PASSWORD_TEXT="password",
        Registry=types.SimpleNamespace(getDesktop=get_desktop or (lambda _i: desktop)))


class WithAtspi(unittest.TestCase):
    """Runs the real Linux probe against a fake pyatspi."""

    def tearDown(self):
        # A walk the caller stopped waiting for finishes in its own thread; the next test starts after it has.
        self.assertTrue(curtain._WALK_BUSY.acquire(timeout=10), "a walk thread never finished")
        curtain._WALK_BUSY.release()

    def probe(self, fake, **kw):
        with mock.patch.dict(sys.modules, {"pyatspi": fake}), mock.patch.object(curtain.sys, "platform", "linux"):
            return _password_field_focused(**kw)


class WholeProbeBudgetTest(WithAtspi):
    """Review of 2a98133d, point 1: the desktop lookup, a child read and the role read each ran past the budget
    and still answered; a failed or depth-limited read answered clear."""

    def test_a_slow_desktop_lookup_is_unsure(self):
        clock = FakeClock()
        tree = Node(children=[Node(focused=True, role="text")])

        def get_desktop(_i):
            clock.t += 0.2   # the lookup alone takes longer than the whole budget
            return tree
        self.assertIsNone(self.probe(atspi(tree, get_desktop), budget_s=0.15, clock=clock))

    def test_a_slow_role_read_is_unsure(self):
        clock = FakeClock()

        class SlowRole(Node):
            def getRole(self):
                clock.t += 0.2
                return "text"
        tree = Node(children=[SlowRole(focused=True)])
        self.assertIsNone(self.probe(atspi(tree), budget_s=0.15, clock=clock))

    def test_a_slow_child_read_is_unsure(self):
        clock = FakeClock()

        class SlowChildren(Node):
            def __iter__(self):
                yield from self.children
                clock.t += 0.2   # the read that finds there are no more children is the slow one
        tree = SlowChildren(children=[Node(), Node()])
        self.assertIsNone(self.probe(atspi(tree), budget_s=0.15, clock=clock))

    def test_a_read_that_blocks_is_unsure_within_the_budget_and_no_second_walk_starts(self):
        release = threading.Event()
        calls = []

        def get_desktop(_i):
            calls.append(1)
            release.wait(10)
            return Node()
        fake = atspi(None, get_desktop)
        out = {}

        def first():
            out["v"] = self.probe(fake, budget_s=0.05)
        t = threading.Thread(target=first, daemon=True)
        t.start()
        t.join(5)
        try:
            self.assertFalse(t.is_alive(), "the probe answered while the app's read was still stuck")
            self.assertIsNone(out.get("v"))
            self.assertIsNone(self.probe(fake, budget_s=0.05), "still stuck: unsure at once")
            self.assertEqual(len(calls), 1, "no second walk into the stalled app")
        finally:
            release.set()

    def test_a_failed_state_read_is_unsure_not_clear(self):
        class Broken(Node):
            def getState(self):
                raise RuntimeError("the app went away")
        tree = Node(children=[Node(), Broken()])
        self.assertIsNone(self.probe(atspi(tree)))

    def test_a_failed_child_read_is_unsure_not_clear(self):
        class Broken(Node):
            def __iter__(self):
                yield Node()
                raise RuntimeError("the app went away")
        self.assertIsNone(self.probe(atspi(Node(children=[Broken()]))))

    def test_a_depth_limited_walk_is_unsure_not_clear(self):
        node = Node(focused=True, role="password")
        for _ in range(20):
            node = Node(children=[node])
        self.assertIsNone(self.probe(atspi(node)), "the focused password field sits below the depth limit")
        with self.assertRaises(WalkBudgetExceeded):
            _focused_accessible(node, FAKE_ATSPI, 0)

    def test_a_complete_walk_still_answers(self):
        tree = Node(children=[Node(), Node(children=[Node(focused=True, role="password")])])
        self.assertTrue(self.probe(atspi(tree)))
        tree = Node(children=[Node(), Node(children=[Node(focused=True, role="text")])])
        self.assertIs(self.probe(atspi(tree)), False)
        self.assertIs(self.probe(atspi(Node(children=[Node(), Node()]))), False, "every node read, none focused")


class TypingDuringTheWalkTest(WithAtspi):
    """Review of 2a98133d, point 2: typing that starts while the walk runs stops it, and its answer is not a clear."""

    def test_typing_mid_walk_stops_the_reads_and_is_unsure(self):
        typing = threading.Event()
        noticed = threading.Event()
        reads = []

        def person_active():
            if typing.is_set():
                noticed.set()
                return True
            return False

        class Read(Node):
            def __init__(self, i, **kw):
                super().__init__(**kw)
                self.i = i

            def getState(self):
                reads.append(self.i)
                if self.i == 3:
                    typing.set()       # the person starts typing here
                    noticed.wait(5)    # and the poller notices before this read returns
                return self.state
        tree = Node(children=[Read(i) for i in range(50)])
        d = PasswordFieldDetector(person_active=person_active)
        with mock.patch.dict(sys.modules, {"pyatspi": atspi(tree)}), \
                mock.patch.object(curtain.sys, "platform", "linux"):
            got = d.poll()
        self.assertEqual(got, "password_field", "a walk the person typed through is unsure: curtain up")
        self.assertEqual(reads, [0, 1, 2, 3], "no read after the person started typing")

    def test_typing_that_began_during_an_injected_probe_is_not_a_clear(self):
        state = {"typing": False}

        def probe():
            state["typing"] = True
            return False
        d = PasswordFieldDetector(probe=probe, person_active=lambda: state["typing"])
        self.assertEqual(d.poll(), "password_field")


if __name__ == "__main__":
    unittest.main()
