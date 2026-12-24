"""Attach to an app the person has open, with their yes for each app (plan 129): config attach_apps."""
import io
import os
import shutil
import struct
import subprocess
import sys
import tempfile
import unittest
import zlib
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer import attach  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402

X_TOOLS = ("xdotool", "xprop", "import")


def tiny_png(path):
    raw = b"\x00\xff\x00\x00"
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data) & 0xFFFFFFFF)
    with open(path, "wb") as f:
        f.write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 1, 1, 8, 2, 0, 0, 0))
                + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b""))


class FakeX:
    """The person's X11 session as xdotool and xprop see it: windows (id -> WM_CLASS class) and the front one."""

    def __init__(self, windows, front):
        self.windows = dict(windows)
        self.front = front
        self.calls = []
        self.fail = None          # an argv[0] or argv[1] that fails (exit 2)
        self.on_front = []        # called on each getactivewindow, in turn (a clock moved on between looks)

    def __call__(self, argv, **kw):
        self.calls.append(list(argv))
        done = lambda rc, out="": subprocess.CompletedProcess(argv, rc, out, "")
        if self.fail in (argv[0], argv[1]):
            return done(2)
        if argv[:2] == ["xdotool", "getactivewindow"]:
            if self.on_front:
                self.on_front.pop(0)()
            return done(0, self.front + "\n") if self.front else done(1)
        if argv[:2] == ["xdotool", "search"]:
            want = argv[-1][1:-1].replace("\\.", ".")
            ids = [w for w, k in self.windows.items() if k.lower() == want]
            return done(0, "".join(w + "\n" for w in ids)) if ids else done(1)
        if argv[0] == "xprop":
            k = self.windows.get(argv[2])
            return done(0, 'WM_CLASS(STRING) = "inst", "%s"\n' % k) if k else done(1)
        raise AssertionError("unexpected %r" % argv)


class AttachTest(unittest.TestCase):
    def boot(self, level="observe", tools=X_TOOLS, env=None, **config):
        self.dir = tempfile.mkdtemp(prefix="ov-attach-")
        self.addCleanup(shutil.rmtree, self.dir, ignore_errors=True)
        self.out = Out()
        which = lambda name: "/usr/bin/" + name if name in tools else None
        self.plugin = Computer(which=which, env={"DISPLAY": ":0"} if env is None else env, platform="linux")
        self.x = FakeX({"101": "firefox", "202": "Code", "303": "Signal"}, front="101")
        self.plugin.attach_run = self.x
        self.src = os.path.join(self.dir, "window.png")
        tiny_png(self.src)
        self.shots = []

        def tool(wid, out):
            self.shots.append(wid)
            return [sys.executable, "-c", "import shutil,sys; shutil.copy(sys.argv[1], sys.argv[2])", self.src, out]
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.plugin._attach_tool = lambda: tool if self.plugin.env.get("DISPLAY") and all(which(t) for t in X_TOOLS) else None
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [self.dir], "notify": False,
                                                    "desk_dir": os.path.join(self.dir, "desks"),
                                                    "browser_profile": os.path.join(self.dir, "browser"), **config}})
        self.n = 0
        return self.out.msgs()

    def cmd(self, kind, value):
        self.n += 1
        cid = "a%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        return reply(self.out, cid)

    def assert_nack(self, r, code, words=""):
        self.assertEqual(r["op"], "nack", r)
        self.assertEqual(r["fault_code"], code, r)
        self.assertIn(words, r.get("message", ""))

    # ---- the person's yes, per app ----------------------------------------------------------------------------------
    def test_off_by_default_nothing_can_be_attached(self):
        caps = self.boot()[0]["capabilities"]
        self.assertNotIn("attach", caps)
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "unsupported", "attach_apps")
        self.assert_nack(self.cmd("screen", {"apps": True}), "unsupported")
        self.assertEqual(self.x.calls, [], "nothing on the screen was looked at")
        self.assertEqual(self.shots, [])

    def test_the_machine_says_which_apps_it_lets_agents_attach_to(self):
        caps = self.boot(attach_apps=["Firefox", "code", "firefox"])[0]["capabilities"]
        self.assertEqual(caps["attach"], {"apps": ["firefox", "code"], "screen": True, "input": False,
                                          "stream": False, "front_only": True})
        self.assertNotIn("attach", self.boot(attach_apps=["firefox"], tools=("xdotool", "xprop"))[0]["capabilities"],
                         "without import there is no picture of one window, so attach is not offered")
        self.assertNotIn("attach", self.boot(attach_apps=["firefox"], env={})[0]["capabilities"])

    def test_bad_lists_and_desk_hosts_for_other_people_are_refused(self):
        for bad in ("firefox", ["fire fox"], ["a" * 65], [""], ["^.*$"], ["x"] * 11, [3]):
            with self.assertRaises(Exception, msg=bad) as e:
                Computer(platform="linux")._configure({"attach_apps": bad})
            self.assertEqual(getattr(e.exception, "code", None), "bad_value")
        with self.assertRaises(Exception) as e:
            Computer(platform="linux")._configure({"level": "trusted", "desk_isolation": "sandbox", "attach_apps": ["firefox"]})
        self.assertIn("never lends", str(e.exception))

    def test_an_app_the_person_did_not_name_is_refused_before_anything_is_looked_at(self):
        self.boot(attach_apps=["firefox"])
        self.assert_nack(self.cmd("screen", {"app": "signal"}), "not_allowed", "signal")
        self.assert_nack(self.cmd("screen", {"app": "fire.*"}), "bad_value")
        self.assertEqual(self.x.calls, [])
        self.assertEqual(self.shots, [])

    # ---- which apps are open -------------------------------------------------------------------------------------------
    def test_the_list_names_only_the_apps_allowed_and_no_titles(self):
        self.boot(attach_apps=["firefox", "code", "gimp"])
        r = self.cmd("screen", {"apps": True})
        self.assertEqual(r["data"], {"apps": [{"app": "firefox", "open": True, "front": True},
                                              {"app": "code", "open": True, "front": False},
                                              {"app": "gimp", "open": False, "front": False}]})
        self.assertNotIn("signal", repr(r).lower(), "an app the person did not name is never mentioned")
        self.assertFalse([c for c in self.x.calls if "getwindowname" in c], "no window title is read")

    def test_a_lookup_that_fails_is_an_error_not_closed(self):
        self.boot(attach_apps=["firefox"])
        self.x.fail = "search"
        self.assert_nack(self.cmd("screen", {"apps": True}), "hardware", "could not tell")
        self.x.fail = None

        def gone(argv, **kw):
            raise OSError("xdotool is gone")
        self.plugin.attach_run = gone
        self.assert_nack(self.cmd("screen", {"apps": True}), "hardware")

    # ---- a picture of that app alone -----------------------------------------------------------------------------------
    def test_a_picture_of_the_front_app_window_alone(self):
        self.boot(attach_apps=["firefox"])
        with mock.patch.object(Computer, "_native_display", side_effect=AssertionError("ov-desk takes the whole screen")):
            r = self.cmd("screen", {"app": "Firefox", "max_width": 640})
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.shots, ["101"], "the capture names that window, never the root")
        self.assertEqual(r["data"]["app"], "firefox")
        self.assertEqual(r["data"]["watching"], {"surface": "app", "label": "firefox", "detail": "an app you have open"})
        self.assertTrue(r["data"]["content_b64"])

    def test_the_real_capture_is_one_window(self):
        c = Computer(which=lambda n: "/usr/bin/" + n, env={"DISPLAY": ":0"}, platform="linux")
        self.assertEqual(c._attach_tool()("101", "/tmp/x.png"), ["import", "-silent", "-window", "101", "/tmp/x.png"])
        self.assertIsNone(Computer(which=lambda n: "/usr/bin/" + n, env={"DISPLAY": ":0", "WAYLAND_DISPLAY": "w"},
                                   platform="linux")._attach_tool())
        self.assertIsNone(Computer(which=lambda n: "/usr/bin/" + n, env={}, platform="darwin")._attach_tool())

    def test_an_app_behind_another_or_closed_gives_no_picture(self):
        self.boot(attach_apps=["firefox", "code", "gimp"])
        self.assert_nack(self.cmd("screen", {"app": "code"}), "not_ready", "open but not in front")
        self.assert_nack(self.cmd("screen", {"app": "gimp"}), "not_ready", "gimp is not open")
        self.x.front = ""
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "not_ready")
        self.assertEqual(self.shots, [])

    def test_a_window_that_changes_while_its_picture_is_taken_sends_nothing(self):
        self.boot(attach_apps=["firefox"])
        # The person switches to Signal while the picture is taken: the second look finds another window in front.
        self.x.on_front = [lambda: None, lambda: setattr(self.x, "front", "303")]
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "not_ready", "nothing was sent")
        # The same id now belongs to another app (closed and reused).
        self.x.front = "101"
        self.x.on_front = [lambda: None, lambda: self.x.windows.update({"101": "Signal"})]
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "not_ready", "nothing was sent")
        self.assertEqual(self.shots, ["101", "101"])

    def test_a_yes_taken_back_while_it_waited_sends_nothing(self):
        self.boot(attach_apps=["firefox"])
        self.x.on_front = [lambda: None, lambda: setattr(self.plugin, "attach_apps", ())]
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "not_allowed")

    def test_input_and_live_views_never_fall_back_to_the_whole_screen(self):
        self.boot("trusted", attach_apps=["firefox"])
        for kind, v in (("input", {"action": "click", "x": 5, "y": 5, "app": "firefox"}),
                        ("screen_stream", {"action": "start", "app": "firefox"}),
                        ("browser", {"action": "read", "app": "firefox"})):
            self.assert_nack(self.cmd(kind, v), "unsupported", "not here yet")
        self.assert_nack(self.cmd("screen", {"app": "firefox", "desk": "private"}), "bad_value")
        self.assert_nack(self.cmd("screen", {"app": "firefox", "find": "Save"}), "bad_value")
        self.assert_nack(self.cmd("screen", {"app": "firefox", "apps": True}), "bad_value")
        self.assertEqual(self.shots, [])


class AttachHelpersTest(unittest.TestCase):
    def test_xdotool_finding_nothing_is_empty_and_anything_else_is_an_error(self):
        none = lambda argv, **k: subprocess.CompletedProcess(argv, 1, "", "")
        self.assertEqual(attach.windows(none, {}, "firefox"), [])
        broken = lambda argv, **k: subprocess.CompletedProcess(argv, 1, "garbage\n", "")
        with self.assertRaises(attach.AttachError):
            attach.windows(broken, {}, "firefox")
        seen = []
        attach.windows(lambda argv, **k: seen.append(argv) or none(argv), {}, "org.gimp")
        self.assertEqual(seen[0][-1], "^org\\.gimp$")


if __name__ == "__main__":
    unittest.main()
