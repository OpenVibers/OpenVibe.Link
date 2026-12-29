"""A desk's picture says whether it is new and whether it shows anything (plan item 170).

The 12-13 checks of Computer's live view: the picture loaded with a width and a height and stayed white. A size is not
content, so each picture of a desk carries frame {seq, changed, blank}.
"""
import base64
import io
import os
import sys
import threading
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
import test_lent_desktops  # noqa: E402


def picture(text=None, colour="white", size=(640, 400), bar=None):
    """One page drawn at 1280 x 800 and scaled to the size asked: the same picture at any size."""
    im = Image.new("RGB", (1280, 800), colour)
    draw = ImageDraw.Draw(im)
    if text:
        for i in range(12):   # a page's worth of lines
            draw.text((80, 80 + 52 * i), "%s %d" % (text, i), fill="black", font_size=28)
    if bar:
        draw.rectangle((0, 0, 1279, 3), fill=bar)   # a loading bar along the top
    return im if size == im.size else im.resize(size)


def jpeg(text=None, colour="white", size=(640, 400), quality=70, bar=None):
    buf = io.BytesIO()
    picture(text, colour, size, bar).save(buf, "JPEG", quality=quality)
    return buf.getvalue()


def png(text=None, size=(640, 400), bar=None):
    buf = io.BytesIO()
    picture(text, size=size, bar=bar).save(buf, "PNG")
    return buf.getvalue()


class FromOne(unittest.TestCase):
    """A run of the Link starts its picture numbers at random (frames._first); here they start from 1, to be read."""

    def setUp(self):
        start = mock.patch.object(frames, "_first", return_value=0)
        start.start()
        self.addCleanup(start.stop)


def shot(data, fmt="jpeg", size=(640, 400)):
    return {"format": fmt, "width": size[0], "height": size[1], "content_b64": base64.b64encode(data).decode("ascii")}


def faint(kind, width):
    """A white page with only a faint divider (a 1 px line of 240) or a 1 px black dot, drawn at 1280 x 800, as the
    plugin sends it at a max_width: a PNG at 1280, else shrunk and a JPEG at quality 75 (Computer._encode)."""
    im = Image.new("RGB", (1280, 800), "white")
    draw = ImageDraw.Draw(im)
    if kind == "line":
        draw.rectangle((0, 100, 1279, 100), fill=(240, 240, 240))
    else:
        draw.point((600, 400), fill="black")
    buf = io.BytesIO()
    if width == 1280:
        im.save(buf, "PNG")
        return shot(buf.getvalue(), "png", im.size)
    size = (width, width * 5 // 8)
    im.resize(size).save(buf, "JPEG", quality=75, optimize=True)
    return shot(buf.getvalue(), size=size)


def terminal(typed, width):
    """A terminal with a prompt where ``typed`` has been typed, drawn at 1280 x 800 and sent as the plugin sends it at a
    max_width: a PNG at 1280, else shrunk and a JPEG at quality 75. One more character moves the 64 x 40 grid by less
    than its tolerance."""
    im = Image.new("RGB", (1280, 800), "white")
    draw = ImageDraw.Draw(im)
    for i in range(10):
        draw.text((40, 40 + 30 * i), "$ ls -la /home/user/project%d" % i, fill="black", font_size=16)
    draw.text((40, 340), "$ " + typed, fill="black", font_size=16)
    buf = io.BytesIO()
    if width == 1280:
        im.save(buf, "PNG")
        return shot(buf.getvalue(), "png", im.size)
    size = (width, width * 5 // 8)
    im.resize(size, Image.BICUBIC).save(buf, "JPEG", quality=75, optimize=True)
    return shot(buf.getvalue(), size=size)


class BlankTest(FromOne):
    def test_one_colour_is_blank_and_a_word_is_not(self):
        self.assertTrue(frames.blank(jpeg()))
        self.assertTrue(frames.blank(jpeg(colour="black", size=(1600, 900))))
        self.assertFalse(frames.blank(jpeg("Sign in")))
        self.assertIsNone(frames.blank(b"not a picture"))

    def test_a_visible_grey_loading_bar_is_not_blank(self):
        # Review of 8d62a7f: a light grey bar (240 on a white 255 page) was within the old spread of 16, and the 1/8
        # draft decode thinned it further, so a page that was visibly loading was called blank.
        for size in ((1280, 800), (640, 400)):
            for grey in ((240, 240, 240), (241, 243, 244)):
                self.assertFalse(frames.blank(jpeg(size=size, bar=grey)), (size, grey))
        self.assertTrue(frames.blank(jpeg(colour=(250, 250, 250), size=(1280, 800))), "one light grey is still one colour")

    def test_without_pillow_it_does_not_guess(self):
        white = jpeg()
        with mock.patch.dict(sys.modules, {"PIL": None}):
            self.assertIsNone(frames.blank(white))
            out = frames.Frames().note("desk-a", shot(white))
        self.assertEqual(out["frame"], {"seq": 1, "changed": True})


class FramesTest(FromOne):
    def test_the_counter_moves_only_when_the_picture_does(self):
        f = frames.Frames()
        white, page = jpeg(), jpeg("Example Domain")
        self.assertEqual(f.note("desk-a", shot(white))["frame"], {"seq": 1, "changed": True, "blank": True})
        self.assertEqual(f.note("desk-a", shot(white))["frame"], {"seq": 1, "changed": False, "blank": True})
        self.assertEqual(f.note("desk-a", shot(page))["frame"], {"seq": 2, "changed": True, "blank": False})
        # Each desk keeps its own count; a new one (or a new run) goes on above every number handed out before.
        self.assertEqual(f.note("desk-b", shot(page))["frame"]["seq"], 3)
        self.assertEqual(f.note("desk-a", shot(white))["frame"]["seq"], 3)
        f.forget("desk-a")
        self.assertEqual(f.note("desk-a", shot(page))["frame"], {"seq": 4, "changed": True, "blank": False})

    def test_it_keeps_the_picture_and_stays_bounded(self):
        f = frames.Frames(max_desks=2)
        s = shot(jpeg())
        out = f.note("a", s)
        self.assertEqual({k: v for k, v in out.items() if k != "frame"}, s)
        self.assertNotIn("frame", s, "the answer is a copy")
        f.note("b", s)
        f.note("c", s)
        self.assertEqual(list(f.last), ["b", "c"])
        self.assertEqual(len(f.last["c"].grid), 64 * 40 * 3, "a small thumbnail per desk, never the picture")
        self.assertEqual(f.note("x", {"format": "png"}), {"format": "png"})
        self.assertEqual(f.note("x", {"content_b64": "@@"}), {"content_b64": "@@"})

    def test_retired_or_superseded_picture_never_decoded_or_counted(self):
        f = frames.Frames()
        old = f.life("desk-a")
        f.forget("desk-a")
        with mock.patch.object(frames, "_decode", return_value=(None, None)) as decode:
            late = shot(b"not current")
            self.assertEqual(f.note("desk-a", late, old), late)
            prior = f.life("desk-a")
            latest = f.life("desk-a")
            self.assertEqual(f.note("desk-a", late, prior), late)
            decode.assert_not_called()
            self.assertEqual(f.note("desk-a", late, latest)["frame"]["seq"], 1)
            self.assertEqual(decode.call_count, 1)

    def test_new_demand_during_decode_does_not_commit_old_picture(self):
        f = frames.Frames()
        initial = f.life("desk-a")
        def supersede(_):
            f.life("desk-a")
            return None, None
        picture = shot(b"old")
        with mock.patch.object(frames, "_decode", side_effect=supersede):
            self.assertNotIn("frame", f.note("desk-a", picture, initial))
        self.assertIsNone(f.last["desk-a"].digest)
        self.assertEqual(f.note("desk-a", shot(b"new"), f.life("desk-a"))["frame"]["seq"], 1)

    def test_ambiguous_sizes_stay_bounded_without_making_old_aim_safe(self):
        f = frames.Frames()
        with mock.patch.object(frames, "_decode", return_value=(None, None)):
            # Without comparable pixels these may all name different pictures
            # at the same seq. Forgetting an old size must never make it safe.
            for n in range(frames.MAX_SIZES + 4):
                data = shot(bytes([n]), size=(320 + n, 200))
                seq = f.note("desk-a", data)["frame"]["seq"]
            seen = f.last["desk-a"]
            self.assertLessEqual(len(seen.doubt or ()), frames.MAX_SIZES)
            for width in (320, 320 + n):
                with self.assertRaises(frames.Stale):
                    f.aimed("desk-a", seq, width, 200)
            fresh = f.note("desk-a", shot(b"new", size=(320 + n, 200)))["frame"]["seq"]
            self.assertGreater(fresh, seq)
            self.assertEqual(f.aimed("desk-a", fresh), (320 + n, 200))

    def test_evicted_size_stays_stale(self):
        # Review of ee92d066: a size pushed out of the known sizes was not refused after a picture that
        # could not be compared, so an old picture at it still passed as current.
        f = frames.Frames()
        sizes = [(320 + 10 * n, 200) for n in range(frames.MAX_SIZES + 1)]
        with mock.patch.object(frames, "_decode", return_value=(None, None)):
            for size in sizes:
                seq = f.note("desk-a", shot(b"same", size=size))["frame"]["seq"]
            old = sizes[0]
            ambiguous = f.note("desk-a", shot(b"other", size=old))["frame"]
            self.assertEqual(ambiguous["seq"], seq)
            self.assertNotIn("changed", ambiguous)
            for size in (old, sizes[-1]):
                with self.assertRaises(frames.Stale):
                    f.aimed("desk-a", seq, *size)
            again = f.note("desk-a", shot(b"same", size=sizes[-1]))["frame"]
            self.assertEqual(again["seq"], seq)
            with self.assertRaises(frames.Stale):
                f.aimed("desk-a", seq, *old)   # still stale: no definite new version yet
            fresh = f.note("desk-a", shot(b"new", size=sizes[-1]))["frame"]
            self.assertTrue(fresh["changed"])
            self.assertGreater(fresh["seq"], seq)
            self.assertEqual(f.aimed("desk-a", fresh["seq"]), sizes[-1])

    def test_another_size_or_format_of_the_same_picture_is_not_fresh(self):
        # Review of 8d62a7f: the counter followed the bytes, so the same page asked at another max_width, re-encoded at
        # another quality or sent as PNG counted as a new picture.
        f = frames.Frames()
        page = "Example Domain"
        self.assertEqual(f.note("d", shot(jpeg(page)))["frame"], {"seq": 1, "changed": True, "blank": False})
        for again in (shot(jpeg(page, size=(1280, 800)), size=(1280, 800)),
                      shot(jpeg(page, size=(1280, 800), quality=90), size=(1280, 800)),
                      shot(jpeg(page, size=(320, 200), quality=50), size=(320, 200)),
                      shot(png(page), "png"),
                      shot(jpeg(page))):
            self.assertEqual(f.note("d", again)["frame"], {"seq": 1, "changed": False, "blank": False}, again["width"])
        # A real change at another size still counts; and encoded alike, other pixels are another picture.
        self.assertEqual(f.note("d", shot(jpeg("Sign in", size=(1280, 800)), size=(1280, 800)))["frame"]["seq"], 2)
        self.assertEqual(f.note("d", shot(jpeg("Sign in!", size=(1280, 800)), size=(1280, 800)))["frame"]["seq"], 3)
        self.assertEqual(f.note("d", shot(jpeg()))["frame"], {"seq": 4, "changed": True, "blank": True})

    def test_blank_to_content_across_format_and_width_counts_once_in_both_orders(self):
        # Review of 2b81c8f: a white page and the same page with a light grey loading bar, asked at another max_width
        # or format, differed by less than the grid's tolerance, so blank flipped while seq stayed and changed was False.
        grey = (240, 240, 240)
        white = [shot(png(size=(1280, 800)), "png", (1280, 800)), shot(jpeg(size=(640, 400))),
                 shot(jpeg(size=(320, 200), quality=50), size=(320, 200))]
        loading = [shot(jpeg(size=(320, 200), quality=50, bar=grey), size=(320, 200)),
                   shot(png(size=(1280, 800), bar=grey), "png", (1280, 800)), shot(jpeg(size=(640, 400), bar=grey))]
        for first, then in ((white, loading), (loading, white)):
            for a in first:
                for b in then:
                    if (a["format"], a["width"]) == (b["format"], b["width"]):
                        continue   # encoded alike is the same-format case, covered above
                    f, case = frames.Frames(), (a["format"], a["width"], b["format"], b["width"])
                    was = first is white
                    self.assertEqual(f.note("d", a)["frame"], {"seq": 1, "changed": True, "blank": was}, case)
                    self.assertEqual(f.note("d", a)["frame"], {"seq": 1, "changed": False, "blank": was}, case)
                    self.assertEqual(f.note("d", b)["frame"], {"seq": 2, "changed": True, "blank": not was}, case)
                    # Exactly once: the new picture again, or at the other encodings, is not fresh again.
                    for again in [b] + [c for c in then if c is not b]:
                        self.assertEqual(f.note("d", again)["frame"], {"seq": 2, "changed": False, "blank": not was},
                                         case + (again["format"], again["width"]))

    def test_a_faint_line_or_dot_at_two_widths_is_not_fresh_at_every_look(self):
        # Review of a081f90: a faint thing seen at 1280 is lost at 320, so the same page was blank at one width and not
        # at the other; "blank flipped" counted as a new picture, and two viewers at two widths moved seq at every look.
        for kind in ("line", "dot"):
            big, small = faint(kind, 1280), faint(kind, 320)
            self.assertFalse(frames.blank(base64.b64decode(big["content_b64"])), kind)
            self.assertTrue(frames.blank(base64.b64decode(small["content_b64"])), kind)
            for first, second in ((big, small), (small, big)):
                f = frames.Frames()
                self.assertEqual(f.note("d", first)["frame"]["seq"], 1)
                for look in [second, first] * 3:
                    frame = f.note("d", look, f.life("d"))["frame"]
                    self.assertEqual(frame["seq"], 1, (kind, first["width"], frame))
                    self.assertNotEqual(frame.get("changed"), True, (kind, first["width"], frame))
                # A real change still counts.
                self.assertEqual(f.note("d", shot(jpeg("Example Domain")))["frame"]["seq"], 2, kind)

    def test_a_character_typed_between_two_viewers_at_two_widths_is_a_new_picture(self):
        # Review of 1255515: two viewers at two widths ask in turn, so every picture was compared with the other width's
        # on the grid, which one typed character does not move: "git status" typed at a prompt left seq at 2 with
        # changed False at every look, and a viewer that skips a seq it has kept the old picture.
        f = frames.Frames()
        typed, seqs = "", []
        self.assertEqual(f.note("d", terminal("", 1280), f.life("d"))["frame"]["seq"], 1)
        self.assertEqual(f.note("d", terminal("", 640), f.life("d"))["frame"], {"seq": 1, "changed": False, "blank": False})
        for ch in "status":
            typed += ch
            seqs.append(f.note("d", terminal(typed, 640), f.life("d"))["frame"]["seq"])
            again = f.note("d", terminal(typed, 1280), f.life("d"))["frame"]
            self.assertEqual(again["seq"], seqs[-1], (typed, again))
            self.assertIs(again["changed"], False, typed)
        self.assertEqual(seqs[-1], 1 + len("status"), seqs)
        self.assertEqual(seqs, sorted(set(seqs)), "each character is one new picture")
        # The same terminal at each width again is not fresh.
        for width in (640, 1280, 320, 640, 1280):
            frame = f.note("d", terminal(typed, width), f.life("d"))["frame"]
            self.assertEqual(frame["seq"], seqs[-1], (width, frame))
            self.assertNotEqual(frame.get("changed"), True, (width, frame))

    def test_an_older_picture_that_comes_back_later_is_not_counted_as_newer(self):
        # Review of a081f90: two looks at once, the first one slower: its older picture came back last and was counted
        # as the newest (a higher seq, changed) although a newer picture had already been counted.
        f = frames.Frames()
        self.assertEqual(f.note("d", shot(jpeg("Old")), f.life("d"))["frame"]["seq"], 1)
        older, newer = f.life("d"), f.life("d")
        self.assertEqual(f.note("d", shot(jpeg("New")), newer)["frame"], {"seq": 2, "changed": True, "blank": False})
        late = shot(jpeg("Old"))
        self.assertEqual(f.note("d", late, older), late, "the slower, older picture carries no frame")
        self.assertEqual(f.note("d", shot(jpeg("New")), f.life("d"))["frame"], {"seq": 2, "changed": False, "blank": False})
        same = f.life("d")
        f.note("d", shot(jpeg("New")), same)
        self.assertEqual(f.note("d", shot(jpeg("New")), same)["frame"]["seq"], 2, "the same ticket again is counted")

    def test_without_pillow_another_size_is_not_called_fresh(self):
        f = frames.Frames()
        small, big, other = shot(jpeg("A")), shot(jpeg("A", size=(1280, 800)), size=(1280, 800)), shot(jpeg("B", size=(1280, 800)), size=(1280, 800))
        with mock.patch.dict(sys.modules, {"PIL": None}):
            self.assertEqual(f.note("d", small)["frame"], {"seq": 1, "changed": True})
            self.assertEqual(f.note("d", big)["frame"], {"seq": 1},
                             "it cannot compare the pixels, so it does not say the picture changed")
            self.assertEqual(f.note("d", other)["frame"], {"seq": 2, "changed": True})

    def test_a_picture_of_an_ended_run_is_not_counted(self):
        f = frames.Frames()
        life = f.life("d")
        self.assertEqual(f.note("d", shot(jpeg("A")), life)["frame"]["seq"], 1)
        f.note("d", shot(jpeg("B")), life)
        f.forget("d")    # the desk stopped (and maybe started again) while a picture was being taken
        late = shot(jpeg("C"))
        self.assertEqual(f.note("d", late, life), late, "a picture of the old run carries no count")
        self.assertNotEqual(f.life("d")[0], life[0], "a new run")
        self.assertEqual(f.note("d", shot(jpeg("C")), f.life("d"))["frame"], {"seq": 3, "changed": True, "blank": False})
        self.assertEqual(f.note("e", shot(jpeg("C")))["frame"]["seq"], 4)
        f.forget_all()
        self.assertEqual(f.note("e", shot(jpeg("C")))["frame"], {"seq": 5, "changed": True, "blank": False})


class DeskScreenFramesTest(FromOne):
    # The desk tests' harness (a fake display desk, recorded processes), without running their tests again here.
    boot = test_desk.DeskPluginTest.boot
    cmd = test_desk.DeskPluginTest.cmd

    def test_only_latest_admitted_desk_request_reaches_capture(self):
        self.boot("trusted")
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start"}))["op"], "ack")
        pending = []
        with mock.patch.object(threading.Thread, "start", lambda thread: pending.append(thread)), \
             mock.patch.object(self.plugin, "_screen", return_value=shot(b"fixture")) as take:
            a = self.cmd("screen", {"desk": "private", "max_width": 320})
            b = self.cmd("screen", {"desk": "private", "max_width": 640})
            refused = self.cmd("screen", {"desk": "private", "max_width": 960})
            self.assertEqual(reply(self.out, refused)["fault_code"], "not_ready")
            self.assertEqual(len(pending), 2, "no extra worker or unbounded backlog")
            take.assert_not_called()
            pending.pop(0).run()
            self.assertEqual(take.call_count, 0, "superseded demand must not take a picture")
            self.assertEqual(reply(self.out, a)["fault_code"], "expired")
            pending.pop(0).run()
            self.assertEqual(reply(self.out, b)["op"], "ack", "rejected demand did not displace the latest")
            self.assertEqual(take.call_count, 1)
            self.assertEqual(take.call_args.args[1], 640)
            late = self.cmd("screen", {"desk": "private"})
            self.plugin.desk_frames.forget("private")
            pending.pop().run()
            self.assertEqual(reply(self.out, late)["fault_code"], "expired")
            self.assertEqual(take.call_count, 1, "retired desk must not be captured")

    def test_failed_start_preserves_pending(self):
        # Review of ee92d066: B took a ticket and then its worker failed to start, so B errored and A
        # expired: neither returned a picture.
        self.boot("trusted")
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start"}))["op"], "ack")
        pending, broken = [], []

        def start(thread):
            if broken:
                raise RuntimeError("can't start new thread")
            pending.append(thread)

        with mock.patch.object(threading.Thread, "start", start), \
             mock.patch.object(self.plugin, "_screen", return_value=shot(b"fixture")) as take:
            a = self.cmd("screen", {"desk": "private", "max_width": 320})
            broken.append(True)
            b = self.cmd("screen", {"desk": "private", "max_width": 640})
            failed = reply(self.out, b)
            self.assertEqual(failed["op"], "nack")
            self.assertEqual(failed["fault_code"], "not_ready")
            self.assertIn("could not start", failed["message"])
            self.assertEqual(self.plugin.running, 1, "the failed start gave its slot back")
            broken.clear()
            self.assertEqual(len(pending), 1)
            pending.pop().run()
            answer = reply(self.out, a)
            self.assertEqual(answer["op"], "ack", answer)
            self.assertEqual(take.call_count, 1)
            self.assertEqual(take.call_args.args[1], 320)
            self.assertEqual(self.plugin.running, 0)

    def test_failed_admission_never_becomes_current(self):
        # Review of 220a0902: B's ticket was issued before its worker started, so A's worker running in
        # that moment saw B as the newest look and expired for good, though B was then refused.
        self.boot("trusted")
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start"}))["op"], "ack")
        pending, interim = [], []

        def start(thread):
            if pending:
                # A's worker runs while B is being started; B is not yet accepted.
                seen = self.plugin.desk_frames.last["private"]
                interim.append(seen.asked)
                pending.pop().run()
                raise RuntimeError("can't start new thread")
            pending.append(thread)

        with mock.patch.object(threading.Thread, "start", start), \
             mock.patch.object(self.plugin, "_screen", return_value=shot(b"fixture")) as take:
            a = self.cmd("screen", {"desk": "private", "max_width": 320})
            b = self.cmd("screen", {"desk": "private", "max_width": 640})
            self.assertEqual(interim, [1], "B's admission was visible before it was accepted")
            answer = reply(self.out, a)
            self.assertEqual(answer["op"], "ack", answer)
            self.assertEqual(take.call_count, 1)
            self.assertEqual(take.call_args.args[1], 320)
            failed = reply(self.out, b)
            self.assertEqual((failed["op"], failed["fault_code"]), ("nack", "not_ready"))
            self.assertEqual(self.plugin.desk_frames.last["private"].asked, 1, "B left no admission behind")
            self.assertEqual(self.plugin.running, 0)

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
        # A stopped desk starts a new count, above the old numbers: its first picture is new.
        reply(self.out, self.cmd("desk", {"action": "stop", "desk": "desk-a"}))
        reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))
        self.assertEqual(look(), {"seq": 3, "changed": True, "blank": False})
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

    def browser_desk(self, pictures):
        """A browser desk desk-a whose page shows these pictures in turn (at the max_width asked), then the last."""
        class Page(test_desk.FakePageBrowser):
            def screenshot(self, max_width):
                self.calls.append(("screenshot", max_width))
                text = pictures.pop(0) if len(pictures) > 1 else pictures[0]
                size = (max_width, max_width * 5 // 8)
                return shot(jpeg(text, size=size), size=size)
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: Page(binary, profile, headless, env)
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))["op"], "ack")

    def look(self, width=640):
        r = reply(self.out, self.cmd("screen", {"desk": "desk-a", "max_width": width}))
        self.assertEqual(r["op"], "ack", r)
        return r["data"]["frame"]

    def test_the_same_page_at_another_width_is_not_fresh(self):
        self.boot("trusted", max_desks=1)
        self.browser_desk(["Example Domain", "Example Domain", "Example Domain", "Sign in"])
        self.assertEqual(self.look(640), {"seq": 1, "changed": True, "blank": False})
        self.assertEqual(self.look(1280), {"seq": 1, "changed": False, "blank": False}, "a bigger still of the same page")
        self.assertEqual(self.look(320), {"seq": 1, "changed": False, "blank": False})
        self.assertEqual(self.look(1280), {"seq": 2, "changed": True, "blank": False})
        self.plugin.stop()

    def test_a_browser_desk_counts_a_loading_bar_at_another_width_and_format(self):
        # Review of 2b81c8f, through the desk's screen: a white PNG at 1280, then a JPEG at 320 with a grey loading bar.
        self.boot("trusted", max_desks=1)
        grey, sent = (240, 240, 240), []

        class Page(test_desk.FakePageBrowser):
            def screenshot(self, max_width):
                size = (max_width, max_width * 5 // 8)
                bar = grey if sent else None
                sent.append(max_width)
                if max_width == 1280:
                    return shot(png(size=size, bar=bar), "png", size)
                return shot(jpeg(size=size, quality=50, bar=bar), size=size)
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: Page(binary, profile, headless, env)
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))["op"], "ack")
        self.assertEqual(self.look(1280), {"seq": 1, "changed": True, "blank": True})
        self.assertEqual(self.look(320), {"seq": 2, "changed": True, "blank": False}, "the loading bar is a new picture")
        self.assertEqual(self.look(320), {"seq": 2, "changed": False, "blank": False})
        self.assertEqual(self.look(1280), {"seq": 2, "changed": False, "blank": False}, "the same bar at 1280 as PNG")
        self.plugin.stop()

    def test_a_faint_line_asked_at_two_widths_is_not_fresh_at_every_look(self):
        # Review of a081f90, through the desk's screen: Run at 1280 and Computer at 320 looking at the same quiet page.
        self.boot("trusted", max_desks=1)

        class Page(test_desk.FakePageBrowser):
            def screenshot(self, max_width):
                return faint("line", max_width)
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: Page(binary, profile, headless, env)
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))["op"], "ack")
        self.assertEqual(self.look(1280), {"seq": 1, "changed": True, "blank": False})
        for width in (320, 1280, 320, 1280):
            frame = self.look(width)
            self.assertEqual(frame["seq"], 1, (width, frame))
            self.assertNotEqual(frame.get("changed"), True, (width, frame))
        self.plugin.stop()

    def test_typing_seen_by_two_viewers_at_two_widths_moves_the_count(self):
        # Review of 1255515, through a browser desk's screen: Run at 1280 and Computer at 640 looking in turn while a
        # word is typed; seq stayed the same at every look.
        self.boot("trusted", max_desks=1)
        typed = [""]

        class Page(test_desk.FakePageBrowser):
            def screenshot(self, max_width):
                return terminal(typed[0], max_width)
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: Page(binary, profile, headless, env)
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))["op"], "ack")
        self.assertEqual(self.look(1280)["seq"], 1)
        self.assertEqual(self.look(640), {"seq": 1, "changed": False, "blank": False})
        for n, ch in enumerate("ls", start=2):
            typed[0] += ch
            self.assertEqual(self.look(640), {"seq": n, "changed": True, "blank": False}, typed[0])
            self.assertEqual(self.look(1280), {"seq": n, "changed": False, "blank": False}, typed[0])
        self.plugin.stop()

    def test_two_looks_at_once_the_slower_older_one_is_not_newer(self):
        # Review of a081f90: the first look's picture (the page before it changed) came back after the second's and was
        # counted as the desk's newest picture.
        self.boot("trusted", max_desks=1)
        first_taken, second_back = threading.Event(), threading.Event()
        looks = []

        class Page(test_desk.FakePageBrowser):
            def screenshot(self, max_width):
                looks.append(max_width)
                if len(looks) == 2:   # the first look: taken before the page changed, slow to come back
                    first_taken.set()
                    second_back.wait(10)
                    return shot(jpeg("Old"))
                return shot(jpeg("New" if len(looks) > 2 else "Old"))
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: Page(binary, profile, headless, env)
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))["op"], "ack")
        self.assertEqual(self.look()["seq"], 1)
        slow = self.cmd("screen", {"desk": "desk-a", "max_width": 640})
        self.assertTrue(first_taken.wait(10))
        self.assertEqual(self.look(), {"seq": 2, "changed": True, "blank": False})
        second_back.set()
        late = reply(self.out, slow)
        self.assertEqual(late["op"], "ack", late)
        self.assertNotIn("frame", late["data"], "the older picture is not counted after the newer one")
        self.assertEqual(self.look(), {"seq": 2, "changed": False, "blank": False})
        self.plugin.stop()

    def test_a_local_stop_starts_every_count_again(self):
        # Review of 8d62a7f: the local stop (halt, the kill switch) stopped every desk but kept their counts, so the next
        # run of a desk went on from the old run's number and called its first picture old.
        self.boot("trusted", max_desks=1)
        self.browser_desk(["", "Example Domain"])
        self.assertEqual(self.look()["seq"], 1)
        self.assertEqual(self.look()["seq"], 2)
        self.plugin.stop()
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))["op"], "ack")
        self.assertEqual(self.look(), {"seq": 3, "changed": True, "blank": False})
        self.plugin.stop()

    def test_a_desk_that_ended_on_its_own_starts_its_count_again(self):
        self.boot("trusted", max_desks=1)
        self.browser_desk(["", "Example Domain"])
        self.look()
        self.assertEqual(self.look()["seq"], 2)
        gone = self.plugin.desks.get("desk-a")
        if gone.runtime is not None:
            self.addCleanup(gone.runtime.cleanup)
        gone.on = False   # it ended without a stop (its browser or the machine let it go)
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))["op"], "ack")
        self.assertEqual(self.look(), {"seq": 3, "changed": True, "blank": False})
        # Starting a desk that already runs is not a new run: its count goes on.
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"}))["op"], "ack")
        self.assertEqual(self.look(), {"seq": 3, "changed": False, "blank": False})
        self.plugin.stop()


class LentDesktopFramesTest(FromOne):
    # Review of 8d62a7f: a desktop lent to other people's agents answered screen without frame.
    boot = test_lent_desktops.LentDesktopTest.boot
    cmd = test_lent_desktops.LentDesktopTest.cmd

    def test_a_lent_desktop_says_it_too(self):
        self.boot(desk_shared_kinds=["browser", "desktop"])
        self.assertEqual(self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "desktop"})["op"], "ack")
        [d] = [d for d in self.lent if d.on]
        d.shot = lambda max_width=0, max_bytes=0: ("jpeg", jpeg(), 640, 400)   # the Go helper's JPEG at size
        r = self.cmd("screen", {"desk": "desk-a", "max_width": 640})
        self.assertEqual(r["data"]["frame"], {"seq": 1, "changed": True, "blank": True}, r)
        self.assertEqual(self.cmd("screen", {"desk": "desk-a", "max_width": 640})["data"]["frame"],
                         {"seq": 1, "changed": False, "blank": True})
        d.shot = lambda max_width=0, max_bytes=0: ("png", png("Terminal"))   # the Python helper's PNG, encoded here
        self.assertEqual(self.cmd("screen", {"desk": "desk-a", "max_width": 640})["data"]["frame"],
                         {"seq": 2, "changed": True, "blank": False})
        # Stopped and lent again, it starts a new count above the old numbers.
        self.assertEqual(self.cmd("desk", {"action": "stop", "desk": "desk-a"})["op"], "ack")
        self.assertEqual(self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "desktop"})["op"], "ack")
        [d] = [d for d in self.lent if d.on]
        d.shot = lambda max_width=0, max_bytes=0: ("png", png("Terminal"))
        self.assertEqual(self.cmd("screen", {"desk": "desk-a", "max_width": 640})["data"]["frame"],
                         {"seq": 3, "changed": True, "blank": False})
        self.plugin.stop()


if __name__ == "__main__":
    unittest.main()
