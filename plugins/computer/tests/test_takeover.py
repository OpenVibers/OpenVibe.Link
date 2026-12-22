"""Takeover reaches browser steps (plan item 22): when the person takes over the agent's browser in Link's window, its
tabs are theirs. Steps sent before the takeover, waiting or already running, never act on them again, and new steps
are refused until the person gives the browser back. Link's window reads the tab count and who has it from sensors."""
import io
import json
import os
import sys
import threading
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


class Running:
    def poll(self):
        return None


class PipeBrowser(Browser):
    """A real Browser (its call, step and tab count) over a Pipe instead of Chrome. Its click sends two input
    messages and runs between() after the first: the moment a person takes over in the middle of a step."""

    def __init__(self, binary, profile, headless):
        super().__init__(binary, profile, headless)
        self.out, self.proc, self.target = Pipe(self), Running(), "page-1"
        self.between = lambda: None

    def click(self, selector=None, text=None):
        self.call("Input.dispatchMouseEvent", {"type": "mousePressed", "x": 1, "y": 1})
        self.between()
        self.call("Input.dispatchMouseEvent", {"type": "mouseReleased", "x": 1, "y": 1})
        return {"url": "https://example.org/", "title": "Example", "text": "", "links": []}

    def read(self):
        self.call("Runtime.evaluate", {"expression": "document.title"})
        return {"url": "https://example.org/", "title": "Example", "text": "", "links": []}


class TakeoverTest(unittest.TestCase):
    def boot(self, level):
        self.made = []

        def factory(binary, profile, headless):
            b = PipeBrowser(binary, profile, headless)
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

    def test_a_step_running_at_the_takeover_stops_at_its_next_message(self):
        self.boot("trusted")
        reply(self.out, self.cmd({"action": "read"}))
        self.made[0].between = lambda: self.take(True)
        r = reply(self.out, self.cmd({"action": "click", "selector": "#go"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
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


if __name__ == "__main__":
    unittest.main()
