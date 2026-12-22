"""A desk's picture says whether it is new and whether it shows anything (plan item 170).

The 12-13 checks of Computer's live view: the picture loaded with a width and a height and stayed white. A size is not
content, so each picture of a desk carries frame {seq, changed, blank}.
"""
import base64
import io
import os
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from PIL import Image, ImageDraw  # noqa: E402

from openvibe_computer import frames  # noqa: E402
from test_computer import reply  # noqa: E402
import test_desk  # noqa: E402


def jpeg(text=None, colour="white", size=(640, 400)):
    im = Image.new("RGB", size, colour)
    if text:
        ImageDraw.Draw(im).text((40, 40), text, fill="black")
    buf = io.BytesIO()
    im.save(buf, "JPEG", quality=70)
    return buf.getvalue()


def shot(data):
    return {"format": "jpeg", "width": 640, "height": 400, "content_b64": base64.b64encode(data).decode("ascii")}


class BlankTest(unittest.TestCase):
    def test_one_colour_is_blank_and_a_word_is_not(self):
        self.assertTrue(frames.blank(jpeg()))
        self.assertTrue(frames.blank(jpeg(colour="black", size=(1600, 900))))
        self.assertFalse(frames.blank(jpeg("Sign in")))
        self.assertIsNone(frames.blank(b"not a picture"))

    def test_without_pillow_it_does_not_guess(self):
        white = jpeg()
        with mock.patch.dict(sys.modules, {"PIL": None}):
            self.assertIsNone(frames.blank(white))
            out = frames.Frames().note("desk-a", shot(white))
        self.assertEqual(out["frame"], {"seq": 1, "changed": True})


class FramesTest(unittest.TestCase):
    def test_the_counter_moves_only_when_the_picture_does(self):
        f = frames.Frames()
        white, page = jpeg(), jpeg("Example Domain")
        self.assertEqual(f.note("desk-a", shot(white))["frame"], {"seq": 1, "changed": True, "blank": True})
        self.assertEqual(f.note("desk-a", shot(white))["frame"], {"seq": 1, "changed": False, "blank": True})
        self.assertEqual(f.note("desk-a", shot(page))["frame"], {"seq": 2, "changed": True, "blank": False})
        # Each desk counts its own pictures.
        self.assertEqual(f.note("desk-b", shot(page))["frame"]["seq"], 1)
        f.forget("desk-a")
        self.assertEqual(f.note("desk-a", shot(page))["frame"], {"seq": 1, "changed": True, "blank": False})

    def test_it_keeps_the_picture_and_stays_bounded(self):
        f = frames.Frames(max_desks=2)
        s = shot(jpeg())
        out = f.note("a", s)
        self.assertEqual({k: v for k, v in out.items() if k != "frame"}, s)
        self.assertNotIn("frame", s, "the answer is a copy")
        f.note("b", s)
        f.note("c", s)
        self.assertEqual(list(f.last), ["b", "c"])
        self.assertEqual(f.note("x", {"format": "png"}), {"format": "png"})
        self.assertEqual(f.note("x", {"content_b64": "@@"}), {"content_b64": "@@"})


class DeskScreenFramesTest(unittest.TestCase):
    # The desk tests' harness (a fake display desk, recorded processes), without running their tests again here.
    boot = test_desk.DeskPluginTest.boot
    cmd = test_desk.DeskPluginTest.cmd

    def test_a_browser_desk_says_white_then_fresh_content(self):
        self.boot("trusted", max_desks=1)
        pictures = [jpeg(), jpeg(), jpeg("Example Domain")]

        class Page(test_desk.FakePageBrowser):
            def screenshot(self, max_width):
                self.calls.append(("screenshot", max_width))
                return shot(pictures.pop(0) if pictures else jpeg("Example Domain"))
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: Page(binary, profile, headless, env)
        reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))

        def look():
            r = reply(self.out, self.cmd("screen", {"desk": "desk-a", "max_width": 640}))
            self.assertEqual(r["op"], "ack", r)
            self.assertEqual((r["data"]["width"], r["data"]["height"]), (640, 400))
            return r["data"]["frame"]
        self.assertEqual(look(), {"seq": 1, "changed": True, "blank": True}, "a size alone is not a picture")
        self.assertEqual(look(), {"seq": 1, "changed": False, "blank": True}, "the same picture again is not fresh")
        self.assertEqual(look(), {"seq": 2, "changed": True, "blank": False})
        # A stopped desk starts its count again.
        reply(self.out, self.cmd("desk", {"action": "stop", "desk": "desk-a"}))
        reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))
        self.assertEqual(look(), {"seq": 1, "changed": True, "blank": False})
        self.plugin.stop()

    def test_a_display_desk_carries_it_and_the_own_screen_does_not(self):
        self.boot("trusted")
        reply(self.out, self.cmd("desk", {"action": "start", "width": 1000, "height": 500}))
        with mock.patch.object(self.plugin, "_screen", return_value=shot(jpeg("Terminal"))):
            r = reply(self.out, self.cmd("screen", {"desk": "private"}))
            self.assertEqual(r["data"]["frame"], {"seq": 1, "changed": True, "blank": False}, r)
            r = reply(self.out, self.cmd("screen", {}))
            self.assertEqual(r["op"], "ack", r)
            self.assertNotIn("frame", r["data"])
        self.plugin.stop()


if __name__ == "__main__":
    unittest.main()
