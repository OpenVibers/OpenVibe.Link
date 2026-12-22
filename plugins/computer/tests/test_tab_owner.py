"""Each browser tab has one owner (plan item 22): the agent's browser reserves a tab before it attaches to it, never
attaches to a tab the person opened or a tab of a browser process that ended, names its tabs with handles never reused
across restarts, desks or plugin runs, runs a command that names a tab on that tab's own page session or not at all,
and says on each answer which tab it acted on, which tab is in front now and, honestly, what happened to the focus."""
import io
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer.browser import TAB_HANDLE, Browser, BrowserError  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_browser import PUBLIC, FakeBrowser  # noqa: E402
from test_computer import Out, reply  # noqa: E402


def created(target, opener=None):
    info = {"targetId": target, "type": "page"}
    if opener:
        info["openerId"] = opener
    return ("Target.targetCreated", {"targetInfo": info})


def destroyed(target):
    return ("Target.targetDestroyed", {"targetId": target})


class Chrome:
    """DevTools over a pipe, made up: what was sent to which page session, each page's document.hasFocus(), pages that
    closed (a call to them fails as Chrome's does), and what a click on a page makes happen."""

    def __init__(self, test):
        self.test = test
        self.targets = iter(["T5", "T7", "T8", "T9"])
        self.sent, self.attached = [], []
        self.focus = {}            # session -> True / False (missing: the page will not say)
        self.closed = set()        # sessions whose page closed
        self.on_click = {}         # session -> called when a click lands there
        self.on_frame_tree = None

    def browser(self):
        b = Browser("chromium", "/nonexistent")
        self.live = True

        def call(method, params=None, session=True, timeout_s=None, target_session=None):
            sid = (target_session or b.session) if session else None
            self.sent.append((method, sid, params))
            if method == "Target.createTarget":
                return {"targetId": next(self.targets)}
            if method == "Target.attachToTarget":
                self.attached.append(params["targetId"])
                return {"sessionId": "S-" + params["targetId"]}
            if sid in self.closed:
                raise BrowserError("bad_value", "%s: Session closed: its page closed" % method)
            if method == "Runtime.evaluate":
                expression = params["expression"]
                if expression == "document.hasFocus()":
                    focus = self.focus.get(sid)
                    return {"result": {"value": focus} if focus is not None else {"type": "undefined"}}
                if "ov-click" in expression:
                    self.on_click.pop(sid, lambda: None)()
                return {"result": {"value": {"ok": True} if "location.origin" in expression else True}}
            if method == "Page.getFrameTree":
                if self.on_frame_tree:
                    hook, self.on_frame_tree = self.on_frame_tree, None
                    hook()
                return {"frameTree": {"frame": {"url": "https://example.org/login", "id": "frame-" + sid}}}
            if method == "Page.createIsolatedWorld":
                return {"executionContextId": 7}
            return {}

        b.call = call
        b.alive = lambda: self.live
        b._spawn_and_attach_pipes = lambda: None
        b._ready = lambda *a, **k: None
        b._settle = lambda *a, **k: None
        b._before = lambda: None
        b.summary = lambda: (b._follow(), b._check_pin(), {"url": "https://example.org/", "title": "", "text": ""})[2]
        b._start()
        return b

    def to(self, method, sid=None):
        """What was sent with that method (to that session)."""
        return [(s, p) for m, s, p in self.sent if m == method and (sid is None or s == sid)]

    def clicks(self):
        return [s for m, s, p in self.sent if m == "Runtime.evaluate" and "ov-click" in p["expression"]]


def click(b):
    # CLICK_JS names its target; "ov-click" in the selector marks the click among the page scripts.
    return b.click(selector="#ov-click")


class GenerationTest(unittest.TestCase):
    """(1) Tab identity and the agent's right to drive a tab are bound to the browser process (and so the desk)."""

    def test_handles_are_never_reused_by_another_desk_a_restart_or_a_closed_browser(self):
        chrome = Chrome(self)
        main, desk = chrome.browser(), Chrome(self).browser()
        first, other = main.tab_receipt()["front"]["id"], desk.tab_receipt()["front"]["id"]
        self.assertTrue(TAB_HANDLE.fullmatch(first) and TAB_HANDLE.fullmatch(other), (first, other))
        self.assertNotEqual(first, other, "the main browser's tab and a desk's first tab are different handles")
        with self.assertRaises(BrowserError) as e:
            desk.begin_command(first)
        self.assertEqual(e.exception.code, "not_ready", "another desk's handle names nothing here")
        main.close()
        self.assertEqual(main.tabs, {}, "a closed browser owns nothing")
        with self.assertRaises(BrowserError):
            main.begin_command(first)
        main._start()
        again = main.tab_receipt()["front"]["id"]
        self.assertNotIn(again, (first, other))
        with self.assertRaises(BrowserError):
            main.begin_command(first)
        main.begin_command(again)
        main.end_command()

    def test_a_tab_of_an_ended_process_is_never_attached_or_put_back_in_front(self):
        chrome = Chrome(self)
        b = chrome.browser()
        stale = dict(b.tabs["T5"], gen=b.generation - 1)
        b.tabs["T9"] = stale
        with self.assertRaises(BrowserError) as e:
            b._attach("T9")
        self.assertEqual(e.exception.code, "not_allowed")
        # The browser stops while a popup is being attached (a local stop during the follow): nothing of that
        # process is attached after it, and its page is not put back in front.
        base = b.call

        def call(method, params=None, **kw):
            if method == "Target.attachToTarget" and params["targetId"] == "T6":
                b.close()
            return base(method, params, **kw)
        b.call = call
        b.tab_events = [created("T6", opener="T5"), created("T8", opener="T6")]
        b._follow()
        self.assertEqual(chrome.attached, ["T5", "T6"], "T8 (opened by the ended process's popup) is never attached")
        self.assertEqual((b.target, b.session, b.tabs), (None, None, {}))

    def test_the_person_s_tab_is_never_attached_and_a_popup_is_scoped_to_its_opener(self):
        chrome = Chrome(self)
        b = chrome.browser()
        main = b.tab_receipt()["front"]
        b.tab_events = [created("T9"), created("T6", opener="T5")]   # the person's own tab, then a popup of ours
        b._follow()
        self.assertEqual(chrome.attached, ["T5", "T6"], "the person's tab is never attached")
        self.assertNotIn("T9", b.tabs)
        popup = b.tab_receipt()["front"]
        self.assertEqual((popup["kind"], popup["from"]), ("popup", main["id"]))
        b.tab_events = [destroyed("T6")]
        b._follow()
        self.assertEqual((b.tab_receipt()["front"]["id"], sorted(b.tabs)), (main["id"], ["T5"]), "a closed popup is let go")


class BoundCommandTest(unittest.TestCase):
    """(1) A command that names its tab runs on that tab's own page session or not at all, up to the moment it acts; the
    action is addressed to the page it acts on, never to a page another caller brought to the front."""

    def setUp(self):
        self.chrome = Chrome(self)
        self.b = self.chrome.browser()
        self.main = self.b.tab_receipt()["front"]["id"]

    def test_a_popup_that_came_forward_after_the_check_gets_nothing(self):
        b, chrome = self.b, self.chrome
        b.begin_command(self.main)
        b.tab_events = [created("T6", opener="T5")]
        b._follow()   # a desk's live view (another thread) follows the popup between the check and the click
        with self.assertRaises(BrowserError) as e:
            click(b)
        self.assertEqual(e.exception.code, "not_ready")
        self.assertEqual(chrome.clicks(), [], "the click reached no page")
        b.end_command()
        click(b)      # a later command that names no tab acts on the page in front, as before
        self.assertEqual(chrome.clicks(), ["S-T6"])

    def test_a_restart_between_the_check_and_the_action_opens_nothing(self):
        b, chrome = self.b, self.chrome
        b.begin_command(self.main)
        chrome.live = False   # the browser died after the check; open would start a new one
        with self.assertRaises(BrowserError) as e:
            b.open("https://example.org/")
        self.assertEqual(e.exception.code, "not_ready")
        self.assertEqual(chrome.to("Page.navigate"), [], "the new browser's first tab is not the tab named")

    def test_an_action_whose_page_closed_is_not_run_again_on_the_page_behind_it(self):
        b, chrome = self.b, self.chrome
        b.tab_events = [created("T6", opener="T5")]
        b._follow()

        def closes():   # the popup closed itself just as the click reached it
            b.tab_events.append(destroyed("T6"))
            raise BrowserError("bad_value", "Runtime.evaluate: Session closed: its page closed")
        chrome.on_click["S-T6"] = closes
        with self.assertRaises(BrowserError):
            click(b)
        self.assertEqual(chrome.clicks(), ["S-T6"], "never clicked again on the opener")

    def test_each_action_acts_on_the_page_in_front_when_it_acts(self):
        b, chrome = self.b, self.chrome
        chrome.on_click["S-T5"] = lambda: b.tab_events.append(created("T6", opener="T5"))
        click(b)
        click(b)      # no command around them: the second goes to the popup the first opened, not the first's page
        self.assertEqual(chrome.clicks(), ["S-T5", "S-T6"])

    def test_a_blind_fill_stays_on_the_tab_it_checked(self):
        b, chrome = self.b, self.chrome
        # A same-origin popup opens mid-fill and another caller (a desk's live view) follows it.
        chrome.on_frame_tree = lambda: (b.tab_events.append(created("T6", opener="T5")), b._follow())
        out = b.blind_fill("fr_01JAB2C3D4E5F6G7H8J9K0MNPT", "https://example.org", "u", "p")
        self.assertEqual(out, {"outcome": "ok"})
        sessions = {s for m, s, p in chrome.sent if m in ("Page.getFrameTree", "Page.createIsolatedWorld")
                    or (m == "Runtime.evaluate" and "location.origin" in p["expression"])}
        self.assertEqual(sessions, {"S-T5"}, "origin check, world and fill all on the page it checked")

    def test_a_blind_fill_for_a_named_tab_is_refused_once_another_is_in_front(self):
        b, chrome = self.b, self.chrome
        b.begin_command(self.main)
        b.tab_events = [created("T6", opener="T5")]
        with self.assertRaises(BrowserError) as e:
            b.blind_fill("fr_01JAB2C3D4E5F6G7H8J9K0MNPU", "https://example.org", "u", "p")
        self.assertEqual(e.exception.code, "not_ready")
        self.assertEqual(chrome.to("Page.createIsolatedWorld"), [], "no secret came near the popup")


class ReceiptTest(unittest.TestCase):
    """(2) The receipt names the tab acted on and the tab in front, and says unknown when it cannot know the focus."""

    def setUp(self):
        self.chrome = Chrome(self)
        self.b = self.chrome.browser()
        self.main = self.b.tab_receipt()["front"]

    def test_a_click_that_opened_a_popup_names_both_tabs(self):
        b, chrome = self.b, self.chrome
        chrome.focus.update({"S-T5": True, "S-T6": True})
        chrome.on_click["S-T5"] = lambda: (b.tab_events.append(created("T6", opener="T5")),
                                           chrome.focus.update({"S-T5": False}))
        click(b)
        r = b.tab_receipt()
        self.assertEqual(r["tab"], dict(self.main, focus="lost"), "the tab clicked, its window no longer focused")
        self.assertEqual((r["front"]["kind"], r["front"]["from"]), ("popup", self.main["id"]))
        self.assertNotEqual(r["front"]["id"], r["tab"]["id"])

    def test_focus_kept_taken_or_unknown_never_guessed(self):
        b, chrome = self.b, self.chrome
        for before, after, said in ((False, True, "taken"), (True, True, "kept"), (False, False, "kept"),
                                    (True, False, "lost"), (None, True, "unknown"), (True, None, "unknown")):
            chrome.focus = {"S-T5": before} if before is not None else {}
            chrome.on_click["S-T5"] = lambda after=after: chrome.focus.update({"S-T5": after}) if after is not None \
                else chrome.focus.pop("S-T5", None)
            click(b)
            self.assertEqual(b.tab_receipt()["tab"].get("focus"), said, (before, after))
        b.read()
        r = b.tab_receipt()
        self.assertEqual(r["tab"], r["front"])
        self.assertNotIn("focus", r["tab"], "a read did not act: nothing said about focus")

    def test_a_tab_that_closed_says_so_and_its_focus_is_unknown(self):
        b, chrome = self.b, self.chrome
        b.tab_events = [created("T6", opener="T5")]
        b._follow()
        chrome.focus.update({"S-T5": True, "S-T6": False})   # the opener's reading must never stand in for the popup's
        chrome.on_click["S-T6"] = lambda: (chrome.closed.add("S-T6"), b.tab_events.append(destroyed("T6")))
        click(b)
        r = b.tab_receipt()
        self.assertEqual((r["tab"]["kind"], r["tab"]["closed"], r["tab"]["focus"]), ("popup", True, "unknown"))
        self.assertEqual(r["front"], self.main)


class TabBrowser(FakeBrowser):
    tab = "tab-0000abcd-1"
    pinned = None

    def begin_command(self, tab=None):
        self.calls.append(("begin", tab))
        if tab is not None and tab != self.tab:
            raise BrowserError("not_ready", "%s is not the tab in front (%s is)" % (tab, self.tab))
        self.pinned = tab

    def end_command(self):
        self.calls.append(("end",))
        self.pinned = None

    def tab_receipt(self):
        tab = {"id": self.tab, "kind": "main"}
        return {"tab": dict(tab, focus="kept"), "front": tab}


class ComputerTabTest(unittest.TestCase):
    def setUp(self):
        self.made = []

        def factory(binary, profile, headless):
            b = self.kind(binary, profile, headless)
            self.made.append(b)
            return b

        self.kind = TabBrowser
        self.out = Out()
        self.plugin = Computer(env={}, platform="linux", which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                               browser_factory=factory, resolve=lambda h: PUBLIC.get(h, []))
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [HERE]}})
        self.n = 0

    def cmd(self, value):
        self.n += 1
        cid = "t%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": "browser", "value": value, "deadline_ms": 30000})
        return reply(self.out, cid)

    def test_each_answer_names_both_tabs_and_a_step_for_another_tab_does_nothing(self):
        r = self.cmd({"action": "open", "url": "https://example.org/"})
        self.assertEqual(r["data"]["tab"], {"id": "tab-0000abcd-1", "kind": "main", "focus": "kept"})
        self.assertEqual(r["data"]["front"], {"id": "tab-0000abcd-1", "kind": "main"})
        r = self.cmd({"action": "click", "selector": "#go", "tab": "tab-0000abcd-1"})
        self.assertEqual((r["op"], r["data"]["tab"]["id"]), ("ack", "tab-0000abcd-1"))
        self.made[0].tab = "tab-0000abcd-2"   # a popup came to the front
        r = self.cmd({"action": "click", "selector": "#go", "tab": "tab-0000abcd-1"})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.assertEqual([c[0] for c in self.made[0].calls],
                         ["begin", "open", "end", "begin", "click", "end", "begin", "end"],
                         "the refused click never reached the page, and every command let its tab go")
        self.assertIsNone(self.made[0].pinned)
        for bad in ({"action": "click", "selector": "#go", "tab": "T1"}, {"action": "click", "selector": "#go", "tab": "tab-1"},
                    {"action": "close", "tab": "tab-0000abcd-2"}, {"action": "read", "tab": 1}):
            self.assertEqual(self.cmd(bad)["fault_code"], "bad_value", bad)

    def test_a_browser_that_cannot_name_its_tabs_refuses_a_named_tab(self):
        self.kind = FakeBrowser
        self.cmd({"action": "open", "url": "https://example.org/"})
        r = self.cmd({"action": "click", "selector": "#go", "tab": "tab-0000abcd-1"})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "unsupported"))
        self.assertNotIn(("click", "#go", None), self.made[0].calls)


if __name__ == "__main__":
    unittest.main()
