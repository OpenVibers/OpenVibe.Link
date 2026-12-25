"""Input aimed at a desk's picture (plan item 170): mapped with that picture's own size, refused once it is old.

A click is aimed at a picture. When the desk has shown another one since, the point lands on whatever is there now, and
a width and height the agent guessed map it to the wrong place: so an input may name its picture's frame seq.
"""
import os
import sys
import threading
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_plugin import Fault  # noqa: E402

from openvibe_computer import frames  # noqa: E402
from test_computer import reply  # noqa: E402
from test_desk_frames import FromOne, jpeg, shot  # noqa: E402
import test_desk  # noqa: E402


class AimedTest(FromOne):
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

    def test_a_picture_of_an_ended_run_is_never_the_next_runs(self):
        # Review of d66f897: each run of a desk counted from one again, so a click aimed at picture 1 of a run that had
        # ended matched picture 1 of the next run (at the same size) and landed on whatever that run showed.
        f = frames.Frames(max_desks=1)
        f.note("d", shot(jpeg("A")))
        self.assertEqual(f.aimed("d", 1), (640, 400))
        for gone in (lambda: f.forget("d"), f.forget_all, lambda: f.note("other", shot(jpeg("B")))):   # stop, halt, evicted
            gone()
            with self.assertRaises(frames.Stale):
                f.aimed("d", 1)   # the new run has no picture yet
            seq = f.note("d", shot(jpeg("A")))["frame"]["seq"]   # the same picture as before, at the same size
            self.assertGreater(seq, 1, "a number of an ended run is not used again")
            for old in range(1, seq):
                with self.assertRaises(frames.Stale, msg=old):
                    f.aimed("d", old)
            self.assertEqual(f.aimed("d", seq), (640, 400))

    def test_without_pillow_a_picture_it_cannot_compare_is_not_the_one_aimed_at(self):
        # Review of aa172d8: without Pillow, picture A at 640 and then another picture B at 1280 kept the same number
        # (they cannot be compared), so a click aimed at A with A's own size was mapped and sent onto B.
        f = frames.Frames()
        a, b = shot(jpeg("A")), shot(jpeg("B", size=(1280, 800)), size=(1280, 800))
        with mock.patch.dict(sys.modules, {"PIL": None}):
            seq = f.note("d", a)["frame"]["seq"]
            self.assertEqual(f.aimed("d", seq), (640, 400))
            # Main's rule (#263): a picture that cannot be compared leaves out changed and keeps seq.
            self.assertEqual(f.note("d", b)["frame"], {"seq": seq})
            with self.assertRaises(frames.Stale):
                f.aimed("d", seq, 640, 400)      # aimed at A: A may not be what the desk shows now
            with self.assertRaises(ValueError):
                f.aimed("d", seq)                # without its size it cannot tell A's aim from B's
            self.assertEqual(f.aimed("d", seq, 1280, 800), (1280, 800))
            # Another format at the same size (a PNG after a JPEG) cannot be told apart either: refused.
            f.note("d", shot(b"\x89PNG not compared", "png"))
            with self.assertRaises(frames.Stale):
                f.aimed("d", seq, 640, 400)
            # A picture that does change (the same encoding, other bytes) has a new number, and no doubt is left.
            fresh = f.note("d", shot(b"\x89PNG another", "png"))["frame"]
            self.assertEqual(fresh, {"seq": seq + 1, "changed": True})
            self.assertEqual(f.aimed("d", seq + 1), (640, 400))

    def test_a_picture_answered_after_a_later_one_is_not_the_current_one(self):
        # Review of aa172d8: a picture asked for first and answered last (a slow capture) became the desk's newest
        # picture, though the desk had shown another one since.
        f = frames.Frames()
        early, late = f.life("d"), f.life("d")
        newer = f.note("d", shot(jpeg("B")), late)["frame"]["seq"]
        old = shot(jpeg("A"))
        self.assertEqual(f.note("d", old, early), old, "older than the current picture: no number")
        self.assertEqual(f.aimed("d", newer), (640, 400))
        self.assertEqual(f.note("d", shot(jpeg("B")), f.life("d"))["frame"], {"seq": newer, "changed": False, "blank": False})


class DeskInputAimedTest(FromOne):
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

    def test_a_click_aimed_at_a_stopped_runs_picture_is_refused_on_the_next_run(self):
        # Review of d66f897: stop the desk, start it again, let the viewer take its first picture: the agent's click
        # aimed at picture 1 of the old run was accepted and clicked the new run's page.
        self.boot("trusted", max_desks=1)
        pages = ["Example Domain"]
        self.browser_desk(pages)
        self.assertEqual(self.look(640), 1)
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "stop", "desk": "desk-a"}))["op"], "ack")
        pages[0] = "Another page"
        self.browser_desk(pages)
        r = self.click(x=320, y=200, seq=1)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "expired"), "no picture of this run yet")
        seq = self.look(640)
        self.assertNotEqual(seq, 1, "a number of the old run is not used again")
        r = self.click(x=320, y=200, seq=1)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "expired"), r)
        self.assertEqual(self.mice(), [], "nothing moved for the old run's picture")
        self.assertEqual(self.click(x=320, y=200, seq=seq)["op"], "ack")
        self.assertEqual(self.mice(), [("mouse", "click", 640, 400)])
        self.plugin.stop()

    def test_an_input_waiting_while_its_desk_runs_again_is_refused_when_it_runs(self):
        # The same through a wait (an approval at ask): proposed on one run, run on the next one.
        self.boot("trusted", max_desks=1)
        pages = ["Example Domain"]
        self.browser_desk(pages)
        self.look()
        run, _ = self.plugin._input_op("page", {"action": "click", "x": 1, "y": 1, "seq": 1},
                                       env={"DISPLAY": ":1"}, desk="desk-a")
        self.plugin.stop()   # the local stop, then the desk is started again and shown
        self.browser_desk(pages)
        self.look()
        with self.assertRaises(Fault) as e:
            run()
        self.assertEqual(e.exception.code, "expired")
        self.assertEqual(self.mice(), [])
        self.plugin.stop()

    def test_a_slow_answer_older_than_the_desks_picture_cannot_be_aimed_at(self):
        # Review of aa172d8: the agent's screen was captured, the page changed, the viewer's screen was answered, and
        # then the agent's (older) picture was: it was counted as the newest, and a click aimed at it was sent.
        self.boot("trusted", max_desks=1)
        pages = ["Example Domain"]
        gate, entered = threading.Event(), threading.Event()
        test = self

        class Page(test_desk.FakePageBrowser):
            def __init__(self, *a, **kw):
                super().__init__(*a, **kw)
                test.page = self

            def screenshot(self, max_width):
                content = pages[0]
                if max_width == 800:   # the agent's slow capture
                    entered.set()
                    gate.wait(10)
                size = (max_width, max_width * 5 // 8)
                return shot(jpeg(content, size=size), size=size)
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: Page(binary, profile, headless, env)
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))["op"], "ack")
        self.assertEqual(self.look(640), 1)
        slow = self.cmd("screen", {"desk": "desk-a", "max_width": 800})
        self.assertTrue(entered.wait(10))
        pages[0] = "Another page"
        self.assertEqual(self.look(640), 2)   # the viewer's newer picture
        gate.set()
        r = reply(self.out, slow)
        self.assertEqual(r["op"], "ack", r)
        self.assertNotIn("frame", r["data"], "a picture older than the desk's current one has no number")
        r = self.click(x=400, y=250, seq=3, width=800, height=500)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "expired"), r)
        self.assertEqual(self.mice(), [])
        self.assertEqual(self.click(x=320, y=200, seq=2)["op"], "ack", "the newer picture is still the desk's")
        self.assertEqual(self.mice(), [("mouse", "click", 640, 400)])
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



class RestartTest(unittest.TestCase):
    # Review of aa172d8: every run of the Link (or of the plugin) counted its pictures from 1, so a click aimed at
    # picture 1 before a restart matched picture 1 of the desk started again after it.
    # The plugin harness of DeskInputAimedTest, with the real random start (not FromOne's).
    boot, cmd = test_desk.DeskPluginTest.boot, test_desk.DeskPluginTest.cmd
    browser_desk, look, click, mice = (DeskInputAimedTest.browser_desk, DeskInputAimedTest.look,
                                       DeskInputAimedTest.click, DeskInputAimedTest.mice)

    def test_a_number_from_before_a_restart_is_not_one_of_this_runs(self):
        before, after = frames.Frames(), frames.Frames()   # the plugin before and after a restart: its own random start
        seq = before.note("d", shot(jpeg("A")))["frame"]["seq"]
        now = after.note("d", shot(jpeg("A")))["frame"]["seq"]
        self.assertNotEqual(seq, now)
        with self.assertRaises(frames.Stale):
            after.aimed("d", seq)
        self.assertEqual(after.aimed("d", now), (640, 400))
        self.assertLess(max(seq, now), 1 << 53, "exact in a JSON number everywhere")

    def test_a_click_aimed_before_the_plugin_restarted_is_refused(self):
        self.boot("trusted", max_desks=1)
        pages = ["Example Domain"]
        self.browser_desk(pages)
        seq = self.look(640)
        self.plugin.stop()
        self.boot("trusted", max_desks=1)   # a new plugin process: the desk is started again and shown
        pages[0] = "Another page"
        self.browser_desk(pages)
        self.assertNotEqual(self.look(640), seq)
        r = self.click(x=320, y=200, seq=seq)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "expired"), r)
        self.assertEqual(self.mice(), [], "nothing moved for the old run's picture")
        self.plugin.stop()

if __name__ == "__main__":
    unittest.main()
