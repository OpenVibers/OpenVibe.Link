"""A click on a fresh private desk, on a real X11 display (plan card 22, DESK-02): the desk's own Xvfb, started by the
plugin; the click comes through the plugin's input command, as an agent sends it.

A fresh Xvfb's pointer starts at the screen's centre. `xdotool mousemove --sync` to the point where the pointer already
is waits for a move that never comes, so a click at a fresh desk's centre (or at the same point twice) hung until the
plugin's 30 s limit and failed. Here the click must answer at once and reach a window there: xev's, which records each
press with its place on the screen.

Skipped where Xvfb, xdotool or xev (x11-utils) is missing, unless OPENVIBE_EXPECT_X11=1 (CI), which makes that a failure.
"""
import io
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_computer import Out  # noqa: E402

REQUIRED = os.environ.get("OPENVIBE_EXPECT_X11") == "1"
TOOLS = ("Xvfb", "xdotool", "xev")
WIDTH, HEIGHT = 800, 600
CENTRE = (WIDTH // 2, HEIGHT // 2)
PRESS = re.compile(r"^ButtonPress event.*?\n.*?root:\((\d+),(\d+)\)", re.M)


def _missing():
    if not sys.platform.startswith("linux"):
        return "X11 is Linux here"
    return ", ".join(t for t in TOOLS if not shutil.which(t)) or None


@unittest.skipIf(_missing() and not REQUIRED, "needs %s" % _missing())
class ClickAtAFreshDeskCentreTest(unittest.TestCase):
    def setUp(self):
        missing = _missing()
        if missing:
            raise AssertionError("OPENVIBE_EXPECT_X11=1 but this machine lacks %s" % missing)
        self.out = Out()
        self.plugin = Computer(platform="linux")
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [tempfile.gettempdir()], "notify": False}})
        self.addCleanup(self.plugin.desks.stop_all)
        self.n = 0

    def cmd(self, kind, value, timeout=10):
        """One command; its answer within timeout seconds (the plugin's own limit for an input is 30 s)."""
        self.n += 1
        cid = "c%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        return self.out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"), timeout=timeout)

    def xdotool(self, *args):
        return subprocess.run(["xdotool"] + list(args), env=self.env, capture_output=True, text=True, timeout=5).stdout

    def pointer(self):
        where = dict(line.split("=", 1) for line in self.xdotool("getmouselocation", "--shell").split())
        return int(where["X"]), int(where["Y"])

    def presses(self, log, want, timeout=5):
        """The places of the presses xev has written, once there are want of them (or the time is up)."""
        end = time.monotonic() + timeout
        while True:
            with open(log) as f:
                found = [(int(x), int(y)) for x, y in PRESS.findall(f.read())]
            if len(found) >= want or time.monotonic() > end:
                return found
            time.sleep(0.05)

    def test_a_click_at_a_fresh_desk_centre_answers_and_lands_there(self):
        r = self.cmd("desk", {"action": "start", "width": WIDTH, "height": HEIGHT}, timeout=30)
        self.assertEqual(r["op"], "ack", r)
        self.assertTrue(r["data"]["running"], r)
        self.env = self.plugin.desks.env("private")
        # A window over the whole desk that records every press, so a click is seen to land, not only to answer.
        log = tempfile.NamedTemporaryFile(prefix="ov-xev-", suffix=".log", delete=False)
        self.addCleanup(os.unlink, log.name)
        xev = subprocess.Popen(["xev", "-geometry", "%dx%d+0+0" % (WIDTH, HEIGHT), "-event", "button"], env=self.env,
                               stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.DEVNULL)
        log.close()
        self.addCleanup(xev.wait, 5)
        self.addCleanup(xev.kill)
        end = time.monotonic() + 10
        while not self.xdotool("search", "--onlyvisible", "--name", "^Event Tester$").strip():
            self.assertLess(time.monotonic(), end, "xev's window never showed on the desk")
            time.sleep(0.05)
        self.assertEqual(self.pointer(), CENTRE, "a fresh desk's pointer starts at its centre: the case under test")

        for i in (1, 2):   # the first click at the centre, then the same point again
            started = time.monotonic()
            r = self.cmd("input", {"action": "click", "x": CENTRE[0], "y": CENTRE[1], "desk": "private"})
            took = time.monotonic() - started
            self.assertEqual(r["op"], "ack", r)
            self.assertEqual(r["data"], {"done": True, "action": "click", "x": CENTRE[0], "y": CENTRE[1]})
            self.assertLess(took, 5, "click %d answered in %.1f s" % (i, took))
            self.assertEqual(self.presses(log.name, i), [CENTRE] * i, "click %d reached the window at the centre" % i)

        # A move elsewhere and a click in one command still lands at the new point.
        r = self.cmd("input", {"action": "click", "x": 37, "y": 555, "desk": "private"})
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.presses(log.name, 3), [CENTRE, CENTRE, (37, 555)])
        self.assertEqual(self.pointer(), (37, 555))


if __name__ == "__main__":
    unittest.main()
