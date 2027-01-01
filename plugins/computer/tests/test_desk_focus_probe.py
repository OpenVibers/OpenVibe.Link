"""DESK-02: the curtain's password_field check on a desk stream reads that desk's own AT-SPI bus, never the plugin's.

libatspi talks to one bus per process and the plugin's is the owner's desktop, so a desk's focus is read by a helper
started in the desk's environment (DeskFocusProbe). A desk without a bus of its own is unsure (curtain up). The
helpers here are small fakes that answer the same line protocol; the real one is read on a real desk in
test_desk_accessibility.py.
"""
import io
import os
import subprocess
import sys
import tempfile
import time
import types
import unittest
from types import SimpleNamespace
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer, curtain  # noqa: E402
from openvibe_computer.curtain import DeskFocusProbe, PasswordFieldDetector, serve_focus  # noqa: E402

REAL_POPEN = subprocess.Popen
BUS = "unix:path=/tmp/ov-desk-run-test/a11y"
DESK_ENV = {"DISPLAY": ":90", "DBUS_SESSION_BUS_ADDRESS": "unix:path=/tmp/ov-desk-run-test/bus",
            "AT_SPI_BUS_ADDRESS": BUS, "PATH": os.defpath}

# A fake helper: answers "<n> <mode>" to each request; logs each request it got to argv[2]. "late" holds its first
# answer ("no") until the file argv[3] exists, then says "yes"; "wrong" answers for request 7; "exit" ends at once.
FAKE = r"""
import os, sys, time
mode, log, go = sys.argv[1], sys.argv[2], sys.argv[3]
first = True
while True:
    n = sys.stdin.readline().strip()
    if not n:
        break
    with open(log, "a") as f:
        f.write(n + "\n")
    if mode == "exit":
        sys.exit(0)
    answer = mode
    if mode == "late":
        answer = "yes"
        if first:
            while not os.path.exists(go):
                time.sleep(0.05)
            answer = "no"
    if mode == "wrong":
        n, answer = "7", "no"
    first = False
    sys.stdout.write("%s %s\n" % (n, answer))
    sys.stdout.flush()
"""


class Clock:
    def __init__(self):
        self.t = 100.0

    def __call__(self):
        return self.t


class FakeHelpers:
    """popen for DeskFocusProbe: records what it was asked to start, and starts the fake helper instead."""

    def __init__(self, test, mode):
        self.mode = mode
        self.dir = tempfile.mkdtemp(prefix="ov-desk-focus-")
        self.log = os.path.join(self.dir, "asked")
        self.go = os.path.join(self.dir, "go")
        self.started = []
        test.addCleanup(self.cleanup)

    def __call__(self, argv, **kw):
        self.started.append((argv, kw["env"]))
        proc = REAL_POPEN([sys.executable, "-I", "-c", FAKE, self.mode, self.log, self.go], **kw)
        self.procs = getattr(self, "procs", []) + [proc]
        return proc

    def asked(self):
        try:
            with open(self.log) as f:
                return f.read().split()
        except FileNotFoundError:
            return []

    def cleanup(self):
        for proc in getattr(self, "procs", []):
            if proc.poll() is None:
                proc.kill()
                proc.wait()
        for name in ("asked", "go"):
            try:
                os.unlink(os.path.join(self.dir, name))
            except FileNotFoundError:
                pass
        os.rmdir(self.dir)


def wait_until(ready, seconds=10.0):
    end = time.monotonic() + seconds
    while not ready() and time.monotonic() < end:
        time.sleep(0.05)
    return ready()


class DeskFocusProbeTest(unittest.TestCase):
    def probe(self, mode, budget_s=10.0, env=DESK_ENV, clock=None):
        helpers = FakeHelpers(self, mode)
        probe = DeskFocusProbe(env, popen=helpers, budget_s=budget_s, clock=clock or Clock())
        self.addCleanup(probe.close)
        return probe, helpers

    def test_the_helper_runs_in_the_desks_environment(self):
        probe, helpers = self.probe("yes")
        self.assertIs(probe(), True)
        (argv, env), = helpers.started
        self.assertEqual(env["AT_SPI_BUS_ADDRESS"], BUS, "the desk's own accessibility bus")
        self.assertEqual(env["DISPLAY"], ":90")
        self.assertEqual(argv[1], "-I", "the owner's PYTHONPATH and site stay out")
        self.assertEqual(argv[-1], os.path.abspath(curtain.__file__))

    def test_a_field_that_is_not_a_password_is_clear(self):
        probe, _ = self.probe("no")
        self.assertIs(probe(), False)
        self.assertIs(probe(), False, "the same helper answers again")

    def test_an_unsure_helper_is_unsure(self):
        probe, _ = self.probe("unsure")
        self.assertIsNone(probe())

    def test_a_desk_without_its_own_bus_is_unsure_and_starts_nothing(self):
        for env in ({"DISPLAY": ":90", "NO_AT_BRIDGE": "1"}, dict(DESK_ENV, AT_SPI_BUS_ADDRESS=""), None):
            probe = DeskFocusProbe(env, popen=mock.Mock(side_effect=AssertionError("nothing to start")))
            self.assertIsNone(probe(), env)

    def test_a_late_answer_is_never_a_clear_and_no_second_request_goes_out_meanwhile(self):
        probe, helpers = self.probe("late", budget_s=0.3)
        self.assertIsNone(probe(), "no answer in time: unsure")
        self.assertTrue(wait_until(lambda: helpers.asked() == ["1"]), helpers.asked())
        self.assertIsNone(probe(), "the first answer is still late: unsure, and nothing new is asked")
        self.assertEqual(helpers.asked(), ["1"])
        open(helpers.go, "w").close()   # now the late "no" comes, after its poll answered
        self.assertTrue(wait_until(lambda: not probe.busy.locked()))
        probe.budget_s = 10.0
        self.assertIs(probe(), True, "the next answer is for the next request, not the late one")
        self.assertEqual(helpers.asked(), ["1", "2"])
        self.assertEqual(len(helpers.started), 1)

    def test_an_answer_for_another_request_ends_that_helper(self):
        probe, helpers = self.probe("wrong")
        self.assertIsNone(probe())
        self.assertIsNone(probe.proc)
        self.assertTrue(wait_until(lambda: helpers.procs[0].poll() is not None))

    def test_a_helper_that_ends_is_started_again_only_after_a_while(self):
        clock = Clock()
        probe, helpers = self.probe("exit", clock=clock)
        self.assertIsNone(probe())
        self.assertIsNone(probe())
        self.assertEqual(len(helpers.started), 1, "no new helper every poll")
        clock.t += curtain.DESK_FOCUS_RESTART_S
        self.assertIsNone(probe())
        self.assertEqual(len(helpers.started), 2)

    def test_close_ends_the_helper_for_good(self):
        probe, helpers = self.probe("no")
        self.assertIs(probe(), False)
        proc = probe.proc
        probe.close()
        self.assertIsNotNone(proc.poll(), "ended with its stream")
        self.assertIsNone(probe())
        self.assertEqual(len(helpers.started), 1)


FAKE_ATSPI = types.SimpleNamespace(STATE_FOCUSED="focused", ROLE_PASSWORD_TEXT="password")


class Node:
    def __init__(self, children=(), focused=False, role=""):
        self.children, self.focused, self.role = list(children), focused, role

    def getState(self):
        return SimpleNamespace(contains=lambda s: self.focused and s == "focused")

    def getRole(self):
        return self.role

    def __iter__(self):
        return iter(self.children)


def atspi(tree):
    return types.SimpleNamespace(Registry=types.SimpleNamespace(getDesktop=lambda i: tree), **vars(FAKE_ATSPI))


class ServeFocusTest(unittest.TestCase):
    def test_it_answers_each_request_by_number(self):
        out = io.StringIO()
        tree = Node([Node([Node(focused=True, role="password")])])
        with mock.patch.dict(os.environ, {"AT_SPI_BUS_ADDRESS": BUS}):
            self.assertEqual(serve_focus(io.StringIO("1\n2\n"), out, atspi=atspi(tree)), 0)
        self.assertEqual(out.getvalue(), "1 yes\n2 yes\n")
        out = io.StringIO()
        with mock.patch.dict(os.environ, {"AT_SPI_BUS_ADDRESS": BUS}):
            serve_focus(io.StringIO("3\n"), out, atspi=atspi(Node([Node(focused=True, role="text")])))
        self.assertEqual(out.getvalue(), "3 no\n")

    def test_it_refuses_without_a_desk_bus(self):
        out = io.StringIO()
        env = {k: v for k, v in os.environ.items() if k != "AT_SPI_BUS_ADDRESS"}
        with mock.patch.dict(os.environ, env, clear=True):
            self.assertEqual(serve_focus(io.StringIO("1\n"), out, atspi=atspi(Node(focused=True, role="password"))), 2)
        self.assertEqual(out.getvalue(), "", "it never reads the session's or the owner's bus")

    def test_the_boot_line_loads_this_file(self):
        got = subprocess.run([sys.executable, "-I", "-c", curtain._DESK_FOCUS_BOOT, curtain.__file__],
                             env={"PATH": os.defpath}, input="1\n", capture_output=True, text=True, timeout=30)
        self.assertEqual((got.returncode, got.stdout), (2, ""), got.stderr)


class LibatspiNode:
    """A node as pyatspi gives it: children by index up to childCount (no __iter__), a state set. After the desk's
    registry or bus goes away libatspi raises nothing: the count is -1, which iterates as no children, and the state
    holds DEFUNCT (seen on a real desk, test_desk_accessibility.py)."""

    def __init__(self, children=(), focused=False, role="", count=None, defunct=False):
        self.children, self.focused, self.role, self.defunct = list(children), focused, role, defunct
        self.count = len(self.children) if count is None else count

    @property
    def childCount(self):
        return self.count

    def getState(self):
        return SimpleNamespace(contains=lambda s: (self.focused and s == "focused") or (self.defunct and s == "defunct"))

    def getRole(self):
        return self.role

    def __getitem__(self, i):   # pyatspi's Accessible_getitem
        if i < 0 or i >= self.count:
            raise IndexError
        return self.children[i]


def libatspi(tree):
    return types.SimpleNamespace(Registry=types.SimpleNamespace(getDesktop=lambda i: tree), STATE_DEFUNCT="defunct",
                                 **vars(FAKE_ATSPI))


class LostRegistryTest(unittest.TestCase):
    """A desk whose AT-SPI registry or bus ended while a password field stayed on its screen: not a clear."""

    def lost(self):
        password = LibatspiNode([LibatspiNode(focused=True, role="password")])
        return {"count -1": LibatspiNode([password], count=-1),
                "defunct": LibatspiNode([], defunct=True),
                "a defunct app": LibatspiNode([LibatspiNode([], defunct=True)])}

    def test_the_desk_helper_answers_unsure(self):
        out = io.StringIO()
        with mock.patch.dict(os.environ, {"AT_SPI_BUS_ADDRESS": BUS}):
            serve_focus(io.StringIO("1\n"), out, atspi=libatspi(LibatspiNode([LibatspiNode([], focused=False)])))
            self.assertEqual(out.getvalue(), "1 no\n", "a live desk with no password field is clear")
            for name, tree in self.lost().items():
                out = io.StringIO()
                serve_focus(io.StringIO("2\n"), out, atspi=libatspi(tree))
                self.assertEqual(out.getvalue(), "2 unsure\n", name)

    def test_the_owners_screen_read_is_unsure_too(self):
        for name, tree in self.lost().items():
            with mock.patch.dict(sys.modules, {"pyatspi": libatspi(tree)}), \
                    mock.patch.object(curtain.sys, "platform", "linux"):
                self.assertIsNone(curtain._password_field_focused(budget_s=10.0), name)
                self.assertEqual(PasswordFieldDetector().poll(), "password_field", name)


class PluginWiringTest(unittest.TestCase):
    def make(self):
        p = Computer(which=lambda n: "/usr/bin/" + n if n in ("Xvfb", "xdotool", "import", "xprop") else None,
                     env={"DISPLAY": ":0"}, platform="linux")
        self.dir = tempfile.mkdtemp(prefix="ov-desk-focus-plugin-")
        self.addCleanup(os.rmdir, self.dir)
        p.setup({"level": "trusted", "roots": [self.dir], "desk_stream_detectors": ["password_field"]})
        p._person_idle_ms = lambda: None   # the person is not typing
        return p

    def test_a_desk_is_not_read_through_the_plugins_own_bus(self):
        # The plugin's own bus (the owner's desktop) has nothing private focused: that says nothing about a desk.
        p = self.make()
        owner_clear = atspi(Node([Node(focused=True, role="text")]))
        with mock.patch.dict(sys.modules, {"pyatspi": owner_clear}), mock.patch.object(curtain.sys, "platform", "linux"):
            self.assertIsNone(p._desk_stream_detectors([])["password_field"].poll(), "the owner's own screen")
            no_bus = p._desk_stream_detectors([], {"DISPLAY": ":90"}, None,
                                              desk_env={"DISPLAY": ":90", "NO_AT_BRIDGE": "1"})["password_field"]
            self.assertEqual(no_bus.poll(), "password_field", "a desk without its own bus is unsure: curtain up")

    def test_a_desk_stream_reads_the_desks_bus_and_ends_its_helper_with_the_stream(self):
        p = self.make()
        desk = SimpleNamespace(kind="desktop", available=lambda: True, window_manager=lambda: None,
                               running=lambda: True, env=lambda: dict(DESK_ENV),
                               status=lambda: {"running": True, "display": ":90", "width": 800, "height": 600,
                                               "kind": "desktop"})
        p.desks.desks["private"] = desk
        p.emit_event = lambda *a, **k: None
        helpers = FakeHelpers(self, "yes")
        with mock.patch.object(curtain.subprocess, "Popen", helpers):
            got = p.handle(SimpleNamespace(kind="desk.stream", id="c1", deadline=time.monotonic() + 30,
                                           value={"action": "start", "desk": "private", "sid": "s1"}))
        self.addCleanup(p._stop_desk_stream, "test cleanup")
        self.assertTrue(got["streaming"])
        probe = p.desk_stream["detectors"]["password_field"].probe
        self.assertIsInstance(probe, DeskFocusProbe)
        self.assertEqual(probe.env["AT_SPI_BUS_ADDRESS"], BUS)
        self.assertTrue(wait_until(lambda: helpers.asked()), "the curtain asks the desk's helper, not the plugin's bus")
        self.assertTrue(wait_until(lambda: p.desk_stream["curtain"].snapshot()["reason"] == "password_field"),
                        "the desk's password field holds the curtain up")
        proc = probe.proc
        self.assertTrue(p._stop_desk_stream("stopped by its owner", sid="s1"))
        self.assertTrue(probe.closed)
        self.assertIsNotNone(proc.poll(), "the desk's helper ends with its stream")


if __name__ == "__main__":
    unittest.main()
