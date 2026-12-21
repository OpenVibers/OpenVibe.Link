"""Item 97 (II.7): the private owner snapshot primitive carries cookies, localStorage and sessionStorage
without browsing on import. The legacy Browser command does not enable that private session route.
Old exports remain accepted and a non-HTTP(S) storage origin is refused.
"""
import json
import os
import shutil
import sys
import threading
import tempfile
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer.browser import Browser, BrowserError, PROFILE_MAX_BYTES, find_binary, profile_bytes  # noqa: E402


def fake_browser(state):
    b = Browser("unused", "/unused")
    b._need = lambda: None

    def call(method, params=None, **kw):
        params = params or {}
        if method == "Storage.getCookies":
            return {"cookies": state["cookies"]}
        if method == "Storage.setCookies":
            state["cookies"].extend(params["cookies"])
        if method == "Page.getFrameTree":
            return {"frameTree": {"frame": {"securityOrigin": "https://a.example"}}}
        if method == "DOMStorage.getDOMStorageItems":
            store = state["local"] if params["storageId"]["isLocalStorage"] else state["session"]
            return {"entries": store.get(params["storageId"]["securityOrigin"], [])}
        if method == "DOMStorage.setDOMStorageItem":
            store = state["local"] if params["storageId"]["isLocalStorage"] else state["session"]
            store.setdefault(params["storageId"]["securityOrigin"], []).append([params["key"], params["value"]])
        return {}

    b.call = call
    return b


class ProfileStoresTest(unittest.TestCase):
    def test_session_storage_round_trips_with_local_storage(self):
        state = {
            "cookies": [{"name": "login", "value": "fixture-a", "domain": ".a.example", "path": "/"}],
            "local": {"https://a.example": [["theme", "dark"]]},
            "session": {"https://a.example": [["tab-token", "s-1"], ["draft", "hello"]]},
        }
        saved = fake_browser(state).profile_export(owner_profile=True)
        self.assertEqual(saved["session_origins"],
                         [{"origin": "https://a.example", "entries": [["tab-token", "s-1"], ["draft", "hello"]]}])
        restarted = {"cookies": [], "local": {}, "session": {}}
        fake_browser(restarted).profile_import(saved, owner_profile=True)
        self.assertEqual(restarted, state, "cookies, localStorage and sessionStorage all survive the move")

    def test_an_old_export_without_session_stores_still_imports(self):
        old = {"cookies": [{"name": "login", "value": "fixture-a", "domain": ".a.example", "path": "/"}],
               "origins": [{"origin": "https://a.example", "entries": [["theme", "dark"]]}]}
        restarted = {"cookies": [], "local": {}, "session": {}}
        fake_browser(restarted).profile_import(old)
        self.assertEqual(restarted["local"], {"https://a.example": [["theme", "dark"]]})
        self.assertEqual(restarted["session"], {}, "nothing invented where the old export saved nothing")

    def test_a_non_http_origin_in_session_stores_is_refused(self):
        bad = {"cookies": [], "origins": [],
               "session_origins": [{"origin": "file:///etc", "entries": [["k", "v"]]}]}
        with self.assertRaises(BrowserError):
            fake_browser({"cookies": [], "local": {}, "session": {}}).profile_import(bad, owner_profile=True)

    def test_legacy_profile_commands_have_no_owner_session_lane(self):
        a = "https://a.example"
        b = "https://b.example"
        state = {"cookies": [], "local": {a: [["theme", "dark"]], b: [["color", "red"]]},
                 "session": {a: [["draft", "local fixture"]]}}
        browser = fake_browser(state)
        browser._note_origin(b + "/")
        export = browser.profile_export()
        self.assertEqual(export, {"cookies": [], "origins": [{"origin": a, "entries": [["theme", "dark"]]}]})
        private = browser.profile_export(owner_profile=True)
        self.assertEqual([row["origin"] for row in private["origins"]], [a, b])
        self.assertEqual(private["session_origins"][0]["entries"], [["draft", "local fixture"]])
        empty = {"cookies": [], "local": {}, "session": {}}
        with self.assertRaisesRegex(BrowserError, "private transport"):
            fake_browser(empty).profile_import(private)
        self.assertEqual(empty, {"cookies": [], "local": {}, "session": {}},
                         "an unsupported private snapshot fails before the legacy command writes anything")

    def test_unacknowledged_initializer_closes_the_dedicated_browser(self):
        a = "https://a.example"
        browser = fake_browser({"cookies": [], "local": {}, "session": {}})
        browser._owner_profile_pending[a] = {"localStorage": [["theme", "fixture"]]}
        closed = []
        browser.close = lambda: closed.append(True)
        with self.assertRaisesRegex(BrowserError, "could not stage"):
            browser._stage_owner_profile_open(a)
        self.assertEqual(closed, [True])

    def test_export_distinguishes_empty_from_unavailable_browser_results(self):
        a = "https://a.example"
        frame = {"frame": {"securityOrigin": a}}
        for owner_profile in (False, True):
            for method, replies in {
                "Storage.getCookies": (None, {}, {"cookies": None}, {"cookies": {}},
                                       {"cookies": [{"name": "theme", "domain": "a.example"}]}),
                "Page.getFrameTree": (None, {}, {"frameTree": None}, {"frameTree": {}},
                                      {"frameTree": {"frame": {}}},
                                      {"frameTree": {"frame": {"securityOrigin": "https://"}}},
                                      {"frameTree": {**frame, "childFrames": None}},
                                      {"frameTree": {**frame, "childFrames": [frame, {}]}}),
            }.items():
                for reply in replies:
                    with self.subTest(owner_profile=owner_profile, method=method, reply=reply):
                        state = {"cookies": [], "local": {a: [["theme", "paper"]]}, "session": {}}
                        browser = fake_browser(state)
                        base_call = browser.call
                        browser.call = lambda step, params=None, **kw: (
                            reply if step == method else base_call(step, params, **kw))
                        with self.assertRaises(BrowserError) as raised:
                            browser.profile_export(owner_profile=owner_profile)
                        self.assertEqual(raised.exception.code, "hardware")
                        self.assertFalse(browser.storage_origins, "not even a partial tree is kept")
                        browser.call = base_call
                        actual = browser.profile_export(owner_profile=owner_profile)
                        self.assertEqual(actual["cookies"], [])
                        self.assertEqual(actual["origins"], [{"origin": a, "entries": [["theme", "paper"]]}])
                        if owner_profile:
                            self.assertEqual(actual["session_origins"], [{"origin": a, "entries": []}])

        browser = fake_browser({"cookies": [], "local": {}, "session": {}})
        base_call = browser.call
        browser.call = lambda method, params=None, **kw: (
            {"frameTree": {"frame": {"securityOrigin": "://"}, "childFrames": []}}
            if method == "Page.getFrameTree" else base_call(method, params, **kw))
        self.assertEqual(browser.profile_export(), {"cookies": [], "origins": []})

    def test_import_validates_the_whole_snapshot_before_a_browser_write(self):
        a = "https://a.example"
        valid_cookie = {"name": "appearance", "value": "compact", "domain": "a.example", "path": "/",
                        "secure": True, "httpOnly": False, "sameSite": "Lax", "sourcePort": 443,
                        "partitionKey": {"topLevelSite": a, "hasCrossSiteAncestor": False}}
        valid_row = {"origin": a, "entries": [["theme", "paper"]]}
        good = {"cookies": [valid_cookie], "origins": [valid_row]}
        invalid = [
            {},
            {"cookies": []},
            {"origins": []},
            {**good, "cookies": None},
            {**good, "cookies": {}},
            {**good, "origins": None},
            {**good, "origins": {}},
            {**good, "origins": [valid_row, {"origin": "https://b.example"}]},
            {**good, "origins": [valid_row, {"origin": "https://b.example", "entries": [["broken"]]}]},
            {**good, "cookies": [valid_cookie, {"name": "layout", "domain": "b.example"}]},
            {**good, "cookies": [valid_cookie, {**valid_cookie, "secure": "true"}]},
            {**good, "cookies": [valid_cookie, {**valid_cookie, "sameSite": "Unknown"}]},
            {**good, "cookies": [valid_cookie, {**valid_cookie, "sourcePort": False}]},
            {**good, "cookies": [valid_cookie, {**valid_cookie, "partitionKey": {"topLevelSite": a}}]},
        ]
        for owner_profile in (False, True):
            candidates = invalid + ([{**good, "session_origins": [valid_row, {"origin": "https://b.example"}]}]
                                    if owner_profile else [{**good, "session_origins": ""}])
            for snapshot in candidates:
                with self.subTest(owner_profile=owner_profile, snapshot=snapshot):
                    state = {"cookies": [], "local": {}, "session": {}}
                    browser = fake_browser(state)
                    calls, base_call = [], browser.call
                    def call(method, params=None, **kw):
                        calls.append(method)
                        return base_call(method, params, **kw)
                    browser.call = call
                    browser._owner_profile_pending[a] = {"sessionStorage": [["scratch", "fixture"]]}
                    with self.assertRaises(BrowserError) as raised:
                        browser.profile_import(snapshot, owner_profile=owner_profile)
                    self.assertEqual(raised.exception.code, "bad_value")
                    self.assertNotIn("Storage.setCookies", calls)
                    self.assertNotIn("DOMStorage.setDOMStorageItem", calls)
                    self.assertEqual(state, {"cookies": [], "local": {}, "session": {}})
                    self.assertEqual(browser._owner_profile_pending[a], {"sessionStorage": [["scratch", "fixture"]]})
                    self.assertEqual(browser.profile_import(good, owner_profile=owner_profile), {"done": True})
                    self.assertEqual(state["cookies"], [valid_cookie])
                    self.assertEqual(state["local"], {a: [["theme", "paper"]]})
                    self.assertEqual(state["session"], {})

    def test_import_refuses_duplicate_canonical_origins_in_each_store_only(self):
        a = "https://a.example"
        first = {"origin": a, "entries": [["theme", "paper"]]}
        for field, owner_profile in (("origins", False), ("origins", True), ("session_origins", True)):
            for alias in (a, "HTTPS://A.EXAMPLE:443/"):
                for entries in ([], [["pane", "wide"]]):
                    with self.subTest(field=field, alias=alias, entries=entries, owner_profile=owner_profile):
                        state = {"cookies": [], "local": {}, "session": {}}
                        browser = fake_browser(state)
                        snapshot = {"cookies": [{"name": "appearance", "value": "", "domain": "a.example"}],
                                    "origins": [first],
                                    field: [first, {"origin": alias, "entries": entries}]}
                        with self.assertRaises(BrowserError) as raised:
                            browser.profile_import(snapshot, owner_profile=owner_profile)
                        self.assertEqual(raised.exception.code, "bad_value")
                        self.assertEqual(state, {"cookies": [], "local": {}, "session": {}})

        state = {"cookies": [], "local": {}, "session": {}}
        browser = fake_browser(state)
        self.assertEqual(browser.profile_import({"cookies": [], "origins": []}), {"done": True})
        profile = {"cookies": [], "origins": [first],
                   "session_origins": [{"origin": "HTTPS://A.EXAMPLE:443/", "entries": [["tab", "open"]]}]}
        self.assertEqual(browser.profile_import(profile, owner_profile=True), {"done": True})
        self.assertEqual(state["local"], {a: [["theme", "paper"]]})
        self.assertEqual(state["session"], {a: [["tab", "open"]]})

    def test_core_limit_and_optional_fields(self):
        serial = lambda value: len(json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode())
        a = "https://a.example"
        for n in (46975, 46995, 46999, 47000, 47001):
            for draft, rejected in (("", False), ("x" * 250, False), ("", True), ("x" * 250, True)):
                with self.subTest(core=n, draft=bool(draft), report=rejected):
                    entries = [["label", "😀東"]]
                    core = {"cookies": [], "origins": [{"origin": a, "entries": entries}]}
                    entries[0][1] += "x" * (n - serial(core))
                    self.assertEqual(serial(core), n)
                    browser = fake_browser({"cookies": [], "local": {a: entries},
                                            "session": {a: [["draft", draft]]} if draft else {}})
                    if rejected:
                        orig = browser.call
                        def call(method, params=None, **kw):
                            if method == "DOMStorage.getDOMStorageItems" and params["storageId"]["securityOrigin"] != a:
                                raise BrowserError("bad_value", "fixture origin unavailable")
                            return orig(method, params, **kw)
                        browser.call = call
                        browser._note_origin("https://omitted-long-fixture-name.example/")
                    if n > PROFILE_MAX_BYTES:
                        with self.assertRaisesRegex(BrowserError, "exceed"):
                            browser.profile_export(owner_profile=True)
                        continue
                    saved = browser.profile_export(owner_profile=True)
                    self.assertEqual(saved["origins"], core["origins"])
                    self.assertEqual(saved["cookies"], [])
                    self.assertLessEqual(profile_bytes(saved), PROFILE_MAX_BYTES)
                    self.assertEqual(profile_bytes(saved), serial(saved))
                    self.assertFalse(any(item["entries"] for item in saved.get("session_origins", [])))
                    imported = fake_browser({"cookies": [], "local": {}, "session": {}}).profile_import(saved, owner_profile=True)
                    self.assertEqual(imported, {"done": True})
        self.assertEqual(profile_bytes({"surrogate": "\ud800"}), len(b'{"surrogate":"\\ud800"}'))


CHROMIUM = find_binary(shutil.which, sys.platform)


@unittest.skipUnless(CHROMIUM, "no Chromium-family browser on this machine")
class RealOwnerProfileTest(unittest.TestCase):
    def test_cold_open_is_explicit_exact_and_precedes_page_code(self):
        requests, redirects = [], {}

        class Page(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_GET(self):
                requests.append((self.server.server_port, self.path))
                if self.path == "/redirect":
                    self.send_response(302)
                    self.send_header("Location", redirects["target"])
                    self.end_headers()
                    return
                content = b"""<!doctype html><title>Policy fixture</title><script>
                  window.firstStorage = [localStorage.getItem('fixture'), sessionStorage.getItem('draft'),
                    typeof window.__ovRestoredProfileAreas];
                </script>"""
                self.send_response(200)
                self.send_header("Content-Type", "text/html; charset=utf-8")
                self.send_header("Content-Length", str(len(content)))
                self.end_headers()
                self.wfile.write(content)

        def origin():
            server = ThreadingHTTPServer(("127.0.0.1", 0), Page)
            self.addCleanup(server.server_close)
            self.addCleanup(server.shutdown)
            threading.Thread(target=server.serve_forever, daemon=True).start()
            return "http://127.0.0.1:%d" % server.server_port

        a, b = origin(), origin()
        redirects["target"] = b + "/landing"
        with tempfile.TemporaryDirectory(prefix="ov-owner-profile-fixture-") as scratch:
            args = (["--no-sandbox"] if os.environ.get("CI") else []) + [
                "--no-proxy-server", "--host-resolver-rules=MAP * ~NOTFOUND,EXCLUDE 127.0.0.1"]
            original = Browser(CHROMIUM, os.path.join(scratch, "old-desk"), extra_args=args)
            fresh = Browser(CHROMIUM, os.path.join(scratch,"new-desk"), extra_args=args)
            try:
                original.open(a)
                original._eval("localStorage.setItem('fixture','red'); sessionStorage.setItem('draft','old draft'); "
                               "document.cookie='fixture_ui=compact;path=/';")
                saved = original.profile_export(owner_profile=True)
                self.assertEqual(saved["session_origins"], [{"origin": a, "entries": [["draft", "old draft"]]}])
                original.close()
                fresh.start()
                before = list(requests)
                partial = fresh.profile_import(saved, owner_profile=True)
                self.assertEqual(partial, {"done": False, "pending_origins": [a]})
                self.assertEqual(fresh._eval("location.href"), "about:blank")
                self.assertEqual(requests, before, "import must not visit any saved site")
                self.assertIn(saved["session_origins"][0], fresh.profile_export(owner_profile=True)["session_origins"])
                fresh.open(b)
                self.assertEqual(fresh._eval("window.firstStorage"), [None, None, "undefined"])
                fresh.open(a + "/redirect")
                self.assertEqual(fresh._eval("location.origin"), b)
                self.assertEqual(fresh._eval("window.firstStorage"), [None, None, "undefined"])
                self.assertIn(saved["session_origins"][0], fresh.profile_export(owner_profile=True)["session_origins"])
                fresh.open(a)
                self.assertEqual(fresh._eval("window.firstStorage"), ["red", "old draft", "undefined"])
                self.assertEqual(fresh._eval("document.cookie"), "fixture_ui=compact")
                fresh._eval("localStorage.removeItem('fixture'); sessionStorage.removeItem('draft');")
                fresh.open(a)
                self.assertEqual(fresh._eval("window.firstStorage"), [None, None, "undefined"],
                                 "reload must not re-arm the one-open initializer")
                self.assertEqual(fresh.profile_import(saved, owner_profile=True), {"done": True})
                self.assertEqual(fresh._eval("[localStorage.getItem('fixture'),sessionStorage.getItem('draft')]"),
                                 ["red", "old draft"])
                self.assertEqual(fresh.profile_sign_out("127.0.0.1", owner_profile=True), {"done": True})
                self.assertEqual(fresh._eval("[localStorage.getItem('fixture'),sessionStorage.getItem('draft'),document.cookie]"),
                                 [None, None, ""])
                fresh.open(b)
                self.assertEqual(fresh.profile_import(saved, owner_profile=True), partial)
                self.assertEqual(fresh.profile_sign_out("127.0.0.1", owner_profile=True), {"done": True})
                fresh.open(a)
                self.assertEqual(fresh._eval("window.firstStorage"), [None, None, "undefined"],
                                 "sign-out before first matching navigation discards the pending state")
            finally:
                original.close()
                fresh.close()


if __name__ == "__main__":
    unittest.main()
