"""Copilot's outline on a real X11 display: an Xvfb of the test's own (never the person's), read back with xwininfo.

The outline's four windows map at the frame around the step's place, are override-redirect, let clicks through, and
are gone once the person answers; then the step acts where the outline was. Skipped where Xvfb, xwininfo or xdotool is
missing, unless OPENVIBE_EXPECT_X11=1 (CI), which makes that a failure.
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
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer, copilot  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402

REQUIRED = os.environ.get("OPENVIBE_EXPECT_X11") == "1"
TOOLS = ("Xvfb", "xwininfo", "xdotool")
WIDTH, HEIGHT = 1280, 960
ROW = re.compile(r'^\s*(0x[0-9a-f]+) "OpenVibe copilot": \(.*?\)\s+(\d+)x(\d+)\+(-?\d+)\+(-?\d+)\s+\+(-?\d+)\+(-?\d+)')


def _missing():
    if not sys.platform.startswith("linux"):
        return "X11 is Linux here"
    return ", ".join(t for t in TOOLS if not shutil.which(t)) or None


class Xvfb:
    """A virtual display of the test's own: the first free number from :91 (never :97 or :98, which are in use on the
    machine this was written on, nor anything with a lock or socket), stopped by its pid."""

    def __init__(self):
        self.proc = None
        self.display = None

    def start(self):
        for n in range(91, 160):
            if n in (97, 98) or os.path.exists("/tmp/.X%d-lock" % n) or os.path.exists("/tmp/.X11-unix/X%d" % n):
                continue
            # -noreset: without it the server starts over each time its last client leaves (the pointer back in the
            # middle, the idle time from zero), which a person's display never does.
            proc = subprocess.Popen(["Xvfb", ":%d" % n, "-screen", "0", "%dx%dx24" % (WIDTH, HEIGHT), "-nolisten", "tcp", "-noreset"],
                                    stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            end = time.monotonic() + 10
            while time.monotonic() < end and proc.poll() is None:
                if subprocess.run(["xdotool", "getdisplaygeometry"], env=dict(os.environ, DISPLAY=":%d" % n),
                                  capture_output=True).returncode == 0:
                    self.proc, self.display = proc, ":%d" % n
                    return self
                time.sleep(0.1)
            self._end(proc)
        raise RuntimeError("no free display for Xvfb")

    @staticmethod
    def _end(proc):
        if proc.poll() is None:
            proc.terminate()
            try:
                proc.wait(5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait(5)

    def stop(self):
        if self.proc is not None:
            self._end(self.proc)
            self.proc = None

    def env(self):
        return dict(os.environ, DISPLAY=self.display)

    def outline_windows(self):
        """The outline's windows on this display: [(id, w, h, x, y)], from xwininfo -root -tree."""
        out = subprocess.run(["xwininfo", "-root", "-tree"], env=self.env(), capture_output=True, text=True, timeout=10).stdout
        rows = []
        for line in out.splitlines():
            m = ROW.match(line)
            if m:
                rows.append((m.group(1), int(m.group(2)), int(m.group(3)), int(m.group(6)), int(m.group(7))))
        return rows

    def window_info(self, wid):
        return subprocess.run(["xwininfo", "-id", wid], env=self.env(), capture_output=True, text=True, timeout=10).stdout

    def xdotool(self, *args):
        return subprocess.run(["xdotool"] + list(args), env=self.env(), capture_output=True, text=True, timeout=10).stdout


def bars(box):
    """The frame around a box as xwininfo shows it: (w, h, x, y)."""
    return sorted((w, h, x, y) for (x, y, w, h) in copilot.frame(box))


@unittest.skipIf(_missing() and not REQUIRED, "needs %s" % _missing())
class OutlineOnXvfbTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        missing = _missing()
        if missing:
            raise AssertionError("OPENVIBE_EXPECT_X11=1 but this machine lacks %s" % missing)
        cls.x = Xvfb().start()

    @classmethod
    def tearDownClass(cls):
        cls.x.stop()

    def plugin_on_xvfb(self):
        """The plugin as it runs in a session: its environment is the process's own, here pointed at this test's Xvfb
        (and away from any real display), so the input tool it starts acts there."""
        env = mock.patch.dict(os.environ, {"DISPLAY": self.x.display})
        env.start()
        self.addCleanup(env.stop)
        os.environ.pop("WAYLAND_DISPLAY", None)
        return Computer(platform="linux")

    def test_the_outline_maps_at_its_frame_and_goes(self):
        box = (100, 50, 36, 36)
        o = copilot.Outline(self.x.display, box).show()
        try:
            rows = self.x.outline_windows()
            self.assertEqual(sorted((w, h, x, y) for (_, w, h, x, y) in rows), bars(box))
            for wid, *_ in rows:
                info = self.x.window_info(wid)
                self.assertIn("Map State: IsViewable", info)
                self.assertIn("Override Redirect State: yes", info, "no window manager takes it or gives it focus")
            self.assertTrue(o.click_through)
            # The pointer on a bar is not on the bar: its input region is empty, so a click goes to what is under it.
            self.x.xdotool("mousemove", "--sync", "110", "48")
            under = dict(line.split("=", 1) for line in self.x.xdotool("getmouselocation", "--shell").split())
            ids = {int(wid, 16) for wid, *_ in rows}
            self.assertNotIn(int(under["WINDOW"]), ids, "a click on the outline falls through")
        finally:
            o.remove()
        self.assertEqual(self.x.outline_windows(), [], "removed: no window left")
        o.remove()   # idempotent

    def test_a_click_proposal_outlines_the_real_point_and_clicks_it_once_accepted(self):
        out = Out()
        plugin = self.plugin_on_xvfb()
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        root = tempfile.mkdtemp(prefix="ov-copilot-x11-")
        self.addCleanup(lambda: shutil.rmtree(root, ignore_errors=True))
        # The person-first wait stays on (short): the test's own pointer move below is input it waits out.
        rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [root], "notify": False, "person_quiet_ms": 300}})
        # The pointer starts elsewhere, so where it ends up is the click's doing.
        self.x.xdotool("mousemove", "--sync", "10", "10")
        # A point in a 640x480 picture of a 1280x960 screen: it lands at 600, 400.
        rt.dispatch({"op": "command", "id": "x1", "kind": "input", "deadline_ms": 30000,
                     "value": {"action": "click", "x": 300, "y": 200, "width": 640, "height": 480, "copilot": True}})
        ev = out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == "x1")
        self.assertEqual(ev["summary"], "Click at 600, 400 (outlined on the screen)")
        self.assertNotIn("outline", ev)
        rows = self.x.outline_windows()
        self.assertEqual(sorted((w, h, x, y) for (_, w, h, x, y) in rows), bars(copilot.point_box(600, 400)))
        rt.dispatch({"op": "approval", "id": "x1", "approved": True})
        r = reply(out, "x1")
        self.assertEqual(r.get("data"), {"done": True, "action": "click", "x": 600, "y": 400}, r)
        self.assertEqual(self.x.outline_windows(), [], "the outline is gone once answered")
        where = dict(line.split("=", 1) for line in self.x.xdotool("getmouselocation", "--shell").split())
        self.assertEqual((where["X"], where["Y"]), ("600", "400"), "the click landed where the outline was")

    def test_a_skipped_or_stopped_proposal_leaves_nothing_on_the_screen(self):
        out = Out()
        plugin = self.plugin_on_xvfb()
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        root = tempfile.mkdtemp(prefix="ov-copilot-x11-")
        self.addCleanup(lambda: shutil.rmtree(root, ignore_errors=True))
        rt.dispatch({"op": "hello", "config": {"level": "ask", "roots": [root], "notify": False}})
        for cid, answer in (("s1", {"op": "approval", "id": "s1", "approved": False}), ("s2", {"op": "stop"})):
            rt.dispatch({"op": "command", "id": cid, "kind": "input", "deadline_ms": 30000,
                         "value": {"action": "double_click", "x": 200, "y": 300, "copilot": True}})
            out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
            self.assertEqual(len(self.x.outline_windows()), 4)
            rt.dispatch(answer)
            r = reply(out, cid)
            self.assertEqual(self.x.outline_windows(), [], cid)
            if cid == "s1":
                self.assertEqual(r["data"], {"done": False, "skipped": True, "reason": "the person skipped this step"})
            else:
                self.assertEqual((r["op"], r["fault_code"]), ("nack", "local_stop"))


if __name__ == "__main__":
    unittest.main()
