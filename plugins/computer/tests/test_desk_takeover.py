"""A person takes over a desk from its live screen (plan item 22, "Keep each browser tab under one controller"):
screen_stream take/give names the desk the live screen shows. While the person has it, the agent's browser steps and
desk stop there are refused, a step sent before the takeover never acts (even after the hand back), and the hold ends
with the hand back or with that live screen. The person's own input on the desk still goes through."""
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
from openvibe_computer.link_egress import LinkComputer  # noqa: E402
from openvibe_plugin import Fault, Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402
from test_desk import FakeDesk, FakePageBrowser  # noqa: E402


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


class LinkDeskTakeoverTest(DeskTakeoverTest):
    """The same takeover through the class the plugin runs as (__main__: LinkComputer). Its _desk_browser override must
    pass the browser command's fence on: without it every browser step on a desk failed with a TypeError."""
    plugin_class = LinkComputer


if __name__ == "__main__":
    unittest.main()
