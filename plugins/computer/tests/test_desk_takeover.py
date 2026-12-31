"""A person takes over a desk from its live screen (plan item 22, "Keep each browser tab under one controller"):
screen_stream take/give names the desk the live screen shows. While the person has it, the agent's browser steps and
desk stop there are refused, a step sent before the takeover never acts (even after the hand back), and the hold ends
with the hand back or with that live screen. The person's own input on the desk still goes through, its typing checked
for a sign-in as anyone's (plan 315: no input from Bot is proven to be the person's)."""
import io
import os
import shutil
import sys
import tempfile
import threading
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer.browser import Browser  # noqa: E402
from openvibe_computer.link_egress import LinkComputer  # noqa: E402
from openvibe_plugin import Fault, Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402
from test_desk import FakeDesk, FakePageBrowser  # noqa: E402
from test_routine import Page, routine  # noqa: E402


class Gate:
    """A desk's lifecycle lock the test holds, as a browser starting on that desk holds it for seconds: it says when a
    step got past its first check and waits there."""

    def __init__(self):
        self.lock, self.waiting = threading.RLock(), threading.Event()

    def __enter__(self):
        if not self.lock.acquire(blocking=False):
            self.waiting.set()
            self.lock.acquire()
        return self

    def __exit__(self, *exc):
        self.lock.release()


class Watched:
    """A plugin lock the test can hold, that says when the one thread it watches has to wait for it."""

    def __init__(self, watch):
        self.lock, self.waiting, self.watch = threading.RLock(), threading.Event(), watch

    def __enter__(self):
        if not self.lock.acquire(blocking=False):
            if threading.current_thread().name == self.watch:
                self.waiting.set()
            self.lock.acquire()
        return self

    def __exit__(self, *exc):
        self.lock.release()


class SignInPage(FakePageBrowser):
    """A browser desk whose page has the focus in a password field. Its typing is the real Browser's (insert, keys and
    the sign-in check of plan 315), over a pipe that answers the check 'signin' and records what reached the page."""
    insert, keys, _type, _signin_guard = Browser.insert, Browser.keys, Browser._type, Browser._signin_guard
    platform = "linux"

    def __init__(self, *a, **kw):
        super().__init__(*a, **kw)
        self.typed = []

    def _mark(self):
        return "S-page"

    def _before(self):
        return {}

    def _settle(self, *a):
        pass

    def _receipt_only(self, before):
        return {"done": True}

    def call(self, method, params=None, target_session=None, **kw):
        if method in ("Input.insertText", "Input.dispatchKeyEvent"):
            self.typed.append(params.get("text") or params.get("key"))
            return {}
        if method == "Runtime.evaluate":
            return {"result": {"type": "string", "value": "signin"}}
        return {"frameTree": {"frame": {"id": "top"}}, "executionContextId": 5}


class DeskTakeoverTest(unittest.TestCase):
    plugin_class = Computer

    def setUp(self):
        self.out = Out()
        self.desk_dir = tempfile.mkdtemp(prefix="ov-desks-")
        self.addCleanup(lambda: shutil.rmtree(self.desk_dir, ignore_errors=True))
        self.plugin = self.plugin_class(env={"DISPLAY": ":0"}, platform="linux", desk=FakeDesk(), desk_factory=FakeDesk,
                               resolve=lambda host: ["93.184.216.34"], which=lambda n: "/usr/bin/" + n,
                               screen_size=lambda tool: (2000, 1000))
        self.made = []

        def factory(binary, profile, headless, env=None):
            b = FakePageBrowser(binary, profile, headless, env)
            self.made.append(b)
            return b
        self.plugin.browser_factory = factory
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [tempfile.gettempdir()], "notify": False,
                                                    "desk_dir": self.desk_dir, "max_desks": 2}})
        self.addCleanup(self.plugin.stop)
        self.n = 0
        for desk in ("desk-a", "desk-b"):
            self.assertEqual(self.cmd("desk", action="start", desk=desk, kind="browser")["op"], "ack")

    def cmd(self, what, **value):
        self.n += 1
        cid = "t%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": what, "value": value, "deadline_ms": 30000})
        return reply(self.out, cid)

    def open(self, desk):
        return self.cmd("browser", action="open", url="https://example.org/", desk=desk)

    def take(self, desk="desk-a"):
        live = self.cmd("screen_stream", action="start", seconds=30, desk=desk)
        self.assertEqual(live["data"]["desk"], desk, live)
        r = self.cmd("screen_stream", action="take", desk=desk)
        self.assertEqual(r["data"], {"held": True, "desk": desk}, r)

    def test_only_the_desk_its_live_screen_shows(self):
        r = self.cmd("screen_stream", action="take", desk="desk-a")
        self.assertEqual(r["fault_code"], "not_ready", "no live screen: nothing to take over from")
        self.cmd("screen_stream", action="start", seconds=30, desk="desk-b")
        r = self.cmd("screen_stream", action="take", desk="desk-a")
        self.assertEqual(r["fault_code"], "not_ready", "the live screen shows desk-b, not desk-a")
        self.assertEqual(self.cmd("screen_stream", action="take")["fault_code"], "bad_value", "never the person's own screen")
        self.assertEqual(self.cmd("screen_stream", action="take", desk="../x")["fault_code"], "bad_value")
        self.assertEqual(self.open("desk-a")["op"], "ack")

    def test_a_guide_on_a_desk_with_no_page_open_starts_no_browser(self):
        # A guide outlines a field on a page the agent opened. On a desk with none it says "open a URL first" instead
        # of starting a blank browser there for the person to look at (LinkDeskTakeoverTest: through its override too).
        def guide():
            return self.cmd("browser", action="guide", selector="#avatar", why="Choose your profile photo", desk="desk-a")
        for _ in ("none yet", "after close"):
            r = guide()
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), r)
            self.assertIn("open a URL first", r["message"])
            self.assertEqual([b for b in self.made if b.alive()], [], "no browser was started on the desk for it")
            self.assertEqual(self.open("desk-a")["op"], "ack")
            drawn = []
            self.made[-1].guide = lambda selector, why, expect=None, left=None: drawn.append(selector) or {
                "state": "waiting", "say": None, "selector": selector}
            self.assertEqual(guide()["op"], "ack")
            self.assertEqual(drawn, ["#avatar"], "with a page open it is drawn there")
            self.assertEqual(self.cmd("browser", action="close", desk="desk-a")["op"], "ack")

    def test_the_agents_steps_wait_while_the_person_has_the_desk(self):
        self.assertEqual(self.open("desk-a")["op"], "ack")
        a = self.made[0]
        self.take()
        for value in ({"action": "open", "url": "https://example.org/next"}, {"action": "read"}, {"action": "close"}):
            r = self.cmd("browser", desk="desk-a", **value)
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), value)
            self.assertIn("took over this desk", r["message"])
        self.assertTrue(a.alive(), "the browser is never closed under the person")
        self.assertEqual(self.cmd("desk", action="stop", desk="desk-a")["fault_code"], "not_ready")
        self.assertIs(self.cmd("desk", action="status", desk="desk-a")["data"]["held"], True)
        # The person's own mouse on the desk (the live screen sends input) still reaches the page.
        r = self.cmd("input", action="click", x=50, y=50, width=100, height=100, desk="desk-a")
        self.assertEqual(r["op"], "ack", r)
        # Another desk is the agent's as before.
        self.assertEqual(self.open("desk-b")["op"], "ack")
        r = self.cmd("screen_stream", action="give", desk="desk-a")
        self.assertEqual(r["data"], {"held": False, "desk": "desk-a", "given": True})
        self.assertEqual(self.open("desk-a")["op"], "ack")
        self.assertNotIn("held", self.cmd("desk", action="status", desk="desk-a")["data"])

    def test_a_step_sent_before_the_takeover_never_acts(self):
        self.assertEqual(self.open("desk-a")["op"], "ack")
        a = self.made[0]
        env = self.plugin._desk_env({"desk": "desk-a"})
        # Sent, then waiting (for an approval or the browser) while the person takes the desk over and gives it back.
        run, _, _ = self.plugin._browser_op({"action": "open", "url": "https://example.org/late"}, "trusted", env=env, desk="desk-a")
        self.take()
        self.cmd("screen_stream", action="give", desk="desk-a")
        with self.assertRaises(Fault) as e:
            run()
        self.assertEqual(e.exception.code, "not_ready")
        self.assertIn("after this step was sent", e.exception.message)
        self.assertNotIn(("open", "https://example.org/late"), a.calls)
        self.assertEqual(self.open("desk-a")["op"], "ack", "a step sent after the hand back runs")

    def test_the_hold_ends_with_its_live_screen(self):
        self.take()
        self.plugin.desk_used["desk-a"] = self.plugin.clock() - 10 * self.plugin.desk_idle_s
        self.plugin.poll()
        self.assertIn("desk-a", self.plugin.desks.running_names(), "a desk the person has is never idle-stopped")
        self.cmd("screen_stream", action="stop")
        self.assertEqual(self.open("desk-a")["op"], "ack", "the live screen ended: the desk is the agent's again")


    def waiting_on_the_desk(self, what, **value):
        """Send an agent's step on desk-a that waits for the desk (its lifecycle lock is busy) past its first check, take
        the desk over meanwhile, then let the step go on → its answer."""
        gate = Gate()
        self.plugin.desk_lifecycle_locks["desk-a"] = gate
        gate.lock.acquire()
        self.n += 1
        cid = "t%d" % self.n
        sent = threading.Thread(target=self.rt.dispatch, args=({"op": "command", "id": cid, "kind": what, "value": dict(value, desk="desk-a"), "deadline_ms": 30000},))
        sent.start()
        self.assertTrue(gate.waiting.wait(10), "the step waits for the desk")
        self.take()
        gate.lock.release()
        r = reply(self.out, cid)
        sent.join(10)
        return r

    def test_a_close_that_waited_for_the_desk_does_not_close_it_under_the_person(self):
        self.assertEqual(self.open("desk-a")["op"], "ack")
        a = self.made[0]
        r = self.waiting_on_the_desk("browser", action="close")
        self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_ready"), r)
        self.assertTrue(a.alive(), "the person's browser is never closed under them")

    def test_a_step_that_waited_for_the_browser_does_not_replace_it_under_the_person(self):
        self.assertEqual(self.open("desk-a")["op"], "ack")
        a = self.made[0]
        a.allowed_origins = ()
        self.plugin._set_task_origins = lambda b, origins: setattr(b, "allowed_origins", tuple(origins or ()))
        r = self.waiting_on_the_desk("browser", action="open", url="https://example.org/task", origins=["https://example.org"])
        self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_ready"), r)
        self.assertTrue(a.alive(), "a step for other origins never replaces the person's browser")
        self.assertEqual(len(self.made), 1, "no other browser was started on the person's desk")
        self.assertNotIn(("open", "https://example.org/task"), a.calls)

    def test_a_step_for_a_tab_that_waited_for_the_browser_touches_no_tab_under_the_person(self):
        # One owner per browser tab (#261) binds a command to its tab once it holds the browser's action lock. A step
        # that waited for that lock while the person took the desk over is refused before it binds or reads any tab.
        self.assertEqual(self.open("desk-a")["op"], "ack")
        a = self.made[0]
        bound = []
        a.begin_command, a.end_command = (lambda tab=None: bound.append(tab)), (lambda: None)
        gate = Gate()
        self.plugin.browser_locks["desk-a"] = gate
        gate.lock.acquire()
        self.n += 1
        cid = "t%d" % self.n
        step = {"action": "read", "tab": "tab-0000abcd-1", "desk": "desk-a"}
        sent = threading.Thread(target=self.rt.dispatch, args=({"op": "command", "id": cid, "kind": "browser", "value": step, "deadline_ms": 30000},))
        sent.start()
        self.assertTrue(gate.waiting.wait(10), "the step waits for the browser")
        self.take()
        gate.lock.release()
        r = reply(self.out, cid)
        sent.join(10)
        self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_ready"), r)
        self.assertIn("took over this desk", r["message"])
        self.assertEqual(bound, [], "no tab of the person's browser was bound or followed")
        self.assertNotIn("read", [c[0] for c in a.calls])

    def test_a_desk_stop_sent_before_the_takeover_never_acts(self):
        self.plugin.level = "ask"
        self.n += 1
        cid = "t%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": "desk", "value": {"action": "stop", "desk": "desk-a"}, "deadline_ms": 30000})
        self.assertIn(cid, self.plugin.pending, "the stop waits for the person's approval")
        self.take()
        self.cmd("screen_stream", action="give", desk="desk-a")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_ready"), r)
        self.assertIn("after this step was sent", r["message"])
        self.assertIn("desk-a", self.plugin.desks.running_names())

    def test_a_routine_running_when_the_person_takes_over_holds_before_its_next_effect(self):
        # A routine replays many steps under one command, the guard asked before each effect. The person takes the desk
        # over while it types: its click is never sent on their page, it holds (taken_over) at the click, and once they
        # give the desk back the agent resumes it from that checkpoint.
        self.assertEqual(self.open("desk-a")["op"], "ack")
        a = self.made[0]
        page = Page()
        a.routine_driver = lambda **kw: page
        live = self.cmd("screen_stream", action="start", seconds=30, desk="desk-a")
        self.assertEqual(live["data"]["desk"], "desk-a", live)
        taken = []

        def takes_over(step):
            if step["id"] == "type":
                taken.append(self.cmd("screen_stream", action="take", desk="desk-a"))
        page.on_act = takes_over
        plan = routine()
        plan["steps"][1]["confirm"] = False
        value = {"action": "routine", "routine": plan, "inputs": {"note": "hello"}, "desk": "desk-a"}
        self.n += 1
        cid = "t%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": "browser", "value": value, "deadline_ms": 30000})
        self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)
        self.plugin.on_approval(cid, True)
        r = reply(self.out, cid)
        self.assertEqual(taken[0]["data"], {"held": True, "desk": "desk-a"}, taken)
        self.assertEqual((r["op"], r["data"]["state"], r["data"]["hold"], r["data"]["at"]), ("ack", "held", "taken_over", "send"), r)
        self.assertEqual([act[0] for act in page.acts], ["type"], "no click reached the page the person took over")
        page.on_act = None
        resumed = dict(value, resume=r["data"]["resume"])
        self.assertEqual(self.cmd("browser", **resumed)["fault_code"], "not_ready", "not while the person has the desk")
        self.cmd("screen_stream", action="give", desk="desk-a")
        r = self.cmd("browser", **resumed)
        self.assertEqual((r["op"], r["data"]["state"]), ("ack", "done"), r)
        self.assertEqual([act[0] for act in page.acts], ["type", "send"])

    def test_another_machines_grant_never_ends_the_live_screen_a_desk_is_held_from(self):
        # The hold ends with its live screen: a start or stop another machine's grant sent (the core marks it by
        # machine) would hand the desk back to the agents. Only the person's own live screen ends it then.
        self.take()
        sid = self.plugin.stream["sid"]
        for value in ({"action": "stop"}, {"action": "start", "seconds": 30, "desk": "desk-b"},
                      {"action": "start", "seconds": 30}):
            r = self.cmd("screen_stream", by="machine", **value)
            self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_allowed"), value)
            self.assertEqual(self.plugin.stream["sid"], sid, "the person's live screen runs on")
            self.assertIs(self.cmd("desk", action="status", desk="desk-a")["data"].get("held"), True, value)
        self.assertEqual(self.open("desk-a")["fault_code"], "not_ready")
        self.cmd("screen_stream", action="give", desk="desk-a")
        r = self.cmd("screen_stream", action="stop", by="machine")
        self.assertEqual(r["data"], {"streaming": False, "stopped": True}, "nothing is held: a grant's stop ends it")
        self.take()
        r = self.cmd("screen_stream", action="stop")
        self.assertEqual(r["data"], {"streaming": False, "stopped": True}, "the person's own stop always ends it")
        self.assertEqual(self.open("desk-a")["op"], "ack")

    def test_another_machines_grant_has_no_input_on_a_desk_the_person_took_over(self):
        # Bot holds an agent's input off a desk the person uses; another machine's grant reaches the Link through the
        # access relay instead (operator role machine), so the plugin holds it, also one sent before the takeover.
        self.assertEqual(self.open("desk-a")["op"], "ack")
        a = self.made[0]
        click = {"op": "command", "kind": "input", "deadline_ms": 30000, "operator": {"subject": "lnk_peer", "role": "machine"},
                 "value": {"action": "click", "x": 50, "y": 50, "width": 100, "height": 100, "desk": "desk-a"}}
        self.plugin.level = "ask"
        self.rt.dispatch(dict(click, id="early"))
        self.assertIn("early", self.plugin.pending, "the grant's click waits for the person's approval")
        self.take()
        self.rt.dispatch(dict(click, id="during"))
        r = reply(self.out, "during")
        self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_ready"), r)
        self.cmd("screen_stream", action="give", desk="desk-a")
        self.rt.dispatch({"op": "approval", "id": "early", "approved": True})
        r = reply(self.out, "early")
        self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_ready"), r)
        self.assertNotIn("mouse", [c[0] for c in a.calls], "no click of the grant's reached the page")
        self.plugin.level = "trusted"
        self.take()
        r = self.cmd("input", action="click", x=50, y=50, width=100, height=100, desk="desk-a")
        self.assertEqual(r["op"], "ack", "the person's own mouse on the live screen still reaches the page")
        self.cmd("screen_stream", action="give", desk="desk-a")
        self.rt.dispatch(dict(click, id="after"))
        self.assertEqual(reply(self.out, "after")["op"], "ack", "after the hand back a grant's click goes through")

    def signin_page(self):
        """desk-a's browser, its focus in a password field (SignInPage) → that browser."""
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: self.made.append(
            SignInPage(binary, profile, headless, env)) or self.made[-1]
        self.assertEqual(self.open("desk-a")["op"], "ack")
        return self.made[-1]

    def test_input_from_bot_on_a_desk_the_person_took_over_is_checked_for_a_sign_in(self):
        # Plan 315 beside the live screen's keyboard (plan item 22): Bot stamps the person's live-screen keys and an
        # agent's commands alike (operator role owner) and holds an agent off a person's screen only for a few seconds
        # after their last input, so an agent's type during a longer pause (a person waiting for a code) arrives as any
        # input from Bot does. No input is proven the person's: on a desk they took over, typing is checked too.
        a = self.signin_page()
        keys = ({"action": "type", "text": "hunter2"}, {"action": "key", "keys": "a"}, {"action": "key", "keys": "ctrl+v"})
        for held in (False, True):
            if held:
                self.take()
            for value in keys:
                self.rt.dispatch({"op": "command", "id": "k%d" % self.n, "kind": "input", "deadline_ms": 30000,
                                  "operator": {"subject": "usr_owner", "role": "owner"}, "value": dict(value, desk="desk-a")})
                r = reply(self.out, "k%d" % self.n)
                self.n += 1
                self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_allowed"), (held, value, r))
        self.assertEqual(a.typed, [], "nothing reached the password field, held or not")
        # Keys that type no words still go, to a desk the person has too.
        r = self.cmd("input", desk="desk-a", action="key", keys="Tab")
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(set(a.typed), {"Tab"})

    def test_keys_sent_while_held_are_checked_when_the_hold_ended_before_they_go(self):
        # Sent while the person had the desk, then waiting for an approval while the desk is given back (or given back
        # and taken anew): the hold they were sent under has ended, so they are checked as anyone's, right before they go.
        a = self.signin_page()
        self.plugin.level = "ask"
        for again in (False, True):
            self.take()
            cid = "held-%s" % again
            self.rt.dispatch({"op": "command", "id": cid, "kind": "input", "deadline_ms": 30000,
                              "value": {"action": "type", "text": "hunter2", "desk": "desk-a"}})
            self.assertIn(cid, self.plugin.pending, "the person's words wait for an approval at ask")
            self.cmd("screen_stream", action="give", desk="desk-a")
            if again:
                self.take()   # a new take is another hold: the one these were sent under ended
            self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
            r = reply(self.out, cid)
            self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_allowed"), (again, r))
            self.cmd("screen_stream", action="give", desk="desk-a")
            clock = self.plugin.clock   # past the approval's guard after input (INPUT_GUARD_S), for the next approval
            self.plugin.clock = lambda clock=clock: clock() + 3
        self.assertEqual(a.typed, [])

    def test_a_grants_or_a_proposals_keys_on_a_held_desk_are_never_the_persons(self):
        # Only input from Bot (the live screen) on a held desk is the person's: another machine's grant is held off the
        # desk (not_ready), and a proposal (copilot) is the agent's, so its typing is checked when it goes.
        a = self.signin_page()
        self.take()
        self.rt.dispatch({"op": "command", "id": "grant", "kind": "input", "deadline_ms": 30000,
                          "operator": {"subject": "lnk_peer", "role": "machine"},
                          "value": {"action": "type", "text": "hunter2", "desk": "desk-a"}})
        self.assertEqual(reply(self.out, "grant").get("fault_code"), "not_ready")
        self.rt.dispatch({"op": "command", "id": "proposed", "kind": "input", "deadline_ms": 30000,
                          "value": {"action": "type", "text": "hunter2", "desk": "desk-a", "copilot": True}})
        self.assertIn("proposed", self.plugin.pending, "the proposal waits for the person's answer")
        self.rt.dispatch({"op": "approval", "id": "proposed", "approved": True})
        r = reply(self.out, "proposed")
        self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_allowed"), r)
        self.assertEqual(a.typed, [])

    def test_a_take_racing_a_grants_stop_never_holds_a_desk_from_an_ended_live_screen(self):
        # The grant's stop checks that nothing is held and ends the live screen in one step under the plugin's lock; a
        # take looks at the live screen under the same lock. A take that read the live screen first and only then waited
        # would answer held for a live screen that ended meanwhile, and the desk would be the agents' again at once.
        live = self.cmd("screen_stream", action="start", seconds=30, desk="desk-a")
        self.assertEqual(live["data"]["desk"], "desk-a", live)
        mu, stream_mu = Watched("take"), Watched("grant")
        self.plugin.mu, self.plugin.stream_mu = mu, stream_mu
        stream_mu.lock.acquire()
        ended = []
        grant = threading.Thread(target=lambda: ended.append(self.plugin._end_stream_for({"action": "stop", "by": "machine"}, "stopped")), name="grant")
        grant.start()
        self.assertTrue(stream_mu.waiting.wait(10), "the grant's stop holds the plugin's lock, ending the live screen")
        answer = []

        def take():
            try:
                answer.append(self.plugin._desk_takeover({"action": "take", "desk": "desk-a"}))
            except Fault as e:
                answer.append(e.code)
        taking = threading.Thread(target=take, name="take")
        taking.start()
        self.assertTrue(mu.waiting.wait(10), "the take waits for that lock")
        stream_mu.lock.release()
        grant.join(10)
        taking.join(10)
        self.assertEqual(ended, [True])
        self.assertEqual(answer, ["not_ready"], "the live screen ended before the take could hold the desk from it")
        self.assertIsNone(self.plugin.stream)


class LinkDeskTakeoverTest(DeskTakeoverTest):
    """The same takeover through the class the plugin runs as (__main__: LinkComputer). Its _desk_browser override must
    pass the browser command's fence on: without it every browser step on a desk failed with a TypeError."""
    plugin_class = LinkComputer


if __name__ == "__main__":
    unittest.main()
