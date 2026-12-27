"""Takeover reaches browser steps (plan item 22): when the person takes over the agent's browser in Link's window, its
tabs are theirs. Steps sent before the takeover, waiting or already running, never act on them again, and new steps
are refused until the person gives the browser back. Link's window reads the tab count and who has it from sensors."""
import io
import json
import os
import sys
import threading
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer.browser import Browser, BrowserError  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402


class Pipe:
    """The browser's end of the DevTools pipe: every message is recorded and answered at once."""

    def __init__(self, browser):
        self.browser, self.sent = browser, []

    def write(self, data):
        msg = json.loads(data.rstrip(b"\0").decode("utf-8"))
        self.sent.append(msg["method"])
        with self.browser.mu:
            slot = self.browser.waiting[msg["id"]]
        slot[1] = {"id": msg["id"], "result": {}}
        slot[0].set()

    def close(self):
        self.browser.proc.ended = True   # Chrome exits with its pipe


class Running:
    ended, stderr = False, None

    def poll(self):
        return 0 if self.ended else None


class PipeBrowser(Browser):
    """A real Browser (its call, step and tab count) over a Pipe instead of Chrome. Its click sends two input
    messages and runs between() after the first: the moment a person takes over in the middle of a step."""

    def __init__(self, binary, profile, headless):
        super().__init__(binary, profile, headless)
        self.out, self.proc, self.target = Pipe(self), Running(), "page-1"
        self._reserve("page-1", "main")   # the agent's own first tab, as start() reserves it: only its tabs are driven
        self.between = lambda: None

    def click(self, selector=None, text=None):
        self.call("Input.dispatchMouseEvent", {"type": "mousePressed", "x": 1, "y": 1})
        self.between()
        self.call("Input.dispatchMouseEvent", {"type": "mouseReleased", "x": 1, "y": 1})
        return {"url": "https://example.org/", "title": "Example", "text": "", "links": []}

    def read(self):
        self.call("Runtime.evaluate", {"expression": "document.title"})
        return {"url": "https://example.org/", "title": "Example", "text": "", "links": []}

    def fill(self, selector, text):
        self.call("Input.insertText", {"text": text})
        return {"done": True, "selector": selector, "chars": len(text)}


class ActingPipe(Pipe):
    """A pipe that answers the page's scripts as Chrome would: the click's script (a user gesture) finds its button,
    and its navigation loads at once. acted() runs right after the click went out: the moment the person takes over
    while the step reads the page it changed."""

    def __init__(self, browser):
        super().__init__(browser)
        self.acted = lambda: None

    def write(self, data):
        msg = json.loads(data.rstrip(b"\0").decode("utf-8"))
        self.sent.append(msg["method"])
        gesture = msg["method"] == "Runtime.evaluate" and msg["params"].get("userGesture") is True
        with self.browser.mu:
            slot = self.browser.waiting[msg["id"]]
            if gesture:
                # Each event is (method, the page's session it came from), as Browser's reader records it.
                self.browser.events += [(m, msg.get("sessionId")) for m in ("Page.frameStartedLoading", "Page.loadEventFired")]
        # The click's script answers as the page's own does since plan item 23: {"state": "done"} once it clicked.
        slot[1] = {"id": msg["id"], "result": {"result": {"value": {"state": "done"}}} if gesture else {}}
        slot[0].set()
        if gesture:
            self.acted()


class ClickingBrowser(PipeBrowser):
    """PipeBrowser with Browser's own click, press and summary (the receipt read after an act)."""

    def __init__(self, binary, profile, headless):
        super().__init__(binary, profile, headless)
        self.out, self.session = ActingPipe(self), "session-1"

    click = Browser.click
    read = Browser.read


class RoutinePage:
    """The page an approved routine replays on (plan item 310): each effect is a real message through the Browser, so
    the step's fence sees it. on_act runs right after an effect went out."""

    def __init__(self, browser):
        self.browser, self.on_act = browser, lambda step: None

    def context(self):
        return "tab-1"

    def origin(self):
        return "https://example.org"

    def locate(self, match):
        return [1 for _ in match]

    def act(self, step, pick, origin, value):
        self.browser.call("Input.insertText", {"text": value or step["id"]})
        self.on_act(step)
        return "ok"

    def seen(self, expect):
        return True

    def pause(self):
        pass


class RoutinePipeBrowser(PipeBrowser):
    def __init__(self, binary, profile, headless):
        super().__init__(binary, profile, headless)
        self.page = RoutinePage(self)

    def routine_driver(self, left=None):
        return self.page


def two_steps():
    return {"name": "Send a note", "version": 1, "origin": "https://example.org", "inputs": ["note"], "steps": [
        {"id": "type", "do": "fill", "match": [["#note"]], "input": "note"},
        {"id": "send", "do": "click", "match": [["#send"]], "expect": {"text": "Sent"}},
    ]}


class TakeoverTest(unittest.TestCase):
    def boot(self, level, kind=None):
        self.made = []

        def factory(binary, profile, headless):
            b = (kind or PipeBrowser)(binary, profile, headless)
            self.made.append(b)
            return b

        self.out = Out()
        self.plugin = Computer(env={}, platform="linux", which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                               browser_factory=factory, resolve=lambda h: ["93.184.215.14"])
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [HERE]}})
        self.n = 0

    def cmd(self, value):
        self.n += 1
        cid = "t%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": "browser", "value": value, "deadline_ms": 30000})
        return cid

    def take(self, taken):
        self.rt.dispatch({"op": "takeover", "taken": taken})

    def inputs(self):
        return [m for m in self.made[0].out.sent if m.startswith("Input.")] if self.made else []

    def test_new_steps_wait_until_the_person_gives_it_back(self):
        self.boot("trusted")
        self.assertEqual(reply(self.out, self.cmd({"action": "read"}))["op"], "ack")
        self.take(True)
        for value in ({"action": "click", "selector": "#go"}, {"action": "read"}, {"action": "close"}):
            r = reply(self.out, self.cmd(value))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), value)
            self.assertIn("took over", r["message"])
        self.assertEqual(self.inputs(), [], "nothing reached the person's tabs")
        self.assertTrue(self.made[0].alive(), "the person's browser was not closed under them")
        self.take(False)
        self.assertEqual(reply(self.out, self.cmd({"action": "click", "selector": "#go"}))["op"], "ack")
        self.assertEqual(len(self.inputs()), 2)

    def test_the_guide_waits_too_while_the_person_has_the_browser(self):
        # main's guide (plan item 24) reaches the browser without browser(): the takeover still refuses it first.
        self.boot("trusted")
        reply(self.out, self.cmd({"action": "read"}))
        shown = object()
        self.made[0]._guide = shown   # an outline the agent drew before the person took over
        before = list(self.made[0].out.sent)
        self.take(True)
        for value in ({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo"},
                      {"action": "guide_check"}, {"action": "guide_end"}):
            r = reply(self.out, self.cmd(value))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), value)
            self.assertIn("took over", r["message"])
        self.assertEqual(self.made[0].out.sent, before, "nothing was read or drawn on the person's tabs")
        self.assertIs(self.made[0]._guide, shown, "the outline was not taken away under them")
        self.take(False)
        self.made[0]._guide = None
        r = reply(self.out, self.cmd({"action": "guide_end"}))
        self.assertEqual((r["op"], r["data"]["was_shown"]), ("ack", False))

    def test_a_step_running_at_the_takeover_stops_at_its_next_message(self):
        self.boot("trusted")
        reply(self.out, self.cmd({"action": "read"}))
        self.made[0].between = lambda: self.take(True)
        r = reply(self.out, self.cmd({"action": "click", "selector": "#go"}))
        # Its press went out before the takeover: not "send it again" (that would click twice), but "it may have acted".
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "local_stop"))
        self.assertIn("may have acted", r["message"])
        self.assertEqual(self.inputs(), ["Input.dispatchMouseEvent"], "the release never went out")

    def test_a_step_waiting_at_the_takeover_never_runs_even_after_the_hand_back(self):
        self.boot("ask")
        cid = self.cmd({"action": "click", "selector": "#go"})
        self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)
        self.take(True)
        self.take(False)
        self.plugin.on_approval(cid, True)
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.assertIn("after this step was sent", r["message"])
        self.assertEqual(self.inputs(), [])

    def test_the_window_reads_the_tabs_and_who_has_them(self):
        self.boot("trusted")
        sensors = self.plugin.poll()["sensors"]
        self.assertEqual((sensors["computer_browser_tabs"], sensors["computer_browser_held"]), (0, False))
        reply(self.out, self.cmd({"action": "read"}))
        self.made[0].behind = [("page-0", "s0")]   # a popup it followed in front of the page that opened it
        self.take(True)
        sensors = self.plugin.poll()["sensors"]
        self.assertEqual((sensors["computer_browser_tabs"], sensors["computer_browser_held"]), (2, True))

    def test_the_live_view_is_not_a_step(self):
        b = PipeBrowser("chromium", "/nonexistent", True)

        def refuse():
            raise BrowserError("not_ready", "the person took over this browser")
        done = []

        def step():
            with b.step(refuse):
                with self.assertRaises(BrowserError):
                    b.call("Input.insertText", {"text": "x"})
            done.append(True)
        t = threading.Thread(target=step)
        t.start()
        t.join(5)
        self.assertEqual(done, [True])
        b.call("Page.captureScreenshot")   # another thread, outside any step: the person's live view keeps working
        self.assertEqual(b.out.sent, ["Page.captureScreenshot"])

    def test_the_idle_close_waits_while_the_person_has_the_browser(self):
        self.boot("trusted")
        reply(self.out, self.cmd({"action": "read"}))
        self.take(True)
        # The agent's last step was long ago: the person has been working in its tabs since. Long ago on the clock
        # poll() reads (time.monotonic, as Browser.used_at), not the instant 1.0: a runner booted minutes ago is not
        # yet browser_idle_s past it, and the idle close would then wait for the wrong reason.
        self.made[0].used_at = time.monotonic() - self.plugin.browser_idle_s - 1
        self.plugin.poll()
        self.assertFalse(self.made[0].retired, "the idle close shut the person's browser under them")
        self.assertIs(self.plugin.browser, self.made[0])
        self.take(False)
        self.plugin.poll()   # given back: the idle close counts from the hand back
        self.assertIs(self.plugin.browser, self.made[0])
        self.made[0].used_at = time.monotonic() - self.plugin.browser_idle_s - 1
        self.plugin.poll()   # given back and idle since: closed as before
        self.assertIsNone(self.plugin.browser)
        self.assertTrue(self.made[0].retired)

    def test_a_step_sent_while_the_person_had_it_never_runs_after_the_hand_back(self):
        self.boot("ask")
        self.take(True)
        cid = self.cmd({"action": "click", "selector": "#go"})
        self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)
        self.take(False)
        self.plugin.on_approval(cid, True)
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.assertEqual(self.inputs(), [])

    def test_a_step_waiting_to_replace_the_browser_does_not_close_it_after_the_takeover(self):
        # A step for a task with other origins replaces the browser. It waits for the browser lock (a desk's browser
        # starting holds it); the person takes over meanwhile: their browser stays, the step is refused.
        self.boot("trusted")
        reply(self.out, self.cmd({"action": "read"}))
        real, waiting = threading.Lock(), threading.Event()

        class Contended:
            def __enter__(self):
                if not real.acquire(blocking=False):
                    waiting.set()
                    real.acquire()

            def __exit__(self, *exc):
                real.release()
        self.plugin.browser_mu = Contended()
        real.acquire()   # a desk's browser is starting
        cid = self.cmd({"action": "read", "origins": ["https://example.org"]})
        self.assertTrue(waiting.wait(10))
        self.take(True)
        real.release()
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.assertFalse(self.made[0].retired, "the person's browser was closed under them")
        self.assertIs(self.plugin.browser, self.made[0])
        self.assertEqual(len(self.made), 1, "no browser was started in its place")

    def test_a_click_that_acted_before_the_takeover_is_not_answered_send_it_again(self):
        # The click went out; the person took over while the step read the page it changed (its receipt). Answering
        # not_ready ("send it again") would have the agent click a second time after the hand back: a second order,
        # a second payment. The answer says the step may have acted, under a code nothing retries by itself.
        self.boot("trusted", kind=ClickingBrowser)
        self.assertEqual(reply(self.out, self.cmd({"action": "read"}))["op"], "ack")
        b = self.made[0]
        b.out.acted = lambda: self.take(True)
        r = reply(self.out, self.cmd({"action": "click", "selector": "#buy"}))
        self.assertEqual(b.out.sent.count("Runtime.evaluate") >= 3, True, b.out.sent)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "local_stop"), r)
        self.assertIn("may have acted", r["message"])
        self.assertNotIn("send it again", r["message"])

    def test_a_click_stopped_before_its_first_message_still_says_send_it_again(self):
        # Refused before anything reached the browser: resending it is safe, and the answer says so.
        self.boot("trusted", kind=ClickingBrowser)
        reply(self.out, self.cmd({"action": "read"}))
        self.take(True)
        r = reply(self.out, self.cmd({"action": "click", "selector": "#buy"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), r)
        self.assertNotIn("Runtime.evaluate", self.made[0].out.sent[1:])

    def test_a_step_naming_its_tab_is_refused_before_it_binds_while_the_person_has_the_browser(self):
        # A step may name the agent's tab it is meant for (plan item 22, one owner per tab). While the person has the
        # browser it is refused before binding that tab sends anything; after the hand back the same tab is driven.
        self.boot("trusted", kind=ClickingBrowser)
        self.assertEqual(reply(self.out, self.cmd({"action": "read"}))["op"], "ack")
        b = self.made[0]
        handle = b.tabs["page-1"]["id"]
        before = list(b.out.sent)
        self.take(True)
        r = reply(self.out, self.cmd({"action": "click", "selector": "#buy", "tab": handle}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), r)
        self.assertIn("took over", r["message"])
        self.assertEqual(b.out.sent, before, "nothing reached the person's browser")
        self.take(False)
        r = reply(self.out, self.cmd({"action": "read", "tab": handle}))
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(b.tab_receipt()["tab"]["id"], handle, "the step ran on the tab it named")

    def test_an_edited_proposal_sent_before_the_takeover_never_runs_after_the_hand_back(self):
        # Copilot: the agent proposed typing into a field; the person took the browser over and gave it back. Accept
        # refuses the step (it was meant for a page they may have changed); Edit must refuse it the same way, not
        # make a new step out of it that types into whatever the selector finds now.
        self.boot("trusted")
        reply(self.out, self.cmd({"action": "read"}))
        cid = self.cmd({"action": "fill", "selector": "#q", "text": "old", "copilot": True})
        self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)
        self.take(True)
        self.take(False)
        self.plugin.on_approval_edited(cid, {"text": "new"})
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), r)
        self.assertIn("after this step was sent", r["message"])
        self.assertNotIn("Input.insertText", self.made[0].out.sent)


    def test_a_routine_taken_over_while_it_runs_holds_and_still_answers_its_receipt(self):
        # A routine is many effects under one command (plan item 310). A takeover after its first effect holds it
        # before the next one, as "taken_over" (not "uncertain": nothing more was sent), and its receipt still answers
        # with the resume token, so the agent learns where it held. It resumes only after the hand back.
        self.boot("full", kind=RoutinePipeBrowser)
        reply(self.out, self.cmd({"action": "read"}))
        self.made[0].page.on_act = lambda step: self.take(True)
        value = {"action": "routine", "routine": two_steps(), "inputs": {"note": "hello"}}
        cid = self.cmd(value)
        self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)
        self.plugin.on_approval(cid, True)   # a revision new on this machine is the person's at the machine
        r = reply(self.out, cid)
        self.assertEqual(r["op"], "ack", r)
        data = r["data"]
        self.assertEqual((data["state"], data["hold"], data["at"], data["checkpoint"]), ("held", "taken_over", "send", 1))
        self.assertNotIn("uncertain", data)
        self.assertEqual(self.inputs(), ["Input.insertText"], "the second effect never reached the person's tab")
        self.made[0].page.on_act = lambda step: None
        resume = dict(value, resume=data["resume"])
        r = reply(self.out, self.cmd(resume))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), "not while the person has the browser")
        self.take(False)
        r = reply(self.out, self.cmd(resume))
        self.assertEqual((r["op"], r["data"]["state"]), ("ack", "done"), r)
        self.assertEqual(self.inputs(), ["Input.insertText"] * 2, "after the hand back only the step it held at runs")


if __name__ == "__main__":
    unittest.main()
