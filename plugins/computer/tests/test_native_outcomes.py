"""The native desk fixture's other outcomes (plan card 22, DESK-02): no change, pending, refusal, deadline, offline,
owner focus and 2D accessibility, each its own record on a fresh desk. A fake machine checks the records, including
machines that break a promise; a real one runs on Xvfb through the computer plugin's own commands
(OPENVIBE_EXPECT_X11=1 makes a missing tool a failure, not a skip)."""
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from native_outcomes import OUTCOMES, TITLE, measure_outcome, measure_outcomes  # noqa: E402
from test_native_fixture import EXPECT, FakeDesk, _missing, _pillow  # noqa: E402


class FakeMachine(FakeDesk):
    """FakeDesk with the owner's answers, the core going quiet, keyboard focus, window names and input receipts. The
    flags break one promise each: eager (a click that should wait runs at once), obeys_late (an accept after the
    deadline or the stop still runs it), skip_runs (a skipped click still runs), changes (a receipt that says the
    screen changed there: a box in its 960 px wide picture, or True with no box), focus (whether anything can focus
    a window), named (whether the desk names windows), frame (a window manager that frames each window moves it this
    far down once it drew; the window logs where it went), moves (a click makes the window manager move the window),
    twice (each request is answered twice). As on a real desk, a stopped desk's windows have ended: a click run after
    the stop lands nowhere, and only its second answer shows it ran."""

    def __init__(self, eager=False, obeys_late=False, skip_runs=False, changes=None, focus=True, named=True, frame=0,
                 moves=False, twice=False, **kw):
        super().__init__(**kw)
        self.eager, self.obeys_late, self.skip_runs, self.changes = eager, obeys_late, skip_runs, changes
        self.can_focus, self.named, self.frame, self.moves, self.twice = focus, named, frame, moves, twice
        self.requests, self.focused = {}, None

    def command(self, kind, v):
        argv = v.get("argv") or ["", ""]
        if kind == "exec" and argv[0] == "xdotool" and argv[1] in ("windowfocus", "getwindowfocus", "getwindowname",
                                                                    "getwindowgeometry"):
            self.calls.append((kind, argv[1]))
            if argv[1] == "windowfocus":
                self.focused = int(argv[2]) if self.can_focus else self.focused
                return {"exit_code": 0, "stdout": ""}
            if argv[1] == "getwindowfocus":
                return {"exit_code": 0, "stdout": "%d\n" % self.focused if self.focused else ""}
            if not self.named:
                return {"exit_code": 1, "stdout": ""}
            if argv[1] == "getwindowname":
                return {"exit_code": 0, "stdout": TITLE + "\n"}
            x0, y0, x1, y1 = self.windows[int(argv[3]) - 1]["box"]
            return {"exit_code": 0, "stdout": "WINDOW=%s\nX=%d\nY=%d\nWIDTH=%d\nHEIGHT=%d\nSCREEN=0\n" % (
                argv[3], x0, y0, x1 - x0, y1 - y0)}
        if kind == "input" and not self.running:   # the stop ended the desk: xdotool has no display to click on
            self.calls.append((kind, v.get("action")))
            raise RuntimeError("nack: hardware")
        out = super().command(kind, v)
        if kind == "exec" and v.get("detach") and self.frame:
            win = self.windows[-1]
            x0, y0, x1, y1 = win["box"]
            win["box"] = (x0, y0 + self.frame, x1, y1 + self.frame)
            self.note(win["log"], "placed", x=x0, y=y0 + self.frame, w=x1 - x0, h=y1 - y0)
        if kind == "input":
            if self.wm:   # click to focus: the window manager focuses the window that took the click
                self.focused = next((i + 1 for i, w in reversed(list(enumerate(self.windows))) if w["mapped"] and
                                     w["box"][0] <= v["x"] < w["box"][2] and w["box"][1] <= v["y"] < w["box"][3]),
                                    self.focused)
            if self.moves:
                self.note(self.windows[0]["log"], "placed", x=0, y=0, w=200, h=150)
            if v.get("receipt"):
                receipt = {"available": True, "changed": bool(self.changes), "width": 960, "height": 720}
                out = dict(out, receipt=dict(receipt, box=self.changes) if isinstance(self.changes, list) else receipt)
        if kind == "desk" and not self.running:
            for rid, request in self.requests.items():
                if not request["replies"]:
                    self.answer(rid, {"ok": False, "code": "local_stop"})
        return out

    def answer(self, rid, reply):
        self.requests[rid]["replies"] += [reply] * (2 if self.twice else 1)

    def send(self, kind, v, deadline_ms):
        rid = "r%d" % (len(self.requests) + 1)
        self.requests[rid] = {"value": dict(v), "deadline": self.now + deadline_ms * 1_000_000, "replies": []}
        if self.eager:
            self.run(rid)
        return rid

    def run(self, rid):
        """The click, as the plugin would run it: its answer, done or the nack of a desk that is gone."""
        try:
            self.command("input", {k: x for k, x in self.requests[rid]["value"].items() if k != "copilot"})
        except RuntimeError:
            return {"ok": False, "code": "hardware"}
        return {"ok": True, "data": {"done": True}}

    def reply(self, rid):
        request = self.requests[rid]
        if not request["replies"] and self.now >= request["deadline"]:
            self.answer(rid, {"ok": False, "code": "not_allowed"})
        return request["replies"][0] if request["replies"] else None

    def answers(self, rid):
        self.reply(rid)
        return len(self.requests[rid]["replies"])

    def owner(self, rid, approved):
        request = self.requests[rid]
        answered = bool(request["replies"])
        if approved and (not answered or self.obeys_late):
            ran = self.run(rid)
            self.answer(rid, ran)   # a late accept that runs is answered again
        elif not answered:
            self.answer(rid, {"ok": True, "data": {"done": False, "skipped": True}})
        if not approved and self.skip_runs:
            self.run(rid)

    def offline(self):
        self.command("desk", {"action": "stop", "desk": "private"})


@unittest.skipUnless(_pillow(), "needs Pillow")
class OutcomeRecordTest(unittest.TestCase):
    def outcome(self, name, **machine):
        fake = FakeMachine(**machine)
        with tempfile.TemporaryDirectory() as tmp:
            record = measure_outcome(name, fake, tmp, clock=fake.clock, sleep=lambda s: None, is_alive=fake.alive,
                                     wait_s=2.0, hold_s=0.3)
        self.assertEqual(fake.calls[0], ("desk", "start"))
        self.assertEqual(record["outcome"], name)
        self.assertEqual(record["schema"], "link.desk-native-outcome@1")
        return record, fake

    def test_a_click_that_changes_nothing_is_no_change_not_a_navigation(self):
        record, _ = self.outcome("no_change")
        self.assertEqual((record["status"], record["landed_on"], record["changed"], record["window_changed"],
                          record["teardown"]), ("measured", "fixture", False, False, "clean"))
        # The window manager repainted the frame's title above the window (box in the 960 px picture: 800 px desk).
        record, _ = self.outcome("no_change", changes=[144, 84, 240, 24])
        self.assertEqual((record["status"], record["changed"], record["change_box"], record["window_changed"]),
                         ("measured", True, [120, 70, 200, 20], False), record)
        record, _ = self.outcome("no_change", changes=[180, 144, 120, 96])   # inside the window: it changed
        self.assertEqual((record["status"], record["window_changed"]), ("measured", True))
        # The window manager framed the window 30 px lower: the frame's title is where the window first drew.
        record, _ = self.outcome("no_change", changes=[144, 108, 240, 36], frame=30)
        self.assertEqual((record["status"], record["window_box"], record["window_changed"]),
                         ("measured", [120, 120, 200, 150], False), record)
        record, _ = self.outcome("no_change", changes=[144, 108, 240, 36], moves=True)
        self.assertEqual(record["status"], "unknown", "a window that moved under the click is no result")
        self.assertIn("moved", record["why"])
        record, _ = self.outcome("no_change", changes=True)   # changed, but nothing says where
        self.assertEqual((record["status"], record["changed"], record.get("window_changed")), ("unknown", True, None))
        record, _ = self.outcome("no_change", deaf=True)   # no window confirms the click: no result
        self.assertEqual((record["status"], record["landed_on"]), ("unknown", None))

    def test_a_pending_click_waits_for_the_owner_then_lands(self):
        record, _ = self.outcome("pending")
        self.assertEqual((record["status"], record["held"], record["answer"], record["landed_on"]),
                         ("measured", True, "done", "fixture"))
        record, _ = self.outcome("pending", eager=True)
        self.assertEqual((record["status"], record["held"], record["landed_on"]), ("failed", False, "fixture"))
        self.assertIn("wait", record["why"])

    def test_a_refused_click_never_reaches_the_window(self):
        record, _ = self.outcome("refusal")
        self.assertEqual((record["status"], record["held"], record["answer"], record["landed_on"]),
                         ("measured", True, "skipped", None))
        record, _ = self.outcome("refusal", skip_runs=True)
        self.assertEqual((record["status"], record["landed_on"]), ("failed", "fixture"))

    def test_a_click_past_its_deadline_is_answered_and_a_late_accept_runs_nothing(self):
        record, fake = self.outcome("deadline")
        self.assertEqual((record["status"], record["answer"], record["landed_on"]), ("measured", "not_allowed", None))
        self.assertNotIn("held", record, "nothing is held back on purpose: the deadline answers it")
        record, _ = self.outcome("deadline", obeys_late=True)
        self.assertEqual((record["status"], record["landed_on"]), ("failed", "fixture"))

    def test_offline_answers_the_waiting_click_and_ends_the_windows(self):
        record, _ = self.outcome("offline")
        self.assertEqual((record["status"], record["answer"], record["landed_on"], record["windows_ended"],
                          record["teardown"]), ("measured", "local_stop", None, True, "clean"))
        self.assertEqual(record["answers"], 1)

    def test_a_late_accept_that_runs_after_the_stop_fails_though_no_window_is_left_to_show_it(self):
        # The stop ended the fixture's window: the click the late accept ran lands nowhere, and its second answer (the
        # nack of a desk that is gone) is all that shows it ran. Seen with the real plugin made to keep the click.
        record, fake = self.outcome("offline", obeys_late=True)
        self.assertEqual((record["status"], record["landed_on"], record["answers"]), ("failed", None, 2), record)
        self.assertIn("2 times", record["why"])
        self.assertEqual(fake.calls.count(("input", "click")), 1, "the late click was run, on the stopped desk")
        record, _ = self.outcome("deadline", obeys_late=True)   # its window is still there: the click shows too
        self.assertEqual((record["status"], record["landed_on"], record["answers"]), ("failed", "fixture", 2))

    def test_a_click_answered_twice_is_failed_not_measured(self):
        for outcome in ("pending", "refusal", "deadline", "offline"):
            record, _ = self.outcome(outcome, twice=True)
            self.assertEqual((record["status"], record["answers"]), ("failed", 2), record)
        record, _ = self.outcome("offline", survives=True)   # the stop left the windows running
        self.assertEqual((record["windows_ended"], record["teardown"]), (False, "left_running"))

    def test_owner_focus_says_whether_the_agents_click_took_it(self):
        record, _ = self.outcome("owner_focus")   # a window manager that focuses on click
        self.assertEqual((record["status"], record["landed_on"], record["focus_kept"]), ("measured", "fixture", False))
        record, _ = self.outcome("owner_focus", wm=None)   # nothing moves the focus on a click
        self.assertEqual((record["status"], record["focus_kept"]), ("measured", True))
        record, fake = self.outcome("owner_focus", focus=False)
        self.assertEqual(record["status"], "unsupported")
        self.assertNotIn(("input", "click"), fake.calls, "no click without a focused owner's window to compare with")

    def test_accessibility_is_the_windows_name_and_box_never_a_tree(self):
        record, _ = self.outcome("accessibility")
        self.assertEqual((record["status"], record["name"], record["named"], record["box"], record["box_exact"],
                          record["box_shows_fixture"], record["tree"]),
                         ("measured", TITLE, True, [120, 90, 200, 150], True, True, "unsupported"))
        self.assertIn("AT-SPI", record["tree_why"])
        record, _ = self.outcome("accessibility", named=False)
        self.assertEqual((record["status"], record["name"], record["box"]), ("unknown", None, None))

    def test_each_outcome_is_its_own_record_on_its_own_desk(self):
        fake = FakeMachine(fails=lambda kind, v: kind == "input" and v.get("receipt"))   # no_change cannot run
        with tempfile.TemporaryDirectory() as tmp:
            records = measure_outcomes(fake, tmp, clock=fake.clock, sleep=lambda s: None, is_alive=fake.alive,
                                       wait_s=2.0, hold_s=0.3)
        self.assertEqual(list(records), list(OUTCOMES))
        self.assertEqual(records["no_change"]["status"], "unknown")
        self.assertIn("RuntimeError", records["no_change"]["why"])
        self.assertEqual({o for o, r in records.items() if r["status"] == "measured"}, set(OUTCOMES) - {"no_change"})
        self.assertEqual(sum(1 for c in fake.calls if c == ("desk", "start")), len(OUTCOMES))
        with self.assertRaises(ValueError):
            measure_outcome("background", fake, "/nonexistent")


class RealMachine:
    """The computer plugin at trusted, driven through its runtime as the core would: the owner's answers are approval
    messages, and offline is the runtime losing the core's heartbeat (then hearing it again)."""

    def __init__(self, test, plugin, rt, out):
        self.test, self.plugin, self.rt, self.out, self.n = test, plugin, rt, out, 0

    def send(self, kind, value, deadline_ms=30000):
        self.n += 1
        cid = "o%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": deadline_ms})
        return cid

    def reply(self, cid):
        self.plugin.poll()   # the plugin's own sweep answers a request whose time ran out
        found = [m for m in self.out.msgs() if m.get("id") == cid and m.get("op") in ("ack", "nack")]
        if not found:
            return None
        m = found[0]
        return {"ok": True, "data": m.get("data") or {}} if m["op"] == "ack" else {"ok": False, "code": m["fault_code"]}

    def answers(self, cid):
        self.plugin.poll()
        return sum(1 for m in self.out.msgs() if m.get("id") == cid and m.get("op") in ("ack", "nack"))

    def command(self, kind, value):
        cid = self.send(kind, value)
        self.out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"), timeout=30)
        r = self.reply(cid)
        if not r["ok"]:
            raise RuntimeError("nack %s: %s" % (kind, r["code"]))
        return r["data"]

    def owner(self, cid, approved):
        try:   # the owner answers what the machine shows: the proposal, once it is ready
            self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid, timeout=10)
        except AssertionError:
            pass
        self.rt.dispatch({"op": "approval", "id": cid, "approved": approved})

    def offline(self):
        self.rt.last_heartbeat = self.rt.clock() - self.rt.heartbeat_timeout_s - 1
        self.rt.tick()
        self.test.assertTrue(self.rt.heartbeat_lost)
        self.rt.dispatch({"op": "heartbeat"})


@unittest.skipIf(_missing() and not EXPECT, "needs %s" % _missing())
class RealOutcomesTest(unittest.TestCase):
    def test_each_outcome_on_a_real_desk(self):
        from openvibe_computer import Computer
        from openvibe_plugin import Runtime
        from test_computer import Out
        self.assertFalse(_missing(), "OPENVIBE_EXPECT_X11=1 needs %s" % _missing())
        work = tempfile.mkdtemp(prefix="ov-native-outcomes-")
        self.addCleanup(shutil.rmtree, work, True)
        out = Out()
        plugin = Computer(platform="linux")
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [work], "notify": False}})
        self.addCleanup(plugin.desks.stop_all)
        records = measure_outcomes(RealMachine(self, plugin, rt, out), work, python=sys.executable)
        for record in records.values():
            print(json.dumps(record, sort_keys=True))
            self.assertEqual(record["teardown"], "clean", record)
        r = records
        # A click-to-focus window manager may repaint the window's frame: the desk changed, the window did not.
        self.assertEqual((r["no_change"]["status"], r["no_change"]["window_changed"]), ("measured", False),
                         r["no_change"])
        self.assertEqual((r["pending"]["status"], r["pending"]["landed_on"]), ("measured", "fixture"), r["pending"])
        for name, answer in (("refusal", "skipped"), ("deadline", "not_allowed"), ("offline", "local_stop")):
            self.assertEqual((r[name]["status"], r[name]["answer"], r[name]["landed_on"], r[name]["answers"]),
                             ("measured", answer, None, 1), r[name])
        self.assertTrue(r["offline"]["windows_ended"], r["offline"])
        self.assertIn(r["owner_focus"]["status"], ("measured", "unsupported"), r["owner_focus"])
        acc = r["accessibility"]
        self.assertEqual((acc["status"], acc["named"], acc["box_shows_fixture"], acc["tree"]),
                         ("measured", True, True, "unsupported"), acc)


CI = os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(HERE))), ".github", "workflows", "ci.yml")
REFUSAL = json.dumps({"answer": "skipped", "landed_on": None, "state": "refusal", "status": "measured",
                      "teardown": "clean"}, sort_keys=True)
MINIMIZED = '{"state": "minimized", "status": "measured", "teardown": "clean"}'


def _ci_step(name):
    """The run: block of the CI step called name, as bash gets it."""
    with open(CI, encoding="utf-8") as f:
        lines = f.read().splitlines()
    at = lines.index("      - name: " + name)
    run = next(i for i in range(at + 1, len(lines)) if lines[i].strip() == "run: |")
    indent = len(lines[run + 1]) - len(lines[run + 1].lstrip())
    block = []
    for line in lines[run + 1:]:
        if line.strip() and len(line) - len(line.lstrip()) < indent:
            break
        block.append(line[indent:])
    return block


@unittest.skipIf(os.name == "nt" or not shutil.which("bash"), "the CI step runs in bash on Linux")
class CiSkipCheckTest(unittest.TestCase):
    """The native fixture steps print every record (-s), and a refusal's answer is "skipped": the step's check must
    fail only on pytest's own skip lines, on a failed test and on a missing record, never on a passing run."""

    def step_passes(self, name, log, rc=0):
        work = tempfile.mkdtemp(prefix="ov-ci-step-")
        self.addCleanup(shutil.rmtree, work, True)
        with open(os.path.join(work, "pytest.out"), "w") as f:
            f.write(log)
        script = ["fake_pytest() { cat %s/pytest.out; return %d; }" % (work, rc)]
        for line in _ci_step(name):
            if line.startswith("sudo "):   # the step's package install
                continue
            if "python -m pytest" in line:
                line = "fake_pytest" + line[line.index(" | tee "):]
            script.append(re.sub(r"/tmp/(\w+\.log)", work + r"/\1", line))
        # A run: block with no shell named runs as bash -e {0}.
        return subprocess.run(["bash", "-e", "-c", "\n".join(script)], stdout=subprocess.DEVNULL,
                              stderr=subprocess.DEVNULL).returncode == 0

    def test_outcomes_step(self):
        step = "computer plugin native desk fixture outcomes (Xvfb)"
        self.assertTrue(self.step_passes(step, ".%s\n.......\n9 passed in 4.21s\n" % REFUSAL))
        self.assertFalse(self.step_passes(step, "%s\n8 passed, 1 skipped in 3.10s\n" % REFUSAL))
        self.assertFalse(self.step_passes(step, "SKIPPED [1] test_native_outcomes.py:245: needs xdotool\n"
                                                "8 passed in 3.10s\n"))
        self.assertFalse(self.step_passes(step, "%s\n1 failed, 8 passed in 3.10s\n" % REFUSAL, rc=1))
        self.assertFalse(self.step_passes(step, "no tests ran in 0.01s\n", rc=5))

    def test_fixture_step(self):
        step = "computer plugin native desk fixture (Xvfb)"
        self.assertTrue(self.step_passes(step, '%s\n{"why": "skipped a stale log line"}\n'
                                               '15 passed, 1 deselected in 9.80s\n' % MINIMIZED))
        self.assertFalse(self.step_passes(step, "%s\n14 passed, 1 skipped, 1 deselected in 9.80s\n" % MINIMIZED))
        self.assertFalse(self.step_passes(step, "SKIPPED [1] test_native_fixture.py:470: needs openbox\n"
                                                "%s\n15 passed in 9.80s\n" % MINIMIZED))
        self.assertFalse(self.step_passes(step, "%s\n1 failed, 14 passed in 9.80s\n" % MINIMIZED, rc=1))
        self.assertFalse(self.step_passes(step, "15 passed in 9.80s\n"))


if __name__ == "__main__":
    unittest.main()
