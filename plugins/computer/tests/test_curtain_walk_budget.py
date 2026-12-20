"""Item 23 (plan 18.1#7): reading the screen can itself disturb. The AT-SPI walk behind the password-field
curtain detector has a time and a node budget and stops unsure (curtain up) instead of walking a huge tree
into a stalled app, and the detector does not walk at all while the person is typing."""
import os
import sys
import types
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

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
        old = sys.modules.get("pyatspi")
        sys.modules["pyatspi"] = fake
        try:
            got = _password_field_focused(budget_s=3600.0, max_nodes=10, clock=lambda: 0.0)
        finally:
            if old is None:
                sys.modules.pop("pyatspi", None)
            else:
                sys.modules["pyatspi"] = old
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


if __name__ == "__main__":
    unittest.main()
