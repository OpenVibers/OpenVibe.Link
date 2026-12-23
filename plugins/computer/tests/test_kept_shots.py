"""One kept `ov-desk shots` helper answers many screenshots (OPENVIBE_SCREEN_SHOTS_KEEP=1): no process per picture."""
import io
import os
import shutil
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

import openvibe_computer  # noqa: E402
from openvibe_computer import Computer  # noqa: E402
from openvibe_plugin import Fault, Runtime  # noqa: E402

# A stand-in ov-desk: it logs each start, answers `shot` once, and `shots` (when it knows it) a line per request, the
# way the file `mode` next to it says at that request: a picture, or no answer at all, or a wrong one.
FAKE = """#!%(python)s
import json, os, sys
with open(%(log)r, "a") as f:
    f.write(" ".join(sys.argv[1:]) + "\\n")
pic = {"format": "jpeg", "height": 400, "content_b64": "/9j/AAAA"}
if sys.argv[1] == "shot":
    print(json.dumps(dict(pic, width=int(sys.argv[sys.argv.index("-max-width") + 1]))))
    sys.exit(0)
if sys.argv[1] != "shots" or %(old)r:
    sys.exit(2)
print(json.dumps({"ready": True, "helper": "ov-desk"}), flush=True)
for line in sys.stdin:
    req = json.loads(line)
    try:
        with open(%(mode)r) as f:
            mode = f.read().strip()
    except OSError:
        mode = "ok"
    good = dict(pic, id=req["id"], ok=True, width=req["max_width"])
    if mode == "hang":
        continue
    bad = {
        "wrong-id": dict(good, id=req["id"] - 1),
        "string-id": dict(good, id=str(req["id"])),
        "not-ok": dict(good, ok=False),
        "not-base64": dict(good, content_b64="not base64!"),
        "not-jpeg": dict(good, content_b64="iVBORw0KGgo="),
        "too-wide": dict(good, width=req["max_width"] + 1),
        "bool-width": dict(good, width=True),
        "two-lines": good,
    }
    # Two answers to one request leave in one write: the plugin reads them together, never one now and one later.
    out = json.dumps(bad.get(mode, good)) + "\\n"
    if mode == "two-lines":
        out += json.dumps(good) + "\\n"
    sys.stdout.write(out)
    sys.stdout.flush()
"""


@unittest.skipIf(sys.platform == "win32", "X11 and a script ov-desk: Linux and macOS only")
class KeptShots(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.d, True)
        self.log = os.path.join(self.d, "starts")
        self.mode_file = os.path.join(self.d, "mode")
        self.exe = os.path.join(self.d, "ov-desk")
        p = mock.patch.object(Computer, "_native_display", return_value=self.exe)
        p.start()
        self.addCleanup(p.stop)

    def fake(self, old=False):
        with open(self.exe, "w") as f:
            f.write(FAKE % {"python": sys.executable, "log": self.log, "old": old, "mode": self.mode_file})
        os.chmod(self.exe, 0o755)

    def computer(self, keep):
        env = {"DISPLAY": ":7"}
        if keep:
            env["OPENVIBE_SCREEN_SHOTS_KEEP"] = "1"
        c = Computer(which=lambda n: "/usr/bin/" + n if n == "import" else None, env=env, platform="linux")
        self.addCleanup(self.end, c)
        return c

    @staticmethod
    def end(c):
        with c._shots_mu:
            c._end_kept_shots_locked()

    def mode(self, mode):
        with open(self.mode_file, "w") as f:
            f.write(mode)

    def assert_retired(self, c, proc):
        """The helper is gone and nothing of it is kept: no process, no pipe, no capture entry."""
        self.assertIsNone(c._shots)
        self.assertIsNotNone(proc.poll(), "the helper process has ended")
        self.assertTrue(proc.stdin.closed and proc.stdout.closed, "its pipes are closed")
        self.assertNotIn(proc, c.captures)
        self.assertNotIn(proc, c.procs)

    def starts(self):
        with open(self.log) as f:
            return [line.split()[0] for line in f.read().splitlines()]

    def test_one_helper_answers_every_picture(self):
        self.fake()
        c = self.computer(keep=True)
        widths = [c._native_shot(c._screen_tool(), w)["width"] for w in (640, 320, 1280)]
        self.assertEqual(widths, [640, 320, 1280])
        self.assertEqual(self.starts(), ["shots"], "three pictures, one process")
        self.assertIn(c._shots["proc"], c.captures, "the helper is a capture process: a stop kills it")
        # It ended (idle, or a stop killed it): the next picture starts a new one.
        c._shots["proc"].kill()
        c._shots["proc"].wait()
        self.assertEqual(c._native_shot(c._screen_tool(), 200)["width"], 200)
        self.assertEqual(self.starts(), ["shots", "shots"])

    def test_off_by_default_one_process_per_picture(self):
        self.fake()
        c = self.computer(keep=False)
        for w in (640, 320):
            self.assertEqual(c._native_shot(c._screen_tool(), w)["width"], w)
        self.assertEqual(self.starts(), ["shot", "shot"])
        self.assertIsNone(c._shots)

    def test_an_older_ov_desk_keeps_shot(self):
        self.fake(old=True)
        c = self.computer(keep=True)
        self.assertEqual(c._native_shot(c._screen_tool(), 640)["width"], 640)
        self.assertEqual(c._native_shot(c._screen_tool(), 320)["width"], 320)
        self.assertEqual(self.starts(), ["shots", "shot", "shot"], "`shots` is not asked again")
        self.assertEqual(c.captures, set())

    # ---- stop, expiry, exit, cleanup and the one deadline -----------------------------------------------------------
    def test_a_stop_retires_the_helper(self):
        self.fake()
        c = self.computer(keep=True)
        self.assertEqual(c._native_shot(c._screen_tool(), 640)["width"], 640)
        proc = c._shots["proc"]
        c.stop()
        self.assert_retired(c, proc)
        # After the stop a picture starts a helper of its own generation; the old one is never asked again.
        self.assertEqual(c._native_shot(c._screen_tool(), 320)["width"], 320)
        self.assertEqual(self.starts(), ["shots", "shots"])
        self.assertEqual(c._shots["gen"], c.generation)

    def test_a_stop_during_a_picture_drops_it_and_starts_nothing(self):
        self.fake()
        c = self.computer(keep=True)
        self.assertEqual(c._native_shot(c._screen_tool(), 640)["width"], 640)
        proc = c._shots["proc"]
        real = Computer._kept_line

        def stopped_meanwhile(srv, end):
            if srv["id"] == 2:
                c.stop()   # the request is written; the stop comes while its answer is awaited
            return real(srv, end)
        with mock.patch.object(Computer, "_kept_line", staticmethod(stopped_meanwhile)):
            with self.assertRaises(Fault) as caught:
                c._native_shot(c._screen_tool(), 320)
        self.assertEqual(caught.exception.code, "local_stop")
        self.assertEqual(self.starts(), ["shots"], "no new helper and no `ov-desk shot` after the stop")
        self.assert_retired(c, proc)

    def test_a_picture_answered_across_a_stop_is_dropped(self):
        # The helper answered, but a stop came between the request and the answer: the picture is not given out.
        self.fake()
        c = self.computer(keep=True)
        real = Computer._kept_line

        def stop_counted(srv, end):
            doc = real(srv, end)
            if srv["id"] == 1:
                with c.mu:
                    c.generation += 1
            return doc
        with mock.patch.object(Computer, "_kept_line", staticmethod(stop_counted)):
            with self.assertRaises(Fault) as caught:
                c._native_shot(c._screen_tool(), 640)
        self.assertEqual(caught.exception.code, "local_stop")
        self.assertEqual(self.starts(), ["shots"])

    def test_a_command_past_its_deadline_gets_no_picture_and_no_fallback(self):
        self.fake()
        c = self.computer(keep=True)
        c._gate.expires, c._gate.clock = 10.0, lambda: 11.0
        try:
            with self.assertRaises(Fault) as caught:
                c._native_shot(c._screen_tool(), 640)
        finally:
            del c._gate.expires, c._gate.clock
        self.assertEqual(caught.exception.code, "expired")
        self.assertFalse(os.path.exists(self.log), "nothing was started: neither a helper nor `ov-desk shot`")

    def test_the_command_deadline_bounds_a_hung_helper(self):
        # A helper that never answers is waited for only until the command's deadline, then retired: no picture, no
        # restart and no fallback after it.
        self.fake()
        self.mode("hang")
        c = self.computer(keep=True)
        t0 = time.monotonic()
        run = c._authorized(lambda: c._native_shot(c._screen_tool(), 640), expires=time.monotonic() + 1.0,
                            clock=time.monotonic)
        with self.assertRaises(Fault) as caught:
            run()
        self.assertEqual(caught.exception.code, "expired")
        self.assertLess(time.monotonic() - t0, 5.0, "not 15 s twice and a fallback on top")
        self.assertEqual(self.starts(), ["shots"])
        self.assertIsNone(c._shots)
        self.assertEqual(c.captures, set())

    def test_an_approval_window_does_not_end_the_pictures_of_the_step_it_approved(self):
        # At ask a step must be approved within approval_timeout_s (10 s here); its command has 600 s. A step approved
        # in time whose run (its find, its receipts) goes past those 10 s still gets its pictures: only its command's
        # own deadline ends them. Both ways a step waits: an approval and a copilot proposal.
        from openvibe_plugin import Command, Deferred
        from openvibe_computer import copilot
        self.fake()
        for path in ("approval", "proposal"):
            for late, want in ((2, "ok"), (700, "expired")):
                with self.subTest(path=path, run_takes=late):
                    c = self.computer(keep=True)
                    c.level, c.approval_timeout_s = "ask", 10
                    t = [1000.0]
                    c.clock = lambda: t[0]   # the runtime's clock too: there is no runtime here
                    answers, answered = [], threading.Event()
                    c.complete = lambda cid, data=None: (answers.append(("ok", data)), answered.set())
                    c.fail = lambda cid, code, message="": (answers.append((code, message)), answered.set())

                    def run():
                        t[0] += late   # the step's input and settle: past the approval window
                        return c._native_shot(c._screen_tool(), 640)
                    cmd = Command("s-%s-%d" % (path, late), "input", {}, 600000, t[0])
                    with self.assertRaises(Deferred):
                        if path == "approval":
                            c._act(cmd, "ask", run, "a step", False)
                        else:
                            c._propose(cmd, "ask", lambda: copilot.Plan(run, "a step"))
                    for _ in range(500):
                        if cmd.id in c.pending:
                            break
                        time.sleep(0.01)
                    t[0] += 9   # approved within its 10 s
                    c.on_approval(cmd.id, True)
                    self.assertTrue(answered.wait(10.0))
                    self.assertEqual(answers[0][0], want, answers)
                    if want == "ok":
                        self.assertEqual(answers[0][1]["width"], 640)

    def test_one_deadline_for_the_whole_picture(self):
        # Without a command deadline the picture still has one bound for everything (helper, restart and fallback);
        # a hung helper uses it up and is retired, and the screen tool takes over as when `shot` fails.
        self.fake()
        self.mode("hang")
        c = self.computer(keep=True)
        t0 = time.monotonic()
        with mock.patch.object(openvibe_computer, "SHOT_DEADLINE_S", 1.0):
            self.assertIsNone(c._native_shot(c._screen_tool(), 640))
        self.assertLess(time.monotonic() - t0, 5.0)
        self.assertEqual(self.starts(), ["shots"], "no second helper and no `shot` past the deadline")
        self.assertIsNone(c._shots)
        self.assertEqual(c.captures, set())

    def test_a_second_picture_waits_for_the_helper_only_until_its_own_deadline(self):
        # Two screen commands at once while the helper hangs on the first: the second waits for the kept helper only
        # within its own deadline, not for as long as the first one holds it.
        self.fake()
        self.mode("hang")
        c = self.computer(keep=True)
        asked = threading.Event()
        real = Computer._kept_line

        def flag(srv, end):
            if srv["id"] >= 1:
                asked.set()   # the first picture holds the helper and waits for its answer
            return real(srv, end)
        first = []
        with mock.patch.object(openvibe_computer, "SHOT_DEADLINE_S", 4.0), \
                mock.patch.object(Computer, "_kept_line", staticmethod(flag)):
            t = threading.Thread(target=lambda: first.append(c._native_shot(c._screen_tool(), 640)))
            t.start()
            self.assertTrue(asked.wait(5.0))
            t0 = time.monotonic()
            second = c._authorized(lambda: c._native_shot(c._screen_tool(), 320), expires=time.monotonic() + 0.5,
                                   clock=time.monotonic)
            with self.assertRaises(Fault) as caught:
                second()
            waited = time.monotonic() - t0
            t.join(10.0)
        self.assertEqual(caught.exception.code, "expired")
        self.assertLess(waited, 2.0, "the second command's own deadline (0.5 s) bounds its wait, not the first's 4 s")
        self.assertEqual(first, [None])

    def test_an_idle_helper_is_retired_by_the_plugin(self):
        self.fake()
        c = self.computer(keep=True)
        c._native_shot(c._screen_tool(), 640)
        proc = c._shots["proc"]
        c._retire_kept_shots(idle=True)
        self.assertIs(c._shots["proc"], proc, "used just now: kept")
        c._shots["used"] -= openvibe_computer.SHOTS_IDLE_S
        c.poll()
        self.assert_retired(c, proc)

    def test_a_plugin_exit_retires_the_helper(self):
        self.fake()
        c = self.computer(keep=True)
        c._native_shot(c._screen_tool(), 640)
        proc = c._shots["proc"]
        Runtime(c, infile=io.StringIO(""), outfile=io.StringIO()).shutdown("eof")
        self.assert_retired(c, proc)

    # ---- replies -----------------------------------------------------------------------------------------------------
    def test_an_invalid_reply_retires_the_helper(self):
        # Anything but exactly this request's picture: the helper goes (its pipe is out of step or it is not ours),
        # this picture comes from `ov-desk shot` once, and the next picture starts a fresh helper.
        for mode in ("wrong-id", "string-id", "not-ok", "not-base64", "not-jpeg", "too-wide", "bool-width", "two-lines"):
            with self.subTest(mode=mode):
                if os.path.exists(self.log):
                    os.unlink(self.log)
                self.fake()
                self.mode("ok")
                c = self.computer(keep=True)
                self.assertEqual(c._native_shot(c._screen_tool(), 640)["width"], 640)
                proc = c._shots["proc"]
                self.mode(mode)
                self.assertEqual(c._native_shot(c._screen_tool(), 320),
                                 {"format": "jpeg", "width": 320, "height": 400, "content_b64": "/9j/AAAA"})
                self.assert_retired(c, proc)
                self.mode("ok")
                self.assertEqual(c._native_shot(c._screen_tool(), 480)["width"], 480)
                self.assertEqual(self.starts(), ["shots", "shot", "shots"])


if __name__ == "__main__":
    unittest.main()
