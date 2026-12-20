"""Item 97 (II.7): a kept profile that moves (export/import over the private Run transport) carries the
browser state a sign-in can live in — cookies, localStorage AND sessionStorage. Session storage used to be
dropped silently on every move. Old exports without the new key still import (their session stores simply
were not saved), and an origin that is not http(s) is refused on the way in, as before.
"""
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer.browser import Browser, BrowserError  # noqa: E402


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
        saved = fake_browser(state).profile_export()
        self.assertEqual(saved["session_origins"],
                         [{"origin": "https://a.example", "entries": [["tab-token", "s-1"], ["draft", "hello"]]}])
        restarted = {"cookies": [], "local": {}, "session": {}}
        fake_browser(restarted).profile_import(saved)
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
            fake_browser({"cookies": [], "local": {}, "session": {}}).profile_import(bad)


if __name__ == "__main__":
    unittest.main()
