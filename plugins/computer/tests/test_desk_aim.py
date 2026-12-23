"""Input aimed at a desk's picture (plan item 170): mapped with that picture's own size, refused once it is old.

A click is aimed at a picture. When the desk has shown another one since, the point lands on whatever is there now, and
a width and height the agent guessed map it to the wrong place: so an input may name its picture's frame seq.
"""
import os
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_plugin import Fault  # noqa: E402

from openvibe_computer import frames  # noqa: E402
from test_computer import reply  # noqa: E402
from test_desk_frames import jpeg, shot  # noqa: E402
import test_desk  # noqa: E402


class AimedTest(unittest.TestCase):
    def test_the_size_is_the_pictures_own_and_an_old_picture_is_refused(self):
        f = frames.Frames()
        with self.assertRaises(frames.Stale):
            f.aimed("d", 1)   # no picture yet
        f.note("d", shot(jpeg("A")))
        self.assertEqual(f.aimed("d", 1), (640, 400))
        f.note("d", shot(jpeg("A", size=(1280, 800)), size=(1280, 800)))   # the same picture, bigger
        with self.assertRaises(ValueError):
            f.aimed("d", 1)   # answered at two sizes: which one was it aimed at?
        self.assertEqual(f.aimed("d", 1, 1280, 800), (1280, 800))
        self.assertEqual(f.aimed("d", 1, 640, 400), (640, 400))
        with self.assertRaises(ValueError) as e:
            f.aimed("d", 1, 100, 100)
        self.assertNotIsInstance(e.exception, frames.Stale)
        f.note("d", shot(jpeg()))   # the page went white: another picture
        with self.assertRaises(frames.Stale):
            f.aimed("d", 1)
        self.assertEqual(f.aimed("d", 2), (640, 400), "a new picture keeps only its own size")
        with self.assertRaises(frames.Stale):
            f.aimed("d", 3)
        f.forget("d")
        with self.assertRaises(frames.Stale):
            f.aimed("d", 2)


class DeskInputAimedTest(unittest.TestCase):
    boot = test_desk.DeskPluginTest.boot
    cmd = test_desk.DeskPluginTest.cmd

    def browser_desk(self, pages):
        test = self

        class Page(test_desk.FakePageBrowser):
            def __init__(self, *a, **kw):
                super().__init__(*a, **kw)
                test.page = self

            def screenshot(self, max_width):
                size = (max_width, max_width * 5 // 8)
                return shot(jpeg(pages[0], size=size), size=size)
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: Page(binary, profile, headless, env)
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))["op"], "ack")

    def look(self, width=640):
        r = reply(self.out, self.cmd("screen", {"desk": "desk-a", "max_width": width}))
        self.assertEqual(r["op"], "ack", r)
        return r["data"]["frame"]["seq"]

    def click(self, **v):
        return reply(self.out, self.cmd("input", dict({"action": "click", "desk": "desk-a"}, **v)))

    def mice(self):
        return [c for c in self.page.calls if c[0] == "mouse"]

    def test_a_browser_desk_maps_with_the_pictures_size_and_refuses_an_old_one(self):
        self.boot("trusted", max_desks=1)
        pages = ["Example Domain"]
        self.browser_desk(pages)
        self.assertEqual(self.look(640), 1)
        r = self.click(x=320, y=200, seq=1)   # the middle of the 640 x 400 picture: the middle of the 1280 x 800 page
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.mice(), [("mouse", "click", 640, 400)])
        r = self.click(x=320, y=200, seq=1, width=1000, height=500)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), "a size the picture was not answered at")
        pages[0] = None   # the page went white
        self.assertEqual(self.look(640), 2)
        r = self.click(x=320, y=200, seq=1)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "expired"), r)
        self.assertIn("take a new one", r.get("fault_message", "") or str(r))
        self.assertEqual(len(self.mice()), 1, "nothing moved for the old picture")
        self.assertEqual(self.look(1280), 2)   # the same picture, bigger: now give its width and height
        self.assertEqual(self.click(x=640, y=400, seq=2)["fault_code"], "bad_value")
        self.assertEqual(self.click(x=640, y=400, seq=2, width=1280, height=800)["op"], "ack")
        self.assertEqual(self.mice()[-1], ("mouse", "click", 640, 400))
        self.plugin.stop()

    def test_a_picture_that_goes_old_while_waiting_is_refused_when_it_runs(self):
        self.boot("trusted", max_desks=1)
        pages = ["Example Domain"]
        self.browser_desk(pages)
        self.look()
        run, _ = self.plugin._input_op("page", {"action": "click", "x": 1, "y": 1, "seq": 1},
                                       env={"DISPLAY": ":1"}, desk="desk-a")
        pages[0] = None
        self.assertEqual(self.look(), 2)
        with self.assertRaises(Fault) as e:
            run()
        self.assertEqual(e.exception.code, "expired")
        self.assertEqual(self.mice(), [])
        self.plugin.stop()

    def test_a_display_desk_maps_with_the_pictures_size_and_the_own_screen_has_no_seq(self):
        self.boot("trusted")
        reply(self.out, self.cmd("desk", {"action": "start", "width": 1000, "height": 500}))
        with mock.patch.object(self.plugin, "_screen", return_value=shot(jpeg("Terminal", size=(500, 250)), size=(500, 250))):
            r = reply(self.out, self.cmd("screen", {"desk": "private"}))
        self.assertEqual(r["data"]["frame"]["seq"], 1, r)
        self.calls.clear()
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 250, "y": 125, "seq": 1, "desk": "private"}))
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual((r["data"]["x"], r["data"]["y"]), (500, 250))
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 250, "y": 125, "seq": 1}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), "the own screen has no picture numbers")
        for bad in (0, True, "1", 1.0):
            r = reply(self.out, self.cmd("input", {"action": "click", "x": 1, "y": 1, "seq": bad, "desk": "private"}))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), bad)
        r = reply(self.out, self.cmd("input", {"action": "type", "text": "hi", "seq": 1, "desk": "private"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), "seq is for a point")
        self.plugin.stop()


if __name__ == "__main__":
    unittest.main()
