import http.server
import io
import json
import os
import shutil
import socketserver
import subprocess
import sys
import threading
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer.browser import (FOCUS_JS, Browser, BrowserError, find_binary, find_headless_shell,  # noqa: E402
                                       is_headless_shell)
from openvibe_plugin import Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402


class StartBudgetTest(unittest.TestCase):
    def test_a_first_start_gives_its_first_page_the_cold_start_budget_and_a_popup_the_usual_time(self):
        # CI, 12-26: on a cold runner the first page's Page.enable waits for its renderer, and was refused after the
        # usual 15 s although createTarget had 90 s. The first page's attach shares the start's one deadline.
        from openvibe_computer.browser import STARTUP_S
        b = Browser("chromium", "/nonexistent")
        b.page_size = (1000, 600)   # a browser desk: its page gets its size too
        waits = []

        def call(method, params=None, session=True, timeout_s=None, target_session=None):
            waits.append((method, timeout_s))
            if method == "Target.createTarget":
                return {"targetId": "T%d" % len(waits)}
            if method == "Target.attachToTarget":
                return {"sessionId": "S-" + params["targetId"]}
            return {}
        b.call = call
        b._spawn_and_attach_pipes = lambda: None
        b._start()
        first = {m: t for m, t in waits}
        for method in ("Target.createTarget", "Target.attachToTarget", "Page.enable", "Runtime.enable",
                       "Emulation.setDeviceMetricsOverride"):
            self.assertGreater(first[method] or 0, b.timeout_s, method)
            self.assertLessEqual(first[method], STARTUP_S, method)
        del waits[:]
        b._reserve("T9", "popup", b.target)
        b._attach("T9")
        self.assertEqual({m: t for m, t in waits}, dict.fromkeys(
            ("Target.attachToTarget", "Page.enable", "Runtime.enable", "Emulation.setDeviceMetricsOverride")),
            "a popup's page has the usual answer time")


    def test_a_clock_that_has_not_moved_never_gives_more_than_the_start_budget(self):
        # CI (windows-latest), 12-29: monotonic() did not move between setting the deadline and the first call, and
        # (now + 90.0) - now came out as 90.00000000000006 there; 4090.833771576286 rounds the same way.
        from openvibe_computer.browser import STARTUP_S
        b = Browser("chromium", "/nonexistent")
        with mock.patch("openvibe_computer.browser.time.monotonic", return_value=4090.833771576286):
            deadline = time.monotonic() + max(b.timeout_s, STARTUP_S)
            self.assertGreater(deadline - time.monotonic(), STARTUP_S, "the fixture clock rounds above the budget")
            self.assertEqual(b._left(deadline), STARTUP_S)
        self.assertEqual(b._left(time.monotonic() - 1), b.timeout_s, "never less than the usual answer time")
        self.assertIsNone(b._left(None))


class BrowserRetirementTests(unittest.TestCase):
    def test_retirement_withdraws_permission_to_spawn_without_starting_a_process(self):
        def require_no_process(*args, **kwargs):
            self.fail("a retired browser must not launch a child")

        b = Browser("unused", "/unused", popen=require_no_process)
        b.retire()
        self.assertFalse(b.alive())
        for ensure in (b.start, b.page):
            with self.assertRaises(BrowserError) as fault:
                ensure()
            self.assertEqual(fault.exception.code, "not_ready")


    def test_retirement_reports_uncertain_exit_and_can_retry(self):
        b = Browser("unused", "/unused")
        process = mock.Mock(pid=1, stderr=None)
        process.poll.return_value = None
        process.wait.side_effect = subprocess.TimeoutExpired("fixture", 5)
        b.proc = process
        with mock.patch("openvibe_computer.browser.os.killpg", create=True):
            with self.assertRaisesRegex(BrowserError, "exit could not be confirmed"):
                b.retire()
        self.assertIs(b.proc, process, "the owner can retry the same process")
        process.poll.return_value = 0
        self.assertTrue(b.retire()["closed"])
        self.assertIsNone(b.proc)

    def test_overlapping_close_calls_share_confirmed_exit(self):
        b = Browser("unused", "/unused")
        process = mock.Mock(pid=1, stderr=None)
        kill_waiting, graceful_waiting, exit_allowed = (threading.Event() for _ in range(3))
        observed_exit, graceful_done = threading.Event(), threading.Event()
        result, errors = [], []

        def wait(timeout=None):
            if threading.current_thread().name == "force-close":
                kill_waiting.set()
                if not exit_allowed.wait(3):
                    raise AssertionError("the test did not allow the synthetic process to exit")
                observed_exit.set()
                return 0
            graceful_waiting.set()
            raise subprocess.TimeoutExpired("fixture", timeout)

        process.poll.side_effect = lambda: 0 if observed_exit.is_set() else None
        process.wait.side_effect = wait
        b.proc = process
        b.call = mock.Mock(return_value={})

        def stop(graceful=False):
            try:
                result.append(b.retire(graceful=graceful))
            except Exception as error:
                errors.append(error)
            finally:
                if graceful:
                    graceful_done.set()

        force = threading.Thread(target=stop, name="force-close")
        graceful = threading.Thread(target=stop, args=(True,))
        with mock.patch("openvibe_computer.browser.os.killpg", create=True):
            force.start()
            try:
                self.assertTrue(kill_waiting.wait(2))
                graceful.start()
                self.assertTrue(graceful_waiting.wait(2))
                self.assertFalse(graceful_done.wait(0.05), "close cannot finish before the actual exit")
                self.assertIs(b.proc, process)
            finally:
                exit_allowed.set()
                force.join(2)
                if graceful.ident is not None:
                    graceful.join(2)
        self.assertFalse(errors)
        self.assertTrue(graceful_done.is_set())
        self.assertEqual(sum(r["closed"] for r in result), 1)
        self.assertIsNone(b.proc)


class ActorProfileTests(unittest.TestCase):
    def _fake_browser(self, state, frame_origin="https://a.example"):
        """A Browser over a dict state. Origins in state['reject'] make Chromium refuse DOMStorage calls
        for them (frame gone after switching sites, cold storage key); clearDataForOrigin's type list does
        not include session storage, exactly as in Chromium, so only per-key removeDOMStorageItem clears it."""
        b = Browser("unused", "/unused")
        b._need = lambda: None
        current = [state.get("current", frame_origin)]

        def call(method, params=None, **kw):
            params = params or {}
            if method == "Storage.getCookies": return {"cookies": state["cookies"]}
            if method == "Storage.setCookies": state["cookies"].extend(params["cookies"])
            if method == "Page.getFrameTree": return {"frameTree": {"frame": {"securityOrigin": current[0]}}}
            if method == "Page.navigate":
                raise AssertionError("import must not visit any saved origin")
            if method == "DOMStorage.getDOMStorageItems":
                if params["storageId"]["securityOrigin"] in state.get("reject", set()):
                    raise BrowserError("hardware", "origin not found")
                return {"entries": state["origins" if params["storageId"]["isLocalStorage"] else "session_origins"].get(params["storageId"]["securityOrigin"], [])}
            if method == "DOMStorage.setDOMStorageItem":
                if params["storageId"]["securityOrigin"] != current[0]:
                    raise BrowserError("hardware", "origin not found")   # Chromium rejects writes with no live frame
                if params["storageId"]["securityOrigin"] in state.get("reject", set()):
                    raise BrowserError("hardware", "origin not found")
                state["origins" if params["storageId"]["isLocalStorage"] else "session_origins"].setdefault(params["storageId"]["securityOrigin"], []).append([params["key"], params["value"]])
            if method == "DOMStorage.removeDOMStorageItems":
                raise BrowserError("hardware", "'DOMStorage.removeDOMStorageItems' wasn't found")   # Chromium has no bulk remove
            if method == "DOMStorage.removeDOMStorageItem":
                store = state["origins" if params["storageId"]["isLocalStorage"] else "session_origins"]
                origin = params["storageId"]["securityOrigin"]
                if origin in store:
                    store[origin] = [e for e in store[origin] if e[0] != params["key"]]
                    if not store[origin]:
                        del store[origin]
            if method == "Network.deleteCookies": state["cookies"] = [c for c in state["cookies"] if c["domain"] != params["domain"]]
            if method == "Storage.clearDataForOrigin": state["origins"].pop(params["origin"], None)
            return {}

        b.call = call
        return b

    def test_restart_and_site_only_signout(self):
        state = {"cookies": [{"name": "login", "value": "fixture-a", "domain": ".a.example", "path": "/"}, {"name": "login", "value": "fixture-b", "domain": "b.example", "path": "/"}, {"name": "sso", "value": "fixture-c", "domain": "accounts.a.example", "path": "/"}], "origins": {"https://a.example": [["theme", "dark"]], "https://b.example": [["theme", "light"]]}, "session_origins": {"https://a.example": [["tab", "open"]], "https://b.example": [["tab", "b"]]}}
        src = self._fake_browser(state)
        src._note_origin("https://b.example/visited")
        saved = src.profile_export(owner_profile=True)
        restarted = {"cookies": [], "origins": {}, "session_origins": {}}
        b = self._fake_browser(restarted)
        restored = b.profile_import(saved, owner_profile=True)
        self.assertEqual(restored, {"done": False, "pending_origins": ["https://b.example"]})
        self.assertEqual(restarted["origins"], {"https://a.example": [["theme", "dark"]]})
        self.assertEqual(restarted["session_origins"], {"https://a.example": [["tab", "open"]]})
        self.assertEqual(restarted["cookies"], state["cookies"])
        b.profile_sign_out("a.example", owner_profile=True)
        self.assertEqual([c["domain"] for c in restarted["cookies"]], ["b.example"])
        saved = b.profile_export(owner_profile=True)
        self.assertEqual(restarted["session_origins"], {}, "sign-out clears this site's live session storage")
        self.assertIn({"origin": "https://b.example", "entries": [["theme", "light"]]}, saved["origins"])
        self.assertIn({"origin": "https://b.example", "entries": [["tab", "b"]]}, saved["session_origins"],
                      "sign-out leaves another site's pending state alone")

    def test_legacy_export_accepts_empty_but_never_reports_unavailable_or_partial_stores(self):
        first, missing = "https://a.example", "https://b.example"
        state = {"cookies": [], "origins": {}, "session_origins": {}}
        b = self._fake_browser(state)
        self.assertEqual(b.profile_export(), {"cookies": [], "origins": [{"origin": first, "entries": []}]})
        state["origins"][first] = [["appearance", "fixture"]]
        b.storage_origins.add(missing)

        base_call = b.call
        for reply in (None, {}, {"entries": None}, {"entries": [["incomplete"]]}):
            with self.subTest(reply=reply):
                def call(method, params=None, **kw):
                    if method == "DOMStorage.getDOMStorageItems" and params["storageId"]["securityOrigin"] == missing:
                        if reply is None:
                            raise BrowserError("hardware", "fixture storage is unavailable")
                        return reply
                    return base_call(method, params, **kw)
                b.call = call
                with self.assertRaises(BrowserError) as e:
                    b.profile_export()
                self.assertEqual(e.exception.code, "hardware")
        b.call = base_call
        self.assertEqual(b.profile_export(), {"cookies": [], "origins": [
            {"origin": first, "entries": [["appearance", "fixture"]]}, {"origin": missing, "entries": []}]})

    def test_legacy_import_refuses_failed_writes_before_and_after_a_valid_store(self):
        first, missing = "https://a.example", "https://b.example"
        for origins in ([{"origin": missing, "entries": [["layout", "wide"]]}],
                        [{"origin": first, "entries": [["appearance", "fixture"]]},
                         {"origin": missing, "entries": [["layout", "wide"]]}]):
            with self.subTest(origins=len(origins)):
                state = {"cookies": [], "origins": {}, "session_origins": {}}
                b = self._fake_browser(state)
                with self.assertRaises(BrowserError) as e:
                    b.profile_import({"cookies": [], "origins": origins})
                self.assertEqual(e.exception.code, "hardware")
                self.assertEqual(state["origins"], {first: [["appearance", "fixture"]]} if len(origins) > 1 else {})
        b = self._fake_browser({"cookies": [], "origins": {}, "session_origins": {}})
        self.assertEqual(b.profile_import({"cookies": [], "origins": []}), {"done": True})
        self.assertEqual(b.profile_import({"cookies": [], "origins": [{"origin": first, "entries": []}]}),
                         {"done": True})

    def test_legacy_import_refuses_explicitly_partial_and_out_of_scope_before_writing(self):
        a, b = "https://a.example", "https://b.example"
        from openvibe_computer.browser import split_origin
        for profile in ({"omitted_origins": [a]}, {"pending_origins": [a]},
                        {"session_origins": [{"origin": a, "entries": [["draft", "ordinary fixture"]]}]},
                        {"origins": [{"origin": b, "entries": [["label", "ordinary fixture"]]}]}):
            with self.subTest(profile=list(profile.keys())):
                state = {"cookies": [], "origins": {}, "session_origins": {}}
                browser = self._fake_browser(state)
                browser.allowed_origins = {split_origin(a)}
                fixture = {"cookies": [{"name": "layout", "value": "compact", "domain": "a.example", "path": "/"}],
                           "origins": [{"origin": a, "entries": [["appearance", "fixture"]]}], **profile}
                with self.assertRaises(BrowserError) as e:
                    browser.profile_import(fixture)
                self.assertEqual(e.exception.code, "bad_value")
                self.assertEqual(state, {"cookies": [], "origins": {}, "session_origins": {}})

    def test_export_after_switching_sites_keeps_visited_origins_and_omits_rejected(self):
        state = {"cookies": [{"name": "login", "value": "fixture-a", "domain": ".a.example", "path": "/"}],
                 "origins": {"https://a.example": [["theme", "dark"]], "https://b.example": [["theme", "light"]]},
                 "session_origins": {"https://a.example": [["tab", "open"]]},
                 "reject": {"https://gone.example"}}
        b = self._fake_browser(state, frame_origin="https://b.example")   # the person has switched to b
        b._note_origin("https://a.example/some/page?x=1")                  # visited earlier, then switched away
        b._note_origin("https://a.example:8443/other")
        b.storage_origins.add("https://gone.example")
        self.assertIn("https://a.example", b._owner_profile_origins)
        self.assertIn("https://a.example:8443", b._owner_profile_origins, "non-default ports keep their port")
        saved = b.profile_export(owner_profile=True)
        self.assertEqual([o["origin"] for o in saved["origins"]], ["https://a.example", "https://a.example:8443", "https://b.example"])
        self.assertEqual(saved["omitted_origins"], ["https://gone.example"],
                         "the origin Chromium rejects is omitted and reported, not fatal")
        self.assertEqual(len(saved["cookies"]), 1)

    def test_import_isolates_a_rejected_warm_origin(self):
        profile = {"cookies": [{"name": "login", "value": "fixture-a", "domain": ".a.example", "path": "/"}],
                   "origins": [{"origin": "https://a.example", "entries": [["theme", "dark"]]}, {"origin": "https://gone.example", "entries": [["k", "v"]]}],
                   "session_origins": [{"origin": "https://a.example", "entries": [["tab", "open"]]}]}
        restarted = {"cookies": [], "origins": {}, "session_origins": {}, "reject": {"https://gone.example"}}
        b = self._fake_browser(restarted, frame_origin="https://gone.example")
        out = b.profile_import(profile, owner_profile=True)
        self.assertEqual(out, {"done": False, "omitted_origins": ["https://gone.example"], "pending_origins": ["https://a.example"]})
        saved = b.profile_export(owner_profile=True)
        self.assertIn({"origin": "https://a.example", "entries": [["theme", "dark"]]}, saved["origins"])
        self.assertIn({"origin": "https://a.example", "entries": [["tab", "open"]]}, saved["session_origins"])
        self.assertEqual(len(restarted["cookies"]), 1)

    def test_cold_reopen_defers_both_stores_without_visiting_sites(self):
        profile = {"cookies": [{"name": "login", "value": "fixture-a", "domain": ".a.example", "path": "/"}],
                   "origins": [{"origin": "https://a.example", "entries": [["theme", "dark"]]}, {"origin": "https://b.example", "entries": [["theme", "light"]]}],
                   "session_origins": [{"origin": "https://a.example", "entries": [["tab", "open"]]}, {"origin": "https://b.example", "entries": [["tab", "b"]]}]}
        restarted = {"cookies": [], "origins": {}, "session_origins": {}, "current": "about:blank"}
        browser = self._fake_browser(restarted)
        out = browser.profile_import(profile, owner_profile=True)
        self.assertEqual(out, {"done": False, "pending_origins": ["https://a.example", "https://b.example"]})
        self.assertEqual(restarted["origins"], {})
        self.assertEqual(restarted["session_origins"], {})
        self.assertEqual(browser.profile_export(owner_profile=True), profile,
                         "deferred data is retained in a private save before the owner opens the site")

    def test_compact_measure_admits_a_valid_snapshot_spaced_json_would_refuse(self):
        # A snapshot whose compact form fits the 47,000 budget but whose spaced form does not: the old
        # spaced measure refused it, the shared compact measure (Run's) admits it. Sizes are calibrated
        # here so the premise (compact <= limit < spaced) holds by construction.
        saved = None
        for vlen in range(220, 40, -4):
            cookies = [{"name": f"n{i}", "value": "v" * vlen, "domain": ".a.example", "path": "/"} for i in range(280)]
            state = {"cookies": cookies, "origins": {"https://a.example": [["theme", "dark"]]}, "session_origins": {}}
            probe = {"cookies": cookies, "origins": [{"origin": "https://a.example", "entries": [["theme", "dark"]]}], "session_origins": [{"origin": "https://a.example", "entries": []}]}
            if len(json.dumps(probe, separators=(",", ":")).encode()) <= 47000 < len(json.dumps(probe).encode()):
                saved = self._fake_browser(state).profile_export(owner_profile=True)
                break
        self.assertIsNotNone(saved, "fixture calibrated: compact fits, spaced does not")
        self.assertLessEqual(len(json.dumps(saved, separators=(",", ":")).encode()), 47000)
        self.assertGreater(len(json.dumps(saved).encode()), 47000,
                           "…although spaced JSON would measure over it (the old refusal)")

    def test_active_signout_clears_live_session_and_export_does_not_resurrect_it(self):
        state = {"cookies": [{"name": "login", "value": "fixture-a", "domain": ".a.example", "path": "/"}],
                 "origins": {"https://a.example": [["theme", "dark"]]},
                 "session_origins": {"https://a.example": [["tab", "open"], ["draft", "hello"]]}}
        b = self._fake_browser(state)
        b.storage_origins.add("https://a.example")
        b.profile_sign_out("a.example", owner_profile=True)
        self.assertEqual(state["session_origins"], {}, "the live tab's session storage is cleared per key")
        saved = b.profile_export(owner_profile=True)
        self.assertTrue(all(not s["entries"] for s in saved.get("session_origins", [])), "a later save does not resurrect the forgotten session state")
        self.assertEqual(saved["cookies"], [], "nor the forgotten cookie")

    def test_empty_session_metadata_cannot_erase_the_omission_report(self):
        state = {"cookies": [{"name": "login", "value": "x" * 43000, "domain": ".a.example", "path": "/"}],
                 "origins": {"https://a.example": [["theme", "dark"]]},
                 "session_origins": {f"https://s{i}.example": [] for i in range(60)}}
        b = self._fake_browser(state)
        b.storage_origins.update(state["session_origins"])
        with self.assertRaises(BrowserError) as raised:
            b.profile_export(owner_profile=True)
        self.assertEqual(raised.exception.code, "profile_too_large")
        self.assertEqual(len(state["cookies"]), 1, "a refused snapshot does not erase the live browser state")

    def test_oversize_session_draft_is_omitted_not_fatal(self):
        state = {"cookies": [{"name": "login", "value": "fixture-a", "domain": ".a.example", "path": "/"}],
                 "origins": {"https://a.example": [["theme", "dark"]]},
                 "session_origins": {"https://a.example": [["draft", "x" * 48000]]}}
        saved = self._fake_browser(state).profile_export(owner_profile=True)
        self.assertEqual(saved["origins"], [{"origin": "https://a.example", "entries": [["theme", "dark"]]}],
                         "cookie/local sign-in data is retained")
        self.assertEqual(saved["session_origins"], [], "the oversize session draft is omitted")
        self.assertEqual(saved["omitted_origins"], ["https://a.example"], "the omission is reported")


class FakeBrowser:
    """What the plugin asks of a browser, recorded; pages are made up."""

    def __init__(self, binary, profile, headless):
        self.binary, self.profile, self.headless = binary, profile, headless
        self.calls = []
        self.open_ = True
        self.used_at = 0

    def alive(self):
        return self.open_

    def _page(self, url="https://example.org/"):
        return {"url": url, "title": "Example", "text": "Example page", "truncated": False, "links": []}

    def open(self, url):
        self.calls.append(("open", url))
        return self._page(url)

    def read(self):
        self.calls.append(("read",))
        return self._page()

    def click(self, selector=None, text=None):
        self.calls.append(("click", selector, text))
        return self._page()

    def fill(self, selector, text):
        self.calls.append(("fill", selector, text))
        return {"done": True, "selector": selector, "chars": len(text), "receipt": {"outcome": "input_sent"}}

    def press(self, key):
        self.calls.append(("press", key))
        return self._page()

    def back(self):
        self.calls.append(("back",))
        return self._page()

    def active_origin(self):
        self.calls.append(("active_origin",))
        return {"origin": "https://example.org"}

    def blind_fill(self, request_id, origin, username, password, code="", submit=False):
        self.calls.append(("blind_fill", request_id, origin, username, password, code, submit))
        return {"outcome": "ok"}

    def screenshot(self, max_width):
        self.calls.append(("screenshot", max_width))
        return {"format": "jpeg", "width": max_width, "height": 10, "content_b64": ""}

    def close(self):
        self.open_ = False
        self.calls.append(("close",))
        return {"done": True}


PUBLIC = {"example.org": ["93.184.215.14"], "router.lan": ["192.168.1.1"], "sneaky.example": ["93.184.215.14", "10.0.0.5"]}


class BrowserKindTest(unittest.TestCase):
    @staticmethod
    def host_method(headless):
        return {"rung": 3, "id": "exact_browser", "name": "Exact browser route",
                "pointer": False, "focus": False, "clipboard": False,
                "visible": not headless, "needs_screen": not headless}

    def boot(self, level, **config):
        self.made = []

        def factory(binary, profile, headless):
            b = FakeBrowser(binary, profile, headless)
            self.made.append(b)
            return b

        self.out = Out()
        self.plugin = Computer(env={}, platform="linux", which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                               browser_factory=factory, resolve=lambda h: PUBLIC.get(h, []))
        self.rt = Runtime(self.plugin, infile=__import__("io").StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [HERE], **config}})
        self.n = 0
        return self.out.msgs()

    def cmd(self, value):
        self.n += 1
        cid = "b%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": "browser", "value": value, "deadline_ms": 30000})
        return cid

    def test_described_with_its_level(self):
        caps = self.boot("ask")[0]["capabilities"]
        self.assertEqual(caps["browser"], {"level": "ask", "browser": "chromium", "headless": True, "egress": "public",
                                           "headless_shell": False, "profile_folder": "platform",
                                           "method": self.host_method(True)})
        caps = self.boot("ask", allow_browser=False)[0]["capabilities"]
        self.assertNotIn("browser", caps)

    def test_a_headless_start_runs_chrome_headless_shell_where_it_is_installed(self):
        # Link v0.69: lighter and quicker than full Chrome headless; never for a browser on a display, never over the
        # owner's browser_path, and off with browser_headless_shell: off.
        paths = {"chromium": "/usr/bin/chromium", "chrome-headless-shell": "/usr/bin/chrome-headless-shell"}

        def boot(**config):
            plugin = Computer(env={}, platform="linux", which=paths.get, resolve=lambda h: PUBLIC.get(h, []))
            out = Out()
            rt = Runtime(plugin, infile=__import__("io").StringIO(""), outfile=out)
            rt.dispatch({"op": "hello", "config": {"level": "ask", "roots": [HERE], **config}})
            return plugin, out.msgs()

        plugin, msgs = boot()
        self.assertEqual(plugin._headless_binary("/usr/bin/chromium", True), "/usr/bin/chrome-headless-shell")
        self.assertEqual(plugin._headless_binary("/usr/bin/chromium", False), "/usr/bin/chromium", "a browser on a display")
        self.assertTrue(msgs[0]["capabilities"]["browser"]["headless_shell"])
        self.assertEqual(boot(browser_headless_shell="off")[0]._headless_binary("/usr/bin/chromium", True), "/usr/bin/chromium")
        self.assertEqual(boot(browser_path=HERE)[0]._headless_binary(HERE, True), HERE, "the owner's browser_path wins")
        bad = boot(browser_headless_shell="sometimes")[1]
        self.assertNotEqual(bad[-1].get("op"), "ready", bad)

    def test_reading_runs_at_observe_and_acting_does_not(self):
        self.boot("observe")
        r = reply(self.out, self.cmd({"action": "open", "url": "https://example.org/"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"))
        self.assertEqual(self.made, [], "nothing is started for a refused command")
        r = reply(self.out, self.cmd({"action": "read"}))
        self.assertEqual(r["op"], "ack", "reading the agent's page is observing")
        self.assertEqual(self.made[0].calls, [("read",)])

    def test_ask_waits_for_the_owner_and_shows_what_is_typed(self):
        self.boot("ask")
        cid = self.cmd({"action": "fill", "selector": "#q", "text": "hello"})
        ev = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval")
        self.assertEqual((ev["kind"], ev["summary"]), ("browser", "type 5 characters into #q in the browser: 'hello'"))
        self.assertEqual(self.made, [], "nothing happens before the owner approves")
        self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["data"], {"done": True, "selector": "#q", "chars": 5,
                                                   "receipt": {"outcome": "input_sent",
                                                               "method": {"rung": 3, "id": "exact_browser", "name": "Exact browser route",
                                                                          "pointer": False, "focus": False, "clipboard": False,
                                                                          "visible": False, "needs_screen": False}},
                                                   "method": {"rung": 3, "id": "exact_browser", "name": "Exact browser route",
                                                              "pointer": False, "focus": False, "clipboard": False,
                                                              "visible": False, "needs_screen": False}})
        cid = self.cmd({"action": "click", "text": "Sign in"})
        ev = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)
        self.assertEqual(ev["summary"], "click the 'Sign in' button or link in the browser")
        self.plugin.on_approval(cid, False)
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")
        long_text = "secret" * 60
        cid = self.cmd({"action": "fill", "selector": "#q", "text": long_text})
        ev = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("%d characters" % len(long_text), ev["summary"])
        self.assertIn(__import__("hashlib").sha256(long_text.encode()).hexdigest()[:16], ev["summary"])
        self.assertNotIn(long_text, ev["summary"], "a long fill shows its length and digest, not a cut prefix")
        self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["data"]["chars"], len(long_text))

    def test_host_browser_method_matches_caps_and_receipts_in_both_modes(self):
        actions = (
            ({"action": "click", "selector": "#go"}, ("click", "#go", None)),
            ({"action": "fill", "selector": "#text", "text": "fixture"}, ("fill", "#text", "fixture")),
            ({"action": "press", "key": "Enter"}, ("press", "Enter")),
            ({"action": "back"}, ("back",)),
        )
        for headless in (True, False):
            expected = self.host_method(headless)
            with self.subTest(headless=headless, phase="advertise"):
                caps = self.boot("trusted", browser_headless=headless)[0]["capabilities"]["browser"]
                self.assertEqual(self.made, [], "describe does not start the browser")
                self.assertIs(caps["headless"], headless)
                self.assertEqual(caps.get("method"), expected)
            for value, call in actions:
                for requested in (False, True):
                    with self.subTest(headless=headless, action=value["action"], receipt=requested):
                        response = reply(self.out, self.cmd({**value, "receipt": requested}))
                        self.assertEqual(response["op"], "ack", response)
                        data = response["data"]
                        if requested or value["action"] == "fill":
                            self.assertEqual(data.get("method"), expected)
                            self.assertEqual(data["receipt"]["method"], expected)
                            if value["action"] == "fill":
                                self.assertEqual(data["receipt"]["outcome"], "input_sent")
                            else:
                                self.assertIs(data["receipt"]["available"], False)
                        else:
                            self.assertNotIn("method", data)
                            self.assertNotIn("receipt", data)
                        self.assertIs(self.made[0].headless, headless)
                        self.assertEqual(self.made[0].calls[-1], call)
            self.assertEqual(len(self.made), 1)
            self.assertEqual(len(self.made[0].calls), len(actions) * 2, "no extra browser work for metadata")

    def test_close_and_a_guide_with_no_browser_label_the_receipt_they_were_asked_for(self):
        # close acts (it ends the browser) and returned only done before the method was attached; a guide_end with no
        # browser left returned early the same way. A requested receipt is labelled on both, an unrequested one is not.
        for headless in (True, False):
            with self.subTest(headless=headless):
                self.boot("trusted", browser_headless=headless)
                expected = self.host_method(headless)
                reply(self.out, self.cmd({"action": "open", "url": "https://example.org/a"}))
                data = reply(self.out, self.cmd({"action": "close", "receipt": True}))["data"]
                self.assertEqual(self.made[0].calls[-1], ("close",), "it closed the browser")
                self.assertEqual(data, {"done": True, "method": expected,
                                        "receipt": {"available": False, "method": expected}})
                data = reply(self.out, self.cmd({"action": "guide_end", "receipt": True}))["data"]
                self.assertEqual(data, {"done": True, "was_shown": False, "method": expected,
                                        "receipt": {"available": False, "method": expected}})
                self.assertEqual(reply(self.out, self.cmd({"action": "close", "receipt": False}))["data"], {"done": True})
                self.assertEqual(len(self.made), 1, "the guide and the label start no browser")

    def test_trusted_drives_it_and_the_profile_is_its_own(self):
        self.boot("trusted")
        self.assertEqual(reply(self.out, self.cmd({"action": "open", "url": "https://example.org/a"}))["data"]["url"], "https://example.org/a")
        reply(self.out, self.cmd({"action": "click", "selector": "a.next"}))
        reply(self.out, self.cmd({"action": "press", "key": "Enter"}))
        reply(self.out, self.cmd({"action": "back"}))
        reply(self.out, self.cmd({"action": "screenshot", "max_width": 640}))
        b = self.made[0]
        self.assertEqual(len(self.made), 1, "one browser for the session")
        self.assertEqual(b.calls, [("open", "https://example.org/a"), ("click", "a.next", None), ("press", "Enter"), ("back",), ("screenshot", 640)])
        self.assertTrue(b.profile.endswith(os.path.join("openvibe-link", "browser")), b.profile)

    def test_addresses_and_values_it_refuses(self):
        self.boot("trusted")
        for value, code in [
            ({"action": "open", "url": "file:///etc/passwd"}, "bad_value"),
            ({"action": "open", "url": "javascript:alert(1)"}, "bad_value"),
            ({"action": "open", "url": "http://192.168.1.1/"}, "not_allowed"),
            ({"action": "open", "url": "http://router.lan/"}, "not_allowed"),
            ({"action": "open", "url": "https://sneaky.example/"}, "not_allowed"),
            ({"action": "open", "url": "http://[::1]:8080/"}, "not_allowed"),
            ({"action": "press", "key": "ctrl+alt+Delete"}, "bad_value"),
            ({"action": "fill", "text": "x"}, "bad_value"),
            ({"action": "click"}, "bad_value"),
            ({"action": "eval", "script": "1"}, "bad_value"),
        ]:
            r = reply(self.out, self.cmd(value))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", code), value)
        self.boot("full")
        self.assertEqual(reply(self.out, self.cmd({"action": "open", "url": "http://router.lan/"}))["op"], "ack", "full reaches the local network")

    def test_the_kill_switch_closes_it(self):
        self.boot("trusted")
        reply(self.out, self.cmd({"action": "open", "url": "https://example.org/"}))
        self.plugin.stop()
        self.assertFalse(self.made[0].alive())
        self.assertEqual(reply(self.out, self.cmd({"action": "close"}))["data"], {"done": True})

    def test_downloads_are_refused_below_full(self):
        # F4: the browser is told to deny downloads at every level but full.
        self.boot("trusted")
        reply(self.out, self.cmd({"action": "open", "url": "https://example.org/"}))
        self.assertIs(self.made[0].allow_downloads, False)
        self.boot("full")
        reply(self.out, self.cmd({"action": "open", "url": "https://example.org/"}))
        self.assertIs(self.made[0].allow_downloads, True)

    def test_blind_fill_is_companion_approved_and_never_returns_fields(self):
        self.boot("ask")
        request = {"action":"blind_fill","request_id":"fr_01JAB2C3D4E5F6G7H8J9K0MNPQ","origin":"https://example.org","username":"alice","password":"vector-password","code":"123456","submit":True}
        result = reply(self.out, self.cmd(request))
        self.assertEqual(result.get("data"), {"outcome":"ok"})
        self.assertEqual(self.made[0].calls[-1], ("blind_fill","fr_01JAB2C3D4E5F6G7H8J9K0MNPQ","https://example.org","alice","vector-password","123456",True))
        self.assertEqual((request["username"],request["password"],request["code"]),("\x00"*5,"\x00"*15,"\x00"*6))
        self.assertNotIn("vector-password", json.dumps(self.out.msgs()))

    def test_active_origin_is_read_only_and_top_level(self):
        self.boot("observe")
        result = reply(self.out, self.cmd({"action":"active_origin"}))
        self.assertEqual(result.get("data"), {"origin":"https://example.org"})
        self.assertEqual(self.made[0].calls[-1], ("active_origin",))


class BlindFillCDPTest(unittest.TestCase):
    def test_top_frame_only_and_origin_recheck(self):
        b=Browser("chromium", "/nonexistent"); b._need=lambda:None; b._follow=lambda:None; b.session="S1"
        b.call=lambda method, params=None, **kw: {"frameTree":{"frame":{"url":"https://example.org/login","id":"top"}},"executionContextId":7,
                                                  "result":{"objectId":"doc"},"node":{"nodeName":"#document","children":[]}}
        seen=[]; b._eval=lambda script, **kwargs: seen.append((script,kwargs)) or {"ok":False,"reason":"no_fields"}
        self.assertEqual(b.active_origin(),{"origin":"https://example.org"})
        request_id = "fr_01JAB2C3D4E5F6G7H8J9K0MNPA"
        self.assertEqual(b.blind_fill(request_id,"https://example.org","u","p"),{"outcome":"failed","reason":"no_fields"})
        self.assertIn("location.origin !== origin",seen[0][0])
        self.assertIn("document.querySelectorAll('input')",seen[0][0])
        self.assertNotIn("iframe",seen[0][0].lower(),"child frames are never searched")
        self.assertIn("const submit = false",seen[0][0],"submit remains guarded by the user's choice")
        self.assertEqual(seen[0][1], {"context_id":7,"sanitize_errors":True,"session":"S1"}, "filled on the page it checked")
        self.assertEqual(b.blind_fill(request_id,"https://example.org","u","p"),{"outcome":"failed","reason":"reused"})
        b.call=lambda method, params=None, **kw: {"frameTree":{"frame":{"url":"http://example.org/login","id":"top"}},"executionContextId":7}
        self.assertEqual(b.active_origin(),{"origin":None},"plain HTTP cannot receive credentials")

    def closed_root_browser(self, answers):
        b=Browser("chromium", "/nonexistent"); b._need=lambda:None; b._follow=lambda:None; b.session="S1"
        frame={"frameTree":{"frame":{"url":"https://example.org/login","id":"top"}},"executionContextId":7}
        b.calls=[]
        def call(method, params=None, **kw):
            b.calls.append((method, params))
            if method == "Runtime.releaseObjectGroup":
                return {}
            return dict(frame, **answers.get(method, {}))
        b.call=call
        b._eval=lambda script, **kw: self.fail("a page whose closed parts were not handed over is never filled")
        return b

    def test_blind_fill_hands_over_the_closed_shadow_roots_or_fills_nothing(self):
        tree={"nodeName":"#document","children":[{"nodeName":"DIV","shadowRoots":[{"shadowRootType":"closed","backendNodeId":41,
              "children":[{"nodeName":"SPAN","shadowRoots":[{"shadowRootType":"open","backendNodeId":42,"children":[
              {"nodeName":"B","shadowRoots":[{"shadowRootType":"closed","backendNodeId":43}]}]}]}]}]},
              {"nodeName":"IFRAME","contentDocument":{"nodeName":"#document","shadowRoots":[{"shadowRootType":"closed","backendNodeId":44}]}}]}
        b=self.closed_root_browser({"Runtime.evaluate":{"result":{"objectId":"doc"}},"DOM.describeNode":{"node":tree},
                                    "DOM.resolveNode":{"object":{"objectId":"root"}},"Runtime.callFunctionOn":{"result":{"value":True}}})
        filled=[]; b._eval=lambda script, **kw: filled.append(kw) or {"ok":True}
        self.assertEqual(b.blind_fill("fr_01JAB2C3D4E5F6G7H8J9K0MNPB","https://example.org","u","p"),{"outcome":"ok"})
        self.assertEqual(sorted(p["backendNodeId"] for m, p in b.calls if m == "DOM.resolveNode"), [41, 43], "every closed root of the top page, none of a frame's")
        self.assertTrue(all(p["executionContextId"] == 7 for m, p in b.calls if m == "DOM.resolveNode"), "handed to the fill's own world")
        self.assertEqual(filled, [{"context_id":7,"sanitize_errors":True,"session":"S1"}])
        # The page's tree could not be read, or a root could not be handed over: nothing is filled.
        for n, answers in enumerate(({"Runtime.evaluate":{"result":{}}},
                                     {"Runtime.evaluate":{"result":{"objectId":"doc"}},"DOM.describeNode":{}},
                                     {"Runtime.evaluate":{"result":{"objectId":"doc"}},"DOM.describeNode":{"node":tree},"DOM.resolveNode":{}},
                                     {"Runtime.evaluate":{"result":{"objectId":"doc"}},"DOM.describeNode":{"node":tree},
                                      "DOM.resolveNode":{"object":{"objectId":"root"}},"Runtime.callFunctionOn":{"exceptionDetails":{"text":"x"}}})):
            with self.subTest(n):
                b=self.closed_root_browser(answers)
                with self.assertRaises(BrowserError):
                    b.blind_fill("fr_01JAB2C3D4E5F6G7H8J9K0MN%02d" % n,"https://example.org","u","p")

    def test_blind_fill_evaluation_errors_do_not_echo_script_or_secret(self):
        b=Browser.__new__(Browser)
        b.session="s"
        b.call=lambda method, params=None: {"exceptionDetails":{"text":"vector-password leaked from expression"}}
        with self.assertRaises(BrowserError) as caught:
            b._eval("secret vector-password", context_id=9, sanitize_errors=True)
        self.assertNotIn("vector-password", str(caught.exception))
        self.assertNotIn("secret", str(caught.exception))

    def test_blind_fill_refuses_when_the_active_top_origin_changed(self):
        b=Browser("chromium", "/nonexistent"); b._need=lambda:None; b._follow=lambda:None; b.session="S1"
        b.call=lambda method, params=None, **kw: {"frameTree":{"frame":{"url":"https://other.example/login","id":"top"}},"executionContextId":7}
        b._eval=lambda script, **kw: self.fail("changed origin must be refused before filling")
        self.assertEqual(b.blind_fill("fr_01JAB2C3D4E5F6G7H8J9K0MNPQ","https://example.org","u","p"),{"outcome":"failed","reason":"origin_changed"})


class SignInGuardTest(unittest.TestCase):
    """Plan 315: the agent never types into a sign-in field. A check that fails or answers oddly refuses."""

    def browser(self, answers):
        # answers: what the check's script says ('ok', 'signin', ..., or an error), then fill's focus (True).
        b = Browser.__new__(Browser)
        b._need = b.start = b._follow = b._mark = lambda: None
        b._before = lambda: {}   # main reads the page before it marks the tab it acts on; the check comes after the mark
        b.used_at = 0
        b.session = "page"
        self.sent, self.evals = [], []

        def call(method, params=None, **kw):
            self.sent.append(method)
            if method == "Runtime.evaluate":
                self.evals.append((params["expression"][:40], {"context_id": params.get("contextId"), "by_value": params.get("returnByValue")}))
                answer = answers.pop(0)
                if isinstance(answer, Exception):
                    raise answer
                return {"result": {"type": "string", "value": answer} if isinstance(answer, str) else {"type": "object", "value": answer}}
            return {"frameTree": {"frame": {"id": "top"}}, "executionContextId": 5}
        b.call = call

        def _eval(script, **kw):   # fill's focus, in the page's own world
            self.evals.append((script[:40], kw))
            return answers.pop(0)
        b._eval = _eval
        return b

    def refused(self, fn):
        with self.assertRaises(BrowserError) as caught:
            fn()
        self.assertEqual(caught.exception.code, "not_allowed")
        self.assertNotIn("Input.insertText", self.sent, "nothing was typed")
        return caught.exception.message

    def test_a_failed_or_odd_check_refuses(self):
        for answer in (BrowserError("bad_value", "the browser refused the page script"), None, "maybe", {"ok": True}):
            b = self.browser([answer])
            self.assertIn("cannot check", self.refused(lambda: b.insert("words")), answer)
        b = self.browser(["ok"])
        b.call = lambda method, params=None, **kw: self.sent.append(method) or {}
        self.assertIn("cannot check", self.refused(lambda: b.insert("words")), "no frame or no isolated world")

    def test_fill_asks_before_focusing_and_again_right_before_typing(self):
        b = self.browser(["signin"])
        self.assertIn("sign-in field", self.refused(lambda: b.fill("#pw", "words")))
        self.assertEqual(len(self.evals), 1, "the field is never focused or cleared")
        self.assertEqual(self.evals[0][1], {"context_id": 5, "by_value": False}, "asked in an isolated world")
        # The field passes, then the focus moves to a password field: refused right before the words go.
        done = {"state": "done"}   # FOCUS_JS's answer (plan item 23): the field took the focus and was cleared
        b = self.browser(["ok", done, "signin"])
        self.refused(lambda: b.fill("#name", "words"))
        b = self.browser(["ok", done, "ok"])
        self.assertTrue(b.fill("#name", "words")["done"])
        self.assertEqual(self.sent.count("Input.insertText"), 1)

    def test_fill_never_clears_a_field_that_became_a_sign_in(self):
        # The page puts a sign-in field where fill's field was, after fill's first check and before its focus step: the
        # focus step asks again itself, before it focuses and before it clears, so a person's typed password stays.
        b = self.browser(["ok", {"state": "signin"}])
        self.assertIn("nothing was cleared", self.refused(lambda: b.fill("#name", "words")))
        self.assertLess(FOCUS_JS.index("if (verdict(el) !== 'ok') return { state: 'signin' };"), FOCUS_JS.index("el.focus()"))
        self.assertLess(FOCUS_JS.index("if (signin(field)) return { state: 'signin' };"), FOCUS_JS.index("field.value = ''"),
                        "the field the focus went to is asked right before it is cleared, in the same page step")

    def test_keys_that_type_words_are_checked_and_others_are_not(self):
        b = self.browser(["signin"])
        b._before = lambda: {}
        self.refused(lambda: b.press("Space"))
        self.assertNotIn("Input.dispatchKeyEvent", self.sent)
        self.refused(lambda: self.browser(["signin"]).keys("a"))
        self.assertNotIn("Input.dispatchKeyEvent", self.sent, "no key went down, not even a modifier")
        self.refused(lambda: self.browser(["signin"]).keys("shift+a"))
        self.assertNotIn("Input.dispatchKeyEvent", self.sent)
        for chord in ("ctrl+v", "cmd+v", "ctrl+shift+v", "shift+Insert"):   # pasting what the agent cut elsewhere
            self.sent.clear()
            self.refused(lambda: self.browser(["signin"]).keys(chord))
            self.assertNotIn("Input.dispatchKeyEvent", self.sent, chord)
        for chord in ("Return", "Tab", "BackSpace", "ctrl+a", "ctrl+c", "ctrl+Insert"):
            b = self.browser([])
            b._before, b._settle, b._receipt_only = (lambda: {}), (lambda *a: None), (lambda before: {"done": True})
            b.keys(chord)
            self.assertEqual(self.evals, [], chord + " types no words")

    def test_a_closed_shadow_root_in_a_div_or_the_body_refuses(self):
        # The focus is on a div (or the body): a closed shadow root in it, which no script can see, takes the words
        # (a password field in it). The browser is asked; a plain div or body (Space scrolls the page) still types.
        for roots, typed in (([{"shadowRootType": "closed"}], False), ([{"shadowRootType": "open"}], False),
                             ([], True), ([{"shadowRootType": "user-agent"}], True), (None, True)):
            b = self.browser([])
            described = []

            def call(method, params=None, _roots=roots, **kw):
                self.sent.append(method)
                if method == "Runtime.evaluate":
                    return {"result": {"type": "object", "subtype": "node", "objectId": "div-1"}}
                if method == "DOM.describeNode":
                    described.append(params)
                    return {"node": {"localName": "div"} if _roots is None else {"localName": "div", "shadowRoots": _roots}}
                return {"frameTree": {"frame": {"id": "top"}}, "executionContextId": 5}
            b.call = call
            if typed:
                self.assertEqual(b.insert("words"), {"done": True}, roots)
                self.assertIn("Input.insertText", self.sent)
            else:
                self.assertIn("cannot check", self.refused(lambda: b.insert("words")), roots)
            self.assertEqual(described, [{"objectId": "div-1", "depth": 0, "pierce": True}])
        b = self.browser([])
        b.call = lambda method, params=None, **kw: self.sent.append(method) or (
            {"result": {"type": "object", "subtype": "node", "objectId": "div-1"}} if method == "Runtime.evaluate" else
            (_ for _ in ()).throw(BrowserError("bad_value", "DOM.describeNode: refused")) if method == "DOM.describeNode" else
            {"frameTree": {"frame": {"id": "top"}}, "executionContextId": 5})
        self.assertIn("cannot check", self.refused(lambda: b.insert("words")), "a failed describe is no 'ok'")

    def test_the_words_go_to_the_page_that_was_checked(self):
        # A look at a browser desk (a frame, a screenshot) runs beside its type and follows a popup that just opened
        # (a sign-in window, focus in its password field): the page in front changes between the check and the typing.
        # The words and keys go to the page that was checked, never unchecked to the popup. Through the real call().
        for act in (lambda b: b.insert("words"), lambda b: b.keys("a"), lambda b: b.press("Space"),
                    lambda b: b.fill("#name", "words")):
            b = Browser("chromium", "/nonexistent", timeout_s=5)
            b.session, b.start, b._follow = "S-page", (lambda: None), (lambda: None)
            b.proc = mock.Mock(poll=mock.Mock(return_value=None))
            b._before, b._settle = (lambda: {}), (lambda *a: None)
            b._receipt_only = b._with_receipt = lambda before: {"done": True}
            sent = []

            class Pipe:
                def write(self, raw):
                    msg = json.loads(raw.rstrip(b"\0"))
                    sent.append((msg["method"], msg.get("sessionId")))
                    result = {"frameTree": {"frame": {"id": "top"}}, "executionContextId": 5}
                    if msg["method"] == "Runtime.evaluate":
                        expression = msg["params"]["expression"]
                        result = {"result": {"type": "object", "value": {"state": "done"}} if "focus()" in expression else {"type": "string", "value": "ok"}}
                        if "activeElement" in expression and "(null)" in expression:
                            b.session = "S-popup"   # what a concurrent _follow does when the popup comes to the front
                    with b.mu:
                        slot = b.waiting[msg["id"]]
                    slot[1] = {"id": msg["id"], "result": result}
                    slot[0].set()

                def flush(self):
                    pass
            b.out = Pipe()
            act(b)
            typed = [sid for method, sid in sent if method in ("Input.insertText", "Input.dispatchKeyEvent")]
            self.assertTrue(typed)
            self.assertEqual(set(typed), {"S-page"}, sent)


class DownloadPolicyTest(unittest.TestCase):
    def test_the_download_behavior_sent_to_the_browser(self):
        # F4: below full the browser's own download policy is replaced with deny; at full only a desk's own folder is used.
        b = Browser("chromium", "/nonexistent")
        calls = []
        b.call = lambda method, params=None, **kw: calls.append((method, params))
        b.allow_downloads, b.download_dir = False, "/tmp/downloads"
        b._apply_download_policy()
        self.assertEqual(calls, [("Browser.setDownloadBehavior", {"behavior": "deny"})])
        calls.clear()
        b.allow_downloads = True
        b._apply_download_policy()
        self.assertEqual(calls, [("Browser.setDownloadBehavior", {"behavior": "allow", "downloadPath": "/tmp/downloads"})])
        calls.clear()
        b.allow_downloads, b.download_dir = False, "/tmp/downloads"
        b._apply_download_policy()   # the level was lowered again
        calls.clear()
        b.allow_downloads, b.download_dir = True, None
        b._apply_download_policy()
        self.assertEqual(calls, [("Browser.setDownloadBehavior", {"behavior": "default"})],
                         "at full the main browser goes back to its own download folder")


class ReceiptTest(unittest.TestCase):
    def test_what_an_action_changed(self):
        from openvibe_computer.browser import receipt
        before = {"url": "https://a/", "text": "One\nTwo\n\nThree"}
        self.assertEqual(receipt(before, {"url": "https://a/", "text": "One\nTwo\nThree"}), {"url_changed": False, "appeared": [], "gone": 0})
        self.assertEqual(receipt(before, {"url": "https://a/#x", "text": "One\nFour\nThree\n" + "\n".join("n%d" % i for i in range(20))}),
                         {"url_changed": True, "appeared": ["Four"] + ["n%d" % i for i in range(7)], "gone": 1})
        self.assertIsNone(receipt(None, {"url": "x", "text": ""}), "no receipt without a before")
        long = receipt(before, {"url": "https://a/", "text": "x" * 500})
        self.assertEqual(len(long["appeared"][0]), 160)


class RefusedTest(unittest.TestCase):
    def test_a_covering_element_is_named_only_when_its_tag_and_role_are_plain(self):
        from openvibe_computer.browser import refused
        self.assertIsNone(refused({"state": "done"}, "#a", "clicked"))
        self.assertEqual(refused(None, "#a", "clicked").message, "nothing on the page matches #a", "an odd answer is no match, never done")
        self.assertEqual(refused({"state": "covered", "by": {"tag": "my-pop", "role": "dialog"}}, "#a", "clicked").message,
                         "covered: #a is under another element (my-pop (dialog)): close that first; nothing was clicked")
        odd = refused({"state": "covered", "by": {"tag": "div onclick=x", "role": "a\nb"}}, "#a", "clicked").message
        self.assertEqual(odd, "covered: #a is under another element: close that first; nothing was clicked")


class PageKeysTest(unittest.TestCase):
    """A browser desk's keys (Desks plan D2): xdotool's names, pressed on the page as the browser's own key events."""

    def browser(self):
        b = Browser("chromium", "/nonexistent")
        b.session = "S1"   # the page the keys go to (each action is sent to its page's session)
        self.sent = []
        b.call = lambda method, params=None, **kw: (self.sent.append(params) if method.startswith("Input.") else None) or {}
        b.start = lambda: None
        b._eval = lambda expression, **kw: {"url": "https://a/", "text": ""}
        b._settle = lambda *a: None
        b._signin_guard = lambda selector=None, session=None: None   # its own tests: SignInGuardTest
        return b

    def pressed(self):
        return [(p["type"], p["key"], p["modifiers"], p.get("text")) for p in self.sent]

    def test_keys_and_chords(self):
        b = self.browser()
        b.keys("ctrl+a")
        self.assertEqual(self.pressed(), [("rawKeyDown", "Control", 2, None), ("rawKeyDown", "a", 2, None),
                                          ("keyUp", "a", 2, None), ("keyUp", "Control", 0, None)], "a chord types nothing")
        self.sent.clear()
        b.keys("Return")
        self.assertEqual(self.pressed(), [("keyDown", "Enter", 0, "\r"), ("keyUp", "Enter", 0, None)])
        self.sent.clear()
        b.keys("shift+a")
        self.assertEqual(self.pressed()[1], ("keyDown", "A", 8, "A"))
        self.sent.clear()
        b.keys("Page_Down")
        self.assertEqual(self.pressed()[0][:2], ("rawKeyDown", "PageDown"))
        for bad in ("hyper+a", "Menu"):
            with self.assertRaises(BrowserError):
                b.keys(bad)
        # A modifier named twice would add its bit twice: alt+alt+w would hold ctrl, cmd+meta+a shift. Refused, nothing sent.
        self.sent.clear()
        for bad in ("alt+alt+w", "cmd+meta+a", "ctrl+control+a", "shift+shift+a"):
            with self.assertRaises(BrowserError) as e:
                b.keys(bad)
            self.assertEqual(e.exception.code, "bad_value", bad)
        self.assertEqual(self.sent, [], "nothing pressed")

    def test_a_call_to_a_page_that_closed_fails_at_once(self):
        # A popup that closes itself: Chrome on macOS never answers a call still waiting on its session, which hung the
        # next read for the whole timeout (2026-10-27, the first macOS CI runs). The detach answers it at once, and
        # _eval then reads the page in front again.
        b = Browser("chromium", "/nonexistent", timeout_s=30)
        b.session = "S-popup"
        b.out = io.BytesIO()
        events = [{"method": "Target.detachedFromTarget", "params": {"sessionId": "S-popup", "targetId": "T2"}}]
        b.inp = io.BytesIO(b"".join(json.dumps(m).encode() + b"\0" for m in events))
        started = time.monotonic()
        errors = []
        caller = threading.Thread(target=lambda: errors.append(self._call_error(b)))
        caller.start()
        time.sleep(0.2)          # the call is waiting on the popup's session
        b._reader()              # then the browser says that page is gone
        caller.join(5)
        self.assertLess(time.monotonic() - started, 5, "not the 30 s timeout")
        self.assertIn("session closed", errors[0].lower())

    @staticmethod
    def _call_error(b):
        try:
            b.call("Runtime.evaluate", {"expression": "1"})
        except BrowserError as e:
            return e.message
        return "answered"

    def test_editing_shortcuts_on_a_mac(self):
        # Chrome on a Mac runs select all, copy, paste… only when the key event names the command: ctrl+a then
        # BackSpace deleted one letter there (2026-10-27). An agent's ctrl or cmd chord does the same on every OS.
        b = self.browser()
        b.platform = "darwin"
        for chord, command in (("ctrl+a", "selectAll"), ("cmd+a", "selectAll"), ("ctrl+c", "copy"), ("ctrl+v", "paste"),
                               ("ctrl+x", "cut"), ("ctrl+z", "undo"), ("ctrl+shift+z", "redo"), ("cmd+y", "redo")):
            self.sent.clear()
            b.keys(chord)
            down = [p for p in self.sent if p["type"] in ("rawKeyDown", "keyDown") and p["key"].lower() in "acvxzy"][0]
            self.assertEqual(down.get("commands"), [command], chord)
        self.sent.clear()
        b.keys("a")
        self.assertNotIn("commands", self.sent[0], "a plain key types")
        b.platform = "linux"
        self.sent.clear()
        b.keys("ctrl+a")
        self.assertFalse(any("commands" in p for p in self.sent), "Linux and Windows run the shortcut themselves")


class Handler(http.server.SimpleHTTPRequestHandler):
    PAGES = {
        "/": b"<!doctype html><title>Home</title><h1>Hello</h1><a href='/two'>Second page</a>"
             b"<form action='/two'><input id='q' name='q'><button>Search</button></form>",
        "/two": b"<!doctype html><title>Two</title><p>Arrived</p>",
        # Node v0.24.0: a page that opens another (a sign-in popup), and one that sets a cookie.
        "/pop": b"<!doctype html><title>Pop</title><button id='open' onclick=\"window.open('/two', 'signin', 'popup')\">Sign in</button>",
        "/cookie": b"<!doctype html><title>Cookie</title><script>if (!document.cookie.includes('kept=yes')) document.cookie = 'kept=yes; max-age=3600; path=/';</script>",
        "/session": b"<!doctype html><title>Session</title><script>if (!document.cookie.includes('sid=')) document.cookie = 'sid=s1; path=/';</script>",
        # Desks plan D3: a page whose button changes the page without going anywhere, and things that are not elements.
        "/faulty": b"<!doctype html><title>Faulty</title><meta name=viewport content='width=device-width'><style>.wide{width:700px;height:20px;background:#ccc}</style>"
                   b"<p>Words</p><div class=wide>too wide</div><button id=tiny style='width:20px;height:20px;padding:0'>x</button><select id=pick><option>A</option></select>"
                   b"<span style='font-size:9px'>small print</span><img src=/none.png width=10 height=10>",
        "/app": b"<!doctype html><title>App</title><p>Ready</p><button id='go' aria-label='Add a row'>+</button>"
                b"<input type='email' placeholder='Email'><input type='checkbox' checked><a href='/two'>Second page</a>"
                b"<button style='display:none'>Hidden</button><div id='rows'></div>"
                b"<script>document.getElementById('go').onclick = () => { document.getElementById('rows').insertAdjacentHTML('beforeend', '<p>Row added</p>'); document.querySelector('p').remove(); };</script>",
        # Plan 315: sign-in fields, one behind a focus thief, in shadow roots and in frames, on a page whose script
        # lies about input types (the check runs in an isolated world).
        "/signin": b"<!doctype html><title>Sign in</title><input id=user name=user><input id=pw type=password value=kept>"
                   b"<input id=shown autocomplete=current-password><input id=otp autocomplete=one-time-code>"
                   b"<input id=thief onfocus=\"document.getElementById('pw').focus()\"><div id=host></div><my-field id=closed></my-field><div id=dhost></div>"
                   # fill picks the first shown match (plan item 23): a hidden twin before a password with one name, and
                   # a custom field whose open inside holds a password the person typed.
                   b"<div style=display:none><input name=secret></div><input name=secret type=password value=kept2><pw-field id=cpw></pw-field>"
                   b"<iframe id=same src=/pwframe></iframe><iframe id=other></iframe><script>"
                   b"document.getElementById('host').attachShadow({mode: 'open'}).innerHTML = '<input id=inner type=password>';"
                   b"customElements.define('pw-field', class extends HTMLElement { constructor() { super();"
                   b" this.attachShadow({mode: 'open', delegatesFocus: true}).innerHTML = '<input type=password value=kept>'; } });"
                   b"customElements.define('my-field', class extends HTMLElement { constructor() { super();"
                   b" this.attachShadow({mode: 'closed', delegatesFocus: true}).innerHTML = '<input>'; } });"
                   b"const dr = document.getElementById('dhost').attachShadow({mode: 'closed', delegatesFocus: true});"
                   b"dr.innerHTML = '<input id=dpw type=password>'; dr.getElementById('dpw').oninput = (e) => { window.got = e.target.value; };"
                   b"document.getElementById('other').src = 'http://localhost:' + location.port + '/two';"
                   b"Object.defineProperty(HTMLInputElement.prototype, 'type', {get() { return 'text'; }});</script>",
        "/pwframe": b"<!doctype html><title>Frame</title><input id=p type=password>",
        # Plan 315: a textarea and an editable element marked or named for a code (not only an input), an ordinary
        # textarea, and passwords a person left filled in, one with no label (a read named it by its value), on a page
        # whose script lies about input types (read runs in the page's own world).
        "/codes": b"<!doctype html><title>Codes</title><textarea id=code autocomplete=one-time-code>kept3</textarea>"
                  b"<textarea id=named name=otp>kept4</textarea><div id=ce contenteditable=true aria-label='Verification code'></div>"
                  b"<textarea id=note></textarea><input id=user value=me><input id=pw type=password value=hunter2>"
                  b"<input id=tok autocomplete=one-time-code value=123456 aria-label=Code>"
                  b"<script>Object.defineProperty(HTMLInputElement.prototype, 'type', {get() { return 'text'; }});</script>",
        # Plan item 23: controls a person could not use. Every click that lands writes its button's id into #log.
        "/blocked": b"<!doctype html><title>Blocked</title><p id=log></p>"
                    b"<button id=off disabled>Pay</button><button id=aria aria-disabled=true>Send</button>"
                    b"<fieldset disabled><input id=inset></fieldset>"
                    b"<div style='position:relative'><button id=save>Save</button>"
                    b"<div role=listbox style='position:absolute;inset:-20px;background:#fff'>Suggestion secret-word</div></div>"
                    b"<a id=far href='https://elsewhere.invalid/' style='display:none'>Next</a><a id=near href='/two'>Next</a>"
                    b"<input id=ro readonly value=kept><input id=box type=checkbox>"
                    b"<input id=thief><input id=other><input id=ok>"
                    b"<script>for (const b of document.querySelectorAll('button')) b.addEventListener('click', () => { log.textContent += b.id + ' '; });"
                    b"thief.addEventListener('focus', () => other.focus());</script>",
        # Controls a person can use that the first checks refused: a link that wraps onto a second line (the middle of
        # its two boxes together is the paragraph's own words), a field whose first match is a closed menu's hidden
        # copy, and a design system's custom field that hands its focus to an input inside it.
        "/reachable": b"<!doctype html><title>Reachable</title><p id=log></p>"
                      b"<p style='width:20ch;font:16px/20px monospace;margin:0'>aaaaaaaaaaaaaa <a id=wrap href='#w' "
                      b"onclick=\"log.textContent += 'wrap '; return false\">Open next page</a> bbbbbbbbbb</p>"
                      b"<div style='display:none'><input name=email id=mob></div><input name=email id=desk>"
                      b"<my-field id=cf></my-field><my-field id=cfro ro></my-field>"
                      b"<script>customElements.define('my-field', class extends HTMLElement { connectedCallback() {"
                      b" const r = this.attachShadow({ mode: 'open', delegatesFocus: true });"
                      b" r.innerHTML = this.hasAttribute('ro') ? '<input readonly value=kept>' : '<input>'; }"
                      b" get inner() { return this.shadowRoot.querySelector('input').value; } });</script>",
    }

    def do_GET(self):
        body = self.PAGES.get(self.path.split("?")[0], b"not found")
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


@unittest.skipUnless(find_binary(shutil.which, sys.platform), "no Chromium-family browser on this machine")
class RealBrowserRelayTest(unittest.TestCase):
    """The browser's pipe through ov-desk's relay (Link v0.77). Its own class, so the headless-shell run (which counts
    any skip as a failure) does not inherit it where no ov-desk is built."""

    def binary(self):
        return find_binary(shutil.which, sys.platform)

    def test_through_ov_desks_relay_everything_works_and_frames_are_taken_in_rust(self):
        # Link v0.77: the browser's pipe through `ov-desk browser` (OV_DESK_BIN names a build; CI's plugin job has
        # none, so this runs where one is built). The same page, links, clicks and screenshot as below, and a desk frame
        # written by ov-desk (OV.frame) without the picture passing through this process.
        relay = os.environ.get("OV_DESK_BIN")
        if not relay or not os.access(relay, os.X_OK):
            self.skipTest("no ov-desk build (set OV_DESK_BIN)")
        srv = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        base = "http://127.0.0.1:%d" % srv.server_address[1]
        profile = __import__("tempfile").mkdtemp(prefix="ov-browser-relay-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        b = Browser(self.binary(), profile, extra_args=["--no-sandbox"] if os.environ.get("CI") else [], relay=relay)
        self.addCleanup(b.close)
        page = b.open(base + "/")
        self.assertEqual((page["title"], [l["text"] for l in page["links"]]), ("Home", ["Second page"]))
        self.assertEqual(b.click(text="Second page")["title"], "Two")
        shot = b.screenshot(640)
        self.assertEqual((shot["format"], shot["width"] <= 640, len(shot["content_b64"]) > 100), ("jpeg", True, True), "scaled by Chrome, handed back as it came")
        frame = os.path.join(profile, "frame.jpg")
        b.frame(frame, 320, 60)
        with open(frame, "rb") as f:
            head = f.read(3)
        self.assertEqual(head, b"\xff\xd8\xff", "a JPEG, written whole by ov-desk")
        self.assertFalse(os.path.exists(frame + ".part"))
        self.assertEqual(b.proc.args[1:3] if isinstance(b.proc.args, list) else None, ["browser", "--"])


@unittest.skipUnless(find_binary(shutil.which, sys.platform), "no Chromium-family browser on this machine")
class RealBrowserTest(unittest.TestCase):
    def binary(self):
        return find_binary(shutil.which, sys.platform)

    def test_a_real_browser_over_the_pipe(self):
        srv = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        base = "http://127.0.0.1:%d" % srv.server_address[1]
        profile = __import__("tempfile").mkdtemp(prefix="ov-browser-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        # CI runners (Ubuntu 24.04) refuse the unprivileged user namespaces Chrome's sandbox needs; a person's machine does
        # not, and the plugin never turns the sandbox off.
        b = Browser(self.binary(), profile, extra_args=["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(b.close)
        page = b.open(base + "/")
        self.assertEqual((page["title"], [l["text"] for l in page["links"]]), ("Home", ["Second page"]))
        self.assertEqual(b.click(text="Second page")["title"], "Two")
        self.assertEqual(b.back()["title"], "Home")
        self.assertEqual(b.fill("#q", "two words"), {
            "done": True, "selector": "#q", "chars": 9, "receipt": {"outcome": "input_sent"},
        })
        self.assertTrue(b.press("Enter")["url"].endswith("/two?q=two+words"))
        shot = b.screenshot(640)
        self.assertEqual((shot["format"], shot["width"] <= 1280), ("jpeg", True))
        # Desks plan D3: the page's interactive elements as refs, and a receipt for each action.
        app = b.open(base + "/app")
        refs = {line.split(" ", 2)[2].split('"')[1]: line.split(" ", 1)[0] for line in app["elements"]}
        self.assertEqual(set(refs), {"Add a row", "Email", "", "Second page"}, app["elements"])
        self.assertTrue(any(l.endswith(' "Email" (email)') for l in app["elements"]), "an input says its type")
        self.assertTrue(any(" checkbox " in l and l.endswith(" checked") for l in app["elements"]), "a checkbox says it is checked")
        self.assertFalse(any("Hidden" in l for l in app["elements"]), "a hidden element is not offered")
        done = b.click(selector='[data-ov-ref="%s"]' % refs["Add a row"])
        from openvibe_computer.fence import parse_fenced
        self.assertEqual({**done["receipt"], "appeared": [parse_fenced(x) for x in done["receipt"]["appeared"]]},
                         {"url_changed": False, "appeared": ["Row added"], "gone": 1})
        again = b.read()
        self.assertIn('%s button "Add a row"' % refs["Add a row"], again["elements"], "the same element keeps its ref")
        away = b.click(selector='[data-ov-ref="%s"]' % refs["Second page"])
        self.assertTrue(away["receipt"]["url_changed"])
        self.assertEqual(b.back()["receipt"]["url_changed"], True)
        self.assertTrue(shot["content_b64"])
        b.close()
        self.assertFalse(b.alive())

    def test_the_agent_never_types_into_a_sign_in_field(self):
        # Plan 315: sign-ins are the person's or the Companion's blind fill. fill, typing and keys that type words are
        # refused on a sign-in field, and where the check cannot see; nothing is typed and a typed password stays.
        # A server thread per request: the page's frames load from two sites at once, and /loading never answers.
        loading = threading.Event()

        class Frames(Handler):
            def do_GET(self):
                if self.path == "/loading":
                    loading.wait()
                    return
                Handler.do_GET(self)
        srv = socketserver.ThreadingTCPServer(("127.0.0.1", 0), Frames)
        srv.daemon_threads = True
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        self.addCleanup(loading.set)
        profile = __import__("tempfile").mkdtemp(prefix="ov-browser-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        b = Browser(self.binary(), profile, extra_args=["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(b.close)
        b.open("http://127.0.0.1:%d/signin" % srv.server_address[1])

        def refused(fn, words):
            with self.assertRaises(BrowserError) as caught:
                fn()
            self.assertEqual(caught.exception.code, "not_allowed")
            self.assertIn(words, caught.exception.message)
        for selector in ("#pw", "#shown", "#otp", "input[name=secret]", "#cpw"):
            refused(lambda: b.fill(selector, "typed"), "sign-in field")
        refused(lambda: b.fill("#closed", "typed"), "cannot check")   # a custom field closed to script: before its focus
        # The field check (plan item 23) refuses these first: the thief's field never keeps the focus, and a div whose
        # closed shadow root holds a password takes no typed words. Nothing is typed either way.
        for selector, state in (("#thief", "not_focused"), ("#dhost", "not_text")):
            with self.assertRaises(BrowserError) as caught:
                b.fill(selector, "typed")
            self.assertEqual((caught.exception.code, caught.exception.message.split(":")[0]), ("bad_value", state))
        b._eval("document.getElementById('user').focus()")
        b.insert("cut")
        b.keys("ctrl+a")
        b.keys("ctrl+x")   # words the agent typed and cut elsewhere are not pasted into a password field either
        b._eval("document.getElementById('pw').focus()")
        refused(lambda: b.keys("ctrl+v"), "sign-in field")
        refused(lambda: b.keys("shift+Insert"), "sign-in field")
        values = "[...document.querySelectorAll('input')].map(e => e.value).join('|')"
        self.assertEqual(b._eval(values), "|kept|||||kept2", "nothing typed, the passwords the person typed are kept")
        self.assertEqual(b._eval("document.getElementById('cpw').shadowRoot.querySelector('input').value"), "kept",
                         "a custom field's inner password is checked before fill clears it")
        self.assertTrue(b.fill("#user", "me")["done"])
        # A frame still loading the page it names (here from the other site, never answered): its empty first page is
        # what script sees, the page it loads may be a sign-in, so it cannot be checked.
        b._eval("document.body.insertAdjacentHTML('beforeend', '<iframe id=late src=\"http://localhost:' + location.port"
                " + '/loading\"></iframe>')")
        for focus, words in (("document.getElementById('late')", "cannot check"),
                             ("document.getElementById('host').shadowRoot.getElementById('inner')", "sign-in field"),
                             ("document.getElementById('same').contentDocument.getElementById('p')", "sign-in field"),
                             ("document.getElementById('closed')", "cannot check"),
                             ("document.getElementById('dhost')", "cannot check"),
                             ("document.getElementById('other')", "cannot check")):
            b._eval(focus + ".focus()")
            refused(lambda: b.insert("typed"), words)
            refused(lambda: b.keys("a"), words)
            refused(lambda: b.press("Space"), words)
            refused(lambda: b.keys("ctrl+v"), words)
            refused(lambda: b.keys("shift+Insert"), words)
        self.assertEqual(b._eval("document.getElementById('host').shadowRoot.getElementById('inner').value + "
                                 "document.getElementById('same').contentDocument.getElementById('p').value"), "")
        self.assertIsNone(b._eval("window.got"), "nothing reached the password in the div's closed shadow root")
        b._eval("document.activeElement.blur()")
        self.assertIsInstance(b.press("Space"), dict, "Space on the page (no field, no shadow root) still scrolls")
        b._eval("document.getElementById('user').focus()")
        b.insert("!")
        b.keys("a")
        self.assertEqual(b._eval("document.getElementById('user').value"), "me!a", "an ordinary field still types")

    def test_fill_never_clears_a_field_the_page_turned_into_a_sign_in(self):
        # The page turns fill's field into a password a person typed, after fill's first check and before its focus
        # step (its script lies that every input is text): the focus step asks again, and the password stays.
        b = self.codes_page()
        check = b._signin_guard

        def swapped(selector=None, **kw):
            check(selector, **kw)
            if selector == "#user":
                b._eval("(() => { const u = document.getElementById('user'); u.setAttribute('type', 'password');"
                        " u.value = 'typed-by-person'; })()")
        b._signin_guard = swapped
        with self.assertRaises(BrowserError) as caught:
            b.fill("#user", "words")
        self.assertEqual(caught.exception.code, "not_allowed")
        self.assertEqual(b._eval("document.getElementById('user').value"), "typed-by-person", "not cleared, not typed")
        b._signin_guard = check
        b._eval("(() => { const u = document.getElementById('user'); u.setAttribute('type', 'text'); u.value = ''; })()")
        self.assertTrue(b.fill("#user", "me")["done"])
        self.assertEqual(b._eval("document.getElementById('user').value"), "me", "an ordinary field still fills")

    def test_keys_from_the_keyboard_are_checked_on_every_page_of_the_browser(self):
        # Plan 315 for xdotool or cliclick on a screen the browser shows on: the keys go to whichever page has the
        # window's focus, so every page is asked, a tab opened from the keyboard (not one this agent drives) too.
        b = self.codes_page()
        b.signin_anywhere()   # the agent's page: no field has the focus
        other = b.call("Target.createTarget", {"url": "about:blank"}, session=False)["targetId"]
        self.assertNotIn(other, b.tabs, "a tab this agent does not drive")
        sid = b.call("Target.attachToTarget", {"targetId": other, "flatten": True}, session=False)["sessionId"]
        b.call("Runtime.evaluate", {"expression": "document.body.innerHTML = '<input id=p type=password>';"
                                                  " document.getElementById('p').focus()"}, target_session=sid)
        b.call("Target.detachFromTarget", {"sessionId": sid}, session=False)
        with self.assertRaises(BrowserError) as caught:
            b.signin_anywhere()
        self.assertEqual(caught.exception.code, "not_allowed")
        b._eval("document.getElementById('user').focus()")
        with self.assertRaises(BrowserError):
            b.signin_anywhere()   # the other tab still has its focus in the password
        b.call("Target.closeTarget", {"targetId": other}, session=False)
        b._eval("document.getElementById('pw').focus()")
        with self.assertRaises(BrowserError):
            b.signin_anywhere()   # and the agent's own page now
        b._eval("document.getElementById('user').focus()")
        b.signin_anywhere()

    def codes_page(self):
        """A real browser on /codes (plan 315) → that browser."""
        srv = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        profile = __import__("tempfile").mkdtemp(prefix="ov-browser-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        b = Browser(self.binary(), profile, extra_args=["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(b.close)
        b.open("http://127.0.0.1:%d/codes" % srv.server_address[1])
        return b

    def test_a_textarea_or_editable_field_marked_for_a_code_is_a_sign_in_field(self):
        # Not only an input: a textarea marked one-time-code was focused, cleared and typed into.
        b = self.codes_page()
        for selector in ("#code", "#named", "#ce"):
            with self.assertRaises(BrowserError) as caught:
                b.fill(selector, "typed")
            self.assertEqual(caught.exception.code, "not_allowed", selector)
            self.assertIn("sign-in field", caught.exception.message, selector)
            b._eval("document.querySelector(%r).focus()" % selector)
            for act in (lambda: b.insert("typed"), lambda: b.keys("a")):
                with self.assertRaises(BrowserError) as caught:
                    act()
                self.assertEqual(caught.exception.code, "not_allowed", selector)
        self.assertEqual(b._eval("[code.value, named.value, ce.textContent].join('|')"), "kept3|kept4|",
                         "the person's code is never cleared and nothing is typed")
        self.assertTrue(b.fill("#note", "notes")["done"], "an ordinary textarea still types")
        self.assertEqual(b._eval("note.value"), "notes")

    def test_read_never_shows_what_a_sign_in_field_holds(self):
        # A password a person left filled in: read listed its first 40 characters (value=), and with no label named the
        # field by its value. The page's script says every input is text: the attribute still says password.
        b = self.codes_page()
        b.fill("#note", "notes")
        page = b.summary()
        shown = "\n".join(page["elements"]) + page["text"]
        for secret in ("hunter2", "123456", "kept3", "kept4"):
            self.assertNotIn(secret, shown, "read never shows what a sign-in field holds")
        lines = {line.split(" ", 1)[1] for line in page["elements"]}
        self.assertIn('textbox "" (sign-in)', lines, "a password with no label: no name from its value")
        self.assertIn('textbox "Code" (sign-in)', lines)
        self.assertIn('textbox "me" value="me"', lines, "an ordinary field still shows its value")
        self.assertIn('textbox "notes" value="notes"', lines)

    def test_a_click_or_fill_on_a_control_a_person_could_not_use_is_refused_by_name(self):
        # Plan item 23: el.click() on a disabled or covered button and typing into a field that never took the focus
        # used to answer done. Each is now refused with its state first, and nothing happens on the page.
        srv = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        base = "http://127.0.0.1:%d" % srv.server_address[1]
        profile = __import__("tempfile").mkdtemp(prefix="ov-browser-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        b = Browser(self.binary(), profile, extra_args=["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(b.close)
        b.open(base + "/blocked")

        def refusal(act):
            with self.assertRaises(BrowserError) as e:
                act()
            self.assertEqual(e.exception.code, "bad_value")
            return e.exception.message

        self.assertEqual(refusal(lambda: b.click(selector="#off")), "disabled: #off is turned off (disabled) on the page; nothing was clicked")
        self.assertTrue(refusal(lambda: b.click(text="Send")).startswith("disabled: 'Send' "), "aria-disabled counts")
        covered = refusal(lambda: b.click(selector="#save"))
        self.assertEqual(covered, "covered: #save is under another element (div (listbox)): close that first; nothing was clicked")
        self.assertNotIn("secret-word", covered, "the covering element is named by tag and role, never its words")
        self.assertEqual(b._eval("log.textContent"), "", "no refused click reached the page")
        self.assertTrue(refusal(lambda: b.click(selector="#far")).startswith("hidden: #far "))
        # A hidden twin is passed over for the shown match, and the origins check picks that same link.
        self.assertEqual(b.click_href(text="Next"), base + "/two")
        for selector, state in (("#inset", "disabled"), ("#ro", "read_only"), ("#box", "not_text"), ("#thief", "not_focused")):
            self.assertTrue(refusal(lambda: b.fill(selector, "typed words")).startswith(state + ": " + selector + " "), selector)
        self.assertEqual(b._eval("[ro.value, other.value, thief.value]"), ["kept", "", ""], "no refused fill typed anywhere")
        self.assertEqual(b.fill("#ok", "typed words")["receipt"], {"outcome": "input_sent"})
        self.assertEqual(b._eval("ok.value"), "typed words")
        self.assertEqual(refusal(lambda: b.click(selector="#none")), "nothing on the page matches #none")
        b._eval("document.querySelector('[role=listbox]').remove()")
        b.click(selector="#save")
        self.assertEqual(b._eval("log.textContent"), "save ", "once uncovered, the same click lands")
        self.assertEqual(b.click(text="Next")["title"], "Two", "a text click follows the shown link")

    def test_a_control_a_person_can_use_is_not_refused(self):
        # The checks above must not refuse what a person can use: a wrapped link (two boxes; the middle of both is the
        # paragraph), the shown one of two fields with one selector (the docs: the first shown match is the target, as
        # for a click), and a custom field whose focus goes to its inner input (its inner field is what is checked).
        srv = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        base = "http://127.0.0.1:%d" % srv.server_address[1]
        profile = __import__("tempfile").mkdtemp(prefix="ov-browser-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        b = Browser(self.binary(), profile, extra_args=["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(b.close)
        b.open(base + "/reachable")
        self.assertEqual(b._eval("wrap.getClientRects().length"), 2, "the fixture's link wraps onto a second line")
        b.click(selector="#wrap")
        b.click(text="Open next page")
        self.assertEqual(b._eval("log.textContent"), "wrap wrap ", "a wrapped link is clicked, by selector and by text")
        self.assertEqual(b.fill("input[name=email]", "a@b.example")["receipt"], {"outcome": "input_sent"})
        self.assertEqual(b._eval("[mob.value, desk.value]"), ["", "a@b.example"], "the shown field took the words")
        self.assertEqual(b.fill("my-field#cf", "hello")["receipt"], {"outcome": "input_sent"})
        self.assertEqual(b._eval("cf.inner"), "hello")
        with self.assertRaises(BrowserError) as e:
            b.fill("my-field#cfro", "typed words")
        self.assertTrue(e.exception.message.startswith("read_only: my-field#cfro "), e.exception.message)
        self.assertEqual(b._eval("[cfro.inner, cfro.childNodes.length]"), ["kept", 0], "nothing typed, nothing cleared")

    def test_a_page_check_draws_the_page_as_a_phone_and_a_desktop(self):
        # Plan §AD.25 (Design's eyes): one page at 390 and 1280 px, dark and light: what sticks out, small targets on a
        # phone, small text, native controls, pictures without alt, and a picture of each view.
        srv = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        base = "http://127.0.0.1:%d" % srv.server_address[1]
        profile = __import__("tempfile").mkdtemp(prefix="ov-browser-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        b = Browser(self.binary(), profile, extra_args=["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(b.close)
        out = b.page_check(base + "/faulty", (390, 1280), ("dark", "light"), True)
        self.assertEqual(out["title"], "Faulty")
        self.assertEqual([(v["width"], v["theme"]) for v in out["views"]], [(390, "dark"), (1280, "dark"), (390, "light"), (1280, "light")])
        phone, desk = out["views"][0]["metrics"], out["views"][1]["metrics"]
        self.assertEqual((phone["width"], phone["scroll_width"] > 390, phone["overflow"]["count"] >= 1), (390, True, True), phone)
        self.assertEqual(desk["overflow"]["count"], 0, "at 1280 nothing sticks out")
        self.assertTrue(any(e.startswith("button#tiny 20x20") for e in phone["small_targets"]["examples"]), phone["small_targets"])
        self.assertEqual(desk["small_targets"]["count"], 0, "small targets are a phone's fault")
        self.assertEqual((phone["small_text"]["count"], phone["native_controls"]["count"], phone["images_without_alt"]["count"]), (1, 1, 1))
        self.assertTrue(all(v["screenshot"]["content_b64"] and v["screenshot"]["width"] <= 900 for v in out["views"]))
        back = b.read()
        self.assertTrue(back["url"].endswith("/faulty"), "the page stays open, the emulation cleared")
        b.close()

    def test_a_popup_is_followed_and_a_cookie_kept(self):
        # Node v0.24.0: a page this page opens comes to the front (the agent and a person watching see it), the page
        # it came from when it closes; and a browser closed gracefully keeps the cookie it was given.
        srv = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        base = "http://127.0.0.1:%d" % srv.server_address[1]
        profile = __import__("tempfile").mkdtemp(prefix="ov-browser-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        extra = ["--no-sandbox"] if os.environ.get("CI") else []
        b = Browser(self.binary(), profile, extra_args=extra)
        self.addCleanup(b.close)
        self.assertEqual(b.open(base + "/pop")["title"], "Pop")
        opened = b.click(selector="#open")
        self.assertEqual((opened["title"], opened["receipt"]["page"]), ("Two", "opened"), opened.get("receipt"))
        b._eval("window.close()")
        back = b.read()
        self.assertEqual(back["title"], "Pop", "the page it came from is in front again")
        # A cookie survives a graceful close.
        b.open(base + "/cookie")
        b.close(graceful=True)
        again = Browser(self.binary(), profile, extra_args=extra)
        self.addCleanup(again.close)
        again.open(base + "/cookie")
        self.assertIn("kept=yes", again._eval("document.cookie"))
        # A session cookie (no expiry) ends with the browser; it is kept and put back by hand (Node v0.24.1).
        again.open(base + "/session")
        session = again.session_cookies()
        self.assertEqual([c["name"] for c in session], ["sid"])
        again.close(graceful=True)
        third = Browser(self.binary(), profile, extra_args=extra)
        self.addCleanup(third.close)
        third.after_start = lambda: third.restore_cookies(session)
        third.open(base + "/two")
        self.assertIn("sid=s1", third._eval("document.cookie"), "the session sign-in is back")

    def test_a_browser_desk_its_page_is_the_screen(self):
        # Desks plan D2 in a real browser: no display; the page is the desk's screen, mouse and keyboard, and live view.
        srv = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        base = "http://127.0.0.1:%d" % srv.server_address[1]
        tmp = __import__("tempfile").mkdtemp(prefix="ov-bdesk-")
        self.addCleanup(lambda: shutil.rmtree(tmp, ignore_errors=True))
        extra = ["--no-sandbox"] if os.environ.get("CI") else []
        out = Out()
        plugin = Computer(platform=sys.platform)
        plugin.browser_factory = lambda binary, profile, headless, env=None: Browser(binary, profile, headless, env=env, extra_args=extra)
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        # Level full: the test page is on 127.0.0.1, which only full may open.
        rt.dispatch({"op": "hello", "config": {"level": "full", "roots": [tmp], "notify": False, "desk_dir": os.path.join(tmp, "desks"),
                                                "browser_profile": os.path.join(tmp, "profile")}})
        self.addCleanup(plugin.stop)
        n = [0]

        def cmd(kind, value):
            n[0] += 1
            rt.dispatch({"op": "command", "id": "b%d" % n[0], "kind": kind, "value": dict(value, desk="desk-t"), "deadline_ms": 60000})
            cid = "b%d" % n[0]
            r = out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"), timeout=120)   # the browser gets STARTUP_S (90 s) for a first start
            self.assertEqual(r["op"], "ack", r)
            return r["data"]
        self.assertEqual(cmd("desk", {"action": "start", "kind": "browser", "width": 1000, "height": 600})["kind"], "browser")
        cmd("browser", {"action": "open", "url": base + "/app"})
        shot = cmd("screen", {"max_width": 500})
        self.assertEqual((shot["format"], shot["width"]), ("jpeg", 500), "a picture of the 1000-wide page, at most 500 wide")
        b = plugin.desk_browsers["desk-t"]
        self.assertEqual(b.viewport(), (1000, 600), "the page is the desk's size")
        # Click the button where it is in the 500-wide picture: the page's own click, with what it changed.
        r = b._eval("(() => { const r = document.getElementById('go').getBoundingClientRect(); return [r.x + r.width / 2, r.y + r.height / 2]; })()")
        x, y = round(r[0] * shot["width"] / 1000), round(r[1] * shot["height"] / 600)
        clicked = cmd("input", {"action": "click", "x": x, "y": y, "width": shot["width"], "height": shot["height"]})
        from openvibe_computer.fence import parse_fenced
        self.assertEqual([parse_fenced(x) for x in clicked["receipt"]["appeared"]], ["Row added"], clicked)
        # Type into the field it focused, select all, delete.
        b._eval("document.querySelector('input[type=email]').focus()")
        cmd("input", {"action": "type", "text": "a@b.co"})
        self.assertEqual(b._eval("document.querySelector('input[type=email]').value"), "a@b.co")
        cmd("input", {"action": "key", "keys": "ctrl+a"})
        cmd("input", {"action": "key", "keys": "BackSpace"})
        self.assertEqual(b._eval("document.querySelector('input[type=email]').value"), "")
        cmd("input", {"action": "scroll", "dy": 2})
        # A frame of the live view: a JPEG from the browser itself.
        frame = os.path.join(tmp, "frame.jpg")
        plugin._stream_frame(("page", None), frame, desk="desk-t")
        with open(frame, "rb") as f:
            self.assertEqual(f.read(2), b"\xff\xd8")
        cmd("desk", {"action": "stop"})
        self.assertFalse(b.alive())



@unittest.skipUnless(find_headless_shell(shutil.which, os.environ.get("OPENVIBE_HEADLESS_SHELL")),
                     "no chrome-headless-shell here (OPENVIBE_HEADLESS_SHELL names one)")
class RealHeadlessShellTest(RealBrowserTest):
    """Every real browser test again on chrome-headless-shell (Link v0.69: browser desks run it where it is installed);
    CI downloads Chrome for Testing's and names it."""
    def binary(self):
        return find_headless_shell(shutil.which, os.environ.get("OPENVIBE_HEADLESS_SHELL"))

    def test_it_takes_no_headless_flag(self):
        self.assertTrue(is_headless_shell(self.binary()))
        self.assertFalse(is_headless_shell(find_binary(shutil.which, sys.platform) or "/usr/bin/google-chrome"))


if __name__ == "__main__":
    unittest.main()
