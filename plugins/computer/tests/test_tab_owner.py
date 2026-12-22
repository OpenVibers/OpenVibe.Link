"""Each browser tab has one owner (plan item 22): the agent's browser reserves a tab before it attaches to it, never
attaches to a tab the person opened, numbers its tabs so a handle from before a restart names nothing, says on each
answer which tab it worked on and whether the window took the focus, and refuses a step meant for a tab no longer in
front."""
import io
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer.browser import Browser, BrowserError  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_browser import PUBLIC, FakeBrowser  # noqa: E402
from test_computer import Out, reply  # noqa: E402


def created(target, opener=None):
    info = {"targetId": target, "type": "page"}
    if opener:
        info["openerId"] = opener
    return ("Target.targetCreated", {"targetInfo": info})


class BrowserTabOwnerTest(unittest.TestCase):
    def setUp(self):
        b = Browser("chromium", "/nonexistent")
        self.attached, self.focus = [], {"now": True}

        def call(method, params=None, **kw):
            if method == "Target.createTarget":
                return {"targetId": "T5"}
            if method == "Target.attachToTarget":
                self.attached.append(params["targetId"])
                return {"sessionId": "S-" + params["targetId"]}
            return {}
        b.call = call
        b._ready = lambda *a, **k: None
        b._eval = lambda expression, **kw: self.focus["now"] if expression == "document.hasFocus()" else {}
        b._spawn_and_attach_pipes = lambda: None
        b._start()   # its first tab (T5) is reserved, then attached
        self.b = b

    def test_only_reserved_tabs_are_attached_and_a_popup_is_scoped_to_its_opener(self):
        b = self.b
        self.assertEqual(b.tab_receipt(), {"id": "tab-1", "kind": "main"})
        b.tab_events = [created("T9"), created("T6", opener="T5")]   # the person's own tab, then a popup of ours
        b._follow()
        self.assertEqual(self.attached, ["T5", "T6"], "the person's tab is never attached")
        self.assertNotIn("T9", b.tabs)
        self.assertEqual(b.tab_receipt(), {"id": "tab-2", "kind": "popup", "from": "tab-1"})
        with self.assertRaises(BrowserError) as e:
            b._attach("T9")
        self.assertEqual(e.exception.code, "not_allowed")
        b.tab_events = [("Target.targetDestroyed", {"targetId": "T6"})]
        b._follow()
        self.assertEqual((b.tab_receipt()["id"], sorted(b.tabs)), ("tab-1", ["T5"]), "a closed popup is no longer owned")

    def test_a_step_for_another_tab_is_refused(self):
        b = self.b
        b.check_tab("tab-1")
        b.tab_events = [created("T6", opener="T5")]   # a popup came to the front before the step ran
        with self.assertRaises(BrowserError) as e:
            b.check_tab("tab-1")
        self.assertEqual(e.exception.code, "not_ready")
        self.assertIn("tab-2 is", e.exception.message)
        b.check_tab("tab-2")

    def test_a_restarted_browser_never_reuses_a_handle(self):
        b = self.b
        b.close()
        self.assertEqual(b.tabs, {}, "a closed browser owns nothing")
        with self.assertRaises(BrowserError):
            b.check_tab("tab-1")
        b._start()
        self.assertEqual(b.tab_receipt()["id"], "tab-2")
        with self.assertRaises(BrowserError):
            b.check_tab("tab-1")

    def test_the_receipt_says_whether_the_window_took_the_focus(self):
        b = self.b
        self.focus["now"] = False   # the person works in another window
        b._mark()
        self.focus["now"] = True    # the page raised its window
        self.assertEqual(b.tab_receipt()["focus"], "taken")
        b._mark()
        self.assertEqual(b.tab_receipt()["focus"], "kept")
        self.assertNotIn("focus", b.tab_receipt(), "a read that did not act says nothing about focus")
        b._mark()
        b._eval = lambda expression, **kw: {}   # the page cannot say
        self.assertEqual(b.tab_receipt()["focus"], "unknown")


class TabBrowser(FakeBrowser):
    tab = "tab-1"

    def tab_receipt(self):
        return {"id": self.tab, "kind": "main", "focus": "kept"}

    def check_tab(self, handle):
        self.calls.append(("check_tab", handle))
        if handle != self.tab:
            raise BrowserError("not_ready", "%s is not the tab in front (%s is)" % (handle, self.tab))


class ComputerTabTest(unittest.TestCase):
    def setUp(self):
        self.made = []

        def factory(binary, profile, headless):
            b = TabBrowser(binary, profile, headless)
            self.made.append(b)
            return b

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

    def test_each_answer_names_its_tab_and_a_step_for_another_tab_does_nothing(self):
        r = self.cmd({"action": "open", "url": "https://example.org/"})
        self.assertEqual(r["data"]["tab"], {"id": "tab-1", "kind": "main", "focus": "kept"})
        r = self.cmd({"action": "click", "selector": "#go", "tab": "tab-1"})
        self.assertEqual((r["op"], r["data"]["tab"]["id"]), ("ack", "tab-1"))
        self.made[0].tab = "tab-2"   # a popup came to the front
        r = self.cmd({"action": "click", "selector": "#go", "tab": "tab-1"})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.assertEqual([c[0] for c in self.made[0].calls], ["open", "check_tab", "click", "check_tab"],
                         "the refused click never reached the page")
        for bad in ({"action": "click", "selector": "#go", "tab": "T1"}, {"action": "close", "tab": "tab-1"},
                    {"action": "read", "tab": 1}):
            self.assertEqual(self.cmd(bad)["fault_code"], "bad_value", bad)


if __name__ == "__main__":
    unittest.main()
