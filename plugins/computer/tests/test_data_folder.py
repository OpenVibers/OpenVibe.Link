"""Where the computer plugin keeps the agent's browser profile and the desks' folders (computer 0.16.0): each platform's
own data folder, an old ~/.local/share/openvibe-link that already holds a profile kept so a sign-in is not lost, and
describe naming which one is in use, so the old path can be retired once no Link reports it.
"""
import io
import os
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer, node_data_place  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402


class Out(io.StringIO):
    def msgs(self):
        import json
        return [json.loads(line) for line in self.getvalue().splitlines() if line.strip()]


def make(*parts):
    os.makedirs(os.path.join(*parts))


class DataPlaceTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.home = os.path.realpath(self.tmp.name)
        self.old = os.path.join(self.home, ".local", "share", "openvibe-link")
        self.mac = os.path.join(self.home, "Library", "Application Support", "openvibe-link")

    def tearDown(self):
        self.tmp.cleanup()

    def place(self, platform, env=None):
        return node_data_place(platform, env or {}, self.home)

    def test_macos_uses_application_support(self):
        self.assertEqual(self.place("darwin"), (self.mac, "platform"))

    def test_macos_keeps_an_old_folder_with_a_kept_sign_in(self):
        make(self.old, "browser-kept-work")
        self.assertEqual(self.place("darwin"), (self.old, "old"))
        # The Link's own per-user folder on macOS is the same one: its config alone is not the plugin's data.
        make(self.mac, "plugins")
        open(os.path.join(self.mac, "config.json"), "w").close()
        self.assertEqual(self.place("darwin"), (self.old, "old"))
        make(self.mac, "browser")
        self.assertEqual(self.place("darwin"), (self.mac, "platform"), "the platform's folder wins once it holds a profile")

    def test_an_empty_old_folder_is_not_kept(self):
        make(self.old)
        self.assertEqual(self.place("darwin"), (self.mac, "platform"))
        self.assertEqual(self.place("win32", {"LOCALAPPDATA": os.path.join(self.home, "Local")})[1], "platform")

    def test_linux_follows_xdg_data_home(self):
        self.assertEqual(self.place("linux"), (self.old, "platform"))
        xdg = os.path.join(self.home, "data")
        self.assertEqual(self.place("linux", {"XDG_DATA_HOME": xdg}), (os.path.join(xdg, "openvibe-link"), "platform"))
        self.assertEqual(self.place("linux", {"XDG_DATA_HOME": "relative/data"}), (self.old, "platform"),
                         "a relative XDG_DATA_HOME is ignored, as the spec says")
        make(self.old, "desks")
        self.assertEqual(self.place("linux", {"XDG_DATA_HOME": xdg}), (self.old, "old"))
        self.assertEqual(self.place("linux"), (self.old, "platform"), "the default is the same folder: never old")

    def test_windows_uses_localappdata(self):
        local = os.path.join(self.home, "Local")
        new = os.path.join(local, "openvibe-link")
        self.assertEqual(self.place("win32", {"LOCALAPPDATA": local}), (new, "platform"))
        self.assertEqual(self.place("win32"), (os.path.join(self.home, "AppData", "Local", "openvibe-link"), "platform"))
        make(self.old, "browser")
        self.assertEqual(self.place("win32", {"LOCALAPPDATA": local}), (self.old, "old"))
        make(new, "browser")
        self.assertEqual(self.place("win32", {"LOCALAPPDATA": local}), (new, "platform"))


class DescribedFolderTest(unittest.TestCase):
    """Through the plugin itself: the profile and desks land in the chosen folder and describe says which."""

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.home = os.path.realpath(self.tmp.name)
        patch = mock.patch.dict(os.environ, {"HOME": self.home, "USERPROFILE": self.home})
        patch.start()
        self.addCleanup(patch.stop)
        self.addCleanup(self.tmp.cleanup)

    def boot(self, platform, **config):
        plugin = Computer(env={}, platform=platform, which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                          resolve=lambda h: [])
        out = Out()
        Runtime(plugin, infile=io.StringIO(""), outfile=out).dispatch(
            {"op": "hello", "config": {"level": "ask", "roots": [HERE], **config}})
        return plugin, out.msgs()[0]["capabilities"]["browser"]["profile_folder"]

    def test_a_new_mac_keeps_its_profile_in_application_support(self):
        plugin, folder = self.boot("darwin")
        base = os.path.join(self.home, "Library", "Application Support", "openvibe-link")
        self.assertEqual((plugin.browser_profile, plugin.desks.base_dir, folder),
                         (os.path.join(base, "browser"), os.path.join(base, "desks"), "platform"))

    def test_a_mac_with_an_old_profile_keeps_it_and_says_so(self):
        old = os.path.join(self.home, ".local", "share", "openvibe-link")
        make(old, "browser")
        plugin, folder = self.boot("darwin")
        self.assertEqual((plugin.browser_profile, plugin.desks.base_dir, folder),
                         (os.path.join(old, "browser"), os.path.join(old, "desks"), "old"))

    def test_a_chosen_profile_is_configured(self):
        mine = os.path.join(self.home, "mine")
        plugin, folder = self.boot("darwin", browser_profile=mine)
        self.assertEqual((plugin.browser_profile, folder), (mine, "configured"))


if __name__ == "__main__":
    unittest.main()
