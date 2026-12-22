"""The platform block of describe (plan DESK-02): one exact status per surface for each OS, never a promise the OS
does not keep (background work on the owner's own screen, or a macOS permission the plugin cannot see)."""
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer.support import STATUSES  # noqa: E402

ALL = {"import", "xdotool", "grim", "Xvfb", "metacity", "chromium", "screencapture", "cliclick"}


def surfaces(platform, env, tools=ALL, **config):
    which = lambda name: "/usr/bin/" + name if name in tools else None  # noqa: E731
    plugin = Computer(env=env, platform=platform, which=which)
    caps = plugin.describe({"level": "trusted", "roots": [tempfile.gettempdir()], "notify": False, **config})
    block = caps["platform"]
    for name, s in block["surfaces"].items():
        assert s["status"] in STATUSES and s["why"], (name, s)
    return caps, block["session"], {name: s["status"] for name, s in block["surfaces"].items()}


class PlatformSupportTest(unittest.TestCase):
    def test_linux_x11_drives_its_screen_and_works_in_the_background_on_a_desk(self):
        caps, session, st = surfaces("linux", {"DISPLAY": ":0"})
        self.assertEqual(session, "x11")
        self.assertEqual(st, {"screen": "native", "input": "native", "background": "emulated",
                              "desk_desktop": "emulated", "desk_browser": "emulated"})
        self.assertIn("screen", caps)
        self.assertIn("input", caps)

    def test_wayland_has_no_input(self):
        caps, session, st = surfaces("linux", {"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"})
        self.assertEqual((session, st["screen"], st["input"]), ("wayland", "native", "unsupported"))
        self.assertNotIn("input", caps, "the capability and the status agree")

    def test_macos_waits_on_permissions_it_cannot_see(self):
        _, session, st = surfaces("darwin", {})
        self.assertEqual(session, "macos")
        self.assertEqual((st["screen"], st["input"]), ("unknown", "unknown"))
        self.assertEqual(st["desk_desktop"], "unsupported", "whole desks are Linux only")
        _, _, st = surfaces("darwin", {}, tools={"screencapture"})
        self.assertEqual(st["input"], "unsupported", "no cliclick")

    def test_windows_is_honest_about_what_is_missing(self):
        _, session, st = surfaces("win32", {})
        self.assertEqual(session, "windows")
        self.assertEqual(st, {"screen": "unsupported", "input": "unsupported", "background": "unsupported",
                              "desk_desktop": "unsupported", "desk_browser": "unsupported"})

    def test_a_phone_is_presence_not_control(self):
        _, session, st = surfaces("android", {})
        self.assertEqual(session, "mobile")
        self.assertEqual((st["screen"], st["input"]), ("unsupported", "unsupported"))

    def test_background_is_never_native_on_the_owners_screen(self):
        for platform, env in (("linux", {"DISPLAY": ":0"}), ("darwin", {}), ("win32", {})):
            _, _, st = surfaces(platform, env, tools={"import", "xdotool", "screencapture", "cliclick"})
            self.assertEqual(st["background"], "unsupported", platform)

    def test_switches_do_not_change_what_the_os_allows(self):
        caps, _, st = surfaces("linux", {"DISPLAY": ":0"}, allow_input=False, allow_desk=False)
        self.assertNotIn("input", caps)
        self.assertNotIn("desk", caps)
        self.assertEqual((st["input"], st["desk_desktop"]), ("native", "emulated"))

    def test_no_display_is_unsupported(self):
        _, session, st = surfaces("linux", {}, tools=set())
        self.assertEqual(session, "none")
        self.assertEqual(st, {"screen": "unsupported", "input": "unsupported", "background": "unsupported",
                              "desk_desktop": "unsupported", "desk_browser": "unsupported"})


if __name__ == "__main__":
    unittest.main()
