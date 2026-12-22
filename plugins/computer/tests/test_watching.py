"""The Now card labels named observations and omits unbound screenshot titles."""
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


class WatchingAnswersTest(unittest.TestCase):
    """Check the observation metadata in the command acknowledgement."""

    def boot(self, level="observe", **config):
        self.dir = tempfile.mkdtemp(prefix="ov-watching-")
        self.addCleanup(shutil.rmtree, self.dir, ignore_errors=True)
        with open(os.path.join(self.dir, "notes.txt"), "w") as f:
            f.write("hello computer\n")
        os.mkdir(os.path.join(self.dir, "sub"))
        self.out = Out()
        self.plugin = Computer(env={}, platform="linux")
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [self.dir],
                                                    "desk_dir": os.path.join(self.dir, "desks"),
                                                    "browser_profile": os.path.join(self.dir, "browser"), **config}})
        self.n = 0
        return self.out.msgs()

    def cmd(self, kind, value):
        self.n += 1
        cid = "w%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        answer = reply(self.out, cid)
        self.assertEqual(answer["op"], "ack", answer)
        return answer["data"]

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

    def test_browser_screenshots_omit_the_tab_opened_after_capture(self):
        from test_desk import FakePageBrowser

        class SwitchingBrowser(FakePageBrowser):
            title = "Captured tab"

            def screenshot(self, max_width):
                shot = super().screenshot(max_width)
                self.title = "Different tab"
                return shot

            def summary(self):
                self.calls.append(("summary",))
                return {"url": "https://example.org/", "title": self.title}

        for source in ("browser action", "owner desk", "shared desk"):
            with self.subTest(source=source):
                isolation = "sandbox" if source == "shared desk" else "none"
                self.boot("trusted", desk_isolation=isolation, notify=False)
                self.plugin._browser_binary = lambda: "/fixture/chromium"
                browser = SwitchingBrowser("chromium", self.dir, True)
                self.plugin.browser_factory = lambda *args, **kwargs: browser
                if source == "browser action":
                    shot = self.cmd("browser", {"action": "screenshot"})
                else:
                    desk = "desk-a"
                    self.cmd("desk", {"action": "start", "kind": "browser", "desk": desk})
                    try:
                        shot = self.cmd("screen", {"desk": desk})
                    finally:
                        self.cmd("desk", {"action": "stop", "desk": desk})
                self.assertEqual(shot["format"], "jpeg")
                self.assertNotIn("watching", shot.keys())
                self.assertNotIn(("summary",), browser.calls)

    def test_display_capture_does_not_borrow_x11_focus(self):
        self.boot()
        self.plugin.env = {"DISPLAY": ":7"}
        # One black PNG pixel works with either encoder.
        pixel = base64.b64decode("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGNgYGAAAAAEAAH2FzhVAAAAAElFTkSuQmCC")

        def capture(argv, **kwargs):
            with open(argv[-1], "wb") as output:
                output.write(pixel)
            process = mock.Mock(pid=None, returncode=0)
            process.communicate.return_value = (None, b"")
            return process

        self.plugin.popen = capture
        for backend, title, klass in (
            ("screencapture", "XQuartz editor", "Editor"),
            ("scrot", "Unclassified window", ""),
            ("scrot", "Newly focused window", "Editor"),
            ("scrot", "Personal vault", "Bitwarden"),
            ("scrot", "Bitwarden — vault", "Editor"),
            ("grim", "XWayland window", "Editor"),
        ):
            with self.subTest(backend=backend, title=title):
                self.plugin.env["WAYLAND_DISPLAY"] = "wayland-1" if backend == "grim" else ""
                self.plugin.platform = "darwin" if backend == "screencapture" else "linux"
                self.plugin.which = lambda name: "/fixture/" + name if name == backend else None
                with mock.patch.object(self.plugin, "_native_shot", return_value=None), \
                     mock.patch("openvibe_computer._active_window", return_value=(title, klass)) as focus:
                    shot = self.cmd("screen", {})
                self.assertTrue(shot["content_b64"])
                self.assertNotIn("watching", shot.keys())
                focus.assert_not_called()

    def test_ov_desk_frame_cannot_be_named_from_later_focus(self):
        self.boot()
        self.plugin.env = {"DISPLAY": ":7"}
        self.plugin._screen_tool = lambda: ("import", None)
        frame = {"format": "jpeg", "width": 64, "height": 48, "content_b64": "/9j/"}
        with mock.patch.object(self.plugin, "_native_shot", return_value=frame), \
             mock.patch("openvibe_computer._active_window", return_value=("New window", "Editor")) as focus:
            self.assertEqual(self.cmd("screen", {}), frame)
            focus.assert_not_called()


if __name__ == "__main__":
    unittest.main()
