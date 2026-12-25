"""A private desk's own AT-SPI (DESK-02, desk.py with desk_accessibility): on a real Xvfb desk, the desk starts its own
accessibility bus and at-spi2-registryd, a GTK fixture window opens there, and its role, name and box are read back
through AT-SPI on that bus, never the owner's. Stopping the desk ends the registry and its bus.

It needs Xvfb, dbus-daemon, dbus-send, at-spi2-registryd and a Python with GTK 3 and Atspi (python3-gi,
gir1.2-gtk-3.0, gir1.2-atspi-2.0). Without them it is skipped; OPENVIBE_EXPECT_ATSPI=1 makes that a failure.
"""
import json
import os
import shutil
import subprocess
import sys
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer.desk import WINDOW_MANAGERS, PrivateDesk  # noqa: E402

APP = os.path.join(HERE, "toolkit_fixture_app.py")
READER = os.path.join(HERE, "atspi_windows.py")
TITLE = "OpenVibe desk fixture"
BOX = [40, 30, 200, 120]
PROBE = "import gi; gi.require_version('Gtk', '3.0'); gi.require_version('Atspi', '2.0'); from gi.repository import Gtk, Atspi"


def toolkit_python():
    """A Python that has GTK 3 and Atspi: this one, or the system's (a CI's setup-python has no gi)."""
    for python in dict.fromkeys((sys.executable, "/usr/bin/python3")):
        try:
            if os.path.exists(python) and subprocess.run([python, "-I", "-c", PROBE], env={"PATH": os.defpath},
                                                         capture_output=True, timeout=30).returncode == 0:
                return python
        except (OSError, subprocess.SubprocessError):
            pass
    return None


def missing():
    if not sys.platform.startswith("linux"):
        return "AT-SPI desks are Linux only"
    tools = [t for t in ("Xvfb", "dbus-daemon", "dbus-send") if not shutil.which(t)]
    if PrivateDesk(which=lambda n: None if n == "at-spi2-registryd" else shutil.which(n)).registryd() is None:
        tools.append("at-spi2-registryd")
    if toolkit_python() is None:
        tools.append("a Python with GTK 3 and Atspi")
    return ", ".join(tools)


def no_window_manager(name):
    # Without a window manager the window sits exactly where it asked to: its box is known before it is read.
    return None if name in WINDOW_MANAGERS else shutil.which(name)


class RealDeskAccessibilityTest(unittest.TestCase):
    def setUp(self):
        why = missing()
        if why:
            if os.environ.get("OPENVIBE_EXPECT_ATSPI") == "1":
                self.fail("OPENVIBE_EXPECT_ATSPI=1 but this machine lacks " + why)
            self.skipTest("needs " + why)
        self.python = toolkit_python()

    def read(self, env):
        got = subprocess.run([self.python, "-I", READER], env=env, stdin=subprocess.DEVNULL, capture_output=True,
                             text=True, timeout=20)
        self.assertEqual(got.returncode, 0, got.stderr)
        return [json.loads(line) for line in got.stdout.splitlines() if line.strip()]

    def test_a_toolkit_window_on_a_desk_has_a_role_and_a_box(self):
        desk = PrivateDesk(which=no_window_manager, accessibility=True)
        self.addCleanup(desk.stop)
        st = desk.start(800, 600)
        self.assertTrue(st["accessibility"], st)
        env = desk.env()
        runtime = env["XDG_RUNTIME_DIR"]
        self.assertTrue(env["AT_SPI_BUS_ADDRESS"].startswith("unix:path=" + runtime + "/"), "the desk's own bus")
        app = subprocess.Popen([self.python, "-I", APP, TITLE] + [str(n) for n in BOX], env=env,
                               stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.addCleanup(lambda: app.poll() is None and (app.kill(), app.wait()))
        window, end = None, time.monotonic() + 15
        while window is None and time.monotonic() < end:
            self.assertIsNone(app.poll(), "the fixture window ended as it started")
            window = next((w for w in self.read(env) if w["name"] == TITLE), None)
            if window is None:
                time.sleep(0.2)
        self.assertIsNotNone(window, "the fixture window never appeared on the desk's accessibility bus")
        self.assertEqual(window["role"], "frame")
        self.assertEqual(window["box"], BOX, "the box AT-SPI gives is where the window is")

        def roles(nodes):
            for node in nodes:
                yield node["role"], node["name"]
                yield from roles(node["children"])
        found = list(roles(window["tree"]))
        # AT-SPI 2.60 names the role "button"; older releases "push button".
        self.assertTrue({("button", "Press"), ("push button", "Press")} & set(found), found)

        pids = [p.pid for _, p in desk.procs]
        self.assertEqual([name for name, _ in desk.procs], ["Xvfb", "dbus-daemon", "dbus-daemon", "at-spi2-registryd"])
        desk.stop()
        for pid in pids:
            with self.assertRaises(ProcessLookupError):
                os.kill(pid, 0)
        self.assertFalse(os.path.exists(runtime), "the desk's runtime folder, with both buses, is gone")


if __name__ == "__main__":
    unittest.main()
