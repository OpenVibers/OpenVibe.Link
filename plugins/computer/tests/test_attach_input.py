"""Mouse and keyboard inside one app the person has open (plan 129, attach): the step stays inside that app's window,
is approved at ask like any input, and the attach capability says the machine allows it."""
import io
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer import attach  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_attach import NO_DISPLAY, X_TOOLS, FakeX  # noqa: E402
from test_computer import Out, reply  # noqa: E402

CLICK = {"action": "click", "x": 100, "y": 75, "width": 200, "height": 150}   # the middle of a 200x150 picture
BOX = {"101": (100, 50, 400, 300)}                                            # where firefox's window is on the screen


class FakeInputX(FakeX):
    """The same X11 session with a mouse pointer, and the pointer lookup answered as xdotool prints it."""

    def __init__(self, windows, front, mouse=(150, 100), screen=(800, 600)):
        super().__init__(windows, front)
        self.mouse = mouse      # None: the lookup fails
        self.screen = screen    # None: the lookup fails

    def __call__(self, argv, **kw):
        if argv[:2] not in (["xdotool", "getmouselocation"], ["xdotool", "getdisplaygeometry"]):
            return super().__call__(argv, **kw)
        self.calls.append(list(argv))
        done = lambda rc, out="", err="": subprocess.CompletedProcess(argv, rc, out, err)
        if self.no_display:
            return done(1, "", NO_DISPLAY)
        if self.fail in (argv[0], argv[1]):
            return done(2)
        if argv[1] == "getdisplaygeometry":
            return done(1, "", "xdotool: no screen\n") if self.screen is None else done(0, "%d %d\n" % self.screen)
        if self.mouse is None:
            return done(1, "", "xdotool: could not read the pointer\n")
        return done(0, "x:%d y:%d screen:0 window:1\n" % self.mouse, "")


class Proc:
    returncode = 0
    pid = 1

    def communicate(self, timeout=None):
        return b"", b""


class AttachInputTest(unittest.TestCase):
    def boot(self, level="trusted", tools=X_TOOLS, env=None, platform="linux", **config):
        self.dir = tempfile.mkdtemp(prefix="ov-attach-input-")
        self.addCleanup(shutil.rmtree, self.dir, ignore_errors=True)
        self.out = Out()
        self.argvs = []

        def popen(argv, **kw):
            self.argvs.append(list(argv))
            return Proc()

        which = lambda name: "/usr/bin/" + name if name in tools else None
        self.plugin = Computer(which=which, popen=popen, env={"DISPLAY": ":0"} if env is None else env, platform=platform)
        self.x = FakeInputX({"101": "firefox", "202": "Code", "303": "Signal"}, front="101")
        self.plugin.attach_run = self.x
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        # person_quiet_ms 0: the person-first wait is test_person_first's; here it would read a real display's idle time.
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [self.dir], "notify": False,
                                                    "person_quiet_ms": 0, "desk_dir": os.path.join(self.dir, "desks"),
                                                    "browser_profile": os.path.join(self.dir, "browser"), **config}})
        self.n = 0
        return self.out.msgs()

    def cmd(self, kind, value):
        self.n += 1
        cid = "i%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        return cid

    def input(self, value):
        return reply(self.out, self.cmd("input", value))

    def ask(self, value):
        """The command at ask, and the approval event it waits on."""
        cid = self.cmd("input", value)
        return cid, self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)

    def assert_nack(self, r, code, words=""):
        self.assertEqual(r["op"], "nack", r)
        self.assertEqual(r["fault_code"], code, r)
        self.assertIn(words, r.get("message", ""))

    # ---- what the machine says it allows --------------------------------------------------------------------------
    def test_the_attach_capability_reports_input_only_where_the_machine_allows_mouse_and_keyboard(self):
        caps = self.boot(attach_apps=["firefox"])[0]["capabilities"]
        self.assertEqual(caps["attach"], {"apps": ["firefox"], "screen": True, "input": True, "stream": False,
                                          "front_only": True})
        self.assertFalse(self.boot(attach_apps=["firefox"], allow_input=False)[0]["capabilities"]["attach"]["input"],
                         "the owner's allow_input: false holds inside an app too")
        self.assertNotIn("attach", self.boot(attach_apps=["firefox"], tools=("xdotool", "xprop", "xwininfo"))[0]["capabilities"])
        self.assertNotIn("attach", self.boot(attach_apps=[])[0]["capabilities"], "off by default")

    # ---- a step stays inside the window ---------------------------------------------------------------------------
    def test_a_click_inside_one_app_lands_inside_that_window_and_nowhere_else(self):
        self.boot(attach_apps=["firefox"])
        self.x.places = dict(BOX)
        r = self.input(dict(CLICK, app="Firefox"))
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.argvs, [["xdotool", "mousemove", "300", "200", "click", "1"]])
        self.assertEqual((r["data"]["x"], r["data"]["y"]), (300, 200))
        self.assertEqual(r["data"]["window"], {"x": 100, "y": 50, "width": 400, "height": 300})
        self.assertEqual(r["data"]["app"], "firefox")
        self.assertEqual(r["data"]["watching"], {"surface": "app", "label": "firefox", "detail": "an app you have open"})
        # The last pixel of the picture is the last pixel of the window, never past it.
        r = self.input({"app": "firefox", "action": "right_click", "x": 199, "y": 149, "width": 200, "height": 150})
        self.assertEqual(self.argvs[-1], ["xdotool", "mousemove", "498", "348", "click", "3"])

    def test_a_point_outside_the_picture_of_the_window_is_refused_before_anything_runs(self):
        self.boot("ask", attach_apps=["firefox"])
        for v in ({"x": 200, "y": 10, "width": 200, "height": 150}, {"x": 10, "y": 150, "width": 200, "height": 150},
                  {"x": 10, "y": 10}):
            self.assert_nack(self.input(dict(v, app="firefox", action="click")), "bad_value")
        self.assertEqual(self.argvs, [], "nothing touched the screen")
        self.assertEqual(self.x.calls, [], "the screen was not even looked at")
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval"], "nobody was asked")

    def test_typing_a_key_and_a_scroll_without_a_point_need_the_pointer_inside_the_window(self):
        self.boot(attach_apps=["firefox"])
        self.x.places = dict(BOX)
        self.x.mouse = (150, 100)
        r = self.input({"app": "firefox", "action": "type", "text": "hello"})
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.argvs[-1], ["xdotool", "type", "--delay", "12", "--", "hello"])
        self.assertEqual(self.input({"app": "firefox", "action": "key", "keys": "ctrl+s"})["op"], "ack")
        self.assertEqual(self.argvs[-1], ["xdotool", "key", "--", "ctrl+s"])
        self.assertEqual(self.input({"app": "firefox", "action": "scroll", "dy": -3})["op"], "ack")
        self.assertEqual(self.argvs[-1], ["xdotool", "click", "--repeat", "3", "4"])
        # One pixel outside the window's left edge: the keys and the scroll would land on whatever is there.
        self.x.mouse = (99, 100)
        self.assert_nack(self.input({"app": "firefox", "action": "type", "text": "hello"}), "not_ready", "pointer is outside")
        self.assert_nack(self.input({"app": "firefox", "action": "key", "keys": "ctrl+s"}), "not_ready", "pointer is outside")
        self.assert_nack(self.input({"app": "firefox", "action": "scroll", "dy": -3}), "not_ready", "pointer is outside")
        self.assertEqual(len(self.argvs), 3, "nothing ran for a refused step")
        # A scroll with a point inside the window moves there first, wherever the pointer was.
        self.x.mouse = (0, 0)
        r = self.input({"app": "firefox", "action": "scroll", "dy": 2, "x": 10, "y": 10, "width": 200, "height": 150})
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.argvs[-1], ["xdotool", "mousemove", "120", "70", "click", "--repeat", "2", "5"])

    def test_typing_inside_an_app_never_reaches_the_agents_browser_sign_in_on_that_screen(self):
        # Plan 315 on main: keys typed with xdotool on the person's own screen are refused while the agent's browser
        # shown there has the focus in a sign-in field, as the keys may reach it. Inside one app they are that screen's
        # keys too, so they get the same check before any goes; keys that type no words still go, and a headless
        # browser (no window the keys could reach) is not asked.
        from test_desk import SignInWindowBrowser
        self.boot(attach_apps=["firefox"])
        self.x.places = dict(BOX)
        self.x.mouse = (150, 100)
        self.plugin.browser = SignInWindowBrowser("chromium", "/p", False)
        for value in ({"action": "type", "text": "hunter2"}, {"action": "key", "keys": "a"},
                      {"action": "key", "keys": "ctrl+v"}):
            self.assert_nack(self.input(dict(value, app="firefox")), "not_allowed", "sign-in field")
        self.assertEqual(self.argvs, [], "nothing typed while the agent's browser has the focus in a sign-in field")
        self.assertIn("S-other", self.plugin.browser.asked, "every page of that browser is asked")
        self.assertEqual(self.input({"app": "firefox", "action": "key", "keys": "Return"})["op"], "ack")
        self.assertEqual(self.input(dict(CLICK, app="firefox"))["op"], "ack", "a click types no words")
        self.assertEqual(len(self.argvs), 2)
        self.plugin.browser = SignInWindowBrowser("chromium", "/p", True)
        self.assertEqual(self.input({"app": "firefox", "action": "type", "text": "hello"})["op"], "ack")
        self.assertEqual(self.argvs[-1], ["xdotool", "type", "--delay", "12", "--", "hello"])

    def test_nothing_acts_unless_the_app_is_the_front_window_with_nothing_over_it(self):
        self.boot(attach_apps=["firefox", "code", "gimp"])
        click = lambda app: self.input({"app": app, "action": "click", "x": 1, "y": 1, "width": 800, "height": 600})
        self.assert_nack(click("code"), "not_ready", "open but not in front")
        self.assert_nack(click("gimp"), "not_ready", "gimp is not open")
        self.x.stack = ["303", "101", "202"]   # Signal kept above Firefox, even with Firefox in front
        self.assert_nack(click("firefox"), "not_ready", "lies over firefox")
        self.x.stack = None
        self.x.front = ""
        self.assert_nack(click("firefox"), "not_ready", "not in front")
        self.assertEqual(self.argvs, [], "nothing touched the screen")

    def test_the_point_is_measured_again_when_the_step_runs_so_it_stays_inside_the_window(self):
        self.boot(attach_apps=["firefox"])
        self.x.places = dict(BOX)
        # The window moves after the step was checked and before it runs: the point follows the window, not the screen.
        self.x.on_front = [lambda: None, lambda: self.x.places.update({"101": (500, 400, 200, 100)})]
        r = self.input(dict(CLICK, app="firefox"))
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.argvs, [["xdotool", "mousemove", "600", "450", "click", "1"]])
        self.assertEqual(r["data"]["window"], {"x": 500, "y": 400, "width": 200, "height": 100})

    def test_a_point_in_a_part_of_the_window_that_is_off_the_screen_is_refused(self):
        # X holds the pointer at the screen's edge: a point in the part of the window that hangs off it would land
        # somewhere else, so it is refused instead of clamped.
        self.boot(attach_apps=["firefox"])
        self.x.places = {"101": (-100, 50, 400, 300)}
        self.assert_nack(self.input({"app": "firefox", "action": "click", "x": 10, "y": 75, "width": 200, "height": 150}),
                         "not_ready", "off the screen")
        self.assertEqual(self.argvs, [], "nothing touched the screen")
        r = self.input({"app": "firefox", "action": "click", "x": 150, "y": 75, "width": 200, "height": 150})
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.argvs, [["xdotool", "mousemove", "200", "200", "click", "1"]])
        self.x.screen = None   # the screen size cannot be read: an error, never a click
        self.assert_nack(self.input({"app": "firefox", "action": "click", "x": 150, "y": 75, "width": 200, "height": 150}),
                         "hardware", "screen size")
        self.assertEqual(len(self.argvs), 1)

    def test_a_yes_for_one_app_never_reaches_another_app_or_the_rest_of_the_screen(self):
        self.boot(attach_apps=["firefox"])
        self.assert_nack(self.input({"app": "signal", "action": "click", "x": 1, "y": 1, "width": 800, "height": 600}),
                         "not_allowed", "signal")
        self.assertEqual(self.x.calls, [], "an app the person did not name is not even looked at")
        for extra, code, words in (({"desk": "private"}, "bad_value", "takes no desk"),
                                    ({"target": "Save"}, "unsupported", "target is not offered"),
                                    ({"receipt": True}, "unsupported", "receipt is not offered"),
                                    ({"seq": 3}, "bad_value", "seq names a picture of a desk")):
            self.assert_nack(self.input(dict(CLICK, app="firefox", **extra)), code, words)
        self.assert_nack(self.input({"app": "fire.*", "action": "click", "x": 1, "y": 1, "width": 8, "height": 6}), "bad_value")
        self.assertEqual(self.argvs, [], "nothing touched the screen")

    def test_a_lookup_that_fails_is_an_error_not_a_click_somewhere(self):
        self.boot(attach_apps=["firefox"])
        self.x.no_display = True
        self.assert_nack(self.input(dict(CLICK, app="firefox")), "hardware", "could not find")
        self.x.no_display = False
        self.x.mouse = None
        self.assert_nack(self.input({"app": "firefox", "action": "type", "text": "hi"}), "hardware", "pointer")
        self.assertEqual(self.argvs, [], "nothing touched the screen")

    # ---- the person's yes --------------------------------------------------------------------------------------------
    def test_observe_refuses_it_before_the_screen_is_looked_at(self):
        self.boot("observe", attach_apps=["firefox"])
        self.assert_nack(self.input(dict(CLICK, app="firefox")), "not_allowed")
        self.assertEqual((self.x.calls, self.argvs), ([], []))

    def test_at_ask_the_person_approves_each_step_before_anything_touches_the_screen(self):
        self.boot("ask", attach_apps=["firefox"])
        self.x.places = dict(BOX)
        cid, ev = self.ask(dict(CLICK, app="firefox"))
        self.assertEqual((ev["kind"], ev["summary"]), ("input", "click at 100, 75 of a 200×150 picture of its window in firefox"))
        self.assertEqual(self.argvs, [], "nothing touches the screen before the person approves")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")
        self.assertEqual(self.argvs, [], "a denied step never runs")
        cid, ev = self.ask({"app": "firefox", "action": "type", "text": "hello there"})
        self.assertEqual(ev["summary"], "type 11 characters in firefox: 'hello there'")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        r = reply(self.out, cid)
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.argvs, [["xdotool", "type", "--delay", "12", "--", "hello there"]])

    def test_a_yes_taken_back_while_the_step_waited_stops_it(self):
        self.boot("ask", attach_apps=["firefox"])
        self.x.places = dict(BOX)
        cid, _ = self.ask(dict(CLICK, app="firefox"))
        self.plugin.attach_apps = ()
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        self.assert_nack(reply(self.out, cid), "not_allowed", "attach_apps")
        self.assertEqual(self.argvs, [], "nothing touched the screen")

    def test_a_step_that_cannot_run_is_refused_before_the_person_is_asked(self):
        self.boot("ask", attach_apps=["firefox"])
        self.x.front = "303"   # Signal is in front
        self.assert_nack(self.input(dict(CLICK, app="firefox")), "not_ready", "not in front")
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval"], "nobody was asked")

    # ---- copilot: one more yes, never one less ------------------------------------------------------------------------
    def test_a_copilot_step_inside_an_app_waits_in_words_for_the_person_to_accept_it(self):
        self.boot(attach_apps=["firefox"])
        self.x.places = dict(BOX)
        cid, ev = self.ask(dict(CLICK, app="firefox", copilot=True))
        self.assertEqual((ev["copilot"], ev["summary"], ev["editable"]), (True, "Click at 100, 75 in firefox", False))
        self.assertIn("not outlined", ev["outline"])
        self.assertEqual(self.argvs, [], "nothing runs before the person answers")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        r = reply(self.out, cid)
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.argvs, [["xdotool", "mousemove", "300", "200", "click", "1"]])
        # A skipped step drove nothing (each answer on a machine of its own: an approval is never taken while the
        # agent drove the mouse or keyboard, nor for 2 s after).
        self.boot(attach_apps=["firefox"])
        self.x.places = dict(BOX)
        cid, _ = self.ask(dict(CLICK, app="firefox", copilot=True))
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["data"]["skipped"], True)
        self.assertEqual(self.argvs, [], "a skipped step drove nothing")
        # The person's own text instead of the agent's, typed inside the same app.
        self.boot(attach_apps=["firefox"])
        self.x.places = dict(BOX)
        cid, ev = self.ask({"app": "firefox", "action": "type", "text": "hello", "copilot": True})
        self.assertEqual((ev["summary"], ev["editable"]), ("Type 'hello' into the focused field in firefox", True))
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False, "edit": {"text": "-goodbye"}})
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["data"]["edited"]), ("ack", True), r)
        self.assertEqual(self.argvs, [["xdotool", "type", "--delay", "12", "--", "-goodbye"]])

    def test_the_owners_copilot_holds_a_step_inside_an_app_too(self):
        self.boot(copilot=True, attach_apps=["firefox"])
        self.x.places = dict(BOX)
        cid, ev = self.ask(dict(CLICK, app="firefox", copilot=False))
        self.assertTrue(ev["copilot"], "a command cannot turn the owner's copilot off")
        self.assertEqual(self.argvs, [])


class AttachInputHelpersTest(unittest.TestCase):
    def test_the_pointer_and_the_window_box_are_read_as_the_tools_print_them(self):
        ran = lambda rc, out="", err="": (lambda argv, **k: subprocess.CompletedProcess(argv, rc, out, err))
        self.assertEqual(attach.pointer(ran(0, "x:12 y:-34 screen:0 window:56\n"), {}), (12, -34))
        for bad in (ran(1, "", "xdotool: no mouse\n"), ran(2), ran(0, "garbage\n"), ran(-9, "x:1 y:2\n"), ran(0, "")):
            with self.assertRaises(attach.AttachError, msg=repr(bad)):
                attach.pointer(bad, {})
        self.assertEqual(attach.screen(ran(0, "1280 800\n"), {}), (1280, 800))
        for bad in (ran(1, "", "xdotool: no screen\n"), ran(2), ran(0, "1280\n"), ran(0, "1280 x\n"), ran(0, "")):
            with self.assertRaises(attach.AttachError, msg=repr(bad)):
                attach.screen(bad, {})
        x = FakeX({"101": "firefox"}, front="101")
        x.places = {"101": (10, 20, 300, 200)}
        self.assertEqual(attach.box(x, {}, "101"), {"x": 10, "y": 20, "width": 300, "height": 200, "viewable": True})
        x.hidden = {"101"}
        self.assertFalse(attach.box(x, {}, "101")["viewable"])
        x.fail = "xwininfo"
        with self.assertRaises(attach.AttachError):
            attach.box(x, {}, "101")

    def test_a_window_whose_place_cannot_be_read_is_an_error_not_a_box(self):
        lines = ("\nxwininfo: Window id: 0x40000a\n\n  Root window id: 0x4f7 (the root window) (has no name)\n"
                 "  Parent window id: 0x200148 (has no name)\n     0 children.\n\n  Absolute upper-left X:  0\n"
                 "  Absolute upper-left Y:  37\n  Width: 300\n  Map State: IsViewable\n")
        ran = lambda argv, **k: subprocess.CompletedProcess(argv, 0, lines, "")
        with self.assertRaises(attach.AttachError):
            attach.box(ran, {}, "4194314")


if __name__ == "__main__":
    unittest.main()
