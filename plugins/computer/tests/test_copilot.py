"""Copilot (Link automations step 2, 2026-12-10): the agent proposes each step, outlined on the screen and said in plain
words; the person accepts, edits or skips it. Copilot is one more yes in front of a step, never a way around the level."""
import io
import os
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer, _parse_dialog  # noqa: E402
from openvibe_computer import copilot  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_browser import PUBLIC, FakeBrowser  # noqa: E402
from test_computer import FakePrompt, Out, reply  # noqa: E402

SKIPPED = {"done": False, "skipped": True, "reason": "the person skipped this step"}


class FakeOutline:
    """An outline that records where it was drawn and when it was taken down."""

    def __init__(self, made, display, box):
        self.display, self.box = display, box
        self.shown = self.removed = False
        made.append(self)

    def show(self):
        self.shown = True
        return self

    def remove(self):
        self.removed = True


class Proc:
    returncode = 0
    pid = 1

    def communicate(self, timeout=None):
        return b"", b""


def event(out, cid, name="approval"):
    return out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == name and m.get("id") == cid)


class CopilotTest(unittest.TestCase):
    def boot(self, level, platform="linux", tool="xdotool", size=(2560, 1440), env=None, **config):
        self.argvs = []
        self.outlines = []

        def popen(argv, **kw):
            if argv[0] in ("notify-send", "osascript"):
                p = FakePrompt(argv)
                self.prompts.append(p)
                return p
            self.argvs.append(argv)
            return Proc()

        self.prompts = []
        self.dir = tempfile.mkdtemp(prefix="ov-copilot-")
        self.addCleanup(lambda: __import__("shutil").rmtree(self.dir, ignore_errors=True))
        self.out = Out()
        if env is None:
            env = {"DISPLAY": ":0"} if platform == "linux" else {}
        self.plugin = Computer(which=lambda n: "/usr/bin/" + n if n == tool else None, popen=popen, env=env,
                               platform=platform, screen_size=lambda t: size,
                               outline_factory=lambda display, box: FakeOutline(self.outlines, display, box))
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        # person_quiet_ms 0: the person-first wait is test_person_first's; here it would read a real display's idle time.
        cfg = {"level": level, "roots": [self.dir], "notify": False, "person_quiet_ms": 0, **config}
        self.rt.dispatch({"op": "hello", "config": cfg})
        self.n = 0
        return self.out.msgs()

    def cmd(self, kind, value, deadline_ms=30000):
        self.n += 1
        cid = "p%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": deadline_ms})
        return cid

    def propose(self, value, kind="input"):
        cid = self.cmd(kind, dict(value, copilot=True))
        return cid, event(self.out, cid)

    # ---- the mode rules --------------------------------------------------------------------------------------------
    def test_copilot_never_raises_the_level(self):
        self.boot("observe")
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 10, "y": 10, "copilot": True}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), "observe refuses a proposal like any act")
        self.boot("observe", copilot=True)
        r = reply(self.out, self.cmd("input", {"action": "type", "text": "hi"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), "and the owner's copilot does not lift it")
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval"], "nothing was proposed")
        self.assertEqual((self.argvs, self.outlines), ([], []), "nothing touched the screen")

    def test_a_stop_latch_refuses_a_proposal(self):
        self.boot("full")
        self.rt.estopped = True
        r = reply(self.out, self.cmd("input", {"action": "key", "keys": "Return", "copilot": True}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "local_stop"))

    def test_copilot_works_at_ask_trusted_and_full(self):
        for level in ("ask", "trusted", "full"):
            self.boot(level)
            cid, ev = self.propose({"action": "key", "keys": "ctrl+s"})
            self.assertEqual((ev["kind"], ev["summary"], ev["copilot"], ev["editable"]), ("input", "Press ctrl+s", True, False), level)
            self.assertEqual(self.argvs, [], "%s: nothing runs before the person answers" % level)
            self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
            self.assertEqual(reply(self.out, cid)["data"], {"done": True, "action": "key"}, level)
            self.assertEqual(self.argvs, [["xdotool", "key", "--", "ctrl+s"]], level)

    def test_without_copilot_trusted_acts_at_once(self):
        self.boot("trusted")
        r = reply(self.out, self.cmd("input", {"action": "key", "keys": "ctrl+s"}))
        self.assertEqual(r["data"], {"done": True, "action": "key"})
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval"])

    def test_the_owners_copilot_cannot_be_turned_off_by_a_command(self):
        self.boot("trusted", copilot=True)
        cid = self.cmd("input", {"action": "key", "keys": "Return", "copilot": False})
        ev = event(self.out, cid)
        self.assertTrue(ev["copilot"])
        self.assertEqual(self.argvs, [])

    def test_copilot_is_a_boolean(self):
        self.boot("trusted")
        r = reply(self.out, self.cmd("input", {"action": "key", "keys": "Return", "copilot": "yes"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"))
        msgs = self.boot("trusted", copilot="always")
        self.assertEqual(msgs[-1]["op"], "fault")

    def test_a_proposal_checks_the_step_before_it_is_shown(self):
        self.boot("trusted")
        r = reply(self.out, self.cmd("input", {"action": "key", "keys": "ctrl+s; rm -rf ~", "copilot": True}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"))
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval"])

    def test_a_desk_host_for_other_people_has_nobody_to_propose_to(self):
        with mock.patch("os.geteuid", return_value=0, create=True):
            msgs = self.boot("trusted", desk_isolation="sandbox", copilot=True)
        self.assertEqual(msgs[-1]["op"], "fault")
        self.assertIn("copilot", msgs[-1]["message"])

    # ---- the proposal: the outline and the words -------------------------------------------------------------------
    def test_a_click_is_outlined_where_it_will_land(self):
        self.boot("trusted")
        cid, ev = self.propose({"action": "click", "x": 640, "y": 360, "width": 1280, "height": 720})
        self.assertEqual(ev["summary"], "Click at 1280, 720 (outlined on the screen)")
        self.assertNotIn("outline", ev)
        [o] = self.outlines
        self.assertEqual((o.display, o.box, o.shown), (":0", (1262, 702, 36, 36), True),
                         "a square around the point, scaled to the real screen as input scales x and y")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        self.assertEqual(reply(self.out, cid)["data"], {"done": True, "action": "click", "x": 1280, "y": 720},
                         "accepted: the normal answer")
        self.assertTrue(o.removed, "the outline goes away when answered")
        self.assertEqual(self.argvs, [["xdotool", "mousemove", "--sync", "1280", "720", "click", "1"]])

    def test_a_click_by_words_is_found_once_and_lands_where_it_was_shown(self):
        self.boot("trusted")
        found = {"width": 1280, "height": 720, "query": "Save",
                 "matches": [{"text": "Save", "x": 600, "y": 340, "w": 80, "h": 40, "cx": 640, "cy": 360, "score": 1.0}]}
        with mock.patch.object(self.plugin, "_find_on_screen", return_value=found) as find, \
                mock.patch.object(self.plugin, "_screen_tool", return_value=("import", None)):
            cid, ev = self.propose({"action": "click", "target": "Save"})
            self.assertEqual(ev["summary"], "Click 'Save' (outlined on the screen)")
            self.assertEqual(self.outlines[0].box, (1200, 680, 160, 80), "the word's own box, on the real screen")
            self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
            r = reply(self.out, cid)
        self.assertEqual(find.call_count, 1, "the screen is read for the proposal, not again after it was accepted")
        self.assertEqual(r["data"], {"done": True, "action": "click", "x": 1280, "y": 720,
                                     "target": {"text": "Save", "box": [600, 340, 80, 40], "width": 1280, "height": 720}})
        self.assertEqual(self.argvs, [["xdotool", "mousemove", "--sync", "1280", "720", "click", "1"]])

    def test_words_that_are_not_on_the_screen_are_never_proposed(self):
        self.boot("trusted")
        with mock.patch.object(self.plugin, "_find_on_screen", return_value={"width": 10, "height": 10, "matches": []}), \
                mock.patch.object(self.plugin, "_screen_tool", return_value=("import", None)):
            r = reply(self.out, self.cmd("input", {"action": "click", "target": "Nowhere", "copilot": True}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"))
        self.assertEqual(self.plugin.proposals, {})

    def test_the_words(self):
        self.boot("trusted")
        cases = [({"action": "type", "text": "hello"}, "Type 'hello' into the focused field", True),
                 ({"action": "key", "keys": "ctrl+s"}, "Press ctrl+s", False),
                 ({"action": "scroll", "dy": 3}, "Scroll down 3", False),
                 ({"action": "double_click", "x": 5, "y": 6}, "Double-click at 5, 6 (outlined on the screen)", False),
                 ({"action": "right_click", "x": 5, "y": 6}, "Right-click at 5, 6 (outlined on the screen)", False),
                 ({"action": "move", "x": 5, "y": 6}, "Move the mouse to 5, 6 (outlined on the screen)", False)]
        for value, words, editable in cases:
            cid, ev = self.propose(value)
            self.assertEqual((ev["summary"], ev["editable"]), (words, editable))
            self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
            reply(self.out, cid)
        long = "x" * 300
        cid, ev = self.propose({"action": "type", "text": long})
        self.assertIn("300 characters", ev["summary"])
        self.assertNotIn(long, ev["summary"])

    # ---- the three answers -----------------------------------------------------------------------------------------
    def test_skip_is_not_an_error(self):
        for level in ("ask", "trusted"):
            self.boot(level)
            cid, _ = self.propose({"action": "click", "x": 10, "y": 10})
            self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
            r = reply(self.out, cid)
            self.assertEqual((r["op"], r["data"]), ("ack", SKIPPED), level)
            done = event(self.out, cid, "approval_done")
            self.assertEqual((done["approved"], done["reason"]), (False, "skipped"))
            self.assertEqual(self.argvs, [], "a skipped step never runs")
            self.assertTrue(self.outlines[0].removed)

    def test_edit_types_the_persons_text(self):
        self.boot("ask")
        cid, ev = self.propose({"action": "type", "text": "hello"})
        self.assertTrue(ev["editable"])
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False, "edit": {"text": "-goodbye"}})
        r = reply(self.out, cid)
        self.assertEqual(r["data"], {"done": True, "action": "type", "edited": True}, "the edited step's answer, marked")
        self.assertEqual(self.argvs, [["xdotool", "type", "--delay", "12", "--", "-goodbye"]], "only the person's text")
        done = event(self.out, cid, "approval_done")
        self.assertEqual((done["approved"], done.get("edited")), (True, True))

    def test_an_edit_is_checked_like_the_step(self):
        self.boot("trusted")
        for bad in ("", "x" * 2001, "a\x00b"):
            cid, _ = self.propose({"action": "type", "text": "hello"})
            self.rt.dispatch({"op": "approval", "id": cid, "approved": False, "edit": {"text": bad}})
            r = reply(self.out, cid)
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), repr(bad[:10]))
        self.assertEqual(self.argvs, [])

    def test_an_edit_to_a_step_without_text_is_a_skip(self):
        self.boot("trusted")
        cid, ev = self.propose({"action": "click", "x": 10, "y": 10})
        self.assertFalse(ev["editable"])
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False, "edit": {"text": "anything"}})
        self.assertEqual(reply(self.out, cid)["data"], SKIPPED)
        self.assertEqual(self.argvs, [])

    def test_an_edit_never_approves_a_plain_request(self):
        self.boot("ask")
        cid = self.cmd("input", {"action": "type", "text": "hello"})   # an ordinary approval, not a proposal
        event(self.out, cid)
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False, "edit": {"text": "other"}})
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"))
        self.assertEqual(self.argvs, [])

    def test_the_notification_says_accept_and_skip(self):
        self.boot("trusted", notify=True)
        self.plugin.which = lambda name: "/usr/bin/" + name
        self.plugin.notify_actions = True
        cid, _ = self.propose({"action": "type", "text": "hi"})
        argv = self.prompts[0].argv
        self.assertIn("--action=approve=Accept", argv)
        self.assertIn("--action=deny=Skip", argv)
        self.assertEqual(argv[-2], "OpenVibe: your agent proposes a step")
        self.assertIn("openvibe-link edit %s" % cid, argv[-1])
        self.prompts[0].answer("deny\n")
        self.assertEqual(reply(self.out, cid)["data"], SKIPPED)
        self.assertEqual(_parse_dialog("button returned:Accept, gave up:false"), True)
        self.assertEqual(_parse_dialog("button returned:Skip, gave up:false"), False)

    # ---- expiry and stop -------------------------------------------------------------------------------------------
    def test_an_unanswered_proposal_expires_as_approvals_do(self):
        self.boot("trusted", approval_timeout_s=10)
        cid, ev = self.propose({"action": "click", "x": 10, "y": 10})
        self.assertLessEqual(ev["expires_s"], 10)
        with mock.patch.object(self.plugin, "clock", return_value=time.monotonic() + 11):
            self.plugin.poll()
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"], r["message"]), ("nack", "not_allowed", "nobody answered on the machine in time"))
        done = event(self.out, cid, "approval_done")
        self.assertEqual(done["reason"], "expired")
        self.assertTrue(self.outlines[0].removed, "the outline goes away at expiry")
        self.assertEqual(self.plugin.proposals, {})
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        self.assertEqual(self.argvs, [], "a late answer runs nothing")

    def test_stop_denies_a_waiting_proposal_and_takes_its_outline_down(self):
        self.boot("trusted")
        cid, _ = self.propose({"action": "click", "x": 10, "y": 10})
        self.rt.dispatch({"op": "stop"})
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "local_stop"))
        self.assertTrue(self.outlines[0].removed)
        self.assertEqual((self.plugin.proposals, self.plugin.pending), ({}, {}))
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        self.assertEqual(self.argvs, [], "an answer after the stop runs nothing")

    def test_stop_while_a_proposal_is_prepared(self):
        self.boot("trusted")
        reading, release = threading.Event(), threading.Event()

        def slow_find(*a, **kw):
            reading.set()
            release.wait(10)
            return {"width": 100, "height": 100, "matches": [{"text": "Go", "x": 1, "y": 1, "w": 5, "h": 5, "cx": 3, "cy": 3, "score": 1}]}
        with mock.patch.object(self.plugin, "_find_on_screen", side_effect=slow_find), \
                mock.patch.object(self.plugin, "_screen_tool", return_value=("import", None)):
            cid = self.cmd("input", {"action": "click", "target": "Go", "copilot": True})
            self.assertTrue(reading.wait(5))
            self.plugin.stop()
            r = reply(self.out, cid)
            release.set()
            time.sleep(0.2)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "local_stop"))
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval" and m.get("id") == cid],
                         "a proposal stopped while it was prepared is never shown")
        self.assertTrue(all(o.removed for o in self.outlines), "and leaves no outline behind")
        self.assertEqual([m for m in self.out.msgs() if m.get("id") == cid and m.get("op") in ("ack", "nack")], [r],
                         "its command is answered once")

    def test_waiting_proposals_count_against_the_limit(self):
        self.boot("trusted")
        for _ in range(8):
            self.propose({"action": "key", "keys": "a"})
        r = reply(self.out, self.cmd("input", {"action": "key", "keys": "a", "copilot": True}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))

    def test_a_plain_request_never_replaces_a_proposal_being_prepared(self):
        self.boot("ask")
        reading, release = threading.Event(), threading.Event()

        def slow_find(*a, **kw):
            reading.set()
            release.wait(10)
            return {"width": 100, "height": 100, "matches": [{"text": "Go", "x": 1, "y": 1, "w": 5, "h": 5, "cx": 3, "cy": 3, "score": 1}]}
        with mock.patch.object(self.plugin, "_find_on_screen", side_effect=slow_find), \
                mock.patch.object(self.plugin, "_screen_tool", return_value=("import", None)):
            self.rt.dispatch({"op": "command", "id": "same", "kind": "input", "deadline_ms": 30000,
                              "value": {"action": "click", "target": "Go", "copilot": True}})
            self.assertTrue(reading.wait(5))
            self.rt.dispatch({"op": "command", "id": "same", "kind": "input", "deadline_ms": 30000,
                              "value": {"action": "key", "keys": "Return"}})
            r = reply(self.out, "same")
            release.set()
            ev = event(self.out, "same")
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.assertEqual(ev["summary"], "Click 'Go' (outlined on the screen)", "the proposal is what waits")

    def test_an_accept_while_the_agent_drives_is_not_taken(self):
        self.boot("trusted")
        cid, _ = self.propose({"action": "key", "keys": "a"})
        self.plugin.input_busy = 1
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.plugin.input_busy = 0
        self.assertEqual(self.argvs, [])

    # ---- no outline: said in the answer, never a failure -----------------------------------------------------------
    def test_no_x11_display_skips_the_outline_and_says_so(self):
        self.boot("trusted", platform="darwin", tool="cliclick", size=(1440, 900))
        cid, ev = self.propose({"action": "click", "x": 640, "y": 400, "width": 1280, "height": 800})
        self.assertEqual(ev["outline"], "not drawn: the outline is drawn on X11 only")
        self.assertEqual(ev["summary"], "Click at 720, 450")
        self.assertEqual(self.outlines, [])
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        self.assertEqual(reply(self.out, cid)["data"], {"done": True, "action": "click", "x": 720, "y": 450,
                                                        "outline": "not drawn: the outline is drawn on X11 only"})
        self.assertEqual(self.argvs, [["cliclick", "c:720,450"]])
        cid, _ = self.propose({"action": "click", "x": 1, "y": 1})
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["data"], dict(SKIPPED, outline="not drawn: the outline is drawn on X11 only"))

    def test_a_display_that_does_not_open_skips_the_outline(self):
        self.boot("trusted")
        self.plugin.outline_factory = copilot.Outline   # the real one, on a display nobody serves
        self.plugin.env = {"DISPLAY": ":12345"}
        cid, ev = self.propose({"action": "click", "x": 10, "y": 10})
        self.assertTrue(ev["outline"].startswith("not drawn: "), ev)
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        r = reply(self.out, cid)
        self.assertEqual(r["op"], "ack")
        self.assertTrue(r["data"]["outline"].startswith("not drawn: "))

    def test_no_display_at_all(self):
        self.assertEqual(copilot.unavailable(None, "linux"), "no X11 display")
        self.assertEqual(copilot.unavailable("", "linux"), "no X11 display")
        self.assertEqual(copilot.unavailable(":0", "darwin"), "the outline is drawn on X11 only")
        self.assertIsNone(copilot.unavailable(":0", "linux"))

    def test_steps_without_a_place_have_no_outline_and_no_note(self):
        self.boot("trusted")
        cid, ev = self.propose({"action": "type", "text": "hi"})
        self.assertNotIn("outline", ev)
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        self.assertEqual(reply(self.out, cid)["data"], {"done": True, "action": "type"})
        self.assertEqual(self.outlines, [])

    def test_the_frame_leaves_the_target_uncovered(self):
        bars = copilot.frame((100, 50, 36, 36), 3)
        self.assertEqual(bars, [(97, 47, 42, 3), (97, 86, 42, 3), (97, 50, 3, 36), (136, 50, 3, 36)])
        for (x, y, w, h) in bars:
            inside = not (x + w <= 100 or x >= 136 or y + h <= 50 or y >= 86)
            self.assertFalse(inside, "a bar never covers the box itself")


class BrowserCopilotTest(unittest.TestCase):
    def boot(self, level, **config):
        self.made = []

        def factory(binary, profile, headless):
            b = FakeBrowser(binary, profile, headless)
            self.made.append(b)
            return b
        self.out = Out()
        self.plugin = Computer(env={}, platform="linux", which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                               browser_factory=factory, resolve=lambda h: PUBLIC.get(h, []))
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [HERE], "notify": False, **config}})
        self.n = 0

    def cmd(self, value):
        self.n += 1
        cid = "b%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": "browser", "value": value, "deadline_ms": 30000})
        return cid

    def test_fill_is_proposed_in_words_and_edited(self):
        self.boot("trusted")
        cid = self.cmd({"action": "fill", "selector": "#q", "text": "cats", "copilot": True})
        ev = event(self.out, cid)
        self.assertEqual((ev["summary"], ev["editable"]), ("Type 'cats' into #q in the browser", True))
        self.assertEqual(self.made, [], "no browser before the answer")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False, "edit": {"text": "dogs"}})
        r = reply(self.out, cid)
        self.assertEqual(r["data"], {"done": True, "selector": "#q", "chars": 4, "edited": True,
                                     "receipt": {"outcome": "input_sent",
                                                 "method": {"rung": 3, "id": "exact_browser", "name": "Exact browser route",
                                                            "pointer": False, "focus": False, "clipboard": False,
                                                            "visible": False, "needs_screen": False}},
                                     "method": {"rung": 3, "id": "exact_browser", "name": "Exact browser route",
                                                "pointer": False, "focus": False, "clipboard": False,
                                                "visible": False, "needs_screen": False},
                                     "outline": "not drawn: a browser step is proposed in words: its page is not outlined"})
        self.assertEqual(self.made[0].calls, [("fill", "#q", "dogs")])

    def test_open_and_skip(self):
        self.boot("ask")
        cid = self.cmd({"action": "open", "url": "https://example.org/", "copilot": True})
        ev = event(self.out, cid)
        self.assertEqual(ev["summary"], "Open https://example.org/ in the browser")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["data"], SKIPPED)
        self.assertEqual(self.made, [])

    def test_copilot_does_not_open_what_the_level_refuses(self):
        self.boot("trusted")
        r = reply(self.out, self.cmd({"action": "open", "url": "http://router.lan/", "copilot": True}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), "the machine's own network is full only")
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval"])

    def test_reads_are_not_steps(self):
        self.boot("trusted", copilot=True)
        r = reply(self.out, self.cmd({"action": "read"}))
        self.assertEqual(r["op"], "ack")
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval"])

    def test_a_blind_fill_keeps_its_own_grant(self):
        self.boot("trusted")
        r = reply(self.out, self.cmd({"action": "blind_fill", "request_id": "r", "origin": "https://example.org",
                                      "username": "u", "password": "p", "submit": False, "copilot": True}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"))


if __name__ == "__main__":
    unittest.main()
