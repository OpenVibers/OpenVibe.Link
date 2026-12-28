"""Actor's Take over and Give it back (plan item 22): a browser `take` or `give` from the network is the same takeover
as Link's window, but it is done only when the person says yes on this machine, at every level, and what they said yes
to is checked again at that moment. Nothing from the network takes the browser over or gives it back on its own."""
import io
import os
import sys
import threading
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import MAX_RUNNING, Computer  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402
from test_takeover import PipeBrowser  # noqa: E402


class TakeoverAskTest(unittest.TestCase):
    def boot(self, level="trusted"):
        self.made = []

        def factory(binary, profile, headless):
            b = PipeBrowser(binary, profile, headless)
            self.made.append(b)
            return b

        self.out = Out()
        self.plugin = Computer(env={}, platform="linux", which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                               browser_factory=factory, resolve=lambda h: ["93.184.215.14"])
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        # A browser with a window: taking it over leaves it as it is (test_takeover's WindowTest: one without a window).
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [HERE], "browser_headless": False}})
        self.n = 0

    def cmd(self, value, operator=None):
        self.n += 1
        cid = "t%d" % self.n
        msg = {"op": "command", "id": cid, "kind": "browser", "value": value, "deadline_ms": 30000}
        if operator:
            msg["operator"] = operator
        self.rt.dispatch(msg)
        return cid

    def asked(self, cid):
        return self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)

    def answered(self, cid):
        return [m for m in self.out.msgs() if m.get("id") == cid and m.get("op") in ("ack", "nack")]

    def held(self):
        return self.plugin.poll()["sensors"]["computer_browser_held"]

    def open_tab(self):
        self.assertEqual(reply(self.out, self.cmd({"action": "read"}))["op"], "ack")

    def test_take_and_give_wait_for_the_persons_yes_even_at_full(self):
        self.boot("full")
        self.open_tab()
        cid = self.cmd({"action": "take"})
        self.assertIn("Take over the agent's browser on this computer (1 tab)", self.asked(cid)["summary"])
        self.assertEqual(self.answered(cid), [], "taken over on the network's word")
        self.assertFalse(self.held())
        self.assertEqual(reply(self.out, self.cmd({"action": "read"}))["op"], "ack", "the agent still has it while it waits")
        self.plugin.on_approval(cid, True)
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["data"]), ("ack", {"held": True, "tabs": 1, "changed": True}))
        r = reply(self.out, self.cmd({"action": "click", "selector": "#go"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        # Give it back: also only on the person's yes, and a no keeps the browser theirs.
        no = self.cmd({"action": "give"})
        self.asked(no)
        self.assertTrue(self.held())
        self.plugin.on_approval(no, False)
        self.assertEqual(reply(self.out, no)["fault_code"], "not_allowed")
        self.assertTrue(self.held())
        yes = self.cmd({"action": "give"})
        self.asked(yes)
        self.plugin.on_approval(yes, True)
        self.assertEqual(reply(self.out, yes)["data"], {"held": False, "tabs": 1, "changed": True})
        self.assertEqual(reply(self.out, self.cmd({"action": "click", "selector": "#go"}))["op"], "ack")

    def test_a_step_sent_before_actors_take_never_runs_after_it(self):
        self.boot("ask")
        self.open_tab()
        step = self.cmd({"action": "click", "selector": "#go"})
        self.asked(step)
        take = self.cmd({"action": "take"})
        self.asked(take)
        self.plugin.on_approval(take, True)
        self.assertEqual(reply(self.out, take)["data"]["changed"], True)
        self.plugin.on_approval(step, True)
        self.assertEqual(reply(self.out, step)["fault_code"], "not_ready")
        self.assertEqual(self.made[0].out.sent.count("Input.dispatchMouseEvent"), 0)

    def test_what_changed_while_it_waited_is_checked_at_the_yes(self):
        self.boot()
        self.open_tab()
        # The person took it over in Link's window meanwhile: the yes changes nothing, and no new epoch.
        cid = self.cmd({"action": "take"})
        self.asked(cid)
        self.rt.dispatch({"op": "takeover", "taken": True})
        epoch = self.plugin.browser_epoch
        self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["data"], {"held": True, "tabs": 1, "changed": False})
        self.assertEqual(self.plugin.browser_epoch, epoch)
        self.rt.dispatch({"op": "takeover", "taken": False})
        # The browser closed while it waited: nothing is taken, so the agent is not locked out of a browser of its own.
        cid = self.cmd({"action": "take"})
        self.asked(cid)
        self.assertEqual(reply(self.out, self.cmd({"action": "close"}))["op"], "ack")
        self.plugin.on_approval(cid, True)
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.assertIn("closed while this waited", r["message"])
        self.assertFalse(self.held())
        # A yes after its time is up does nothing.
        self.open_tab()
        cid = self.cmd({"action": "take"})
        self.asked(cid)
        clock = self.plugin.clock
        self.plugin.clock = lambda: clock() + 3600
        self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["fault_code"], "expired")
        self.assertFalse(self.held())

    def test_once_at_a_time_and_nothing_to_ask_when_nothing_changes(self):
        self.boot()
        r = reply(self.out, self.cmd({"action": "take"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), "no browser, nothing to take over")
        self.assertEqual(reply(self.out, self.cmd({"action": "give"}))["data"], {"held": False, "tabs": 0, "changed": False})
        self.open_tab()
        first = self.cmd({"action": "take"})
        self.asked(first)
        again = reply(self.out, self.cmd({"action": "take"}))
        self.assertEqual((again["op"], again["fault_code"]), ("nack", "not_ready"), "a second prompt for the same thing")
        self.plugin.on_approval(first, True)
        reply(self.out, first)
        self.assertEqual(reply(self.out, self.cmd({"action": "take"}))["data"], {"held": True, "tabs": 1, "changed": False})
        events = [m for m in self.out.msgs() if m.get("op") == "event" and m.get("name") == "approval"]
        self.assertEqual([e["id"] for e in events], [first], "only one question was put to the person")

    def test_the_persons_yes_is_not_held_off_by_an_agent_busy_with_its_steps(self):
        # The agent keeps every running slot busy (one click stopped between its two messages, another queued behind
        # it). The person's yes still takes the browser over, as Link's window would, and the click in the middle
        # stops at its next message, answered as a step that may have acted.
        self.boot()
        self.open_tab()
        go, entered = threading.Event(), threading.Event()

        def between():
            entered.set()
            go.wait(10)
        self.made[0].between = between
        first = self.cmd({"action": "click", "selector": "#a"})
        self.assertTrue(entered.wait(10))
        second = self.cmd({"action": "click", "selector": "#b"})
        self.assertEqual(self.plugin.running, MAX_RUNNING)
        take = self.cmd({"action": "take"})
        self.asked(take)
        self.plugin.on_approval(take, True)
        r = reply(self.out, take)
        self.assertEqual((r["op"], r.get("data")), ("ack", {"held": True, "tabs": 1, "changed": True}), r)
        go.set()
        # The click in the middle had sent its press: it may have acted, so it is not answered "send it again" (that
        # would click twice after the hand back). The one queued behind it sent nothing: resending it is safe.
        r = reply(self.out, first)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "local_stop"), r)
        self.assertIn("may have acted", r["message"])
        r = reply(self.out, second)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), r)
        self.assertIn("took over", r["message"])
        self.assertEqual(self.made[0].out.sent.count("Input.dispatchMouseEvent"), 1, "only the press sent before the yes")
        self.assertTrue(self.held())

    def test_refused_from_another_machine_a_desk_or_at_observe(self):
        self.boot()
        self.open_tab()
        r = reply(self.out, self.cmd({"action": "take"}, operator={"subject": "mch_other", "role": "machine"}))
        self.assertEqual(r["fault_code"], "not_allowed")
        self.assertEqual(reply(self.out, self.cmd({"action": "take", "desk": "private"}))["fault_code"], "bad_value")
        self.assertEqual(reply(self.out, self.cmd({"action": "take", "copilot": True}))["fault_code"], "bad_value")
        self.boot("observe")
        self.assertEqual(reply(self.out, self.cmd({"action": "take"}))["fault_code"], "not_allowed")
        self.assertFalse(self.held())


if __name__ == "__main__":
    unittest.main()
