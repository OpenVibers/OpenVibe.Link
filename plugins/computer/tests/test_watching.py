"""Item 16: every observation answer names what the agent is looking at.

The Now card reads ``watching`` ({surface, label, detail}) from the browser,
file and screen answers. Pure naming rules here; the answers themselves are
checked through the plugin, so this file fails on a tree without the change.
"""
import base64
import io
import os
import shutil
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer import watching  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402

def _png_frame(path):
    try:
        from PIL import Image
    except ImportError:
        return False
    Image.new("RGB", (64, 48), (30, 90, 200)).save(path)
    return True


class WatchingHelpersTest(unittest.TestCase):
    def test_page_names_its_title_and_host(self):
        w = watching.page({"url": "https://blog.example.org/@ada/my-post", "title": "My Post"})
        self.assertEqual(w, {"surface": "page", "label": "My Post", "detail": "blog.example.org"})

    def test_page_without_a_title_falls_back_to_host_then_url(self):
        self.assertEqual(watching.page({"url": "https://example.org/x", "title": "  "})["label"], "example.org")
        self.assertEqual(watching.page({"url": "about:blank", "title": ""})["label"], "about:blank")

    def test_page_names_nothing_without_title_or_url(self):
        self.assertIsNone(watching.page({"url": "", "title": ""}))
        self.assertIsNone(watching.page(None))
        self.assertIsNone(watching.page("https://example.org"))

    def test_labels_are_one_line_and_clipped(self):
        w = watching.page({"url": "https://example.org", "title": "one\ntwo\x1b[31mred" + "x" * 300})
        self.assertNotIn("\n", w["label"])
        self.assertNotIn("\x1b", w["label"])
        self.assertLessEqual(len(w["label"]), watching.MAX_LABEL)

    def test_file_and_folder_name_the_basename(self):
        self.assertEqual(watching.file("/home/ada/work/notes.txt"),
                         {"surface": "file", "label": "notes.txt", "detail": "/home/ada/work/notes.txt"})
        self.assertEqual(watching.folder("/home/ada/work/")["label"], "work")
        self.assertEqual(watching.folder("/")["label"], "/")
        self.assertIsNone(watching.file(""))

    def test_window_names_its_title_or_nothing(self):
        self.assertEqual(watching.window("Editor — notes.txt")["surface"], "window")
        self.assertIsNone(watching.window("  "))
        self.assertIsNone(watching.window(None))


class WatchingAnswersTest(unittest.TestCase):
    """The plugin's answers carry watching: browser pages, files, folders, screens."""

    def boot(self, level="observe", **config):
        self.dir = tempfile.mkdtemp(prefix="ov-watching-")
        self.addCleanup(lambda: shutil.rmtree(self.dir, ignore_errors=True))
        with open(os.path.join(self.dir, "notes.txt"), "w") as f:
            f.write("hello computer\n")
        os.mkdir(os.path.join(self.dir, "sub"))
        self.out = Out()
        self.plugin = Computer(env={}, platform="linux")
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [self.dir], **config}})
        self.n = 0
        return self.out.msgs()

    def cmd(self, kind, value):
        self.n += 1
        cid = "w%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        return reply(self.out, cid)["data"]

    def test_fs_answers_name_the_file_and_folder(self):
        self.boot()
        notes = os.path.join(self.dir, "notes.txt")
        d = self.cmd("fs", {"op": "read", "path": notes})
        self.assertEqual(d["watching"]["surface"], "file")
        self.assertEqual(d["watching"]["label"], "notes.txt")
        d = self.cmd("fs", {"op": "stat", "path": notes})
        self.assertEqual(d["watching"]["label"], "notes.txt")
        d = self.cmd("fs", {"op": "list", "path": self.dir})
        self.assertEqual(d["watching"]["surface"], "folder")

    def test_browser_answers_name_the_page(self):
        self.boot("trusted")   # open acts; observe would refuse it
        from test_browser import FakeBrowser
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: FakeBrowser(binary, profile, headless) \
            if env is None else FakeBrowser(binary, profile, headless)
        self.plugin.which = lambda n: "/usr/bin/chromium" if n == "chromium" else None
        self.plugin.resolve = lambda h: ["93.184.215.14"]
        self.plugin._browser_binary = lambda: "/usr/bin/chromium"
        d = self.cmd("browser", {"action": "open", "url": "https://example.org/post"})
        self.assertEqual(d["watching"], {"surface": "page", "label": "Example", "detail": "example.org"})
        d = self.cmd("browser", {"action": "read"})
        self.assertEqual(d["watching"]["label"], "Example")
        d = self.cmd("browser", {"action": "screenshot"})
        self.assertEqual(d["watching"], {"surface": "page", "label": "Example", "detail": "example.org"},
                         "a screenshot labels the page it captured")

    def test_screen_answer_names_the_active_window(self):
        self.boot()
        src = os.path.join(self.dir, "frame.png")
        if not _png_frame(src):
            self.skipTest("pillow not installed")
        tool = ("fake", lambda out: [sys.executable, "-c", "import shutil,sys; shutil.copy(sys.argv[1], sys.argv[2])", src, out])
        self.plugin._screen_tool = lambda: tool
        self.plugin.which = lambda n: "/usr/bin/xdotool" if n == "xdotool" else None
        self.plugin.env = {"DISPLAY": ":0"}

        def fake_run(argv, **kw):
            class R:
                returncode = 0
            r = R()
            r.stdout = "12345\n" if argv[1:] == ["getactivewindow"] else "Editor — notes.txt\n"
            return r

        with mock.patch("openvibe_computer.subprocess.run", fake_run):
            d = self.cmd("screen", {})
        self.assertEqual(d["watching"], {"surface": "window", "label": "Editor — notes.txt", "detail": ""})

    def test_page_watching_names_the_captured_page_and_omits_unknowns(self):
        from test_browser import FakeBrowser
        plugin = Computer(env={}, platform="linux")
        self.assertEqual(plugin._page_watching(FakeBrowser("x", "y", True)),
                         {"surface": "page", "label": "Example", "detail": "example.org"})

        class Broken:
            def summary(self):
                raise RuntimeError("page gone")

        self.assertIsNone(plugin._page_watching(Broken()), "an unnamed capture omits watching")
        self.assertIsNone(plugin._page_watching(object()))

    def _screen_with_title(self, title, extra_env=None):
        self.boot()
        src = os.path.join(self.dir, "frame.png")
        if not _png_frame(src):
            self.skipTest("pillow not installed")
        tool = ("fake", lambda out: [sys.executable, "-c", "import shutil,sys; shutil.copy(sys.argv[1], sys.argv[2])", src, out])
        self.plugin._screen_tool = lambda: tool
        self.plugin.which = lambda n: "/usr/bin/xdotool" if n == "xdotool" else None
        self.plugin.env = {"DISPLAY": ":0", **(extra_env or {})}

        def fake_run(argv, **kw):
            class R:
                returncode = 0
            r = R()
            r.stdout = "12345\n" if argv[1:] == ["getactivewindow"] else title + "\n"
            return r

        with mock.patch("openvibe_computer.subprocess.run", fake_run):
            return self.cmd("screen", {})

    def test_secret_window_title_is_never_labelled(self):
        d = self._screen_with_title("Bitwarden — vault")
        self.assertNotIn("watching", d, "a secret-classified title stays out of the metadata")

    def test_wayland_screen_is_not_labelled_with_an_x11_title(self):
        d = self._screen_with_title("Editor — notes.txt", {"WAYLAND_DISPLAY": "wayland-1"})
        self.assertNotIn("watching", d, "unknown surface: omit")

    def test_screen_answer_without_a_window_tool_stays_unchanged(self):
        self.boot()
        src = os.path.join(self.dir, "frame.png")
        if not _png_frame(src):
            self.skipTest("pillow not installed")
        tool = ("fake", lambda out: [sys.executable, "-c", "import shutil,sys; shutil.copy(sys.argv[1], sys.argv[2])", src, out])
        self.plugin._screen_tool = lambda: tool
        d = self.cmd("screen", {})
        self.assertEqual(d["format"] in ("png", "jpeg"), True)
        self.assertNotIn("watching", d)


if __name__ == "__main__":
    unittest.main()
