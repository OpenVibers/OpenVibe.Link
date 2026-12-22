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

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from native_fixture import STATES, measure  # noqa: E402


def _pillow():
    try:
        import PIL  # noqa: F401
        return True
    except ImportError:
        return False


class FakeDesk:
    """Windows stacked in start order; a click goes to the top mapped window under it, as on X11."""

    def __init__(self, wm="metacity", draws=True, survives=False):
        self.wm, self.draws, self.survives = wm, draws, survives
        self.now, self.windows, self.calls, self.running = 0, [], [], False

    def clock(self):
        self.now += 1_000_000
        return self.now

    def note(self, log, event, **fields):
        with open(log, "a") as f:
            f.write(json.dumps(dict(fields, event=event, t=self.clock())) + "\n")

    def command(self, kind, v):
        self.calls.append((kind, v.get("action") or v.get("argv", [""])[0]))
        if kind == "desk":
            self.running = v["action"] == "start"
            return {"running": self.running, "window_manager": self.wm}
        if kind == "exec" and v.get("detach"):
            a = dict(zip(v["argv"][3::2], v["argv"][4::2]))
            x, y = (int(n) for n in a["--at"].split(","))
            w, h = (int(n) for n in a["--size"].split("x"))
            win = {"log": a["--log"], "colour": a["--color"], "box": (x, y, x + w, y + h), "mapped": True}
            self.windows.append(win)
            if self.draws:
                self.note(win["log"], "drawn", window=len(self.windows), x=x, y=y, w=w, h=h)
            return {"started": True, "pid": len(self.windows)}
        if kind == "exec":
            win = self.windows[int(v["argv"][2]) - 1]
            if self.wm:
                win["mapped"] = False
                self.note(win["log"], "unmapped")
            return {"code": 0}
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
            for win in reversed(self.windows):
                x0, y0, x1, y1 = win["box"]
                if win["mapped"] and x0 <= v["x"] < x1 and y0 <= v["y"] < y1:
                    self.note(win["log"], "click", x=v["x"], y=v["y"])
                    break
            return {}
        raise AssertionError(kind)

    def alive(self, pid):
        return self.running or self.survives


@unittest.skipUnless(_pillow(), "needs Pillow")
class FixtureRecordTest(unittest.TestCase):
    def run_state(self, state, **desk):
        fake = FakeDesk(**desk)
        with tempfile.TemporaryDirectory() as tmp:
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


EXPECT = os.environ.get("OPENVIBE_EXPECT_X11") == "1"


def _missing():
    need = ["Xvfb", "xdotool"] + ([] if shutil.which("import") or shutil.which("scrot") else ["import or scrot"])
    return [t for t in need if not shutil.which(t)] + ([] if _pillow() else ["Pillow"]) + \
        ([] if sys.platform.startswith("linux") else ["Linux"])


@unittest.skipIf(_missing() and not EXPECT, "needs %s" % _missing())
class RealNativeFixtureTest(unittest.TestCase):
    def test_each_state_on_a_real_desk(self):
        from openvibe_computer import Computer
        from openvibe_plugin import Runtime
        from test_computer import Out
        self.assertFalse(_missing(), "OPENVIBE_EXPECT_X11=1 needs %s" % _missing())
        work = tempfile.mkdtemp(prefix="ov-native-fixture-")
        self.addCleanup(shutil.rmtree, work, True)
        out = Out()
        plugin = Computer(platform="linux")
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [work], "notify": False}})
        self.addCleanup(plugin.desks.stop_all)
        n = [0]

        def command(kind, value):
            n[0] += 1
            cid = "f%d" % n[0]
            rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
            r = out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"), timeout=30)
            self.assertEqual(r["op"], "ack", r)
            return r.get("data") or {}

        records = {state: measure(state, command, work, python=sys.executable) for state in STATES}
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


if __name__ == "__main__":
    unittest.main()
