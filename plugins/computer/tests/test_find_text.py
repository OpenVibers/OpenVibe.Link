"""Text on the screen and input receipts (Link automations step 1, 2026-12-05).

- ocr: tesseract's words join into lines; a query matches a run of words (case, punctuation and a small misread
  forgiven); overlapping runs are reported once, best first.
- With tesseract and a TrueType font on the machine: a real picture of a window finds "Save changes" where it was drawn.
- The plugin: screen {find} returns boxes with the screenshot's size; input {target} clicks the middle of the best
  match, scaled like any point; a missing text is refused, never guessed; receipt reports what changed and where.
"""
import base64
import io
import os
import shutil
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer, ocr  # noqa: E402
from openvibe_plugin import Fault  # noqa: E402

TSV_HEAD = "level\tpage_num\tblock_num\tpar_num\tline_num\tword_num\tleft\ttop\twidth\theight\tconf\ttext"


def tsv(rows):
    return "\n".join([TSV_HEAD] + ["5\t1\t1\t1\t1\t1\t%d\t%d\t%d\t%d\t%s\t%s" % r for r in rows])


def font(size):
    try:
        from PIL import ImageFont
    except ImportError:
        return None
    for path in ("/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf", "/usr/share/fonts/TTF/DejaVuSans.ttf",
                 "/System/Library/Fonts/Supplemental/Arial.ttf", "/Library/Fonts/Arial.ttf"):
        if os.path.exists(path):
            return ImageFont.truetype(path, size)
    return None


class OcrTest(unittest.TestCase):
    def test_lines_and_matches(self):
        words = ocr.parse_tsv(tsv([(10, 10, 40, 16, 95, "File"), (60, 10, 40, 16, 95, "Edit"),
                                   (300, 200, 50, 18, 90, "Save"), (356, 201, 80, 18, 88, "changes"),
                                   (300, 260, 50, 18, 90, "Cancel"), (10, 400, 40, 16, -1, ""), (5, 5, 0, 0, 50, "x")]))
        self.assertEqual(len(words), 5, "empty text and zero-size boxes are dropped")
        rows = ocr.lines_of(words)
        self.assertIn(["Save", "changes"], [[w["text"] for w in r] for r in rows])
        m = ocr.find(words, "save changes")
        self.assertEqual(m[0]["text"], "Save changes")
        self.assertEqual((m[0]["x"], m[0]["y"], m[0]["w"]), (300, 200, 136))
        self.assertEqual((m[0]["cx"], m[0]["cy"]), (368, 209))
        self.assertEqual(ocr.find(words, "SAVE CHANGES!")[0]["text"], "Save changes", "case and punctuation ignored")
        self.assertEqual(ocr.find(words, "Cancle")[0]["text"], "Cancel", "a small misread is forgiven")
        self.assertEqual(ocr.find(words, "Delete everything"), [], "nothing like it: no match")
        self.assertEqual(ocr.find(words, "   "), [])
        self.assertEqual(len(ocr.find(words, "save")), 1, "one place, reported once")

    @unittest.skipUnless(shutil.which("tesseract") and font(28), "needs tesseract and a TrueType font")
    def test_real_picture(self):
        from PIL import Image, ImageDraw
        img = Image.new("RGB", (900, 500), (245, 246, 248))
        d = ImageDraw.Draw(img)
        d.text((20, 15), "File   Edit   View   Help", fill=(20, 20, 20), font=font(24))
        d.rounded_rectangle((520, 380, 760, 440), 10, fill=(37, 99, 235))
        d.text((550, 393), "Save changes", fill=(255, 255, 255), font=font(28))
        d.text((300, 393), "Cancel", fill=(40, 40, 40), font=font(28))
        buf = io.BytesIO()
        img.save(buf, format="PNG")
        m = ocr.find(ocr.read_words(buf.getvalue()), "Save changes")
        self.assertTrue(m, "found")
        self.assertTrue(520 <= m[0]["cx"] <= 760 and 380 <= m[0]["cy"] <= 440, m[0])


class PluginTest(unittest.TestCase):
    def setUp(self):
        self.plugin = Computer(env={"DISPLAY": ":0"}, platform="linux", which=lambda n: "/usr/bin/" + n)

    def test_screen_find(self):
        shot = {"format": "jpeg", "width": 1600, "height": 900, "content_b64": base64.b64encode(b"img").decode()}
        with mock.patch.object(self.plugin, "_screen", return_value=shot), \
                mock.patch.object(ocr, "read_words", return_value=ocr.parse_tsv(tsv([(700, 800, 60, 20, 92, "Save")]))):
            out = self.plugin._find_on_screen(("scrot", None), 1600, "Save")
        self.assertEqual((out["width"], out["height"]), (1600, 900))
        self.assertEqual(out["matches"][0]["cx"], 730)

    def test_target_validation(self):
        with self.assertRaises(Fault):
            self.plugin._input_op("xdotool", {"action": "type", "text": "hi", "target": "Save"})
        with self.assertRaises(Fault):
            self.plugin._input_op("xdotool", {"action": "click", "target": "Save", "x": 1, "y": 2})
        with self.assertRaises(Fault):
            self.plugin._input_op("xdotool", {"action": "click", "target": ""})
        with self.assertRaises(Fault):
            self.plugin._input_op("page", {"action": "click", "target": "Save"}, env={}, desk="d")

    def test_target_clicks_the_words(self):
        found = {"width": 1600, "height": 900, "query": "Save", "matches": [{"text": "Save", "x": 700, "y": 800, "w": 60, "h": 20, "cx": 730, "cy": 810, "score": 1}]}
        seen = {}

        def fake_input_argv(tool, action, at, v):
            seen["at"] = at
            return ["true"]
        with mock.patch.object(self.plugin, "_find_on_screen", return_value=found), \
                mock.patch.object(self.plugin, "_screen_tool", return_value=("scrot", None)), \
                mock.patch.object(self.plugin, "_scale", side_effect=lambda tool, p: (p[0] * 2, p[1] * 2)) as scale, \
                mock.patch.object(self.plugin, "_input_argv", side_effect=fake_input_argv), \
                mock.patch.object(self.plugin, "_check_identity", return_value=None):
            run, _ = self.plugin._input_op("xdotool", {"action": "click", "target": "Save"})
            try:
                out = run()
            except Fault:
                out = None   # a machine without xdotool cannot run the click; the point it chose is what this checks
        scale.assert_called_with("xdotool", (730, 810, 1600, 900))
        if out is not None:
            self.assertEqual(out["target"]["text"], "Save")

    def test_target_missing_is_refused(self):
        with mock.patch.object(self.plugin, "_find_on_screen", return_value={"width": 10, "height": 10, "query": "x", "matches": []}), \
                mock.patch.object(self.plugin, "_screen_tool", return_value=("scrot", None)), \
                mock.patch.object(self.plugin, "_check_identity", return_value=None):
            run, _ = self.plugin._input_op("xdotool", {"action": "click", "target": "Nope"})
            with self.assertRaises(Fault) as e:
                run()
        self.assertIn("Nope", str(e.exception))

    @unittest.skipUnless(font(20) is not None, "needs Pillow and a font")
    def test_receipt(self):
        from PIL import Image, ImageDraw

        def jpeg(changed):
            img = Image.new("RGB", (400, 300), (30, 30, 30))
            if changed:
                ImageDraw.Draw(img).rectangle((100, 120, 220, 170), fill=(240, 240, 240))
            buf = io.BytesIO()
            img.save(buf, format="JPEG", quality=85)
            return {"format": "jpeg", "width": 400, "height": 300, "content_b64": base64.b64encode(buf.getvalue()).decode()}
        before = jpeg(False)
        with mock.patch.object(self.plugin, "_screen", return_value=jpeg(True)), mock.patch("time.sleep"):
            out = self.plugin._receipt(("scrot", None), before)
        self.assertTrue(out["changed"])
        x, y, w, h = out["box"]
        self.assertTrue(95 <= x <= 105 and 115 <= y <= 125 and 110 <= w <= 130 and 40 <= h <= 60, out["box"])
        self.assertIn("content_b64", out["crop"])
        with mock.patch.object(self.plugin, "_screen", return_value=before), mock.patch("time.sleep"):
            self.assertFalse(self.plugin._receipt(("scrot", None), before)["changed"], "nothing changed: the input missed")


if __name__ == "__main__":
    unittest.main()
