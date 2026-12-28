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

X_TOOLS = ("xdotool", "xprop", "xwininfo", "import")
NO_DISPLAY = "Error: Can't open display: (null)\nFailed creating new xdo instance\n"


def tiny_png(path):
    raw = b"\x00\xff\x00\x00"
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data) & 0xFFFFFFFF)
    with open(path, "wb") as f:
        f.write(b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 1, 1, 8, 2, 0, 0, 0))
                + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b""))


class FakeX:
    """The person's X11 session as xdotool, xprop and xwininfo see it: windows (id -> WM_CLASS class), the front one,
    where each one is, which are shown, and their stacking order (top-most first; by default the front one on top)."""

    ROOT = 1

    def __init__(self, windows, front):
        self.windows = dict(windows)
        self.front = front
        self.calls = []
        self.fail = None          # an argv[0] or argv[1] that fails (exit 2)
        self.on_front = []        # called on each getactivewindow, in turn (a clock moved on between looks)
        self.on_cover = []        # called on each look at what lies over a window, in turn
        self.no_display = False   # every tool answers as it does when the display cannot be opened
        self.no_active = False    # a window manager that does not say which window is active
        self.places = {}          # id -> (x, y, width, height); everything fills the screen by default
        self.hidden = set()       # ids not shown (minimized, on another workspace)
        self.stack = None         # top-level ids, top-most first
        self.frames = {}          # client id -> the frame the window manager put it in

    def _tops(self):
        if self.stack is not None:
            return list(self.stack)
        clients = sorted(self.windows, key=lambda w: w != self.front)
        return [self.frames.get(w, w) for w in clients]

    def _place(self, w):
        return self.places.get(w, (0, 0, 800, 600))

    def __call__(self, argv, **kw):
        self.calls.append(list(argv))
        done = lambda rc, out="", err="": subprocess.CompletedProcess(argv, rc, out, err)
        if self.no_display:
            return done(1, "", NO_DISPLAY if argv[0] == "xdotool" else "%s: unable to open display ':0'\n" % argv[0])
        if self.fail in (argv[0], argv[1]):
            return done(2)
        if argv[:2] == ["xdotool", "getactivewindow"]:
            if self.on_front:
                self.on_front.pop(0)()
            if self.no_active:
                return done(1, "", "Your windowmanager claims not to support _NET_ACTIVE_WINDOW, so the attempt to "
                                   "query the active window aborted.\nxdo_get_active_window reported an error\n")
            if not self.front:
                return done(1, "", "XGetWindowProperty[_NET_ACTIVE_WINDOW] failed (code=1)\n"
                                   "xdo_get_active_window reported an error\n")
            return done(0, self.front + "\n")
        if argv[:2] == ["xdotool", "search"]:
            want = argv[-1][1:-1].replace("\\.", ".")
            ids = [w for w, k in self.windows.items() if k.lower() == want and w not in self.hidden]
            return done(0, "".join(w + "\n" for w in ids)) if ids else done(1)
        if argv[0] == "xprop":
            if argv[2] not in self.windows:   # a window that closed, as X answers it
                return done(1, "WM_CLASS", "X Error of failed request:  BadWindow (invalid Window parameter)\n"
                                           "  Major opcode of failed request:  20 (X_GetProperty)\n")
            k = self.windows[argv[2]]
            return done(0, 'WM_CLASS(STRING) = "inst", "%s"\n' % k) if k else done(0, "WM_CLASS:  not found.\n")
        if argv[:3] == ["xwininfo", "-root", "-children"]:
            tops = self._tops()
            lines = ["", "xwininfo: Window id: 0x1 (the root window) (has no name)", "",
                     "  Root window id: 0x1 (the root window) (has no name)", "  Parent window id: 0x0 (none)",
                     "     %d child%s:" % (len(tops), "" if len(tops) == 1 else "ren")]
            for t in tops:
                x, y, w, h = self._place(t)
                lines.append('     %#x (has no name): ()  %dx%d+%d+%d  +%d+%d' % (int(t), w, h, x, y, x, y))
            return done(0, "\n".join(lines) + "\n")
        if argv[:2] == ["xwininfo", "-id"]:
            w = str(argv[2])
            if "-stats" in argv and "-tree" in argv and self.on_cover:
                self.on_cover.pop(0)()
            known = w in self.windows or w in self.frames.values() or w in (self.stack or ())
            if not known:
                return done(1, "", "xwininfo: error: No such window with id %#x.\n" % int(w))
            parent = next((f for c, f in self.frames.items() if c == w), None)
            lines = ["", "xwininfo: Window id: %#x (has no name)" % int(w)]
            if "-tree" in argv:
                lines += ["", "  Root window id: %#x (the root window) (has no name)" % self.ROOT,
                          "  Parent window id: %#x (has no name)" % int(parent or self.ROOT), "     0 children."]
            if "-stats" in argv:
                x, y, ww, hh = self._place(w)
                hidden = w in self.hidden or any(f == w and c in self.hidden for c, f in self.frames.items())
                lines += ["", "  Absolute upper-left X:  %d" % x, "  Absolute upper-left Y:  %d" % y,
                          "  Width: %d" % ww, "  Height: %d" % hh,
                          "  Map State: %s" % ("IsUnMapped" if hidden else "IsViewable")]
            return done(0, "\n".join(lines) + "\n")
        raise AssertionError("unexpected %r" % argv)


class AttachTest(unittest.TestCase):
    def boot(self, level="observe", tools=X_TOOLS, env=None, platform="linux", **config):
        self.dir = tempfile.mkdtemp(prefix="ov-attach-")
        self.addCleanup(shutil.rmtree, self.dir, ignore_errors=True)
        self.out = Out()
        which = lambda name: "/usr/bin/" + name if name in tools else None
        self.plugin = Computer(which=which, env={"DISPLAY": ":0"} if env is None else env, platform=platform)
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
        self.assertEqual(caps["attach"], {"apps": ["firefox", "code"], "screen": True, "input": True,
                                          "stream": False, "front_only": True})
        off = self.boot(attach_apps=["firefox"], allow_input=False)[0]["capabilities"]
        self.assertFalse(off["attach"]["input"], "the owner's allow_input: false holds inside an app too")
        self.assertNotIn("attach", self.boot(attach_apps=["firefox"], tools=("xdotool", "xprop"))[0]["capabilities"],
                         "without import there is no picture of one window, so attach is not offered")
        self.assertNotIn("attach", self.boot(attach_apps=["firefox"], env={})[0]["capabilities"])

    def test_attach_sits_beside_what_this_os_allows_and_never_makes_background_work_native(self):
        # main's platform block (DESK-02) is still there with attach on: a covered window is never seen, which is
        # attach's own front_only rule, so background stays limited to a desk or unavailable.
        caps = self.boot(attach_apps=["firefox"])[0]["capabilities"]
        self.assertTrue(caps["attach"]["front_only"])
        self.assertEqual(caps["platform"]["session"], "x11")
        self.assertNotEqual(caps["platform"]["surfaces"]["background"]["status"], "native")

    def test_a_phone_is_presence_only_even_with_apps_named(self):
        # A phone shows presence only (DESK-02): attach_apps on it offers nothing and every attach command is refused.
        caps = self.boot(attach_apps=["firefox"], platform="android")[0]["capabilities"]
        self.assertEqual(set(caps), {"platform"})
        self.assert_nack(self.cmd("screen", {"apps": True}), "unsupported", "phone")
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "unsupported", "phone")
        self.assertEqual(self.x.calls, [], "nothing on the screen was looked at")
        self.assertEqual(self.shots, [])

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

    def test_a_window_over_the_app_gives_no_picture(self):
        # X11 puts whatever lies over a window in its picture: Signal kept above Firefox, even with Firefox focused,
        # would be in Firefox's picture.
        self.boot(attach_apps=["firefox"])
        self.x.stack = ["303", "101", "202"]
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "not_ready", "lies over firefox")
        self.assertEqual(self.shots, [], "nothing is taken while another window lies over it")
        self.x.places = {"303": (900, 0, 200, 200)}   # Signal is kept above, but beside Firefox
        self.assertEqual(self.cmd("screen", {"app": "firefox"})["op"], "ack")
        self.x.places = {}
        self.x.hidden = {"303"}                       # Signal is kept above, but minimized
        self.assertEqual(self.cmd("screen", {"app": "firefox"})["op"], "ack")
        self.assertEqual(self.shots, ["101", "101"])

    def test_a_window_framed_by_the_window_manager_is_covered_by_the_frame_above(self):
        self.boot(attach_apps=["firefox"])
        self.x.frames = {"101": "9101", "202": "9202", "303": "9303"}
        self.x.stack = ["9303", "9101", "9202"]
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "not_ready", "lies over")
        self.x.stack = ["9101", "9303", "9202"]
        self.assertEqual(self.cmd("screen", {"app": "firefox"})["op"], "ack")
        self.assertEqual(self.shots, ["101"])

    def test_a_window_that_comes_over_the_app_while_its_picture_is_taken_sends_nothing(self):
        self.boot(attach_apps=["firefox"])
        self.x.on_cover = [lambda: None, lambda: setattr(self.x, "stack", ["303", "101", "202"])]
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "not_ready", "came over firefox")
        self.assertEqual(self.shots, ["101"], "the picture was taken, and not sent")

    def test_a_display_that_cannot_be_reached_is_an_error_not_not_open(self):
        self.boot(attach_apps=["firefox", "code"])
        self.x.no_display = True
        self.assert_nack(self.cmd("screen", {"apps": True}), "hardware", "could not tell")
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "hardware")
        self.x.no_display = False
        self.x.no_active = True   # a window manager that does not say which window is active
        self.assert_nack(self.cmd("screen", {"apps": True}), "hardware", "could not tell")
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "hardware")
        self.assertEqual(self.shots, [])
        self.x.no_active = False
        self.x.front = ""         # nothing has focus: that is an answer, not a failure
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "not_ready", "not in front")

    def test_a_window_whose_app_cannot_be_read_is_an_error_not_not_open(self):
        # xprop alone fails (the display went away between two looks, a tool that crashed): that is not "another app"
        # in front, so it is never answered as not open or not in front.
        self.boot(attach_apps=["firefox"])
        self.x.fail = "xprop"
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "hardware", "could not find firefox's window")
        self.assertEqual(self.shots, [])
        self.x.fail = None
        # It fails on the look after the picture: an error, and the picture taken is not sent.
        self.x.on_front = [lambda: None, lambda: setattr(self.x, "fail", "xprop")]
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "hardware")
        self.assertEqual(self.shots, ["101"], "the picture was taken, and not sent")
        self.x.fail = None
        # A window that closed while its picture was taken is an answer (X says BadWindow), and nothing is sent.
        self.x.on_front = [lambda: None, lambda: self.x.windows.pop("101")]
        self.assert_nack(self.cmd("screen", {"app": "firefox"}), "not_ready", "nothing was sent")

    def test_the_browser_and_live_views_never_fall_back_to_the_whole_screen(self):
        self.boot("trusted", attach_apps=["firefox"])
        self.assert_nack(self.cmd("screen_stream", {"action": "start", "app": "firefox"}), "unsupported", "not here yet")
        # browser does not read app: main's field check (plan item 13) refuses it before anything is asked or runs, while
        # screen and input read app (input inside one app is test_attach_input.py).
        self.assert_nack(self.cmd("browser", {"action": "read", "app": "firefox"}), "bad_value", "browser does not take app")
        Computer._known_fields("input", {"action": "click", "x": 5, "y": 5, "width": 10, "height": 10, "app": "firefox"})
        Computer._known_fields("screen", {"app": "firefox", "max_width": 640})
        Computer._known_fields("screen", {"apps": True})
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

    def test_xprop_answers_that_are_not_a_window_s_app_are_errors(self):
        ran = lambda rc, out="", err="": (lambda argv, **k: subprocess.CompletedProcess(argv, rc, out, err))
        self.assertEqual(attach.app_of(ran(0, 'WM_CLASS(STRING) = "Navigator", "Firefox"\n'), {}, "1"), "firefox")
        self.assertEqual(attach.app_of(ran(0, 'WM_CLASS(STRING) = "a \\"b\\"", "Code"\n'), {}, "1"), "code")
        self.assertEqual(attach.app_of(ran(0, "WM_CLASS:  not found.\n"), {}, "1"), "", "a window with no class")
        gone = ran(1, "WM_CLASS", "X Error of failed request:  BadWindow (invalid Window parameter)\n")
        self.assertEqual(attach.app_of(gone, {}, "1"), "", "a window that closed")
        # As xprop prints them on this machine: no display, a crash, a signal, an empty or odd answer.
        for bad in (ran(1, "", "xprop:  unable to open display ''\n"), ran(1), ran(2), ran(-9), ran(0),
                    ran(0, "garbage\n"), ran(-9, "WM_CLASS", "BadWindow (invalid Window parameter)\n")):
            with self.assertRaises(attach.AttachError):
                attach.app_of(bad, {}, "1")

    def test_xdotool_getactivewindow_killed_is_an_error_not_nothing_in_front(self):
        ran = lambda rc, err="": (lambda argv, **k: subprocess.CompletedProcess(argv, rc, "", err))
        self.assertEqual(attach.front(ran(1, attach.NO_FOCUS + " (code=1)\n"), {}), "")
        for bad in (ran(-9), ran(2), ran(-15, attach.NO_FOCUS + "\n")):
            with self.assertRaises(attach.AttachError):
                attach.front(bad, {})

    def test_xwininfo_answers_that_cannot_be_read_are_errors(self):
        x = FakeX({"101": "firefox"}, front="101")
        self.assertFalse(attach.covered(x, {}, "101"))
        x.fail = "xwininfo"
        with self.assertRaises(attach.AttachError):
            attach.covered(x, {}, "101")
        x.fail = None

        def short(argv, **k):   # it says two windows and lists one: a name it could not print in one line
            got = x(argv, **k)
            if argv[1:3] == ["-root", "-children"]:
                got.stdout = got.stdout.replace("1 child:", "2 children:")
            return got
        with self.assertRaises(attach.AttachError):
            attach.covered(short, {}, "101")

        def odd(argv, **k):     # a line naming a window without its place
            got = x(argv, **k)
            if argv[1:3] == ["-root", "-children"]:
                got.stdout = got.stdout.replace("  +0+0", "")
            return got
        with self.assertRaises(attach.AttachError):
            attach.covered(odd, {}, "101")

    def test_the_real_xwininfo_answer_is_read(self):
        # Lines as xwininfo prints them under metacity (Xvfb), a frame with a negative place included.
        children = (
            "\nxwininfo: Window id: 0x4f7 (the root window) (has no name)\n\n"
            "  Root window id: 0x4f7 (the root window) (has no name)\n  Parent window id: 0x0 (none)\n"
            "     3 children:\n"
            '     0x20000d "metacity": ("metacity" "Metacity")  1x1+-200+-200  +-200+-200\n'
            "     0x2000fa (has no name): ()  252x289+24+27  +24+27\n"
            "     0x200148 (has no name): ()  352x389+-26+-23  +-26+-23\n")
        me = ("\nxwininfo: Window id: 0x40000a \"xclock\"\n\n  Root window id: 0x4f7 (the root window) (has no name)\n"
              "  Parent window id: 0x200148 (has no name)\n     0 children.\n\n  Absolute upper-left X:  0\n"
              "  Absolute upper-left Y:  37\n  Width: 300\n  Height: 300\n  Map State: IsViewable\n")
        frame = "\n  Root window id: 0x4f7 (the root window) (has no name)\n  Parent window id: 0x4f7 (the root window)\n"
        shown = {"0x2000fa": "IsViewable"}

        def run(argv, **k):
            ok = lambda out: subprocess.CompletedProcess(argv, 0, out, "")
            if argv[1:3] == ["-root", "-children"]:
                return ok(children)
            if argv[2] == "4194314":
                return ok(me)
            if argv[2] == str(0x200148):
                return ok(frame)
            return ok("  Map State: %s\n" % shown["0x2000fa"])
        self.assertTrue(attach.covered(run, {}, "4194314"), "xeyes' frame above lies over xclock")
        shown["0x2000fa"] = "IsUnMapped"
        self.assertFalse(attach.covered(run, {}, "4194314"), "a minimized window lies over nothing")


if __name__ == "__main__":
    unittest.main()
