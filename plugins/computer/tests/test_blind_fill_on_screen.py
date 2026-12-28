"""A saved sign-in (blind_fill) is filled only into fields a person could see: on the screen once scrolled to, at
least 8 px, not clipped away, not faded out and not under another element, a cover a click passes through too (plan
new 5). Run in a real Chromium-family browser, because what a person sees is the browser's layout."""
import http.server
import json
import os
import re
import shutil
import socketserver
import sys
import tempfile
import threading
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer.browser import BLIND_FILL_JS, Browser, find_binary, find_headless_shell  # noqa: E402

FORM = (b"<form action='/done'><input id=user name=user autocomplete=username>"
        b"<input id=pw name=pw type=password autocomplete=current-password><button id=go>Sign in</button></form>")
# A field a person could not see, each way: kept off the screen, a few pixels big, clipped by a small box around it,
# clipped to nothing (the screen-reader pattern and clip-path), under a cover, faded out.
HIDDEN = {
    "off_screen": b"<div style='position:absolute;left:-9999px;top:0'>%s</div>",
    "tiny": b"<div class=t>%s</div><style>.t input{width:3px;height:3px;padding:0;border:0}</style>",
    "clipped": b"<div style='overflow:hidden;width:4px;height:4px'>%s</div>",
    "screen_reader": b"<div style='position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0)'>%s</div>",
    "clip_path": b"<div style='clip-path:inset(50%%)'>%s</div>",
    "covered": b"<div style='position:relative'>%s<div style='position:absolute;inset:0;background:white'></div></div>",
    "faded": b"<div style='opacity:0'>%s</div>",
    # A cover a click passes through still hides what is under it, drawn by an element or by its ::after, and so does
    # an opaque label for the field itself.
    "covered_click_through": b"<div style='position:relative'>%s<div style='position:absolute;inset:0;background:white;"
                             b"pointer-events:none'></div></div>",
    "covered_by_after": b"<style>.a{position:relative}.a::after{content:'';position:absolute;inset:0;background:white;"
                        b"pointer-events:none}</style><div class=a>%s</div>",
    "covered_inline_important": b"<div style='position:relative'>%s<div style='position:absolute;inset:0;background:white;"
                                b"pointer-events:none !important'></div></div>",
    "covered_by_own_label": b"<style>.w{position:relative;display:inline-block}.w label{position:absolute;inset:0;"
                            b"background:white}</style>%s",
    # Faded out another way: a filter, opacity that adds up, an opacity:0 inside a shadow root it is shown in (open
    # and closed), a cover inside a closed shadow root.
    "filter_faded": b"<div style='filter:opacity(0)'>%s</div>",
    "faded_twice": b"<div style='opacity:.3'><div style='opacity:.3'>%s</div></div>",
    "faded_in_shadow": b"<div><template shadowrootmode=open><div style='opacity:0'><slot></slot></div></template>%s</div>",
    "faded_in_closed_shadow": b"<div><template shadowrootmode=closed><div style='opacity:0'><slot></slot></div>"
                              b"</template>%s</div>",
    "covered_in_closed_shadow": b"<div><template shadowrootmode=closed><div style='position:relative'><slot></slot>"
                                b"<div style='position:absolute;inset:0;background:white;pointer-events:none'></div></div>"
                                b"</template>%s</div>",
    "turned_off": b"<fieldset disabled>%s</fieldset>",
}
PAGES = {
    "/plain": b"<!doctype html><title>Plain</title>" + FORM,
    # Below the fold: a person scrolls to it, so the fill does too.
    "/below": b"<!doctype html><title>Below</title><div style='height:3000px'>Welcome</div>" + FORM,
    # A label drawn over the field's middle (a floating label) is the field's own.
    "/label": b"<!doctype html><title>Label</title><style>.f{position:relative}.f label{position:absolute;left:4px;top:2px}"
              b"input{width:240px;height:32px}</style><form><div class=f><input id=user name=user autocomplete=username>"
              b"<label for=user>Email or phone number</label></div><div class=f><input id=pw type=password>"
              b"<label for=pw>Password of your account</label></div></form>",
    # A floating label a click passes through, the box drawn around the field by a fieldset (as design systems do), and
    # a toast area over the whole page that holds nothing: the field still shows.
    "/kit": b"<!doctype html><title>Kit</title><style>.f{position:relative;margin:16px}.f input{width:260px;height:40px;"
            b"border:0;background:transparent}.f fieldset{position:absolute;inset:-5px 0 0;margin:0;border:1px solid #888;"
            b"pointer-events:none}.f span{position:absolute;left:12px;top:12px;pointer-events:none}</style>"
            b"<div style='position:fixed;inset:16px;z-index:9;pointer-events:none'></div><form><div class=f>"
            b"<input id=user name=user autocomplete=username><fieldset></fieldset><span>Email</span></div><div class=f>"
            b"<input id=pw type=password><fieldset></fieldset><span>Password</span></div></form>",
    # A submit button whose words are in an element of its own: the button is pressed, its words do not cover it.
    "/button": b"<!doctype html><title>Button</title><form action='/done'><input id=user name=user autocomplete=username>"
               b"<input id=pw name=pw type=password><button type=submit name=via value=button style='padding:0'>"
               b"<span style='display:block;padding:6px 12px;background:#06c;color:white'>Sign in</span></button></form>",
    # A code is asked for but the page shows no code field: nothing at all is filled.
    "/code_hidden": b"<!doctype html><title>Code</title><form><input id=user name=user autocomplete=username>"
                    b"<input id=pw type=password><input id=otp name=otp autocomplete=one-time-code style='opacity:0'></form>",
    "/code": b"<!doctype html><title>Code</title><form><input id=user name=user autocomplete=username>"
             b"<input id=pw type=password><input id=otp name=otp autocomplete=one-time-code></form>",
}
DECOY = (b"<input id=duser name=duser autocomplete=username><input id=dpw name=dpw type=password>")


def own_label(html):
    """Each field with a label for it laid over it (covered_by_own_label)."""
    return re.sub(rb"(<input id=(\w+)[^>]*>)", rb"<span class=w>\1<label for=\2></label></span>", html)


for _name, _wrap in HIDDEN.items():
    _dress = own_label if _name == "covered_by_own_label" else (lambda html: html)
    PAGES["/only_" + _name] = b"<!doctype html><title>Only</title>" + _wrap % _dress(FORM)
    PAGES["/decoy_" + _name] = b"<!doctype html><title>Decoy</title>" + _wrap % _dress(DECOY) + FORM

READ = "JSON.stringify([...document.querySelectorAll('input')].map((e) => [e.id, e.value]))"


class Pages(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = PAGES.get(self.path.split("?")[0], b"<!doctype html><title>Done</title>")
        self.send_response(200)
        self.send_header("Content-Type", "text/html")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


@unittest.skipUnless(find_binary(shutil.which, sys.platform), "no Chromium-family browser on this machine")
class BlindFillOnScreenTest(unittest.TestCase):
    def binary(self):
        return find_binary(shutil.which, sys.platform)

    @classmethod
    def setUpClass(cls):
        cls.srv = socketserver.TCPServer(("127.0.0.1", 0), Pages)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        cls.base = "http://127.0.0.1:%d" % cls.srv.server_address[1]

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()
        cls.srv.server_close()

    def setUp(self):
        profile = tempfile.mkdtemp(prefix="ov-blind-fill-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        # CI runners refuse the user namespaces Chrome's sandbox needs; a person's machine does not.
        self.b = Browser(self.binary(), profile, extra_args=["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(self.b.close)

    def fill(self, path, submit=False, code=""):
        """Open the page and run the blind fill's own script there, as blind_fill runs it after its checks (this page is
        plain HTTP, which blind_fill itself refuses before any script): in a world of its own, handed the page's closed
        shadow roots. Answers the script's outcome and each input's value."""
        self.b.open(self.base + path)
        script = BLIND_FILL_JS % (json.dumps(self.base), json.dumps("alice"), json.dumps("saved-words"), json.dumps(code),
                                  "true" if submit else "false")
        out = self.b._fill_page(self.b._mark(), script)
        return out, dict(json.loads(self.b._eval(READ)))

    def test_a_field_a_person_can_see_is_filled(self):
        for path in ("/plain", "/below", "/label", "/kit"):
            with self.subTest(path):
                out, values = self.fill(path)
                self.assertEqual(out, {"ok": True})
                self.assertEqual((values["user"], values["pw"]), ("alice", "saved-words"))

    def test_a_field_a_person_cannot_see_is_never_filled(self):
        for name in HIDDEN:
            with self.subTest(name):
                out, values = self.fill("/only_" + name)
                self.assertEqual(out, {"ok": False, "reason": "no_fields"})
                self.assertEqual(set(values.values()), {""}, "nothing was filled")

    def test_the_sign_in_goes_to_the_shown_fields_past_unseen_ones(self):
        for name in HIDDEN:
            with self.subTest(name):
                out, values = self.fill("/decoy_" + name)
                self.assertEqual(out, {"ok": True})
                self.assertEqual(values, {"duser": "", "dpw": "", "user": "alice", "pw": "saved-words"})

    def test_a_code_with_no_code_field_shown_fills_nothing(self):
        out, values = self.fill("/code_hidden", code="123456")
        self.assertEqual(out, {"ok": False, "reason": "no_fields"})
        self.assertEqual(set(values.values()), {""}, "nothing was filled")
        out, values = self.fill("/code", code="123456")
        self.assertEqual(out, {"ok": True})
        self.assertEqual(values, {"user": "alice", "pw": "saved-words", "otp": "123456"})

    def test_the_check_leaves_the_page_as_it_was(self):
        self.fill("/plain")
        self.assertEqual(self.b._eval("document.adoptedStyleSheets.length + ':' + getComputedStyle(document.body).pointerEvents"
                                      " + ':' + document.querySelectorAll('[style]').length"), "0:auto:0")

    def test_a_submit_after_the_fill_still_signs_in(self):
        out, _ = self.fill("/below", submit=True)
        self.assertEqual(out, {"ok": True})
        self.b._settle()
        self.assertIn("/done?user=alice", self.b._eval("location.href"))
        out, _ = self.fill("/button", submit=True)
        self.assertEqual(out, {"ok": True})
        self.b._settle()
        self.assertIn("&via=button", self.b._eval("location.href"), "pressed with its own button")


@unittest.skipUnless(find_headless_shell(shutil.which, os.environ.get("OPENVIBE_HEADLESS_SHELL")),
                     "no chrome-headless-shell here (OPENVIBE_HEADLESS_SHELL names one)")
class BlindFillOnScreenHeadlessShellTest(BlindFillOnScreenTest):
    def binary(self):
        return find_headless_shell(shutil.which, os.environ.get("OPENVIBE_HEADLESS_SHELL"))


if __name__ == "__main__":
    unittest.main()
