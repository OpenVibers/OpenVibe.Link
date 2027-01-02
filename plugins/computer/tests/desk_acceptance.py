"""A desk shows a real page, and a read, a click and typing on it all work (plan item 170, the acceptance check).

The 12-13 checks of Computer's live view had a picture with a width and a height that stayed white, a page that never
opened, and a Stop that went back home. None of that is a desk that works. This check opens a page of its own on a
browser desk, through the plugin's own commands, and writes one link.desk-page-acceptance@1 record:

* opened: the page opened on the desk (its address, and its words with this run's own word);
* painted: the desk's picture shows the page: not one colour, and the page's green band is where the page draws it;
* read: the page's text, fenced, holds this run's word;
* click: a click aimed at the page's button in the picture (with the picture's seq and size) pressed it once, and
  the next picture is a newer one;
* type: a click on the field and typed words reach it exactly, and the next picture is a newer one.

Each check is passed, failed (the machine answered, and it was not right) or unknown (nothing confirmed it). A size
alone is never painted, a picture without a frame is unknown, and the record passes only when all five pass.

machine is what the agent drives: command(kind, value) answers the ack's data, or raises Refused on a nack.
Run on this machine (a Chromium-family browser and Pillow needed): python3 plugins/computer/tests/desk_acceptance.py
"""
import base64
import http.server
import io
import json
import os
import secrets
import sys
import threading

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path[:0] = [p for p in (HERE, os.path.dirname(HERE), os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
                if p not in sys.path]

from openvibe_computer.fence import parse_fenced  # noqa: E402

SCHEMA = "link.desk-page-acceptance@1"
CHECKS = ("opened", "painted", "read", "click", "type")
DESK = "desk-check"
BAND = (0x1a, 0x7f, 0x37)   # the page's band, across the top 120 px
BAND_Y = 60                 # the band's middle, in the desk's pixels
BUTTON = (200, 240)         # the button's middle
FIELD = (280, 370)          # the field's middle
TOLERANCE = 40              # JPEG noise stays well inside this


class Refused(Exception):
    def __init__(self, code, message=""):
        super().__init__("%s: %s" % (code, message))
        self.code = code


def page(word):
    """The page: a green band, the run's word, a button that counts its presses and a field that echoes itself."""
    return ("<!doctype html><title>OpenVibe desk check</title>"
            "<style>body{margin:0;background:#fff;font:24px sans-serif}"
            "#band{position:absolute;left:0;top:0;width:100%%;height:120px;background:#1a7f37}"
            "#go{position:absolute;left:80px;top:200px;width:240px;height:80px}"
            "#f{position:absolute;left:80px;top:340px;width:400px;height:60px;font-size:24px}"
            "#w{position:absolute;left:80px;top:420px}#log{position:absolute;left:80px;top:480px}</style>"
            "<div id=band></div><button id=go>Press</button><input id=f aria-label=Words>"
            "<p id=w>Word %s</p><p id=log></p>"
            "<script>let n = 0; go.onclick = () => { n++; log.textContent = 'Pressed ' + n; };"
            "f.oninput = () => { log.textContent = 'Typed: ' + f.value; };</script>" % word).encode()


def serve(body):
    """A page server on 127.0.0.1 that answers body at every path. Answers (url, close)."""
    class Page(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            self.send_response(200)
            self.send_header("Content-Type", "text/html")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *a):
            pass
    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Page)
    threading.Thread(target=srv.serve_forever, daemon=True).start()

    def close():
        srv.shutdown()
        srv.server_close()
    return "http://127.0.0.1:%d/check" % srv.server_address[1], close


def _check(result, why, **extra):
    return dict(extra, result=result, why=why)


def _not_done(err, what):
    """A refusal is a failure; no answer confirmed nothing, so it is unknown, never failed or passed."""
    return _check("unknown" if err.startswith("no answer") else "failed", what + " " + err)


def _text(answer):
    """The page's words inside a valid fence, or None."""
    return parse_fenced((answer or {}).get("text")) if isinstance(answer, dict) else None


def _band_seen(shot, desk_size):
    """True when the page's band is on the picture, False when it is not, None when it cannot be told (no Pillow)."""
    try:
        from PIL import Image
    except ImportError:
        return None
    try:
        im = Image.open(io.BytesIO(base64.b64decode(shot["content_b64"]))).convert("RGB")
    except Exception:  # noqa: BLE001 - a picture that does not decode shows nothing
        return False
    x, y = im.width // 2, BAND_Y * im.height // desk_size[1]
    mean = im.crop((x - 4, max(0, y - 4), x + 5, y + 5)).resize((1, 1), Image.BOX).getpixel((0, 0))
    return all(abs(m - c) <= TOLERANCE for m, c in zip(mean, BAND))


def _painted(shot, desk_size, err=None):
    if err:
        return _not_done(err, "the picture was")
    if not isinstance(shot, dict) or not shot.get("content_b64") or not shot.get("width") or not shot.get("height"):
        return _check("failed", "the desk gave no picture")
    frame = shot.get("frame")
    if not isinstance(frame, dict) or not isinstance(frame.get("seq"), int):
        return _check("unknown", "the picture carries no frame: an older Link, or a picture of a desk that ended")
    if frame.get("blank") is True:
        return _check("failed", "the picture is one colour: a size, not a page", seq=frame["seq"])
    seen = _band_seen(shot, desk_size)
    if seen is None:
        return _check("unknown", "without Pillow the picture cannot be looked at", seq=frame["seq"])
    if not seen:
        return _check("failed", "the page's band is not on the picture", seq=frame["seq"])
    return _check("passed", "the picture shows the page", seq=frame["seq"])


def _newer(after, before):
    """Whether the picture after an action is a newer one than the picture it was aimed at: a check of its own."""
    frame = after.get("frame") if isinstance(after, dict) else None
    if not isinstance(frame, dict) or not isinstance(frame.get("seq"), int):
        return "unknown", "the picture after it carries no frame"
    if frame["seq"] > before:   # changed may be false: another viewer may have seen this picture first
        return "passed", None
    return "failed", "the picture did not change after it: the view would still show the old page"


def run(machine, url, word, max_width=640):
    """Start a browser desk, check the page at url (page(word) served there), stop the desk. Answers the record."""
    checks = {name: _check("unknown", "not run: the page did not open") for name in CHECKS}
    record = {"schema": SCHEMA, "desk": DESK, "checks": checks}

    def ask(kind, value):
        try:
            return machine.command(kind, dict(value, desk=DESK)), None
        except Refused as e:
            return None, "refused (%s)" % e.code
        except Exception as e:  # noqa: BLE001 - no answer is not a refusal: nothing confirmed it either way
            return None, "no answer (%s)" % type(e).__name__

    def look():
        return ask("screen", {"max_width": max_width})

    def aim(shot, at):
        w, h = shot["width"], shot["height"]
        seq = shot["frame"]["seq"]
        return {"x": at[0] * w // size[0], "y": at[1] * h // size[1], "width": w, "height": h, "seq": seq}

    started, err = ask("desk", {"action": "start", "kind": "browser"})
    if err:
        checks["opened"] = _not_done(err, "the desk did not start:")
        return _verdict(record)
    size = (started.get("width") or 1280, started.get("height") or 800)
    record["size"] = list(size)
    try:
        opened, err = ask("browser", {"action": "open", "url": url})
        if err:
            checks["opened"] = _not_done(err, "the page did not open:")
        elif not str(opened.get("url", "")).startswith(url) or "Word " + word not in (_text(opened) or ""):
            checks["opened"] = _check("failed", "another page opened")
        else:
            checks["opened"] = _check("passed", "the page opened")
        shot, err = look()
        checks["painted"] = _painted(shot, size, err)
        if checks["opened"]["result"] != "passed":
            return _verdict(record)
        read, err = ask("browser", {"action": "read"})
        text = _text(read)
        checks["read"] = (_not_done(err, "the read was") if err else
                          _check("failed", "the page's words are not fenced") if text is None else
                          _check("passed", "the page's words were read") if "Word " + word in text else
                          _check("failed", "the page's words are not this page's"))
        checks["click"] = _act(ask, look, shot, aim, BUTTON, None, "Pressed 1", "Pressed 2", "Word " + word)
        typed = "ov " + word
        checks["type"] = _act(ask, look, look()[0], aim, FIELD, typed, "Typed: " + typed, None, "Word " + word)
    finally:
        ask("desk", {"action": "stop"})
    return _verdict(record)


def _act(ask, look, shot, aim, at, words, landed, twice, mine):
    """A click at the point the picture shows `at` (then `words` typed, when given): the page must say `landed`
    (not `twice`), and the next picture must be newer than the last one before the effect."""
    if not isinstance(shot, dict) or not isinstance((shot.get("frame") or {}).get("seq"), int):
        return _check("unknown", "no picture with a frame to aim at")
    _, err = ask("input", dict(aim(shot, at), action="click"))
    before = shot["frame"]["seq"]
    if not err and words is not None:
        focused = (look()[0] or {}).get("frame")   # the field's focus ring may be a picture of its own
        if isinstance(focused, dict) and isinstance(focused.get("seq"), int):
            before = max(before, focused["seq"])
        _, err = ask("input", {"action": "type", "text": words})
    if err:
        return _not_done(err, "the input was")
    after = look()[0]
    read, err = ask("browser", {"action": "read"})
    text = _text(read)
    if err or text is None:
        return _check("unknown", "the page could not be read after it")
    if mine not in text:
        return _check("failed", "another page is on the desk now")
    if twice and twice in text:
        return _check("failed", "it landed twice")
    if landed not in text.split("\n"):
        return _check("failed", "it did not reach the page")
    fresh, why = _newer(after, before)
    return _check(fresh, why or "it reached the page, and the picture after it is a newer one")


def _verdict(record):
    results = [record["checks"][name]["result"] for name in CHECKS]
    record["result"] = ("passed" if all(r == "passed" for r in results) else
                        "failed" if "failed" in results else "unknown")
    return record


def word():
    return secrets.token_hex(4)


class Local:
    """This machine's computer plugin at level full (the page is on 127.0.0.1), its answers read as Bot reads them."""

    def __init__(self, folder, extra_args=()):
        from openvibe_computer import Computer
        from openvibe_computer.browser import Browser
        from openvibe_plugin import Runtime
        from test_computer import Out
        self.out, self.n = Out(), 0
        self.plugin = Computer(platform="linux")
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: Browser(
            binary, profile, headless, env=env, extra_args=list(extra_args))
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": "full", "roots": [folder], "notify": False, "max_desks": 1,
                                                    "browser_profile": os.path.join(folder, "browser"),
                                                    "desk_dir": os.path.join(folder, "desks")}})

    def command(self, kind, value, timeout=60):
        self.n += 1
        cid = "accept-%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": timeout * 1000})
        r = self.out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"), timeout=timeout)
        if r["op"] == "nack":
            raise Refused(r.get("fault_code"), r.get("message", ""))
        return r.get("data") or {}

    def close(self):
        self.plugin.stop()


if __name__ == "__main__":
    import shutil
    import tempfile
    folder = tempfile.mkdtemp(prefix="ov-desk-accept-")
    w = word()
    url, stop_serving = serve(page(w))
    machine = Local(folder, ["--no-sandbox"] if os.environ.get("CI") else [])
    try:
        print(json.dumps(run(machine, url, w), indent=1))
    finally:
        machine.close()
        stop_serving()
        shutil.rmtree(folder, ignore_errors=True)
