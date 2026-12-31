"""The desk acceptance check (plan item 170): a size is not a page, and a desk passes only when a real page shows and a
read, a click and typing on it all work. The 12-13 checks of Computer's live view are its failing cases."""
import base64
import io
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)

import desk_acceptance as acc  # noqa: E402
from openvibe_computer.browser import find_binary  # noqa: E402
from openvibe_computer.fence import fence  # noqa: E402
from PIL import Image, ImageDraw  # noqa: E402

WORD = "c0ffee42"
URL = "http://127.0.0.1:9/check"


class FakeDesk:
    """A browser desk showing acc.page(WORD), as the plugin answers it, with one fault at a time switched on."""

    def __init__(self, *faults, size=(1280, 800)):
        self.faults, self.size = set(faults), size
        self.version, self.pressed, self.typed, self.focus = 0, 0, "", False
        self.calls = []

    def picture(self, width):
        w, h = width, width * self.size[1] // self.size[0]
        im = Image.new("RGB", self.size, "white")
        if "white" not in self.faults:
            draw = ImageDraw.Draw(im)
            if "other_page" not in self.faults:
                draw.rectangle((0, 0, self.size[0], 119), fill=acc.BAND)
            draw.text((80, 480), "%d %d %s" % (self.version, self.pressed, self.typed), fill="black", font_size=24)
        buf = io.BytesIO()
        im.resize((w, h)).save(buf, "JPEG", quality=75)
        shot = {"format": "jpeg", "width": w, "height": h, "content_b64": base64.b64encode(buf.getvalue()).decode()}
        seq = 100 if "stale" in self.faults else 100 + self.version
        if "no_frame" not in self.faults:
            shot["frame"] = {"seq": seq, "changed": seq != getattr(self, "seen", None), "blank": "white" in self.faults}
        self.seen = seq
        return shot

    def text(self):
        lines = ["Press", "Word " + ("0ther000" if "swapped" in self.faults and self.version else WORD)]
        if self.typed:
            lines.append("Typed: " + self.typed)
        elif self.pressed:
            lines.append("Pressed %d" % self.pressed)
        return {"url": URL, "text": fence("\n".join(lines), origin="http://127.0.0.1:9")[0]}

    def command(self, kind, value):
        self.calls.append((kind, value.get("action")))
        if kind in self.faults:
            raise TimeoutError
        if kind == "desk":
            return {"running": value["action"] == "start", "width": self.size[0], "height": self.size[1]}
        if kind == "screen":
            return self.picture(value["max_width"])
        if kind == "browser" and value["action"] == "open":
            if "no_open" in self.faults:
                raise acc.Refused("not_ready", "the browser did not answer")
            return self.text()
        if kind == "browser":
            return self.text()
        if value["action"] == "type":
            if self.focus and "lost_typing" not in self.faults:
                self.typed += value["text"]
                self.version += 1
            return {"done": True}
        if value["seq"] != (100 if "stale" in self.faults else 100 + self.version):
            raise acc.Refused("expired", "take a new one")   # the plugin refuses a click aimed at an older picture
        x, y = value["x"] * self.size[0] // value["width"], value["y"] * self.size[1] // value["height"]
        if 80 <= x < 320 and 200 <= y < 280 and "dead_click" not in self.faults:
            self.pressed += 2 if "twice" in self.faults else 1
            self.version += 1
        elif 80 <= x < 480 and 340 <= y < 400:
            self.focus = True
            self.version += 1
        return {"done": True}


def results(record):
    return {name: c["result"] for name, c in record["checks"].items()}, record["result"]


class AcceptanceTest(unittest.TestCase):
    def check(self, *faults):
        desk = FakeDesk(*faults)
        record = acc.run(desk, URL, WORD)
        self.assertEqual((record["schema"], desk.calls[0], desk.calls[-1]),
                         (acc.SCHEMA, ("desk", "start"), ("desk", "stop")), "the desk is always stopped")
        return record

    def test_a_desk_that_works_passes_all_five(self):
        self.assertEqual(results(self.check()), ({n: "passed" for n in acc.CHECKS}, "passed"))
        for size in ((1000, 500), (1600, 900)):   # aimed in the picture's own size, whatever the desk's
            with self.subTest(size):
                self.assertEqual(acc.run(FakeDesk(size=size), URL, WORD)["result"], "passed")

    def test_a_white_picture_with_a_size_is_not_painted(self):
        # 12-13, later Bot/Run sample: the canvas loaded with a size and stayed white.
        record = self.check("white")
        self.assertEqual((record["checks"]["painted"]["result"], record["result"]), ("failed", "failed"))
        self.assertIn("a size, not a page", record["checks"]["painted"]["why"])

    def test_a_picture_of_something_else_is_not_the_page(self):
        record = self.check("other_page")
        self.assertEqual((record["checks"]["painted"]["result"], record["result"]), ("failed", "failed"))

    def test_a_page_that_never_opened_fails_and_nothing_else_passes(self):
        # 12-13, both placements: no paint, no navigation; Stop returning home proves none of it.
        checks, result = results(self.check("no_open", "white"))
        self.assertEqual((checks, result), ({"opened": "failed", "painted": "failed", "read": "unknown",
                                             "click": "unknown", "type": "unknown"}, "failed"))

    def test_a_picture_without_a_frame_is_never_passed(self):
        checks, result = results(self.check("no_frame"))
        self.assertEqual((checks["painted"], checks["click"], checks["type"], result), ("unknown",) * 4)

    def test_a_view_that_never_shows_a_newer_picture_fails(self):
        checks, result = results(self.check("stale"))
        self.assertEqual((checks["painted"], checks["read"], checks["click"], checks["type"], result),
                         ("passed", "passed", "failed", "failed", "failed"))

    def test_a_click_that_does_nothing_lands_twice_or_lands_elsewhere_fails(self):
        # Late or twice, and changed while it waited: another page took the desk after the click.
        for fault, why in (("dead_click", "did not reach"), ("twice", "landed twice"), ("swapped", "another page")):
            with self.subTest(fault):
                record = self.check(fault)
                self.assertEqual((record["checks"]["click"]["result"], record["result"]), ("failed", "failed"))
                self.assertIn(why, record["checks"]["click"]["why"])

    def test_typing_that_never_reaches_the_field_fails(self):
        checks, result = results(self.check("lost_typing"))
        self.assertEqual((checks["click"], checks["type"], result), ("passed", "failed", "failed"))

    def test_no_answer_is_unknown_not_a_pass(self):
        # A command the desk never answers confirms nothing: what needed it is unknown, never passed or failed.
        for kind, silent in (("screen", ("painted", "click", "type")), ("browser", ("opened", "read", "click", "type")),
                             ("input", ("click", "type"))):
            with self.subTest(kind):
                checks, result = results(self.check(kind))
                self.assertEqual((checks, result), ({n: "unknown" if n in silent else "passed" for n in acc.CHECKS},
                                                    "unknown"))


@unittest.skipUnless(find_binary(shutil.which, sys.platform), "no Chromium-family browser on this machine")
class RealDeskAcceptanceTest(unittest.TestCase):
    def machine(self):
        folder = tempfile.mkdtemp(prefix="ov-desk-accept-")
        self.addCleanup(lambda: shutil.rmtree(folder, ignore_errors=True))
        # CI runners refuse the user namespaces Chrome's sandbox needs; a person's machine does not.
        m = acc.Local(folder, ["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(m.close)
        return m

    def run_on(self, body, word):
        url, close = acc.serve(body)
        self.addCleanup(close)
        return acc.run(self.machine(), url, word)

    def test_a_real_browser_desk_shows_the_page_and_reads_clicks_and_types(self):
        word = acc.word()
        record = self.run_on(acc.page(word), word)
        self.assertEqual(results(record), ({n: "passed" for n in acc.CHECKS}, "passed"), record)

    def test_a_real_white_page_fails_as_the_12_13_checks_did(self):
        record = self.run_on(b"<!doctype html><title>OpenVibe desk check</title>", acc.word())
        checks, result = results(record)
        self.assertEqual((checks["opened"], checks["painted"], result), ("failed", "failed", "failed"), record)


if __name__ == "__main__":
    unittest.main()
