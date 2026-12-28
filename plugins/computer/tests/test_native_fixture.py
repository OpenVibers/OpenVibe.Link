"""The native desk fixture (plan card 22, DESK-02): foreground, covered and minimized are separate records, each on a
fresh desk, with first paint and the first click measured. A fake desk checks the records; a real one runs on Xvfb
through the computer plugin's own commands (OPENVIBE_EXPECT_X11=1 makes a missing tool a failure, not a skip)."""
import base64
import io
import json
import os
import shutil
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

import shlex  # noqa: E402

from native_fixture import HEIGHT, STATES, WIDTH, LentDesktop, measure, measure_all  # noqa: E402
from openvibe_computer.desk import WINDOW_MANAGERS  # noqa: E402


def _pillow():
    try:
        import PIL  # noqa: F401
        return True
    except ImportError:
        return False


COUNTED = object()   # FakeDesk's own window ids (1, 2, …), as X11 names them; anything else is what the log says


class FakeDesk:
    """Windows stacked in start order; a click goes to the top mapped window under it, as on X11."""

    ROOT = 1271

    def __init__(self, wm="metacity", draws=True, survives=False, deaf=False, pointer=True, pid=True, fails=None,
                 names=COUNTED, remaps=None, ends=None, minimize_exit=0):
        self.wm, self.draws, self.survives, self.deaf, self.names = wm, draws, survives, deaf, names
        self.pointer, self.pid, self.fails, self.remaps = pointer, pid, fails, remaps
        self.ends, self.minimize_exit, self.dead = ends, minimize_exit, set()   # ends: (window number, how)
        self.now, self.windows, self.calls, self.running, self.at = 10 ** 12, [], [], False, None

    def clock(self):
        self.now += 1_000_000
        return self.now

    def note(self, log, event, **fields):
        with open(log, "a") as f:
            f.write(json.dumps(dict(fields, event=event, t=self.clock())) + "\n")

    def command(self, kind, v):
        self.calls.append((kind, v.get("action") or v.get("argv", [""])[0]))
        if self.fails and self.fails(kind, v):
            raise RuntimeError("nack: %s" % kind)
        if kind == "desk":
            self.running = v["action"] == "start"
            if self.running:
                self.windows = []
            return {"running": self.running, "window_manager": self.wm}
        if kind == "exec" and v.get("detach"):
            a = dict(zip(v["argv"][3::2], v["argv"][4::2]))
            x, y = (int(n) for n in a["--at"].split(","))
            w, h = (int(n) for n in a["--size"].split("x"))
            win = {"log": a["--log"], "colour": a["--color"], "box": (x, y, x + w, y + h), "mapped": True}
            self.windows.append(win)
            if self.draws:
                named = {"window": len(self.windows)} if self.names is COUNTED else \
                    ({} if self.names is None else {"window": self.names})
                self.note(win["log"], "drawn", x=x, y=y, w=w, h=h, **named)
            return {"started": True, "pid": len(self.windows)} if self.pid else {"started": True}
        if kind == "exec" and v["argv"][1] == "getmouselocation":
            if not self.pointer:
                return {"exit_code": 1, "stdout": ""}
            under = next((i + 1 for i, win in reversed(list(enumerate(self.windows))) if win["mapped"] and
                          win["box"][0] <= self.at[0] < win["box"][2] and win["box"][1] <= self.at[1] < win["box"][3]),
                         self.ROOT)
            return {"exit_code": 0, "stdout": "X=%d\nY=%d\nSCREEN=0\nWINDOW=%d\n" % (self.at + (under,))}
        if kind == "exec":
            win = self.windows[int(v["argv"][2]) - 1]
            if self.minimize_exit:   # xdotool itself failed (a bad window, a lost display): nothing was asked of the desk
                return {"exit_code": self.minimize_exit, "stdout": "", "stderr": "X Error: BadWindow"}
            if self.remaps == "adopted":   # a window manager that only now takes the window over: unmapped, mapped again
                self.note(win["log"], "unmapped")
                self.note(win["log"], "mapped")
            elif self.wm:
                win["mapped"] = False
                self.note(win["log"], "unmapped")
            return {"exit_code": 0, "stdout": "", "stderr": ""}
        if kind == "screen":
            from PIL import Image
            image = Image.new("RGB", (800, 600))
            for win in self.windows:
                if win["mapped"]:
                    image.paste(tuple(bytes.fromhex(win["colour"])), win["box"])
            buf = io.BytesIO()
            image.save(buf, "JPEG", quality=70)
            return {"content_b64": base64.b64encode(buf.getvalue()).decode(), "width": 800, "height": 600}
        if kind == "input":
            self.at = (v["x"], v["y"])
            if self.ends:   # a window goes just before the click: its process ended (no log line), or it was unmapped
                number, how = self.ends
                self.windows[number - 1]["mapped"] = False
                if how == "unmapped":
                    self.note(self.windows[number - 1]["log"], "unmapped")
                else:
                    self.dead.add(number)
            if self.remaps == "late":   # the minimized window is mapped again before the click reaches the desk
                for win in self.windows:
                    if not win["mapped"]:
                        win["mapped"] = True
                        self.note(win["log"], "mapped")
            for win in reversed(self.windows):
                x0, y0, x1, y1 = win["box"]
                if win["mapped"] and x0 <= v["x"] < x1 and y0 <= v["y"] < y1 and not self.deaf:
                    self.note(win["log"], "click", x=v["x"], y=v["y"])
                    break
            return {}
        raise AssertionError(kind)

    def alive(self, pid):
        return pid not in self.dead and (self.running or self.survives)


@unittest.skipUnless(_pillow(), "needs Pillow")
class FixtureRecordTest(unittest.TestCase):
    def run_state(self, state, logs=None, **desk):
        fake = FakeDesk(**desk)
        with tempfile.TemporaryDirectory() as tmp:
            for name, lines in (logs or {}).items():   # what an earlier run (or a broken writer) left behind
                with open(os.path.join(tmp, "%s-%s.jsonl" % (state, name)), "w") as f:
                    f.writelines(lines)
            record = measure(state, fake.command, tmp, clock=fake.clock, sleep=lambda s: None, is_alive=fake.alive,
                             wait_s=0.5)
        self.assertEqual(fake.calls[0], ("desk", "start"))
        self.assertEqual(fake.calls[-1], ("desk", "stop"), "every state ends its desk")
        return record, fake

    def test_foreground_paints_and_takes_the_click(self):
        record, _ = self.run_state("foreground")
        self.assertEqual((record["status"], record["visible"], record["landed_on"], record["teardown"]),
                         ("measured", True, "fixture", "clean"))
        self.assertEqual(record["schema"], "link.desk-native-fixture@1")
        self.assertGreater(record["first_frame_ms"], record["app_drawn_ms"])
        self.assertGreater(record["click_ms"], 0)

    def test_covered_is_its_own_result_and_the_click_lands_on_the_cover(self):
        record, _ = self.run_state("covered")
        self.assertEqual((record["status"], record["visible"], record["landed_on"]), ("measured", False, "cover"))
        self.assertIsNotNone(record["first_frame_ms"], "the fixture painted before it was covered")

    def test_minimized_is_its_own_result_and_the_click_reaches_nothing(self):
        record, _ = self.run_state("minimized")
        self.assertEqual((record["status"], record["visible"], record["landed_on"], record["click_ms"]),
                         ("measured", False, "nothing", None))

    def test_minimized_without_a_window_manager_is_unsupported_not_a_pass(self):
        record, fake = self.run_state("minimized", wm=None)
        self.assertEqual(record["status"], "unsupported")
        self.assertIn("minimized", record["why"])
        self.assertEqual((record["visible"], record["landed_on"]), (None, None))
        self.assertNotIn(("input", "click"), fake.calls, "no click is sent for a state the desk could not reach")
        self.assertEqual(record["teardown"], "clean")

    def test_a_fixture_that_never_draws_fails_and_a_survivor_is_reported(self):
        record, _ = self.run_state("foreground", draws=False, survives=True)
        self.assertEqual((record["status"], record["first_frame_ms"], record["teardown"]),
                         ("failed", None, "left_running"))
        with self.assertRaises(ValueError):
            measure("occluded", None, "/nonexistent")

    # C1: what nothing confirmed is "unknown", never "measured".

    def test_a_click_no_window_confirms_is_unknown_not_measured(self):
        for pointer in (True, False):   # the desk says the pointer is over the fixture, or says nothing
            record, _ = self.run_state("foreground", deaf=True, pointer=pointer)
            self.assertEqual((record["status"], record["landed_on"], record["click_ms"]), ("unknown", "unknown", None))
            self.assertIn("confirmed", record["why"])
            self.assertEqual((record["visible"], record["teardown"]), (True, "clean"), "what was seen stays reported")

    def test_minimized_nothing_needs_the_desk_to_place_the_pointer_elsewhere(self):
        record, fake = self.run_state("minimized")
        self.assertEqual((record["status"], record["landed_on"]), ("measured", "nothing"))
        self.assertIn(("exec", "xdotool"), fake.calls[-2:], "the desk was asked where the pointer is")
        record, _ = self.run_state("minimized", pointer=False)
        self.assertEqual((record["status"], record["landed_on"], record["visible"]), ("unknown", "unknown", False))

    def test_a_fixture_window_without_a_logged_id_never_makes_a_silent_click_nothing(self):
        # The desk names the window under the pointer (the fixture's own), but the fixture's "drawn" line gave no
        # whole-number id to compare it with: nothing confirms that the click missed every window of the fixture's.
        for names in (None, "1", True, 1.0):
            record, _ = self.run_state("foreground", deaf=True, names=names)
            self.assertEqual((record["status"], record["landed_on"], record["click_ms"]), ("unknown", "unknown", None),
                             (names, record))
        record, _ = self.run_state("covered", deaf=True)   # named windows still compare as before
        self.assertEqual((record["status"], record["landed_on"]), ("unknown", "unknown"))

    def test_a_window_without_a_pid_has_an_unknown_teardown(self):
        record, _ = self.run_state("foreground", pid=False)
        self.assertEqual((record["status"], record["landed_on"], record["teardown"]),
                         ("measured", "fixture", "unknown"))

    def test_an_unmap_the_window_is_mapped_again_after_is_not_a_minimize(self):
        # A window manager that starts after the fixture drew adopts it: the window is unmapped and mapped again at
        # once (seen on Xvfb with metacity). That is no minimize: the state was never reached, so no click is sent.
        record, fake = self.run_state("minimized", remaps="adopted")
        self.assertEqual((record["status"], record["visible"], record["landed_on"]), ("unsupported", None, None), record)
        self.assertNotIn(("input", "click"), fake.calls)
        # Mapped again once it was minimized, before the click: what the click met is no minimized window's result.
        record, _ = self.run_state("minimized", remaps="late")
        self.assertEqual((record["status"], record["landed_on"]), ("unknown", "unknown"), record)
        self.assertIn("mapped again", record["why"])

    def test_a_window_gone_before_the_click_never_gives_a_measured_record(self):
        # A window's process ends (its 60 s limit, a crash) or its window is unmapped while the click is on its way.
        # The click then meets the desk's background, or the fixture a cover no longer hides: no result of the state.
        for state, ends in (("foreground", (1, "ended")), ("covered", (2, "ended")), ("covered", (2, "unmapped")),
                            ("minimized", (1, "ended"))):
            record, _ = self.run_state(state, ends=ends)
            self.assertEqual((record["status"], record["landed_on"], record["click_ms"]), ("unknown", "unknown", None),
                             (state, ends, record))
            self.assertIn("before the click", record["why"])
        record, _ = self.run_state("covered", ends=(1, "ended"))   # the covered fixture ended: the cover's click is
        self.assertEqual((record["status"], record["landed_on"]), ("unknown", "unknown"), record)   # no covered result

    def test_a_minimize_request_that_failed_is_unknown_not_unsupported(self):
        # The desk has a window manager, but xdotool itself failed: that says nothing about what the desk can minimize.
        record, fake = self.run_state("minimized", minimize_exit=1)
        self.assertEqual((record["status"], record["landed_on"]), ("unknown", None), record)
        self.assertIn("windowminimize", record["why"])
        self.assertNotIn(("input", "click"), fake.calls)
        self.assertEqual(self.run_state("minimized", wm=None)[0]["status"], "unsupported", "no window manager stays so")

    # C2: a malformed or obsolete log line neither stops the record nor gives it a negative time.

    def test_an_earlier_runs_log_lines_are_not_this_runs_times(self):
        old = ['{"event": "drawn", "window": 9, "x": 0, "y": 0, "w": 10, "h": 10, "t": 1}\n',
               '{"event": "click", "x": 5, "y": 5, "t": 2}\n']
        for state in STATES:
            record, _ = self.run_state(state, logs={"fixture": old, "cover": old})
            self.assertEqual(record["status"], "measured", record)
            for key in ("app_drawn_ms", "first_frame_ms", "click_ms"):
                self.assertTrue(record[key] is None or record[key] >= 0, (key, record))
            self.assertGreater(record["app_drawn_ms"], 0, record)
        record, _ = self.run_state("minimized", logs={"fixture": old})
        self.assertEqual((record["landed_on"], record["click_ms"]), ("nothing", None), "an old click is not this one")

    def test_malformed_log_lines_are_skipped(self):
        bad = ["not json\n", "[1, 2]\n", '{"t": 5}\n', '{"event": "drawn"}\n', '{"event": "drawn", "t": "soon"}\n',
               '{"event": "click", "t": true}\n', '{"event": 7, "t": 9}\n', b"\xff\xfe\n".decode("latin-1"),
               '{"event": "drawn", "t": 3\n']
        record, _ = self.run_state("foreground", logs={"fixture": bad})
        self.assertEqual((record["status"], record["landed_on"], record["teardown"]), ("measured", "fixture", "clean"))
        self.assertGreater(record["app_drawn_ms"], 0)
        self.assertGreater(record["click_ms"], 0)

    def test_one_state_that_cannot_be_measured_keeps_the_others_rows(self):
        fake = FakeDesk(fails=lambda kind, v: kind == "exec" and "--color" in v.get("argv", []) and
                        v["argv"][v["argv"].index("--color") + 1] == "c02090")   # the cover never starts
        with tempfile.TemporaryDirectory() as tmp:
            with open(os.path.join(tmp, "foreground-fixture.jsonl"), "w") as f:
                f.write("{broken\n")
            records = measure_all(fake.command, tmp, clock=fake.clock, sleep=lambda s: None, is_alive=fake.alive,
                                  wait_s=0.5)
        self.assertEqual(list(records), list(STATES))
        self.assertEqual({s: r["status"] for s, r in records.items()},
                         {"foreground": "measured", "covered": "unknown", "minimized": "measured"})
        self.assertIn("RuntimeError", records["covered"]["why"])
        self.assertEqual(records["foreground"]["landed_on"], "fixture")


class FakeLentDesk:
    """A desk host's lent desktop over FakeDesk's windows: no exec (the plugin nacks it there), a terminal along the
    bottom that runs what is typed into it once it has the focus, and the desktop's helper for the harness (logs, the
    pointer, the sandbox's process). Its terminal and its browser show shows_ms after the desktop started (a window
    takes a moment in a cold sandbox); until then a click there meets nothing. A browser that steals takes the keyboard
    from every click. under_mouse places each new window as openbox does when the browser and the terminal fill the
    screen: centred on the pointer (the last click), within the screen, whatever --at asked for."""

    TERMINAL, BROWSER = "9001", "9002"

    def __init__(self, home, survives=False, shows_ms=0, browser=True, steals=False, under_mouse=False, **desk):
        self.inner, self.home, self.survives = FakeDesk(**desk), home, survives
        self.shows_ms, self.browser, self.steals, self.since = shows_ms, browser, steals, None
        self.calls, self.focus, self.window, self.line, self.gone = [], None, None, "", False
        self.under_mouse, self.clicked, self.typed_on = under_mouse, None, []

    def shown(self):
        return self.inner.running and self.inner.now >= self.since + self.shows_ms * 1_000_000

    def command(self, kind, v):
        self.calls.append((kind, v.get("action") or v.get("argv", [""])[0]))
        if kind == "exec":
            raise RuntimeError("nack: unsupported: a lent desktop is used through its screen, mouse and keyboard only")
        if kind == "desk" and v["action"] == "start" and v.get("kind") != "desktop":
            raise RuntimeError("nack: bad_value: this host lends desktop desks only")
        if kind == "desk" and v["action"] == "start":
            self.focus, self.since = None, self.inner.now
        if kind == "input" and v["action"] == "click":
            self.clicked = (v["x"], v["y"])
            on = next((i + 1 for i, w in reversed(list(enumerate(self.inner.windows))) if w["mapped"] and
                       w["box"][0] <= v["x"] < w["box"][2] and w["box"][1] <= v["y"] < w["box"][3]), None)
            self.focus = "window" if on else "terminal" if v["y"] >= HEIGHT - 30 and self.shown() else None
            self.window = on
            if self.focus == "terminal" and self.browser and self.steals:
                self.focus = "browser"
            if self.focus == "terminal":   # a click to type there is not the measured one: no window goes on it
                ends, self.inner.ends = self.inner.ends, None
                try:
                    return self.inner.command(kind, v)
                finally:
                    self.inner.ends = ends
        elif kind == "input" and v["action"] == "type":
            self.typed_on.append(self.focus)
            self.line += v["text"] if self.focus == "terminal" else ""
            return {}
        elif kind == "input" and v["action"] == "key":
            line, self.line = self.line, ""
            if self.focus == "terminal" and v["keys"] == "Return" and line:
                line, _, status = line.partition("; echo $? > ")   # the shell writes the command's exit code there
                argv = [a for a in shlex.split(line) if a != "&"]
                if argv[0] == "xdotool":
                    done = self.inner.command("exec", {"argv": argv})
                    if status:
                        with open(os.path.join(self.home, os.path.basename(status)), "w") as f:
                            f.write("%d\n" % done["exit_code"])
                else:   # the sandbox's /tmp/desk/.logs is this fake's home
                    i = argv.index("--log") + 1
                    argv[i] = os.path.join(self.home, os.path.basename(argv[i]))
                    if self.under_mouse:
                        w, h = (int(n) for n in argv[argv.index("--size") + 1].split("x"))
                        x = min(max(0, self.clicked[0] - w // 2), WIDTH - w)
                        y = min(max(0, self.clicked[1] - h // 2), HEIGHT - h)
                        argv[argv.index("--at") + 1] = "%d,%d" % (x, y)
                    self.inner.command("exec", {"argv": argv, "detach": True})
            return {}
        return self.inner.command(kind, v)

    # The desktop's helper, as the plugin's SandboxDesktop answers the harness.
    def lookup(self, desk):
        return None if self.gone or not self.inner.running else self

    @property
    def proc(self):
        fake = self

        class Proc:
            def poll(self):
                return None if fake.inner.running or fake.survives else 0
        return Proc()

    def logs(self):
        tails = {}
        for f in sorted(os.listdir(self.home)):
            with open(os.path.join(self.home, f)) as fh:
                tails[f[:-4]] = fh.read()[-2048:]
        running = {"display": True, "wm": True, "terminal": True}   # as every helper names them
        if self.browser:
            running["browser"] = True
        return {"logs": tails, "running": running}

    def xdotool(self, argv):
        if argv[1] == "search":   # xdotool exits 1 when no window matches
            ids = {"xterm": self.TERMINAL, "chrom": self.BROWSER if self.browser else None}[argv[-1]]
            ok = bool(ids) and self.shown()
            return {"ok": ok, "out": ids + "\n" if ok else "", "err": ""}
        if argv[1] == "getwindowfocus":
            focus = {"terminal": self.TERMINAL, "browser": self.BROWSER,
                     "window": str(self.window)}.get(self.focus, str(FakeDesk.ROOT))
            return {"ok": True, "out": focus + "\n", "err": ""}
        if argv[1] == "getwindowgeometry":   # BadWindow once the window's process ended and took it with it
            number = int(argv[2])
            ok = 0 < number <= len(self.inner.windows) and number not in self.inner.dead
            return {"ok": ok, "out": "Window %d\n" % number if ok else "", "err": "" if ok else "X Error: BadWindow"}
        answer = self.inner.command("exec", {"argv": argv})
        return {"ok": answer["exit_code"] == 0, "out": answer["stdout"], "err": ""}


@unittest.skipUnless(_pillow(), "needs Pillow")
class LentDesktopRecordTest(unittest.TestCase):
    """The same states on a desk host's lent desktop: started from its terminal, never with exec, each record saying
    it is the lent desktop's."""

    def run_state(self, state, gone_after=None, lookup=None, **desk):
        home = tempfile.mkdtemp(prefix="ov-lent-home-")
        self.addCleanup(shutil.rmtree, home, True)
        fake = FakeLentDesk(home, **desk)
        via = LentDesktop(lookup or fake.lookup, show_s=1.0)
        command = fake.command
        if gone_after:
            def command(kind, v):
                out = fake.command(kind, v)
                fake.gone = fake.gone or (kind, v.get("action")) == gone_after
                return out
        records = measure_all(command, "/nonexistent", states=(state,), desk="desk-fixture", clock=fake.inner.clock,
                              sleep=lambda s: None, wait_s=0.5, via=via)
        self.assertEqual(fake.calls[-1], ("desk", "stop"), "every state ends its desktop")
        return records[state], fake

    def test_each_state_is_measured_through_the_terminal_and_named_lent(self):
        want = {"foreground": (True, "fixture"), "covered": (False, "cover"), "minimized": (False, "nothing")}
        for state, (visible, landed) in want.items():
            record, fake = self.run_state(state)
            self.assertEqual((record["surface"], record["status"], record["visible"], record["landed_on"],
                              record["teardown"]), ("lent_desktop", "measured", visible, landed, "clean"), record)
            self.assertNotIn("exec", [k for k, _ in fake.calls], "an agent on a lent desktop has no exec")
            self.assertIn(("input", "type"), fake.calls)
            self.assertGreater(record["app_drawn_ms"], 0)

    def test_the_private_desk_says_it_is_the_private_one(self):
        fake = FakeDesk()
        with tempfile.TemporaryDirectory() as tmp:
            record = measure("foreground", fake.command, tmp, clock=fake.clock, sleep=lambda s: None,
                             is_alive=fake.alive, wait_s=0.5)
        self.assertEqual((record["surface"], record["status"]), ("private_desk", "measured"))

    def test_a_sandbox_that_outlives_its_stop_is_left_running(self):
        record, _ = self.run_state("foreground", survives=True)
        self.assertEqual((record["status"], record["teardown"]), ("measured", "left_running"))
        record, _ = self.run_state("foreground", lookup=lambda desk: None)   # nothing to read or to check
        self.assertEqual((record["surface"], record["status"]), ("lent_desktop", "unknown"), record)
        self.assertIn("gone", record["why"], "a desktop that is gone is no empty log")

    def test_a_desktop_gone_before_the_click_is_unknown_not_failed(self):
        record, _ = self.run_state("foreground", gone_after=("screen", None))
        self.assertEqual((record["surface"], record["status"]), ("lent_desktop", "unknown"), record)
        self.assertIn("RuntimeError", record["why"])

    def test_a_logs_answer_that_is_an_error_is_no_empty_log(self):
        # The desktop's helper answers its logs with an error (the Python helper when a file there cannot be read):
        # the plugin's SandboxDesktop.logs() hands that on as no logs at all, which is not "the fixture never drew".
        from openvibe_computer.sandbox_desk import SandboxDesktop

        def failing(fake):
            helper = SandboxDesktop(lambda: [], lambda w, h: [], lambda name: None)
            helper.call = lambda op, timeout_s, **args: {"id": 1, "ok": False, "err": "[Errno 21] Is a directory"}
            return helper.logs()
        with mock.patch.object(FakeLentDesk, "logs", failing):
            record, _ = self.run_state("foreground")
        self.assertEqual((record["surface"], record["status"]), ("lent_desktop", "unknown"), record)
        self.assertIn("logs", record["why"])

    def test_the_terminal_is_clicked_beside_the_fixture_openbox_put_under_the_pointer(self):
        # CI on 948f1632 (openbox, the browser across the top, the terminal along the bottom): a new window goes under
        # the pointer, which is where the terminal was clicked to start it. The next click on the same line met the
        # fixture, not the terminal, so the cover and the minimize were never typed: "did not give it the keyboard".
        for state, (visible, landed) in (("foreground", (True, "fixture")), ("covered", (False, "cover")),
                                         ("minimized", (False, "nothing"))):
            record, fake = self.run_state(state, under_mouse=True)
            self.assertEqual((record["surface"], record["status"], record["visible"], record["landed_on"],
                              record["teardown"]), ("lent_desktop", "measured", visible, landed, "clean"),
                             (state, record))
            self.assertEqual(set(fake.typed_on), {"terminal"}, (state, "every line was typed into the terminal"))
            self.assertEqual(fake.calls.count(("input", "type")), {"foreground": 1}.get(state, 2), state)

    def test_a_window_on_the_terminal_keeps_the_typing_from_it(self):
        # The fixture drawn on part of the terminal's line: the terminal is clicked beside it, and the typed minimize
        # runs there. Across the whole line, no click can reach the terminal: nothing is typed and the minimize never
        # runs. That is no pass, and no claim about what the desktop can minimize either: unknown.
        import native_fixture
        with mock.patch.object(native_fixture, "AT", (520, HEIGHT - 120)):
            record, fake = self.run_state("minimized")
        self.assertEqual((record["status"], set(fake.typed_on)), ("measured", {"terminal"}), record)
        with mock.patch.object(native_fixture, "AT", (0, HEIGHT - 120)), \
                mock.patch.object(native_fixture, "SIZE", (WIDTH, 120)):
            record, fake = self.run_state("minimized")
        self.assertEqual(fake.calls.count(("input", "type")), 1, "only the fixture's start was typed")
        self.assertEqual((record["status"], record["landed_on"]), ("unknown", None), record)
        self.assertIn("windowminimize", record["why"])

    def test_a_typed_minimize_that_failed_is_unknown_not_unsupported(self):
        # The terminal ran xdotool and it failed: the request did not happen, which says nothing about the desktop.
        record, fake = self.run_state("minimized", minimize_exit=1)
        self.assertEqual((record["surface"], record["status"], record["landed_on"]), ("lent_desktop", "unknown", None),
                         record)
        self.assertIn("exit code 1", record["why"])
        self.assertEqual(fake.calls.count(("input", "click")), 2, "the terminal's two clicks, none on the fixture")
        self.assertEqual(self.run_state("minimized", wm=None)[0]["status"], "unsupported", "no window manager stays so")

    def test_the_terminal_is_typed_into_once_the_desktop_shows_it(self):
        # CI, 12-27: the harness clicked the terminal straight after desk start, before its terminal (and the browser,
        # which takes the keyboard when it shows) were on the screen, so the typed start went nowhere: "never drew".
        for state in ("foreground", "covered", "minimized"):
            record, fake = self.run_state(state, shows_ms=200)
            self.assertEqual((record["surface"], record["status"], record["teardown"]),
                             ("lent_desktop", "measured", "clean"), (state, record))
            self.assertGreater(record["app_drawn_ms"], 0)
        record, _ = self.run_state("foreground", shows_ms=5000)   # longer than the harness waits: no claim on the desk
        self.assertEqual((record["status"], record["visible"], record["teardown"]), ("unknown", None, "clean"), record)
        self.assertIn("never showed its terminal and browser", record["why"])
        record, _ = self.run_state("foreground", shows_ms=5000, browser=False)
        self.assertIn("never showed its terminal in", record["why"], "a desktop without a browser waits for none")

    def test_typing_the_terminal_did_not_get_is_unknown_not_failed(self):
        # The click did not give the terminal the keyboard (the browser kept it): nothing was typed, so the fixture
        # was never started. That is no "never drew" about the desk, and nothing goes to the browser.
        record, fake = self.run_state("foreground", steals=True)
        self.assertEqual((record["surface"], record["status"], record["visible"], record["teardown"]),
                         ("lent_desktop", "unknown", None, "clean"), record)
        self.assertIn("did not give it the keyboard", record["why"])
        self.assertNotIn(("input", "type"), fake.calls, "nothing typed into a window that is not the terminal")

    def test_a_window_gone_before_the_click_is_unknown_on_the_lent_desktop_too(self):
        # No pid from a terminal: whether a window still runs is asked of the desktop's display instead.
        for state, ends in (("foreground", (1, "ended")), ("covered", (2, "ended")), ("covered", (2, "unmapped")),
                            ("covered", (1, "ended")), ("minimized", (1, "ended"))):
            record, _ = self.run_state(state, ends=ends)
            self.assertEqual((record["surface"], record["status"], record["landed_on"], record["click_ms"]),
                             ("lent_desktop", "unknown", "unknown", None), (state, ends, record))
            self.assertIn("before the click", record["why"])


EXPECT = os.environ.get("OPENVIBE_EXPECT_X11") == "1"


def _missing():
    need = ["Xvfb", "xdotool"] + ([] if shutil.which("import") or shutil.which("scrot") else ["import or scrot"])
    return [t for t in need if not shutil.which(t)] + ([] if _pillow() else ["Pillow"]) + \
        ([] if sys.platform.startswith("linux") else ["Linux"])


def _real_plugin(test):
    """The computer plugin on this machine, trusted in a fresh folder: (its folder, its desks, command(kind, value))."""
    from openvibe_computer import Computer
    from openvibe_plugin import Runtime
    from test_computer import Out
    test.assertFalse(_missing(), "OPENVIBE_EXPECT_X11=1 needs %s" % _missing())
    work = tempfile.mkdtemp(prefix="ov-native-fixture-")
    test.addCleanup(shutil.rmtree, work, True)
    out = Out()
    plugin = Computer(platform="linux")
    rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
    rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [work], "notify": False}})
    test.addCleanup(plugin.desks.stop_all)
    n = [0]

    def command(kind, value):
        n[0] += 1
        cid = "f%d" % n[0]
        rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        r = out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"), timeout=30)
        test.assertEqual(r["op"], "ack", r)
        return r.get("data") or {}
    return work, plugin.desks, command


@unittest.skipIf(_missing() and not EXPECT, "needs %s" % _missing())
class RealNativeFixtureTest(unittest.TestCase):
    def test_each_state_on_a_real_desk(self):
        work, _, command = _real_plugin(self)
        records = measure_all(command, work, python=sys.executable)
        for record in records.values():
            print(json.dumps(record, sort_keys=True))
            self.assertEqual(record["teardown"], "clean", record)
        fg, cov, mini = records["foreground"], records["covered"], records["minimized"]
        self.assertEqual((fg["status"], fg["visible"], fg["landed_on"]), ("measured", True, "fixture"), fg)
        self.assertEqual((cov["status"], cov["visible"], cov["landed_on"]), ("measured", False, "cover"), cov)
        if mini["window_manager"]:
            self.assertEqual((mini["status"], mini["visible"]), ("measured", False), mini)
            self.assertNotEqual(mini["landed_on"], "fixture", mini)
        else:
            self.assertEqual(mini["status"], "unsupported", mini)


@unittest.skipUnless(os.environ.get("OPENVIBE_DESK_SANDBOX_TESTS"),
                     "a real lent desktop needs root, a delegated cgroup and the Node")
class RealLentNativeFixtureTest(unittest.TestCase):
    """CI's root step: the same states on a lent desktop in its own `openvibe-link desk-sandbox`, which installs the
    window where the sandbox sees it (native_fixture.LENT_APP)."""

    def test_each_state_on_a_real_lent_desktop(self):
        from openvibe_computer import Computer
        from openvibe_plugin import Runtime
        from test_computer import Out
        from native_fixture import LENT_APP
        self.assertTrue(os.path.exists(LENT_APP), "CI's root step installs the fixture window at %s" % LENT_APP)
        out = Out()
        plugin = Computer(platform="linux")
        tmp = tempfile.TemporaryDirectory(prefix="ov-desks-")
        self.addCleanup(tmp.cleanup)
        self.addCleanup(plugin.stop)
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        rt.dispatch({"op": "hello", "config": {"level": "trusted", "notify": False, "desk_isolation": "sandbox",
                                                "desk_egress": "none", "desk_shared_kinds": ["desktop"],
                                                "desk_dir": tmp.name}})
        self.assertEqual(out.msgs()[-1]["op"], "ready", out.msgs())
        n = [0]

        def command(kind, value):
            n[0] += 1
            cid = "n%d" % n[0]
            rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 60000})
            r = out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"), timeout=120)
            if r["op"] != "ack":
                raise RuntimeError("%s nack: %s" % (kind, r))
            return r.get("data") or {}

        records = measure_all(command, tmp.name, desk="desk-fixture", via=LentDesktop(plugin.desks.get))
        for record in records.values():
            print(json.dumps(record, sort_keys=True))
            self.assertEqual((record["surface"], record["teardown"]), ("lent_desktop", "clean"), record)
        fg, cov, mini = records["foreground"], records["covered"], records["minimized"]
        self.assertEqual((fg["status"], fg["visible"], fg["landed_on"]), ("measured", True, "fixture"), fg)
        self.assertEqual((cov["status"], cov["visible"], cov["landed_on"]), ("measured", False, "cover"), cov)
        self.assertIn(mini["status"], ("measured", "unsupported"), mini)
        self.assertNotEqual(mini["landed_on"], "fixture", mini)


@unittest.skipIf(_missing() and not EXPECT, "needs %s" % _missing())
class RealFreshDeskTest(unittest.TestCase):
    ROUNDS = 20

    def test_the_first_window_on_each_fresh_desk_is_shown(self):
        """A program opened as soon as desk start answers gets its window. A desk handed back while its window manager
        was still starting lost that window about one start in six (openbox on Ubuntu 24.04: the fixture's covered and
        minimized desks, CI 12-26), so twenty fresh desks in a row all but always met it without the wait."""
        work, desks, command = _real_plugin(self)
        if desks.window_manager() is None:
            self.assertFalse(EXPECT, "OPENVIBE_EXPECT_X11=1 needs a window manager (%s)" % ", ".join(WINDOW_MANAGERS))
            self.skipTest("needs a window manager (%s)" % ", ".join(WINDOW_MANAGERS))
        for i in range(self.ROUNDS):
            for name in os.listdir(work):   # each round its own log: an earlier round's drawing is not this one's
                os.unlink(os.path.join(work, name))
            record = measure("foreground", command, work, python=sys.executable)
            self.assertEqual((record["status"], record["landed_on"]), ("measured", "fixture"), (i, record))


if __name__ == "__main__":
    unittest.main()
