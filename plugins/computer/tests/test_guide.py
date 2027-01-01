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
from openvibe_computer.browser import Browser, BrowserError, find_binary  # noqa: E402
from openvibe_computer.guide import (COLOURS, EDGE, GUIDE_CHECK_JS, GUIDE_END_JS, GUIDE_FIELD_JS, GUIDE_FIND_JS,  # noqa: E402
                                     GUIDE_SAY_JS, GUIDE_SHOW_JS, OFF, SIGN_IN, STYLE, GuideError, clean_expect, clean_why,
                                     contrast, holds_sign_in, verdict)
from openvibe_plugin import Runtime  # noqa: E402
from test_browser import PUBLIC, FakeBrowser  # noqa: E402
from test_computer import Out, reply  # noqa: E402
from test_tab_owner import Chrome, created  # noqa: E402

SQUARE = clean_expect({"aspect": "1:1", "min_width": 400})


class VerdictTest(unittest.TestCase):
    def test_states_from_what_the_page_reports(self):
        cases = [
            (None, "gone"),
            ({"found": False}, "gone"),
            ({"found": True, "kind": "file", "has_file": False, "others_changed": 0}, "waiting"),
            ({"found": True, "kind": "file", "has_file": False, "others_changed": 1}, "other_slot"),
            # The slot still holds the picture it held when the guide began, and another slot took a new one.
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 800, "height": 800,
              "others_changed": 1, "own_changed": False}, "other_slot"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": False, "others_changed": 1}, "other_slot"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 800, "height": 800,
              "others_changed": 1, "own_changed": True}, "ready"),
            ({"found": False, "sign_in": True}, "gone"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": False}, "not_image"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 800, "height": 800}, "ready"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 805, "height": 800}, "ready"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 1600, "height": 900}, "wrong_crop"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 200, "height": 200}, "wrong_crop"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "width": 0, "height": 0}, "unreadable"),
            ({"found": True, "kind": "file", "has_file": True, "is_image": True, "slow": True}, "checking"),
            ({"found": True, "kind": "file", "changing": True}, "checking"),
            ({"found": True, "kind": "img", "has_file": False}, "waiting"),
            ({"found": True, "kind": "img", "has_file": True, "is_image": True, "width": 512, "height": 512}, "ready"),
            ({"found": True, "kind": "text", "has_value": False}, "waiting"),
            # A square photo was asked for: a filled text field (or a ticked box) is not one.
            ({"found": True, "kind": "text", "has_value": True}, "waiting"),
        ]
        for seen, state in cases:
            self.assertEqual(verdict(seen, SQUARE)["state"], state, seen)

    def test_a_picture_asked_is_never_ready_without_a_picture(self):
        filled = {"found": True, "kind": "text", "has_value": True}
        for expect in (SQUARE, clean_expect({"aspect": "1:1"}), clean_expect({}), clean_expect({"image": True})):
            out = verdict(filled, expect)
            self.assertEqual((out["state"], out["say"]), ("waiting", None), expect)
        for expect in (None, clean_expect({"image": False})):
            self.assertEqual(verdict(filled, expect)["state"], "ready", "no picture asked: a filled field is done")

    def test_a_field_made_a_sign_in_says_so(self):
        self.assertEqual(verdict({"found": False, "sign_in": True}, SQUARE), {"state": "gone", "say": SIGN_IN})

    def test_a_field_turned_off_says_so(self):
        self.assertEqual(verdict({"found": False, "off": True}, SQUARE), {"state": "gone", "say": OFF})
        self.assertEqual(verdict({"found": False, "sign_in": True, "off": True}, SQUARE)["say"], SIGN_IN,
                         "a sign-in is named first: nothing of it is read either way")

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


    def test_the_shape_boundary_itself_fits(self):
        # 2 % either side, the boundary included: exact fractions, not floating point that refused 102 × 100 as a square.
        square = clean_expect({"aspect": "1:1"})
        for w, h in ((102, 100), (98, 100), (100, 102), (100, 100)):
            self.assertEqual(verdict(self.picture(w, h), square)["state"], "ready", (w, h))
        for w, h in ((103, 100), (97, 100)):
            self.assertEqual(verdict(self.picture(w, h), square)["state"], "wrong_crop", (w, h))
        self.assertEqual(verdict(self.picture(1632, 900), clean_expect({"aspect": "16:9"}))["state"], "ready", "16:9 + 2 %")
        self.assertEqual(verdict(self.picture(400, 400), SQUARE)["state"], "ready", "exactly the smallest size asked")

    @staticmethod
    def picture(w, h):
        return {"found": True, "kind": "file", "has_file": True, "is_image": True, "width": w, "height": h}

    def test_an_image_that_cannot_be_opened_is_never_ready(self):
        for expect in (None, clean_expect({}), SQUARE):
            for size in ({"width": 0, "height": 0}, {}, {"width": 800, "height": 0}):
                seen = dict(self.picture(0, 0), **size)
                self.assertEqual(verdict(seen, expect)["state"], "unreadable", (expect, size))
        self.assertEqual(verdict(self.picture(0, 0), clean_expect({"image": False}))["state"], "ready",
                         "a slot that takes any file takes this one")

    def test_the_words_are_readable_in_every_state(self):
        for state, (bg, fg) in COLOURS.items():
            self.assertGreaterEqual(contrast(bg, fg), 4.5, state)
            self.assertIn(bg, STYLE)
            self.assertIn(fg, STYLE)
        self.assertIn("box-shadow:0 0 0 2px %s" % EDGE, STYLE, "the ring has a dark edge on a light page")


class StaleAnswerTest(unittest.TestCase):
    """Browser.guide_check over the guide's world, its answers scripted: a newer check or file overtakes an older one."""

    def browser(self, answers):
        b = Browser.__new__(Browser)
        b._guide = {"session": "s", "world": 7, "expect": SQUARE}

        def run(expression, where):
            self.assertEqual(where, {"session": "s", "world": 7, "expect": SQUARE}, "always the guide's own world")
            return answers.pop(0)
        b._guide_eval = run
        b._guide_sign_in = lambda selector, where, expression=None: ""   # the field's tree: no sign-in under it
        return b

    def test_an_answer_overtaken_while_it_was_read_is_read_again(self):
        wide = dict(VerdictTest.picture(640, 360), seq=1)
        square = dict(VerdictTest.picture(600, 600), seq=2)
        b = self.browser([wide, "stale", square, "ok"])
        out = b.guide_check()
        self.assertEqual((out["state"], out["width"], out["height"]), ("ready", 600, 600))
        b = self.browser([square, "stale", wide, "ok"])
        self.assertEqual(b.guide_check()["state"], "wrong_crop", "the other order: the newer, wrong picture wins")

    def test_it_never_paints_an_answer_that_keeps_being_overtaken(self):
        wide = dict(VerdictTest.picture(640, 360), seq=1)
        b = self.browser([wide, "stale"] * 3)
        self.assertEqual(b.guide_check()["state"], "checking")

    def test_a_field_gone_ends_the_guide(self):
        b = self.browser([{"found": False}, True])
        self.assertEqual(b.guide_check()["state"], "gone")
        self.assertIsNone(b._guide)
        b = self.browser([dict(VerdictTest.picture(600, 600), seq=1), "gone", False])
        self.assertEqual(b.guide_check()["state"], "gone", "the guide went between the check and the words")
        self.assertIsNone(b._guide)

    def test_a_field_turned_off_while_it_was_read_is_never_painted(self):
        b = self.browser([dict(VerdictTest.picture(600, 600), seq=1), "off", False])
        self.assertEqual(b.guide_check(), {"state": "gone", "say": OFF}, "turned off before the words: never ready")
        self.assertIsNone(b._guide)

    def test_a_field_made_a_sign_in_while_it_was_read_says_so(self):
        b = self.browser([dict(VerdictTest.picture(600, 600), seq=1), "sign_in", False])
        self.assertEqual(b.guide_check(), {"state": "gone", "say": SIGN_IN}, "made a sign-in before the words")
        self.assertIsNone(b._guide)

    def busy(self, answers):
        """A Browser whose page answers from answers, a BrowserError for each the page did not answer in time."""
        b = Browser.__new__(Browser)
        b._guide = {"session": "s", "world": 7, "expect": SQUARE}

        def call(method, params=None, session=True, timeout_s=None, *, target_session=None):
            if (params or {}).get("expression") == GUIDE_FIELD_JS:
                return {"result": {}}   # the field's tree is read through a handle; none here, so nothing to look into
            a = answers.pop(0)
            if isinstance(a, BrowserError):
                raise a
            return {"result": {"value": a}}
        b.call = call
        return b

    def test_a_busy_page_is_not_a_changed_one(self):
        slow = BrowserError("expired", "the browser did not answer Runtime.evaluate in time")
        b = self.busy([slow])
        self.assertEqual(b.guide_check()["state"], "checking", "a page that did not answer in time is still there")
        self.assertIsNotNone(b._guide, "the guide is kept for the next check")
        b = self.busy([dict(VerdictTest.picture(600, 600), seq=1), slow])
        self.assertEqual(b.guide_check()["state"], "checking", "the words could not be shown yet")
        self.assertIsNotNone(b._guide)
        b = self.busy([BrowserError("hardware", "the browser closed"), False])
        self.assertEqual(b.guide_check()["state"], "gone", "a closed page is gone")
        self.assertIsNone(b._guide)

    def test_a_busy_page_refuses_a_new_guide_instead_of_drawing_twice(self):
        b = self.busy([BrowserError("expired", "the browser did not answer Runtime.evaluate in time")])
        b.session, b._need, b._on = "s", lambda: None, lambda: "s"   # the tab the command is bound to (plan item 22)
        with self.assertRaises(BrowserError) as refused:
            b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertEqual(refused.exception.code, "expired")
        self.assertEqual(b._guide["world"], 7, "the guide shown stays the one known")

    def test_a_tree_the_browser_did_not_give_shows_nothing(self):
        sent, shows = [], []

        def call(method, params=None, session=True, timeout_s=None, *, target_session=None):
            sent.append(method)
            if method == "Runtime.evaluate":
                shows.append("data-ov-guide" in params["expression"])
                return {"result": {"objectId": "field"}}
            if method == "DOM.describeNode":
                raise BrowserError("bad_value", "DOM.describeNode: Could not find node")
            if method == "Page.getFrameTree":
                return {"frameTree": {"frame": {"id": "main"}}}
            return {"executionContextId": 8}
        b = Browser.__new__(Browser)
        b.session, b._need, b._on, b.call = "s", lambda: None, lambda: "s", call
        with self.assertRaises(BrowserError):
            b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertIn("DOM.describeNode", sent)
        self.assertEqual(shows, [False], "only the lookup ran: an unread tree is not a clean one, so nothing was shown")
        self.assertIsNone(b._guide)

    def test_a_field_whose_tree_cannot_be_read_is_never_read(self):
        # The check asks the browser's own tree again for a sign-in (a closed shadow root, a frame); when that tree cannot
        # be read, the field is not known to be clean: the guide ends and the field's state is never read.
        sent = []

        def call(method, params=None, session=True, timeout_s=None, *, target_session=None):
            expression = (params or {}).get("expression")
            sent.append(expression if method == "Runtime.evaluate" else method)
            if expression == GUIDE_FIELD_JS:
                return {"result": {"objectId": "field"}}
            if method == "DOM.describeNode":
                raise BrowserError("bad_value", "DOM.describeNode: Could not find node")
            return {"result": {"value": True}}
        b = Browser.__new__(Browser)
        b._guide = {"session": "s", "world": 7, "expect": SQUARE}
        b.call = call
        self.assertEqual(b.guide_check()["state"], "gone")
        self.assertFalse([e for e in sent if isinstance(e, str) and e.startswith(GUIDE_CHECK_JS.split("%")[0])],
                         "the field was not read: %r" % sent)
        self.assertEqual(sent[-1], GUIDE_END_JS, "the outline was taken away")
        self.assertIsNone(b._guide)

    def test_the_outline_goes_on_the_very_element_whose_tree_was_checked(self):
        # The page may rerender between the lookup and the drawing: the show is called on the inspected element's own
        # handle, never on a second lookup of the selector, and that handle is let go only after it.
        sent = []

        def call(method, params=None, session=True, timeout_s=None, *, target_session=None):
            sent.append((method, params))
            if method == "Page.getFrameTree":
                return {"frameTree": {"frame": {"id": "main"}}}
            if method == "Page.createIsolatedWorld":
                return {"executionContextId": 8}
            if method == "Runtime.evaluate" and params["expression"] == GUIDE_FIND_JS % json.dumps("#avatar"):
                return {"result": {"type": "object", "objectId": "inspected-1"}}
            if method == "DOM.describeNode":
                self.assertEqual(params["objectId"], "inspected-1")
                return {"node": {"nodeType": 1, "nodeName": "INPUT", "attributes": ["type", "file"], "children": []}}
            if method == "Runtime.callFunctionOn":
                return {"result": {"value": ""}}
            if method == "Runtime.evaluate" and params["expression"] == GUIDE_FIELD_JS:
                return {"result": {"type": "object", "objectId": "inspected-1"}}
            if method == "Runtime.evaluate" and params["expression"].startswith(GUIDE_CHECK_JS.split("%")[0]):
                return {"result": {"value": {"seq": 1, "found": True, "kind": "file", "has_file": False}}}
            return {"result": {"value": "ok"}}
        b = Browser.__new__(Browser)
        b.session, b._need, b._on, b.call, b.timeout_s = "s", lambda: None, lambda: "s", call, 15.0
        self.assertEqual(b.guide("#avatar", "Choose your profile photo", SQUARE)["state"], "waiting")
        methods = [m for m, _ in sent]
        shows = [p for m, p in sent if m == "Runtime.callFunctionOn"]
        self.assertEqual(len(shows), 1, methods)
        self.assertEqual((shows[0]["functionDeclaration"], shows[0]["objectId"], shows[0]["arguments"][0]),
                         (GUIDE_SHOW_JS, "inspected-1", {"objectId": "inspected-1"}), "drawn on the element checked")
        self.assertFalse([p for m, p in sent if m == "Runtime.evaluate" and "data-ov-guide" in p["expression"]],
                         "no second lookup draws on whatever the selector names by then")
        self.assertLess(methods.index("Runtime.callFunctionOn"), methods.index("Runtime.releaseObjectGroup"),
                        "the checked handle is held until the show ran on it")

    def test_the_drawing_ends_with_its_command_not_a_fresh_wait(self):
        # A guide that waited for the browser behind another command draws only within what its command has left.
        shows = []

        def call(method, params=None, session=True, timeout_s=None, *, target_session=None):
            if method == "Runtime.evaluate" and params["expression"].startswith("(() => { let all"):
                return {"result": {"objectId": "inspected-1"}}
            if method == "DOM.describeNode":
                return {"node": {"nodeType": 1, "nodeName": "INPUT", "attributes": [], "children": []}}
            if method == "Runtime.callFunctionOn":
                shows.append(params["arguments"][4]["value"])
                return {"result": {"value": "late"}}
            return {"result": {}, "executionContextId": 8, "frameTree": {"frame": {"id": "main"}}}
        b = Browser.__new__(Browser)
        b.session, b._need, b._on, b.call, b.timeout_s = "s", lambda: None, lambda: "s", call, 15.0
        b._guide = {"session": "s", "world": 7, "expect": None, "on": None}
        before = time.time()
        with self.assertRaises(BrowserError) as late:
            b.guide("#avatar", "Choose your profile photo", SQUARE, left=0.5)
        self.assertEqual(late.exception.code, "expired")
        self.assertTrue(shows, "the show ran")
        self.assertTrue(all(d <= (time.time() + 0.5) * 1000 for d in shows),
                        "the page is told to draw nothing past the command's own deadline, not %.1f s from now"
                        % ((max(shows) / 1000) - before))
        self.assertEqual(b._guide["world"], 7, "the guide shown stays the one known")

    def test_no_guide_and_no_browser_needed(self):
        b = Browser.__new__(Browser)
        self.assertEqual(b.guide_check()["state"], "gone")
        self.assertEqual(b.guide_end(), {"done": True, "was_shown": False})


class GuideTabTest(unittest.TestCase):
    """One owner per tab (plan item 22): a guide is drawn on the tab its command is bound to; a later check or end reads
    that tab's own page, names it on the answer, and a command for another tab is refused and leaves the guide."""

    def setUp(self):
        self.chrome = Chrome(self)
        b = self.b = self.chrome.browser()
        self.main = b.tab_receipt()["front"]["id"]
        self.guided = []   # (which guide script, the page session it went to)
        inner = b.call
        head = lambda js: js.split("%")[0]

        def call(method, params=None, session=True, timeout_s=None, target_session=None):
            sid = b._address(session, target_session)
            expression = (params or {}).get("expression", "")
            if method == "DOM.describeNode":
                return {"node": {"nodeType": 1, "nodeName": "INPUT", "attributes": ["type", "file"], "children": []}}
            if method == "Runtime.releaseObjectGroup":
                return {}
            if method == "Runtime.callFunctionOn" and params.get("functionDeclaration") == GUIDE_SHOW_JS:
                self.assertEqual(params["objectId"], "field", "drawn on the element whose tree was read")
                self.guided.append(("show", sid))
                return {"result": {"value": ""}}
            if method == "Runtime.evaluate" and params.get("contextId") == 7:   # the guide's own world
                for name, js, value in (("find", GUIDE_FIND_JS, None), ("field", GUIDE_FIELD_JS, None),
                                        ("check", GUIDE_CHECK_JS, {"found": True, "kind": "file", "has_file": False, "seq": 1}),
                                        ("say", GUIDE_SAY_JS, "ok"), ("end", GUIDE_END_JS, True)):
                    if expression.startswith(head(js)):
                        self.guided.append((name, sid))
                        return {"result": {"objectId": "field"}} if name in ("find", "field") else {"result": {"value": value}}
            return inner(method, params, session, timeout_s, target_session=target_session)
        b.call = call

    def command(self, run, tab=None):
        b = self.b
        b.begin_command(tab)
        try:
            return run(), b.tab_receipt()
        finally:
            b.end_command()

    def popup_in_front(self):
        self.b.tab_events = [created("T6", opener="T5")]
        self.b._follow()
        return self.b.tab_receipt()["front"]["id"]

    def test_the_guide_is_drawn_on_its_tab_and_checked_there_with_a_popup_in_front(self):
        out, tabs = self.command(lambda: self.b.guide("#avatar", "Choose your profile photo", SQUARE))
        self.assertEqual((out["state"], tabs["tab"]["id"]), ("waiting", self.main))
        drawn = {s for m, s, p in self.chrome.sent if m in ("Page.getFrameTree", "Page.createIsolatedWorld")}
        self.assertEqual(drawn | {s for _, s in self.guided}, {"S-T5"}, "looked up, checked and drawn on its own tab")
        popup = self.popup_in_front()
        self.guided.clear()
        out, tabs = self.command(self.b.guide_check)
        self.assertEqual(out["state"], "waiting")
        self.assertEqual(tabs["tab"]["id"], self.main, "the answer names the guide's tab, not %s in front" % popup)
        self.assertEqual({s for _, s in self.guided}, {"S-T5"}, "the popup in front was never read")

    def test_a_check_or_end_meant_for_another_tab_is_refused_and_leaves_the_guide(self):
        self.command(lambda: self.b.guide("#avatar", "Choose your profile photo", SQUARE))
        popup = self.popup_in_front()
        self.guided.clear()
        for run in (self.b.guide_check, self.b.guide_end):
            with self.assertRaises(BrowserError) as refused:
                self.command(run, tab=popup)
            self.assertEqual(refused.exception.code, "not_ready")
            self.assertIn(self.main, refused.exception.message, "it says which tab shows the guide")
        self.assertEqual(self.guided, [], "no guide script ran on either page")
        self.assertIsNotNone(self.b._guide, "the guide is still shown")
        out, _ = self.command(self.b.guide_end)
        self.assertEqual((out, self.guided), ({"done": True, "was_shown": True}, [("end", "S-T5")]))


class SignInTreeTest(unittest.TestCase):
    """holds_sign_in over the browser's own tree of the named element (DOM.describeNode, pierced)."""

    @staticmethod
    def el(name, attrs=(), children=(), **more):
        return dict({"nodeType": 1, "nodeName": name.upper(), "attributes": list(attrs), "children": list(children)}, **more)

    def test_a_sign_in_field_anywhere_under_it_is_found(self):
        el = self.el
        password, code = el("input", ["type", "Password"]), el("input", ["autocomplete", "section-a one-time-code"])
        doc = lambda *kids, url="about:srcdoc": {"nodeType": 9, "nodeName": "#document", "documentURL": url, "children": list(kids)}
        for tree in (password, el("div", children=[el("p", children=[code])]),
                     el("login-box", shadowRoots=[{"nodeType": 11, "children": [password]}]),
                     el("iframe", frameId="f", contentDocument=doc(el("html", children=[el("form", children=[password])])))):
            self.assertEqual(holds_sign_in(tree), "sign-in field", tree)

    def test_a_frame_it_cannot_look_into_is_not_a_clean_one(self):
        el = self.el
        self.assertEqual(holds_sign_in(el("iframe", ["src", "https://other.example/login"], frameId="f")), "other-site frame")
        self.assertEqual(holds_sign_in(el("div", children=[el("object", frameId="f")])), "other-site frame")
        blank = {"nodeType": 9, "documentURL": "about:blank", "children": []}
        self.assertEqual(holds_sign_in(el("iframe", ["src", "/login", "loading", "lazy"], frameId="f", contentDocument=blank)),
                         "other-site frame", "a frame still on its first blank page may load a sign-in next")
        self.assertEqual(holds_sign_in(el("iframe", frameId="f", contentDocument=blank)), "", "an empty frame of the page's own")

    def test_ordinary_fields_are_clean(self):
        el = self.el
        tree = el("form", children=[el("input", ["type", "file"]), el("input", ["autocomplete", "username"]),
                                    el("input", ["type", "text"], shadowRoots=[{"nodeType": 11, "children": [el("div")]}])])
        self.assertEqual(holds_sign_in(tree), "")


class GuidingBrowser(FakeBrowser):
    extra_args = ()   # a task's origins set a proxy on it (Computer._set_task_origins)

    left = None   # what the last guide's command had left when it drew
    home = "https://example.org/"   # the page a read finds

    def read(self):
        self.calls.append(("read",))
        return self._page(self.home)

    def guide(self, selector, why, expect=None, left=None):
        self.calls.append(("guide", selector, why, expect))
        self.left = left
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
        self.home = GuidingBrowser.home

        def factory(binary, profile, headless):
            b = GuidingBrowser(binary, profile, headless)
            b.home = self.home
            self.made.append(b)
            return b

        self.out = Out()
        self.plugin = Computer(env={}, platform="linux", which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                               browser_factory=factory, resolve=lambda h: PUBLIC.get(h, []))
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [HERE]}})
        self.n = 0

    def cmd(self, value, deadline_ms=30000):
        self.n += 1
        cid = "g%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": "browser", "value": value, "deadline_ms": deadline_ms})
        return reply(self.out, cid)

    def opened(self, origins=None):
        """The agent's browser with a page in it (a read starts it at ask without asking); its calls start empty."""
        if origins:
            self.home = origins[0] + "/"
        got = self.cmd({"action": "read"} if origins is None else {"action": "read", "origins": origins})
        self.assertEqual(got["op"], "ack", got)
        b = self.made[-1]
        b.calls.clear()
        return b

    def test_guiding_draws_without_asking_and_never_acts(self):
        # At ask, acting waits for the owner; guiding is the takeover itself, so it answers at once.
        self.boot("ask")
        self.opened()
        got = self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo",
                        "expect": {"image": True, "aspect": "1:1", "min_width": 400}})
        self.assertEqual((got["op"], got["data"]["state"]), ("ack", "waiting"), got)
        self.assertEqual(self.cmd({"action": "guide_check"})["data"]["state"], "ready")
        self.assertEqual(self.cmd({"action": "guide_end"})["data"], {"done": True, "was_shown": True})
        self.assertEqual(self.made[0].calls, [
            ("guide", "#avatar", "Choose your profile photo", {"image": True, "aspect": (1, 1), "min_width": 400}),
            ("guide_check",), ("guide_end",)])
        self.assertFalse(any(m.get("name") == "approval" for m in self.out.msgs() if m.get("op") == "event"))

    def test_checking_or_ending_never_starts_a_browser(self):
        self.boot("ask")
        self.assertEqual(self.cmd({"action": "guide_check"})["data"]["state"], "gone")
        self.assertEqual(self.cmd({"action": "guide_end"})["data"], {"done": True, "was_shown": False})
        self.assertEqual(self.made, [], "no browser started to check a guide that was never shown")
        self.opened()
        self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo"})
        self.assertEqual(self.cmd({"action": "close"})["data"], {"done": True})
        self.assertEqual(self.cmd({"action": "guide_check"})["data"]["state"], "gone", "closing ended the guide")
        self.assertEqual(self.cmd({"action": "guide_end"})["data"], {"done": True, "was_shown": False})
        self.assertEqual(len(self.made), 1, "after close, no new browser")
        self.assertEqual([c[0] for c in self.made[0].calls], ["guide", "close"],
                         "nothing was asked of the closed browser")

    def test_a_task_bound_to_other_origins_never_reads_or_ends_the_guide(self):
        # A browser scoped to one task's origins is that task's: another task, restricted to another site, is never
        # given its guide's state (whether the field is filled, an image's size), nor ends it.
        self.boot("ask")
        mine, theirs = ["https://a.example"], ["https://b.example"]
        self.opened(mine)
        self.assertEqual(self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo",
                                   "origins": mine})["data"]["state"], "waiting")
        b = self.made[0]
        self.addCleanup(b.task_egress.stop)
        self.assertEqual(self.cmd({"action": "guide_check", "origins": theirs})["data"]["state"], "gone")
        self.assertEqual(self.cmd({"action": "guide_end", "origins": theirs})["data"], {"done": True, "was_shown": False})
        self.assertEqual([c[0] for c in b.calls], ["guide"], "nothing of the guide was read or ended for the other task")
        self.assertEqual(len(self.made), 1, "and no browser was started for it")
        self.assertEqual(self.cmd({"action": "guide_check", "origins": mine})["data"]["state"], "ready", "its own task still checks")
        self.assertEqual(self.cmd({"action": "guide_end", "origins": mine})["data"], {"done": True, "was_shown": True})
        self.assertEqual([c[0] for c in b.calls], ["guide", "guide_check", "guide_end"])

    def queue_behind(self, seconds):
        """The browser is busy with another command: taking its lock takes that many seconds (on the runtime's clock)."""
        now = [1000.0]
        self.rt.clock = lambda: now[0]

        class Busy:
            def __enter__(self):
                now[0] += seconds
                return self

            def __exit__(self, *a):
                return False
        self.plugin.browser_locks["main"] = Busy()
        return now

    def test_a_guide_that_waited_past_its_deadline_draws_nothing(self):
        self.boot("ask")
        self.opened()
        self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo"})
        self.queue_behind(31.0)
        got = self.cmd({"action": "guide", "selector": "#cover", "why": "Now the cover"})
        self.assertEqual((got["op"], got["fault_code"]), ("nack", "expired"), got)
        self.assertEqual([c[:2] for c in self.made[0].calls], [("guide", "#avatar")],
                         "the person's outline was not replaced after the command's deadline")

    def test_a_guide_draws_only_within_what_its_command_has_left(self):
        self.boot("ask")
        self.opened()
        self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo"})
        self.queue_behind(20.0)
        got = self.cmd({"action": "guide", "selector": "#cover", "why": "Now the cover"})
        self.assertEqual(got["op"], "ack", got)
        self.assertEqual(self.made[0].left, 10.0, "30 s asked, 20 s spent waiting: the 10 s it really has")

    def test_a_guide_with_under_a_second_left_still_draws(self):
        # Under a second left is still time: the guide draws within it (bounded by it), never answered expired.
        self.boot("ask")
        self.opened()
        self.queue_behind(29.25)
        got = self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo"})
        self.assertEqual((got["op"], got["data"]["state"]), ("ack", "waiting"), got)
        self.assertEqual(self.made[0].left, 0.75, "the 750 ms it really has bound the drawing")

    def test_an_idle_browser_guides_a_command_with_750_ms(self):
        self.boot("ask")
        self.opened()
        self.queue_behind(0.0)
        got = self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo"}, deadline_ms=750)
        self.assertEqual((got["op"], got["data"]["state"]), ("ack", "waiting"), got)
        self.assertEqual(self.made[0].left, 0.75)

    def test_a_guide_whose_deadline_came_exactly_while_it_waited_draws_nothing(self):
        self.boot("ask")
        self.opened()
        self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo"})
        self.queue_behind(30.0)
        got = self.cmd({"action": "guide", "selector": "#cover", "why": "Now the cover"})
        self.assertEqual((got["op"], got["fault_code"]), ("nack", "expired"), got)
        self.assertEqual([c[:2] for c in self.made[0].calls], [("guide", "#avatar")], "nothing drawn at the deadline itself")

    def test_what_it_refuses_before_any_browser_starts(self):
        self.boot("ask")
        for value in ({"action": "guide", "why": "Choose a photo"},
                      {"action": "guide", "selector": "#a", "why": ""},
                      {"action": "guide", "selector": "#a", "why": "x" * 200},
                      {"action": "guide", "selector": "#a", "why": "ok", "expect": {"aspect": "square"}}):
            got = self.cmd(value)
            self.assertEqual((got["op"], got["fault_code"]), ("nack", "bad_value"), value)
        self.assertEqual(self.made, [])

    def guide_refused(self, **extra):
        got = self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo", **extra})
        self.assertEqual((got["op"], got["fault_code"]), ("nack", "not_ready"), got)
        self.assertIn("open a URL first", got["message"])

    def test_a_guide_with_no_browser_open_starts_none(self):
        # Nothing is open: a guide would show the person a blank browser with nothing to fill in. It says so instead.
        self.boot("ask")
        self.guide_refused()
        self.assertEqual(self.made, [], "no blank browser was started for the guide")
        self.opened()
        self.assertEqual(self.cmd({"action": "guide", "selector": "#avatar", "why": "Choose your profile photo"})["op"], "ack")
        self.assertEqual(len(self.made), 1)

    def test_a_guide_after_close_or_a_crash_starts_none(self):
        self.boot("ask")
        self.opened()
        self.assertEqual(self.cmd({"action": "close"})["data"], {"done": True})
        self.guide_refused()
        self.assertEqual(len(self.made), 1, "after close, no new browser for a guide")
        self.cmd({"action": "read"})
        self.made[-1].open_ = False   # the browser ended on its own
        self.guide_refused()
        self.assertEqual(len(self.made), 2, "a dead browser is not restarted for a guide")
        self.assertEqual(self.made[-1].calls, [("read",)], "nothing was drawn")

    def test_a_guide_never_replaces_another_tasks_browser(self):
        # Another task's browser (bound to other origins) is neither guided nor closed for a blank one of this task's.
        self.boot("ask")
        theirs = self.opened(["https://b.example"])
        self.addCleanup(theirs.task_egress.stop)
        self.guide_refused(origins=["https://a.example"])
        self.assertEqual(len(self.made), 1, "no browser was started for it")
        self.assertTrue(theirs.alive(), "the other task's browser was not closed")
        self.assertEqual(theirs.calls, [], "nothing was drawn on it")


def png(width, height):
    """A plain grey PNG of the given size, made here so the test needs no image library."""
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data) & 0xffffffff)
    rows = b"".join(b"\x00" + b"\x80" * width for _ in range(height))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", width, height, 8, 0, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(rows)) + chunk(b"IEND", b""))


HEAD = (b"<!doctype html><meta name=viewport content='width=device-width'>"
        b"<style>body{margin:0;font:16px sans-serif;background:#fff}.pad{height:900px}"
        b"label,.btn{display:inline-block;position:relative;padding:14px 20px;border:1px solid}</style>")
PAGES = {
    "/": HEAD + (b"<title>Profile</title><div class=pad></div><p>Your profile</p>"
                 b"<label id=pick for=avatar>Upload photo</label><input id=avatar type=file accept='image/*' style='display:none'>"
                 b"<p>Cover</p><input id=cover type=file accept='image/*'>"
                 b"<input id=pw type=password><div class=pad></div>"),
    "/hidden": HEAD + (b"<title>Hidden</title>"
                       b"<form id=f><input id=name><input id=loose type=file style='display:none'></form>"
                       b"<input id=secret style='display:none'><input id=ghost style='opacity:0'>"
                       b"<input id=away style='position:absolute;left:-9999px'><input id=tok type=hidden value=x>"
                       b"<div style='position:relative'><input id=covered>"
                       b"<div style='position:absolute;inset:0;background:#fff'></div></div>"
                       b"<div class=btn id=drop>Upload<input id=inbtn type=file "
                       b"style='opacity:0;position:absolute;inset:0;width:100%;height:100%'></div>"
                       b"<p><input id=shown></p>"),
    # Fields a person cannot use though they are shown (the browser's click and fill refuse them too), and a file slot's
    # label that wraps onto a second line: the middle of its two boxes together is the paragraph's own words.
    "/off": HEAD + (b"<title>Off</title><input id=off disabled><fieldset disabled><input id=inset></fieldset>"
                    b"<div inert><input id=asleep></div><input id=aria aria-disabled=true>"
                    b"<label id=offpick for=offfile>Upload</label><input id=offfile type=file disabled style='display:none'>"
                    b"<div inert><label id=sleeppick for=sleepfile>Upload</label></div>"
                    b"<input id=sleepfile type=file style='display:none'>"
                    b"<p style='width:21ch;font:16px/20px monospace;margin:0'>aaaaaaaaaaaaa <label id=wrap for=wrapfile "
                    b"style='display:inline;padding:0;border:0'>Upload it</label> bbbbbbbbbbbbbbbbb</p>"
                    b"<input id=wrapfile type=file accept='image/*' style='display:none'><p><input id=on></p>"),
    # A file slot hidden inside the label that wraps it, and labels around or inside a slot's place that name another
    # field: a press there opens that other picker.
    "/wrapped": HEAD + (b"<title>Wrapped</title><label id=wrapick>Upload photo<input id=avatar type=file accept='image/*'"
                        b" style='display:none'></label><p>Cover</p><input id=cover type=file accept='image/*'>"
                        b"<p><label id=wrongpick for=cover>Upload<input id=stray type=file style='display:none'></label></p>"
                        b"<div class=btn id=box>Upload <label for=cover>cover</label>"
                        b"<input id=boxed type=file style='display:none'></div>"),
    "/tall": HEAD + (b"<title>Tall</title><p>About you</p><textarea id=bio style='width:96%;height:1500px'></textarea>"
                     b"<p>End</p><input id=last style='margin-bottom:2px'>"),
    "/form": HEAD + (b"<title>Form</title><label><input id=terms type=checkbox> I agree</label>"
                     b"<p><input id=yes type=radio name=r> Yes</p><p><input id=save type=submit value=Save></p>"
                     b"<form id=login><label id=pwl for=pw>Password</label><input id=pw type=password>"
                     b"<p id=otpbox><input id=otp autocomplete=one-time-code></p><input id=user></form>"),
    # Sign-ins the page's own scripts cannot see into: a shadow root (open and closed) and frames (the page's own, a data:
    # one, and a sandboxed one, which runs apart like another site's and cannot be looked into; and a box around that).
    "/hosts": HEAD + (b"<title>Hosts</title><sign-in id=open></sign-in><sign-in id=closed></sign-in><plain-box id=plain></plain-box>"
                      b"<iframe id=own srcdoc=\"<form><input type=password></form>\"></iframe>"
                      b"<iframe id=data src='data:text/html,<input type=password>'></iframe>"
                      b"<div id=around><iframe id=apart sandbox srcdoc='<p>Sign in'></iframe></div><p><input id=name></p>"
                      b"<script>for (const [id, mode] of [['open', 'open'], ['closed', 'closed']])"
                      b" document.getElementById(id).attachShadow({ mode }).innerHTML = '<input autocomplete=current-password>';"
                      b"window.plainRoot = document.getElementById('plain').attachShadow({ mode: 'closed' });"
                      b"plainRoot.innerHTML = '<input id=inner>';</script>"),
}
LONG = ("Write two lines about what you build and for whom, so the people who find your profile know at once "
        "whether to follow you.")


class Page(http.server.SimpleHTTPRequestHandler):
    def do_GET(self):
        body = PAGES.get(self.path.split("?")[0], b"")
        self.send_response(200 if body else 404)
        self.send_header("Content-Type", "text/html")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


def rgb(css):
    r, g, b = (int(float(x)) for x in css[css.index("(") + 1:css.index(")")].split(",")[:3])
    return "#%02x%02x%02x" % (r, g, b)


@unittest.skipUnless(find_binary(shutil.which, sys.platform), "no Chromium-family browser on this machine")
class RealGuideTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.srv = socketserver.TCPServer(("127.0.0.1", 0), Page)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        cls.tmp = tempfile.mkdtemp(prefix="ov-guide-")
        cls.files = {}
        for name, (w, h) in {"square": (600, 600), "wide": (640, 360), "small": (100, 100)}.items():
            cls.files[name] = os.path.join(cls.tmp, name + ".png")
            with open(cls.files[name], "wb") as f:
                f.write(png(w, h))
        cls.files["text"] = os.path.join(cls.tmp, "notes.txt")
        with open(cls.files["text"], "w") as f:
            f.write("not a picture")
        cls.files["broken"] = os.path.join(cls.tmp, "broken.png")
        with open(cls.files["broken"], "wb") as f:
            f.write(b"\x89PNG\r\n\x1a\n" + b"\x00" * 64)   # an image by its name and type, but not one that opens
        cls.b = Browser(find_binary(shutil.which, sys.platform), os.path.join(cls.tmp, "profile"),
                        extra_args=["--no-sandbox"] if os.environ.get("CI") else [])

    @classmethod
    def tearDownClass(cls):
        cls.b.close()
        cls.srv.shutdown()
        cls.srv.server_close()
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def setUp(self):
        self.b.guide_decode_s = Browser.guide_decode_s
        self.addCleanup(self.b.guide_end)

    def open(self, path="/", width=None):
        b = self.b
        b.open("http://127.0.0.1:%d%s" % (self.srv.server_address[1], path))
        if width:
            b.call("Emulation.setDeviceMetricsOverride", {"width": width, "height": 844 if width < 600 else 800,
                                                         "deviceScaleFactor": 1, "mobile": width < 600})
            self.addCleanup(lambda: b.call("Emulation.clearDeviceMetricsOverride"))
        return b

    def put(self, selector, path):
        obj = self.b.call("Runtime.evaluate", {"expression": "document.querySelector(%s)" % json.dumps(selector)})["result"]
        self.b.call("DOM.setFileInputFiles", {"files": [path], "objectId": obj["objectId"]})

    def world(self, expression):
        """Run in the guide's own world (the test's view of what the person sees), after the next frame is drawn."""
        return self.b._guide_eval("(async () => { await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));"
                                  " const g = window.__ovGuide; return (%s); })()" % expression, self.b._guide)

    def geometry(self):
        return self.world("""(() => { const q = (e) => { const r = e.getBoundingClientRect(); return [r.left, r.top, r.right, r.bottom]; };
            const cs = getComputedStyle(g.ring), ss = getComputedStyle(g.words), t = q(g.target);
            return { field: t, ring: q(g.ring), border: parseFloat(cs.borderTopWidth), say: q(g.words), text: g.words.textContent,
                     cls: g.box.className, shown: g.box.style.display !== 'none', bg: ss.backgroundColor, fg: ss.color,
                     view: [document.documentElement.clientWidth, document.documentElement.clientHeight],
                     hit: document.elementFromPoint((t[0] + t[2]) / 2, (t[1] + t[3]) / 2) === g.target }; })()""")

    def overlays(self):
        return self.b._eval("document.querySelectorAll('[data-ov-guide]').length")

    def test_the_outline_sits_around_the_field_and_follows_the_person(self):
        b = self.open()
        with self.assertRaises(BrowserError) as refused:
            b.guide("#pw", "Type your password")
        self.assertEqual(refused.exception.code, "not_allowed", "a sign-in field is never guided")
        with self.assertRaises(BrowserError):
            b.guide("input[type=file]", "Choose a photo")   # two match: name exactly one

        out = b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertEqual((out["state"], out["selector"]), ("waiting", "#avatar"))
        g = self.geometry()
        fl, ft, fr, fb = g["field"]
        rl, rt, rr, rb = g["ring"]
        self.assertTrue(fr - fl > 0 and fb - ft > 0, "the hidden file field is outlined at its visible label")
        self.assertTrue(rl + g["border"] <= fl and rt + g["border"] <= ft and rr - g["border"] >= fr and rb - g["border"] >= fb,
                        "the ring's border is drawn outside the field: %r" % g)
        sl, st, sr, sb = g["say"]
        self.assertTrue(sb <= ft or st >= fb, "the words sit above or below the field, never on it: %r" % g)
        self.assertTrue(0 <= sl and sr <= g["view"][0], "the words stay on the screen")
        self.assertTrue(g["hit"], "a click in the middle of the field reaches the field")
        self.assertEqual(g["text"], "Choose your profile photo")
        self.assertNotIn("Choose your profile photo", b.read()["text"], "the words are not page text for the agent")

        self.put("#cover", self.files["square"])
        self.assertEqual(b.guide_check()["state"], "other_slot", "a picture in another slot is caught")
        self.assertIn("different slot", self.geometry()["text"])
        self.put("#avatar", self.files["text"])
        self.assertEqual(b.guide_check()["state"], "not_image")
        self.put("#avatar", self.files["wide"])
        out = b.guide_check()
        self.assertEqual((out["state"], out["width"], out["height"]), ("wrong_crop", 640, 360))
        self.assertEqual(self.geometry()["cls"], "box wrong")
        self.put("#avatar", self.files["small"])
        self.assertEqual(b.guide_check()["state"], "wrong_crop", "too small for the slot")
        self.put("#avatar", self.files["square"])
        out = b.guide_check()
        self.assertEqual((out["state"], out["width"], out["height"]), ("ready", 600, 600))
        g = self.geometry()
        self.assertEqual((g["cls"], g["text"]), ("box ready", "This picture fits. Hand it back when you are done."))
        self.assertNotIn("square.png", json.dumps(out), "the file's name never leaves the page")

        self.assertEqual(b.guide_end(), {"done": True, "was_shown": True})
        self.assertEqual(self.overlays(), 0)
        self.assertEqual(b.guide_check()["state"], "gone")

    def press_ring(self):
        """A person's real click (the browser's own pointer) in the middle of the ring; answers the file field it opened."""
        b = self.b
        b._eval("window.opened = null; if (!window.watching) { window.watching = true; document.addEventListener('click',"
                " (e) => { if (e.target.type === 'file') { window.opened = e.target.id; e.preventDefault(); } }, true); }")
        rl, rt, rr, rb = self.geometry()["ring"]
        x, y = (rl + rr) / 2, (rt + rb) / 2
        for kind in ("mousePressed", "mouseReleased"):
            b.call("Input.dispatchMouseEvent", {"type": kind, "x": x, "y": y, "button": "left", "clickCount": 1})
        return b._eval("window.opened")

    def test_a_label_the_page_points_at_another_slot_takes_the_ring_off_it(self):
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertEqual(self.world("g.target.id"), "pick")
        self.assertEqual(self.press_ring(), "avatar", "the ring leads the person's pointer to the avatar picker")
        # The page points the visible label at the cover slot: the ring must not stay there while the check reads avatar.
        b._eval("document.getElementById('pick').htmlFor = 'cover'")
        self.assertEqual(b._eval("new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() =>"
                                 " r(document.querySelectorAll('[data-ov-guide]').length))))"), 0,
                         "no ring left on a label for another slot, even before anyone checks")
        self.assertEqual(b.guide_check()["state"], "gone")

        # The page offers another label for the same slot: the ring moves there, and the pointer still opens the avatar.
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        b._eval("(() => { const l = document.createElement('label'); l.id = 'pick2'; l.htmlFor = 'avatar';"
                " l.textContent = 'Choose a photo'; document.getElementById('cover').before(l);"
                " document.getElementById('pick').htmlFor = 'cover'; })()")
        self.assertEqual(self.world("g.target.id"), "pick2")
        self.assertEqual(self.press_ring(), "avatar", "the ring still leads to the outlined slot")
        self.assertEqual(b.guide_check()["state"], "waiting")

        # Checked before any frame moved the ring (a tab that draws none): the check itself refuses the wrong place.
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertEqual(self.world("(document.getElementById('pick').htmlFor = 'cover', g.check(3000))"), {"found": False})
        self.assertEqual(self.overlays(), 0)

        # The label switched while a picture was read, before its answer is painted: the answer is not painted there.
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.put("#avatar", self.files["square"])
        self.assertEqual(self.world("g.check(3000).then((seen) => { document.getElementById('pick').htmlFor = 'cover';"
                                    " return g.say(seen.seq, 'ready', 'This picture fits.'); })"), "gone")
        self.assertEqual(self.overlays(), 0)

        # A file slot's own button that comes to hold another file field too is no longer that slot's button.
        b = self.open("/hidden")
        b.guide("#inbtn", "Upload your file")
        self.assertEqual(self.world("g.target.id"), "drop")
        b._eval("document.getElementById('drop').append(Object.assign(document.createElement('input'), { type: 'file' }))")
        self.assertEqual(b.guide_check()["state"], "gone", "the button now opens two slots: the ring goes")
        self.assertEqual(self.overlays(), 0)

    def test_a_replacement_label_another_control_covers_is_never_its_place(self):
        # The page points the guided label at the cover slot and offers another label for the avatar, but the cover's own
        # label lies over it: a press there opens the cover picker. The start refuses such a place ('covered field'), so
        # a place found later is never taken either: the ring goes rather than move onto it.
        frames = ("new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() =>"
                  " r(document.querySelectorAll('[data-ov-guide]').length))))")
        cover = ("(() => { const l = document.createElement('label'); l.id = 'pick2'; l.htmlFor = 'avatar';"
                 " l.textContent = 'Choose a photo'; document.getElementById('cover').before(l);"
                 " const r = l.getBoundingClientRect(), c = document.createElement('label'); c.id = 'over'; c.htmlFor = 'cover';"
                 " c.textContent = 'Cover'; c.style.cssText = 'position:fixed;padding:0;border:0;background:#eee;z-index:5;left:'"
                 " + (r.left - 4) + 'px;top:' + (r.top - 4) + 'px;width:' + (r.width + 8) + 'px;height:' + (r.height + 8) + 'px';"
                 " document.body.append(c); document.getElementById('pick').htmlFor = 'cover'; })()")
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertEqual(self.world("g.target.id"), "pick")
        b._eval(cover)
        self.assertEqual(b._eval("(() => { const r = pick2.getBoundingClientRect();"
                                 " return document.elementFromPoint((r.left + r.right) / 2, (r.top + r.bottom) / 2).id; })()"),
                         "over", "the cover's label lies over the avatar's new one")
        self.assertEqual(b._eval(frames), 0, "no ring moved onto a label another control covers")
        self.assertEqual(b.guide_check()["state"], "gone")

        # Checked before any frame ran (a tab that draws none): the check refuses the covered place too.
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertEqual(self.world("(%s, g.check(3000))" % cover), {"found": False})
        self.assertEqual(self.overlays(), 0)

        # A label for the slot off the screen cannot be checked for what a press there reaches: not taken either.
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        b._eval("(() => { const l = document.createElement('label'); l.htmlFor = 'avatar'; l.textContent = 'Choose a photo';"
                " document.body.append(l); document.getElementById('pick').htmlFor = 'cover'; })()")
        self.assertEqual(b._eval(frames), 0, "no ring on a place no press was checked to reach")
        self.assertEqual(b.guide_check()["state"], "gone")

    def test_a_label_wrapping_the_slot_is_never_its_place_once_it_names_another(self):
        # The hidden avatar field sits inside its visible label; the page points that label at the cover slot. A press on
        # the label now opens the cover picker, though it still holds the avatar field: it is no place for the ring.
        frames = ("new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() =>"
                  " r(document.querySelectorAll('[data-ov-guide]').length))))")
        b = self.open("/wrapped")
        self.assertEqual(b.guide("#avatar", "Choose your profile photo", SQUARE)["state"], "waiting")
        self.assertEqual(self.world("g.target.id"), "wrapick")
        self.assertEqual(self.press_ring(), "avatar", "the wrapping label opens the avatar picker")
        b._eval("document.getElementById('wrapick').htmlFor = 'cover'")
        self.assertEqual(b._eval(frames), 0, "no ring on a label that opens the cover picker, even before anyone checks")
        self.assertEqual(b.guide_check()["state"], "gone")

        # Checked before any frame ran: the check finds no place that leads to the avatar field and ends the guide.
        b = self.open("/wrapped")
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertEqual(self.world("(document.getElementById('wrapick').htmlFor = 'cover', g.check(3000))"), {"found": False})
        self.assertEqual(self.overlays(), 0)

        # A label of its own elsewhere still leads to the slot: the ring moves there, and a press opens the avatar picker.
        b = self.open("/wrapped")
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        b._eval("(() => { const l = document.createElement('label'); l.id = 'pick2'; l.htmlFor = 'avatar';"
                " l.textContent = 'Choose a photo'; document.getElementById('cover').before(l);"
                " document.getElementById('wrapick').htmlFor = 'cover'; })()")
        self.assertEqual(self.world("g.target.id"), "pick2")
        self.assertEqual(self.press_ring(), "avatar")
        self.assertEqual(b.guide_check()["state"], "waiting")

        # At the start too: a wrapping label that names another field, or a button that holds a label for another field,
        # is no place for this slot, so the slot is refused rather than outlined there.
        for selector in ("#stray", "#boxed"):
            b = self.open("/wrapped")
            with self.assertRaises(BrowserError, msg=selector) as refused:
                b.guide(selector, "Choose your photo", SQUARE)
            self.assertEqual(refused.exception.code, "bad_value", selector)
            self.assertEqual(self.overlays(), 0, selector)

    def test_a_frame_that_ends_the_guide_before_its_words_leaves_its_reason(self):
        # The check read the slot; before its words are painted a frame finds the field turned off (or made a sign-in)
        # and ends the guide. The person and the agent are told that reason, not a generic "the page changed".
        b = self.b
        plain = b._guide_eval
        self.addCleanup(lambda: b.__dict__.pop("_guide_eval", None))
        for make, said in (("wrapfile.disabled = true", OFF),
                           ("wrapfile.setAttribute('autocomplete', 'one-time-code')", SIGN_IN)):
            self.open("/off")
            b.guide("#wrapfile", "Choose your photo", SQUARE)
            self.put("#wrapfile", self.files["square"])

            def between(expression, where, make=make):
                out = plain(expression, where)
                if expression.startswith(GUIDE_CHECK_JS.split("%")[0]):
                    plain("(async () => { %s; await new Promise((r) => requestAnimationFrame(() =>"
                          " requestAnimationFrame(r))); return true; })()" % make, where)
                return out
            b._guide_eval = between
            self.assertEqual(b.guide_check(), {"state": "gone", "say": said}, make)
            del b._guide_eval
            self.assertIsNone(b._guide, make)
            self.assertEqual(self.overlays(), 0, make)

    def test_the_page_cannot_read_or_steer_the_guide(self):
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertEqual(b._eval("typeof window.__ovGuide"), "undefined", "the guide's state is not the page's")
        self.assertEqual(b._eval("(() => { const h = document.querySelector('[data-ov-guide]');"
                                 " return [h.shadowRoot === null, h.textContent]; })()"), [True, ""])
        b._eval("window.__ovGuide = { check: async () => ({ found: true, kind: 'text', has_value: true }) }")
        self.assertEqual(b.guide_check()["state"], "waiting", "a page's own __ovGuide changes nothing")

    def test_a_replaced_file_in_another_slot_is_caught(self):
        b = self.open()
        self.put("#cover", self.files["wide"])   # the cover slot already held a picture before the guide
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.assertEqual(b.guide_check()["state"], "waiting", "what was there before is not the person's step")
        self.put("#cover", self.files["square"])  # the person swapped the cover's picture, not the avatar's
        self.assertEqual(b.guide_check()["state"], "other_slot")

    def test_a_replacement_put_in_another_slot_is_caught_while_the_slot_holds_a_picture(self):
        b = self.open()
        self.put("#avatar", self.files["square"])   # the avatar already held a fitting picture before the guide
        b.guide("#avatar", "Choose your new profile photo", SQUARE)
        self.assertEqual(b.guide_check()["state"], "ready")
        self.put("#cover", self.files["square"])    # the person put its replacement in the cover slot
        out = b.guide_check()
        self.assertEqual(out["state"], "other_slot", "the old picture in the avatar is not the person's new one: %r" % out)
        self.assertEqual(self.geometry()["cls"], "box wrong")
        self.put("#avatar", self.files["wide"])     # now in the outlined slot: that one is judged, wrong shape and all
        self.assertEqual(b.guide_check()["state"], "wrong_crop")
        self.put("#avatar", self.files["square"])
        self.assertEqual(b.guide_check()["state"], "ready")

    def cover_during_decode(self, path):
        """While the outlined slot's picture is read, the person puts the file at path in the cover slot instead."""
        with open(path, "rb") as f:
            data = list(f.read())
        self.assertTrue(self.world("""(() => { const file = new File([new Uint8Array(%s)], 'cover.png', { type: 'image/png' });
            const real = createImageBitmap;
            globalThis.createImageBitmap = (f) => { globalThis.createImageBitmap = real;
              const dt = new DataTransfer(); dt.items.add(file); document.querySelector('#cover').files = dt.files; return real(f); };
            return true; })()""" % json.dumps(data)))

    def test_a_replacement_put_in_another_slot_while_the_old_picture_is_read_is_caught(self):
        b = self.open()
        self.put("#avatar", self.files["square"])   # the avatar already held a fitting picture before the guide
        b.guide("#avatar", "Choose your new profile photo", SQUARE)
        self.cover_during_decode(self.files["square"])   # its replacement goes to the cover while the old one is read
        out = b.guide_check()
        self.assertEqual(out["state"], "other_slot", "the old picture is not reported ready over a wrong slot: %r" % out)
        self.assertEqual(self.geometry()["cls"], "box wrong")

    def test_an_answer_is_not_painted_once_another_slot_changed_since_it_was_read(self):
        b = self.open()
        self.put("#avatar", self.files["square"])
        b.guide("#avatar", "Choose your new profile photo", SQUARE)
        got = self.world("""(async () => { const a = await g.check(3000);
            const dt = new DataTransfer(); dt.items.add(new File(['x'], 'c.png', { type: 'image/png' }));
            document.querySelector('#cover').files = dt.files;
            return [a.others_changed, g.say(a.seq, 'ready', 'for slots that changed since'), g.words.textContent]; })()""")
        self.assertEqual(got[:2], [0, "stale"], "the ready read before the cover changed is not shown")
        self.assertNotEqual(got[2], "for slots that changed since")
        self.assertEqual(b.guide_check()["state"], "other_slot", "read again, it is caught")

    def swap_during_decode(self, width, height):
        """While the slot's picture is read, the person picks another one (made here, width × height)."""
        self.assertTrue(self.world("""(async () => { const c = new OffscreenCanvas(%d, %d); c.getContext('2d').fillRect(0, 0, 1, 1);
            const file = new File([await c.convertToBlob({ type: 'image/png' })], 'swap.png', { type: 'image/png' });
            const real = createImageBitmap;
            globalThis.createImageBitmap = (f) => { globalThis.createImageBitmap = real;
              const dt = new DataTransfer(); dt.items.add(file); g.field.files = dt.files; return real(f); };
            return true; })()""" % (width, height)))

    def test_a_picture_changed_while_it_is_read_is_read_again_both_ways(self):
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.put("#avatar", self.files["square"])
        self.swap_during_decode(640, 360)
        out = b.guide_check()
        self.assertEqual((out["state"], out["width"], out["height"]), ("wrong_crop", 640, 360),
                         "the square that was replaced while it was read is not reported ready")
        self.assertEqual(self.geometry()["cls"], "box wrong")
        self.put("#avatar", self.files["wide"])
        self.swap_during_decode(600, 600)
        out = b.guide_check()
        self.assertEqual((out["state"], out["width"], out["height"]), ("ready", 600, 600))
        self.assertEqual(self.geometry()["cls"], "box ready")

    def test_an_older_answer_never_paints_over_a_newer_one(self):
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.put("#avatar", self.files["wide"])
        got = self.world("""(async () => { const a = await g.check(3000), b = await g.check(3000);
            return [g.say(a.seq, 'wrong_crop', 'old'), g.say(b.seq, 'ready', 'new'), g.say(a.seq, 'wrong_crop', 'old'),
                    g.box.className]; })()""")
        self.assertEqual(got, ["stale", "ok", "stale", "box ready"])
        self.assertEqual(self.geometry()["text"], "new")
        got = self.world("""(async () => { const a = await g.check(3000); const first = g.say(a.seq, 'waiting', 'first');
            const dt = new DataTransfer(); dt.items.add(new File(['x'], 'n.txt', { type: 'text/plain' })); g.field.files = dt.files;
            return [first, g.say(a.seq, 'ready', 'for a file no longer there')]; })()""")
        self.assertEqual(got, ["ok", "stale"], "an answer for a file the person already replaced is not shown")

    def test_a_slow_picture_is_never_reported_from_an_earlier_one(self):
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        self.put("#avatar", self.files["square"])
        self.world("(() => { globalThis.__real = createImageBitmap; globalThis.createImageBitmap = () => new Promise(() => {}); return true; })()")
        b.guide_decode_s = 0.05
        self.assertEqual(b.guide_check()["state"], "checking")
        g = self.geometry()
        self.assertEqual((g["cls"], g["text"]), ("box", "Still reading this picture. A moment."))
        self.world("(() => { globalThis.createImageBitmap = globalThis.__real; return true; })()")
        b.guide_decode_s = Browser.guide_decode_s
        self.assertEqual(b.guide_check()["state"], "ready")

    def test_an_image_that_does_not_open_is_not_ready(self):
        b = self.open()
        b.guide("#avatar", "Choose your profile photo")   # no crop asked
        self.put("#avatar", self.files["broken"])
        out = b.guide_check()
        self.assertEqual(out["state"], "unreadable", out)
        self.assertEqual(self.geometry()["cls"], "box wrong")

    def test_a_removed_field_takes_its_outline_with_it(self):
        b = self.open()
        b.guide("#cover", "Choose a cover picture")
        b._eval("document.getElementById('cover').remove()")
        self.assertEqual(b.guide_check()["state"], "gone")
        self.assertEqual(self.overlays(), 0, "no ring left on the page where the field was")
        self.assertIsNone(b._guide)
        self.assertEqual(b.guide_end(), {"done": True, "was_shown": False})

        self.open()
        b.guide("#cover", "Choose a cover picture")
        b._eval("document.getElementById('cover').remove()")
        self.assertEqual(b._eval("new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() =>"
                                 " r(document.querySelectorAll('[data-ov-guide]').length))))"), 0,
                         "the outline goes with the field even before anyone checks")
        self.assertEqual(b.guide_check()["state"], "gone")

    def test_a_refused_new_guide_keeps_the_one_shown(self):
        b = self.open()
        b.guide("#avatar", "Choose your profile photo", SQUARE)
        for selector in ("#pw", "#nothing", "input[type=file]"):
            with self.assertRaises(BrowserError):
                b.guide(selector, "Something else")
            self.assertEqual(b.guide_check()["state"], "waiting", selector)
            self.assertEqual(self.overlays(), 1)
            self.assertEqual(self.geometry()["text"], "Choose your profile photo", selector)
        self.put("#avatar", self.files["wide"])
        self.assertEqual(b.guide_check()["state"], "wrong_crop", "the kept guide still checks its own crop")
        b.guide("#cover", "Now the cover")
        self.assertEqual(self.overlays(), 1, "a new guide replaces the old one, one ring at a time")

    def test_a_new_page_or_a_closed_browser_ends_the_guide(self):
        b = self.open()
        b.guide("#cover", "Choose a cover picture")
        self.open("/tall")
        self.assertEqual(b.guide_check()["state"], "gone")
        self.assertIsNone(b._guide)
        self.open()
        b.guide("#cover", "Choose a cover picture")
        b.close()
        self.assertIsNone(b._guide)
        self.assertEqual(b.guide_check()["state"], "gone")
        self.assertEqual(b.guide_end(), {"done": True, "was_shown": False})

    def test_fields_the_person_cannot_see_are_refused(self):
        b = self.open("/hidden")
        for selector in ("#secret", "#ghost", "#away", "#tok", "#covered", "#loose"):
            with self.assertRaises(BrowserError, msg=selector) as refused:
                b.guide(selector, "Fill this in")
            self.assertEqual(refused.exception.code, "bad_value", selector)
            self.assertIn("covers" if selector == "#covered" else "cannot see", refused.exception.message, selector)
            self.assertEqual(self.overlays(), 0, selector)
        self.assertEqual(b.guide("#inbtn", "Upload your file")["state"], "waiting")
        self.assertEqual(self.world("g.target.id"), "drop", "a see-through file field is outlined at its own button")
        b.guide("#shown", "Your name")
        self.assertTrue(self.geometry()["shown"])
        b._eval("document.getElementById('shown').style.display = 'none'")
        self.assertFalse(self.geometry()["shown"], "no ring drawn on nothing while the field is hidden")

    def test_fields_the_person_cannot_use_are_refused_as_a_click_would_be(self):
        b = self.open("/off")
        for selector in ("#off", "#inset", "#asleep", "#aria", "#offfile", "#sleepfile"):
            with self.assertRaises(BrowserError, msg=selector) as refused:
                b.guide(selector, "Fill this in")
            self.assertEqual(refused.exception.code, "bad_value", selector)
            self.assertIn("turned off", refused.exception.message, selector)
            self.assertEqual(self.overlays(), 0, selector)
        self.assertEqual(b._eval("wrap.getClientRects().length"), 2, "the fixture's label wraps onto a second line")
        self.assertEqual(b._eval("(() => { const r = wrap.getBoundingClientRect();"
                                 " return document.elementFromPoint((r.left + r.right) / 2, (r.top + r.bottom) / 2).tagName; })()"),
                         "P", "the middle of the label's whole box is the paragraph's words, not the label")
        self.assertEqual(b.guide("#wrapfile", "Choose your photo", SQUARE)["state"], "waiting",
                         "a wrapped label is reached at one of its boxes, as a click reaches it")
        self.assertEqual(self.world("g.target.id"), "wrap")
        self.assertEqual(b.guide("#on", "Your name")["state"], "waiting")

    def test_a_field_turned_off_after_the_guide_began_ends_it(self):
        # Usable when the guide began, then turned off by the page in each way a click or fill refuses: the ring goes
        # (before anyone checks, too) and the check says it is gone, as such a field is refused at the start.
        offs = {"disabled": "on.disabled = true",
                "fieldset": "on.closest('fieldset').disabled = true",
                "inert": "on.parentElement.inert = true",
                "aria-disabled": "on.setAttribute('aria-disabled', 'true')"}
        for name, make in offs.items():
            b = self.open("/off")
            if name == "fieldset":   # a fieldset around the field, turned on until after the guide began
                b._eval("(() => { const on = document.getElementById('on'), fs = document.createElement('fieldset');"
                        " on.before(fs); fs.append(on); return true; })()")
            self.assertEqual(b.guide("#on", "Your name")["state"], "waiting", name)
            self.assertTrue(self.geometry()["shown"], name)
            b._eval("(() => { const on = document.getElementById('on'); %s; return true; })()" % make)
            self.assertEqual(b._eval("new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() =>"
                                     " r(document.querySelectorAll('[data-ov-guide]').length))))"), 0,
                             "%s: no ring left on a field the person cannot use, even before anyone checks" % name)
            self.assertEqual(b.guide_check(), {"state": "gone", "say": OFF}, name)
            self.assertIsNone(b._guide, name)
            self.assertEqual(b.guide_check()["state"], "gone", name)

        # Checked before any frame ran (a tab that draws none): the check itself ends the guide, reads nothing more.
        b = self.open("/off")
        b.guide("#on", "Your name")
        b._eval("document.getElementById('on').value = 'typed'")
        self.assertEqual(self.world("(document.getElementById('on').disabled = true, g.check(3000))"),
                         {"found": False, "off": True})
        self.assertEqual(self.overlays(), 0)

        # A file slot outlined at its label: the hidden field turned off, or the label the person presses.
        for make in ("wrapfile.disabled = true", "wrap.setAttribute('aria-disabled', 'true')",
                     "wrap.parentElement.inert = true"):
            b = self.open("/off")
            b.guide("#wrapfile", "Choose your photo", SQUARE)
            self.assertEqual(self.world("g.target.id"), "wrap", make)
            self.assertEqual(self.world("(%s, g.check(3000))" % make), {"found": False, "off": True}, make)
            self.assertEqual(self.overlays(), 0, make)

        # Turned off while a picture was read, before its answer is painted: never painted ready on it.
        b = self.open("/off")
        b.guide("#wrapfile", "Choose your photo", SQUARE)
        self.put("#wrapfile", self.files["square"])
        self.assertEqual(self.world("g.check(3000).then((seen) => { wrapfile.disabled = true;"
                                    " return g.say(seen.seq, 'ready', 'This picture fits.'); })"), "off")
        self.assertEqual(self.overlays(), 0)

        # A field turned back on is guided again from the start, as any usable field is.
        b = self.open("/off")
        b._eval("(() => { const on = document.getElementById('on'); on.disabled = true; on.disabled = false; return true; })()")
        self.assertEqual(b.guide("#on", "Your name")["state"], "waiting")

    def test_a_box_to_tick_is_ready_only_once_ticked(self):
        b = self.open("/form")
        for selector in ("#terms", "#yes"):
            self.assertEqual(b.guide(selector, "Tick this box")["state"], "waiting", selector)
            self.assertEqual(b.guide_check()["state"], "waiting", selector)
            b._eval("document.querySelector(%s).click()" % json.dumps(selector))
            self.assertEqual(b.guide_check()["state"], "ready", selector)
        self.assertEqual(b.guide("#save", "Save when the rest is done")["state"], "waiting",
                         "a button's own label is not something the person filled in")

    def test_words_about_a_slot_go_once_the_person_changes_it(self):
        # The person sees an answer only while the slot holds what it was said about: a new file, a cleared field or a
        # box ticked off puts the agent's own words back (no colour) until the next check answers for it.
        b = self.open()
        why = "Choose your profile photo"
        b.guide("#avatar", why, SQUARE)
        self.put("#avatar", self.files["square"])
        self.assertEqual(b.guide_check()["state"], "ready")
        self.assertEqual(self.geometry()["cls"], "box ready")
        self.put("#avatar", self.files["wide"])   # chosen again, not checked yet: never "fits" beside it
        g = self.geometry()
        self.assertEqual((g["cls"], g["text"]), ("box", why))
        self.assertEqual(b.guide_check()["state"], "wrong_crop")
        self.assertEqual(self.geometry()["cls"], "box wrong")
        self.put("#cover", self.files["square"])   # another slot changed: what was said about this one may not hold
        self.assertEqual(self.geometry()["text"], why)

        b = self.open("/form")
        b.guide("#user", "Type your name")
        b._eval("document.getElementById('user').value = 'Ada'")
        self.assertEqual(b.guide_check()["state"], "ready")
        self.assertEqual(self.geometry()["cls"], "box ready")
        b._eval("document.getElementById('user').value = ''")
        self.assertEqual((self.geometry()["cls"], self.geometry()["text"]), ("box", "Type your name"))
        b.guide("#terms", "Tick this box")
        b._eval("document.getElementById('terms').click()")
        self.assertEqual(b.guide_check()["state"], "ready")
        b._eval("document.getElementById('terms').click()")
        self.assertEqual((self.geometry()["cls"], self.geometry()["text"]), ("box", "Tick this box"))

    def test_a_field_cleared_between_the_check_and_its_words_is_read_again(self):
        b = self.open("/form")
        b.guide("#user", "Type your name")
        b._eval("document.getElementById('user').value = 'Ada'")
        plain, cleared = b._guide_eval, []
        self.addCleanup(lambda: b.__dict__.pop("_guide_eval", None))

        def between(expression, where):
            out = plain(expression, where)
            if expression.startswith(GUIDE_CHECK_JS.split("%")[0]) and not cleared:
                cleared.append(b._eval("document.getElementById('user').value = ''; true"))
            return out
        b._guide_eval = between
        self.assertEqual(b.guide_check()["state"], "waiting", "the answer is about the field as it is now")
        del b._guide_eval
        self.assertEqual(cleared, [True])
        self.assertEqual((self.geometry()["cls"], self.geometry()["text"]), ("box", "Type your name"))

    def test_a_sign_in_field_is_refused_however_it_is_named(self):
        b = self.open("/form")
        for selector in ("#pw", "#pwl", "label[for=pw]", "#login", "#otp", "#otpbox"):
            with self.assertRaises(BrowserError, msg=selector) as refused:
                b.guide(selector, "Type your password here")
            self.assertEqual(refused.exception.code, "not_allowed", selector)
            self.assertEqual(self.overlays(), 0, selector)
        self.assertEqual(b.guide("#user", "Your name")["state"], "waiting", "the form's other fields are still guided")

    def test_a_sign_in_the_page_hides_in_a_shadow_root_or_a_frame_is_refused(self):
        b = self.open("/hosts")
        b.guide("#name", "Your name")
        for selector in ("#open", "#closed", "#own", "#data", "#apart", "#around"):
            with self.assertRaises(BrowserError, msg=selector) as refused:
                b.guide(selector, "Type your password here")
            self.assertEqual(refused.exception.code, "not_allowed", selector)
            self.assertEqual(self.overlays(), 1, selector)
            self.assertEqual(self.world("g.field.id"), "name", "the guide shown stays as it was: %s" % selector)
        self.assertEqual(b.guide("#plain", "Fill this in")["state"], "waiting", "a shadow root without a sign-in is guided")

    def test_a_field_the_page_makes_a_sign_in_later_ends_the_guide(self):
        b = self.open("/form")
        for make in ("el.type = 'password'", "el.setAttribute('autocomplete', 'one-time-code')",
                     "el.parentElement.insertAdjacentHTML('beforeend', '<label for=user></label>'), el.type = 'password'"):
            b.guide("#user", "Your name")
            b._eval("(() => { const el = document.getElementById('user'); el.value = '123456'; %s; return true; })()" % make)
            out = b.guide_check()
            self.assertEqual(out, {"state": "gone", "say": SIGN_IN}, "%s: nothing about what is typed there is read" % make)
            self.assertNotIn("has_value", out)
            self.assertEqual(self.overlays(), 0, make)
            self.assertIsNone(b._guide, make)
            self.open("/form")
        b.guide("#user", "Your name")
        b._eval("document.getElementById('user').type = 'password'")
        self.assertEqual(b._eval("new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(() =>"
                                 " r(document.querySelectorAll('[data-ov-guide]').length))))"), 0,
                         "the outline leaves the field even before anyone checks")
        self.assertEqual(b.guide_check(), {"state": "gone", "say": SIGN_IN})
        self.assertEqual(b.guide_check()["state"], "gone")

    def test_a_picture_asked_of_a_filled_text_field_is_never_ready(self):
        b = self.open("/form")
        self.assertEqual(b.guide("#user", "Choose your profile photo", SQUARE)["state"], "waiting")
        b._eval("document.getElementById('user').value = 'typed instead'")
        self.assertEqual(b.guide_check()["state"], "waiting", "no picture is in the slot: the upload is not done")
        self.assertEqual(self.geometry()["cls"], "box")

    def test_a_rerender_between_the_check_and_the_drawing_takes_no_outline(self):
        # Between the sign-in check of the element the selector named and its outline, the page swaps that element for
        # a look-alike holding a password field in a closed shadow root: nothing is drawn, the guide shown stays.
        b = self.open("/hosts")
        b.guide("#plain", "Fill this in")
        inner, swapped = b.call, []

        def call(method, params=None, *a, **kw):
            out = inner(method, params, *a, **kw)
            if method == "DOM.describeNode" and not swapped:
                swapped.append(True)
                inner("Runtime.evaluate", {"expression": """(() => { const old = document.getElementById('name');
                    const n = document.createElement('span'); n.id = 'name';
                    n.style.cssText = 'display:inline-block;width:200px;height:30px';
                    n.attachShadow({ mode: 'closed' }).innerHTML = '<input type=password style="width:190px">';
                    old.replaceWith(n); return true; })()""", "returnByValue": True})
            return out
        b.call = call
        try:
            with self.assertRaises(BrowserError) as changed:
                b.guide("#name", "Your name")
        finally:
            del b.call
        self.assertTrue(swapped)
        self.assertEqual(changed.exception.code, "not_ready")
        self.assertEqual(self.overlays(), 1)
        self.assertEqual(self.world("[g.field.id, g.words.textContent]"), ["plain", "Fill this in"])
        self.assertEqual(b.guide_check()["state"], "waiting")

    def test_a_guide_whose_command_ran_out_draws_nothing(self):
        b = self.open("/hosts")
        b.guide("#name", "Your name")
        with self.assertRaises(BrowserError) as late:
            b.guide("#plain", "Fill this in", left=-1)
        self.assertEqual(late.exception.code, "expired")
        self.assertEqual(self.world("[g.field.id, g.words.textContent]"), ["name", "Your name"])

    def test_a_sign_in_the_page_later_puts_in_a_closed_shadow_root_ends_the_guide(self):
        b = self.open("/hosts")
        self.assertEqual(b.guide("#plain", "Fill this in")["state"], "waiting")
        b._eval("plainRoot.innerHTML = '<input autocomplete=current-password>'")   # the page's own reference: unseen by the guide's script
        self.assertEqual(b.guide_check(), {"state": "gone", "say": SIGN_IN})
        self.assertEqual(self.overlays(), 0)
        self.assertIsNone(b._guide)

    def test_a_guide_the_page_held_past_the_wait_is_never_drawn(self):
        b = self.open("/hosts")
        b.guide("#name", "Your name")
        # The page's own script holds it longer than the browser waits: the new guide is answered busy ...
        b._eval("setTimeout(() => { const t = Date.now(); while (Date.now() - t < 2500) {} }, 0)")
        saved, b.timeout_s = b.timeout_s, 1.0
        try:
            with self.assertRaises(BrowserError) as busy:
                b.guide("#plain", "Fill this in")
        finally:
            b.timeout_s = saved
        self.assertEqual(busy.exception.code, "expired")
        # ... and once the page is free again (everything sent to it has run by then), it was not drawn after all.
        self.assertEqual(b._eval("1"), 1)
        self.assertEqual(self.overlays(), 1)
        self.assertEqual(self.world("[g.field.id, g.words.textContent]"), ["name", "Your name"])
        # The same when only the show itself runs too late: it draws nothing.
        b.guide_show_share = -1
        try:
            with self.assertRaises(BrowserError) as late:
                b.guide("#plain", "Fill this in")
        finally:
            del b.guide_show_share
        self.assertEqual(late.exception.code, "expired")
        self.assertEqual(self.world("[g.field.id, g.words.textContent]"), ["name", "Your name"])
        self.assertEqual(b.guide_check()["state"], "waiting")

    def test_the_words_stay_on_screen_and_readable_at_phone_and_desktop_width(self):
        for width in (390, 1280):
            for selector in ("#bio", "#last"):
                b = self.open("/tall", width)
                b.guide(selector, LONG)
                for state, cls in (("waiting", "box"), ("ready", "box ready"), ("wrong_crop", "box wrong")):
                    self.assertEqual(self.world("(async () => { const a = await g.check(100); return g.say(a.seq, %s, null); })()"
                                                % json.dumps(state)), "ok")
                    g = self.geometry()
                    vw, vh = g["view"]
                    sl, st, sr, sb = g["say"]
                    where = (width, selector, state, g)
                    self.assertEqual(g["cls"], cls, where)
                    self.assertTrue(0 <= sl and sr <= vw and 0 <= st and sb <= vh, "the words are not clipped: %r" % (where,))
                    self.assertGreaterEqual(contrast(rgb(g["bg"]), rgb(g["fg"])), 4.5, where)
                    self.assertEqual(g["text"], LONG)
                b.guide_end()
                b.call("Emulation.clearDeviceMetricsOverride")


if __name__ == "__main__":
    unittest.main()
