"""Plan item 24: a person's takeover guided to the exact field, with the image slot and crop checked (guide.py)."""
import http.server
import io
import json
import os
import shutil
import socketserver
import struct
import sys
import tempfile
import threading
import time
import unittest
import zlib

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer.browser import Browser, find_binary  # noqa: E402
from openvibe_computer.guide import GuideError, clean_expect, clean_why, verdict  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_browser import PUBLIC, FakeBrowser  # noqa: E402
from test_computer import Out, reply  # noqa: E402

SQUARE = clean_expect({"aspect": "1:1", "min_width": 400})


class VerdictTest(unittest.TestCase):
    def test_states_from_what_the_page_reports(self):
        cases = [
            (None, "gone"),
            ({"found": False}, "gone"),
            ({"found": True, "kind": "file", "has_file": False, "others_changed": 0}, "waiting"),
            ({"found": True, "kind": "file", "has_file": False, "others_changed": 1}, "other_slot"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": False}, "not_image"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 800, "height": 800}, "ready"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 805, "height": 800}, "ready"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 1600, "height": 900}, "wrong_crop"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 200, "height": 200}, "wrong_crop"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 0, "height": 0}, "wrong_crop"),
            ({"found": True, "kind": "img", "has_file": False}, "waiting"),
            ({"found": True, "kind": "img", "has_file": True, "is_image": True, "width": 512, "height": 512}, "ready"),
            ({"found": True, "kind": "text", "has_value": False}, "waiting"),
            ({"found": True, "kind": "text", "has_value": True}, "ready"),
        ]
        for seen, state in cases:
            self.assertEqual(verdict(seen, SQUARE)["state"], state, seen)

    def test_the_words_name_the_size_and_the_shape_asked(self):
        out = verdict({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 1600, "height": 900}, SQUARE)
        self.assertEqual(out, {"state": "wrong_crop", "width": 1600, "height": 900,
                               "say": "This picture is 1600 × 900. This slot wants square (1:1): crop it to that."})
        self.assertIsNone(verdict({"found": True, "kind": "file", "has_file": False}, SQUARE)["say"],
                          "waiting keeps the agent's own words")
        anything = verdict({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 1600, "height": 900}, None)
        self.assertEqual(anything["state"], "ready", "without a crop asked, any picture fits")

    def test_what_it_accepts(self):
        self.assertEqual(clean_why("  Choose   the\nphoto  "), "Choose the photo")
        for bad in (None, "", "   ", "x" * 161, 5):
            with self.assertRaises(GuideError):
                clean_why(bad)
        self.assertIsNone(clean_expect(None))
        self.assertEqual(clean_expect({"aspect": "16:9"}), {"image": True, "aspect": (16, 9)})
        for bad in ({"aspect": "wide"}, {"aspect": "0:1"}, {"min_width": 0}, {"min_width": True}, {"crop": 1},
                    {"image": "yes"}, {"image": False, "aspect": "1:1"}, "1:1"):
            with self.assertRaises(GuideError):
                clean_expect(bad)


class GuidingBrowser(FakeBrowser):
    def guide(self, selector, why, expect=None):
        self.calls.append(("guide", selector, why, expect))
        return {"state": "waiting", "say": None, "selector": selector}

    def guide_check(self):
        self.calls.append(("guide_check",))
        return {"state": "ready", "say": "This picture fits. Hand it back when you are done.", "width": 800, "height": 800}

    def guide_end(self):
        self.calls.append(("guide_end",))
        return {"done": True, "was_shown": True}


class GuideCommandTest(unittest.TestCase):
    def boot(self, level):
        self.made = []

        def factory(binary, profile, headless):
            b = GuidingBrowser(binary, profile, headless)
            self.made.append(b)
            return b

        self.out = Out()
        self.plugin = Computer(env={}, platform="linux", which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                               browser_factory=factory, resolve=lambda h: PUBLIC.get(h, []))
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [HERE]}})
        self.n = 0

    def cmd(self, value):
        self.n += 1
        cid = "g%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": "browser", "value": value, "deadline_ms": 30000})
        return reply(self.out, cid)

    def test_guiding_draws_without_asking_and_never_acts(self):
        # At ask, acting waits for the owner; guiding is the takeover itself, so it answers at once.
        self.boot("ask")
        got = self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo",
                        "expect": {"image": True, "aspect": "1:1", "min_width": 400}})
        self.assertEqual((got["op"], got["data"]["state"]), ("ack", "waiting"), got)
        self.assertEqual(self.cmd({"action": "guide_check"})["data"]["state"], "ready")
        self.assertEqual(self.cmd({"action": "guide_end"})["data"], {"done": True, "was_shown": True})
        self.assertEqual(self.made[0].calls, [
            ("guide", "#avatar", "Choose your profile photo", {"image": True, "aspect": (1, 1), "min_width": 400}),
            ("guide_check",), ("guide_end",)])
        self.assertFalse(any(m.get("name") == "approval" for m in self.out.msgs() if m.get("op") == "event"))

    def test_what_it_refuses_before_any_browser_starts(self):
        self.boot("ask")
        for value in ({"action": "guide", "why": "Choose a photo"},
                      {"action": "guide", "selector": "#a", "why": ""},
                      {"action": "guide", "selector": "#a", "why": "x" * 200},
                      {"action": "guide", "selector": "#a", "why": "ok", "expect": {"aspect": "square"}}):
            got = self.cmd(value)
            self.assertEqual((got["op"], got["fault_code"]), ("nack", "bad_value"), value)
        self.assertEqual(self.made, [])


def png(width, height):
    """A plain grey PNG of the given size, made here so the test needs no image library."""
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data) & 0xffffffff)
    rows = b"".join(b"\x00" + b"\x80" * width for _ in range(height))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 0, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(rows)) + chunk(b"IEND", b""))


class Page(http.server.SimpleHTTPRequestHandler):
    BODY = (b"<!doctype html><title>Profile</title><meta name=viewport content='width=device-width'>"
            b"<style>body{margin:0;font:16px sans-serif}.pad{height:900px}label{display:inline-block;padding:14px 20px;border:1px solid}</style>"
            b"<div class=pad></div><p>Your profile</p>"
            b"<label id=pick for=avatar>Upload photo</label><input id=avatar type=file accept='image/*' style='display:none'>"
            b"<p>Cover</p><input id=cover type=file accept='image/*'>"
            b"<input id=pw type=password><div class=pad></div>")

    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.send_header("Content-Length", str(len(self.BODY)))
        self.end_headers()
        self.wfile.write(self.BODY)

    def log_message(self, *a):
        pass


@unittest.skipUnless(find_binary(shutil.which, sys.platform), "no Chromium-family browser on this machine")
class RealGuideTest(unittest.TestCase):
    def put(self, b, selector, path):
        obj = b.call("Runtime.evaluate", {"expression": "document.querySelector(%s)" % json.dumps(selector)})["result"]
        b.call("DOM.setFileInputFiles", {"files": [path], "objectId": obj["objectId"]})

    def geometry(self, b):
        return b._eval("""(() => { const g = window.__ovGuide; const q = (e) => { const r = e.getBoundingClientRect();
            return [r.left, r.top, r.right, r.bottom]; };
            const ring = g.box.querySelector('.ring'), cs = getComputedStyle(ring);
            return { field: q(g.target), ring: q(ring), border: parseFloat(cs.borderTopWidth), say: q(g.say),
                     text: g.say.textContent, cls: g.box.className, hit: document.elementFromPoint(
                       (q(g.target)[0] + q(g.target)[2]) / 2, (q(g.target)[1] + q(g.target)[3]) / 2) === g.target }; })()""")

    def test_the_outline_sits_around_the_field_and_follows_the_person(self):
        srv = socketserver.TCPServer(("127.0.0.1", 0), Page)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        tmp = tempfile.mkdtemp(prefix="ov-guide-")
        self.addCleanup(lambda: shutil.rmtree(tmp, ignore_errors=True))
        files = {}
        for name, (w, h) in {"square": (600, 600), "wide": (640, 360), "small": (100, 100)}.items():
            files[name] = os.path.join(tmp, name + ".png")
            with open(files[name], "wb") as f:
                f.write(png(w, h))
        files["text"] = os.path.join(tmp, "notes.txt")
        with open(files["text"], "w") as f:
            f.write("not a picture")
        b = Browser(find_binary(shutil.which, sys.platform), os.path.join(tmp, "profile"),
                    extra_args=["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(b.close)
        b.open("http://127.0.0.1:%d/" % srv.server_address[1])

        with self.assertRaises(Exception) as refused:
            b.guide("#pw", "Type your password")
        self.assertEqual(refused.exception.code, "not_allowed", "a sign-in field is never guided")
        with self.assertRaises(Exception):
            b.guide("input[type=file]", "Choose a photo")   # two match: name exactly one

        out = b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertEqual((out["state"], out["selector"]), ("waiting", "#avatar"))
        time.sleep(0.2)
        g = self.geometry(b)
        fl, ft, fr, fb = g["field"]
        rl, rt, rr, rb = g["ring"]
        self.assertTrue(fr - fl > 0 and fb - ft > 0, "the hidden file field is outlined at its visible label")
        self.assertTrue(rl + g["border"] <= fl and rt + g["border"] <= ft and rr - g["border"] >= fr and rb - g["border"] >= fb,
                        "the ring's border is drawn outside the field: %r" % g)
        sl, st, sr, sb = g["say"]
        self.assertTrue(sb <= ft or st >= fb, "the words sit above or below the field, never on it: %r" % g)
        self.assertTrue(0 <= sl and sr <= b._eval("innerWidth"), "the words stay on the screen")
        self.assertTrue(g["hit"], "a click in the middle of the field reaches the field")
        self.assertEqual(g["text"], "Choose your profile photo")
        self.assertNotIn("Choose your profile photo", b.read()["text"], "the words are not page text for the agent")

        self.put(b, "#cover", files["square"])
        self.assertEqual(b.guide_check()["state"], "other_slot", "a picture in another slot is caught")
        self.assertIn("different slot", self.geometry(b)["text"])
        self.put(b, "#avatar", files["text"])
        self.assertEqual(b.guide_check()["state"], "not_image")
        self.put(b, "#avatar", files["wide"])
        out = b.guide_check()
        self.assertEqual((out["state"], out["width"], out["height"]), ("wrong_crop", 640, 360))
        self.assertEqual(self.geometry(b)["cls"], "box wrong")
        self.put(b, "#avatar", files["small"])
        self.assertEqual(b.guide_check()["state"], "wrong_crop", "too small for the slot")
        self.put(b, "#avatar", files["square"])
        out = b.guide_check()
        self.assertEqual((out["state"], out["width"], out["height"]), ("ready", 600, 600))
        g = self.geometry(b)
        self.assertEqual((g["cls"], g["text"]), ("box ready", "This picture fits. Hand it back when you are done."))
        self.assertNotIn("square.png", json.dumps(out), "the file's name never leaves the page")

        self.assertEqual(b.guide_end(), {"done": True, "was_shown": True})
        self.assertEqual(b._eval("document.querySelectorAll('[data-ov-guide]').length"), 0)
        self.assertEqual(b.guide_check()["state"], "gone")
        b.close()


if __name__ == "__main__":
    unittest.main()
