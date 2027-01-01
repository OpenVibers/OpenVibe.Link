"""Desktops lent to other people's agents (Node v0.65, 2026-11-14): on a desk host for other people whose owner lends
desktops (desk_shared_kinds), a desktop desk is a display, a window manager, a browser and a terminal inside the desk's
own sandbox, driven through its helper over the sandbox's pipe. The plugin's side runs against a fake desktop; the pipe
against a stand-in helper; the last test runs a real desktop in the sandbox and needs what CI's root step gives it
(OPENVIBE_DESK_SANDBOX_TESTS, OPENVIBE_LINK_EXE, Xvfb, xdotool, ImageMagick, openbox and xterm)."""
import base64
import io
import json
import os
import shutil
import struct
import sys
import tempfile
import textwrap
import time
import unittest
import zlib
from pathlib import Path

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer.sandbox_desk import HELPER, PROTO, SandboxDesktop  # noqa: E402
from openvibe_plugin import Fault, Runtime  # noqa: E402
from desk_measure import enabled as desk_measure_enabled, exercise_desks  # noqa: E402
from test_computer import Out, reply  # noqa: E402
from test_desk import FakePageBrowser  # noqa: E402

NODE = "/usr/local/bin/openvibe-link"


def tiny_png(w=4, h=3):
    raw = b"".join(b"\x00" + b"\x20\x40\x60" * w for _ in range(h))

    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data) & 0xffffffff)
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b""))


class FakeLent:
    """A lent desktop, recorded: what started it, the xdotool commands it ran, its pictures."""
    kind, sandboxed = "desktop", True

    def __init__(self, missing=()):
        self._missing, self.on, self.calls, self.size = list(missing), False, [], None

    def missing(self):
        return list(self._missing)

    def available(self):
        return not self._missing

    def window_manager(self):
        return "openbox"

    def terminal(self):
        return "/usr/bin/xterm"

    def running(self):
        return self.on

    def status(self):
        if not self.on:
            return {"running": False, "available": True, "sandboxed": True}
        return {"running": True, "width": self.size[0], "height": self.size[1], "since": 1, "sandboxed": True}

    def start(self, width=1280, height=800):
        self.on, self.size = True, (width, height)
        return self.status()

    def stop(self):
        was, self.on = self.on, False
        return {"running": False, "stopped": was}

    def env(self):
        raise Fault("unsupported", "a lent desktop is used through its screen, mouse and keyboard only")

    def shot(self, max_width=0, max_bytes=0):
        return ("png", tiny_png())

    def xdotool(self, argv):
        self.calls.append(list(argv))
        return {"ok": True, "out": "", "err": ""}


class LentDesktopTest(unittest.TestCase):
    def boot(self, missing=(), **config):
        self.out = Out()
        self.desk_dir = tempfile.mkdtemp(prefix="ov-desks-")
        self.addCleanup(lambda: shutil.rmtree(self.desk_dir, ignore_errors=True))
        self.lent = []

        def lent_factory():
            d = FakeLent(missing)
            self.lent.append(d)
            return d
        self.plugin = Computer(env={"OPENVIBE_LINK_EXE": NODE}, platform="linux", which=lambda n: "/usr/bin/" + n,
                               browser_factory=lambda b, p, h, env=None: FakePageBrowser(b, p, h, env),
                               sandbox_desktop_factory=lent_factory)
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": "trusted", "notify": False, "desk_dir": self.desk_dir,
                                                    "desk_isolation": "sandbox", **config}})
        self.n = 0
        return self.out.msgs()

    def cmd(self, kind, value):
        self.n += 1
        cid = "l%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        return reply(self.out, cid)

    def started(self):
        return [d for d in self.lent if d.on]

    def test_it_lends_desktops_when_its_owner_says_so(self):
        caps = self.boot(desk_shared_kinds=["browser", "desktop"], desk_desktop_memory_mb=3072)[0]["capabilities"]
        self.assertEqual(list(caps), ["desk", "platform"], "still nothing of the machine itself")
        self.assertEqual(sorted(caps["platform"]["surfaces"]), ["desk_browser", "desk_desktop"], "the lent desks only")
        desk = caps["desk"]
        self.assertEqual((desk["kinds"], desk["isolation"], desk["window_manager"]), (["browser", "desktop"], "sandbox", "openbox"))
        self.assertEqual((desk["methods"]["browser"]["rung"], desk["methods"]["desktop"]["rung"]), (3, 1),
                         "each kind reports its own method: a browser desk's page is rung 3, a lent desktop rung 1")
        self.assertEqual(desk["desktop_limits"], {"memory_mb": 3072, "cpu_millis": 2000, "disk_mb": 1024, "pids": 1024})
        r = self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "desktop", "width": 1000, "height": 600})
        self.assertEqual(r["op"], "ack", r)
        [d] = self.started()
        self.assertEqual(d.size, (1000, 600))
        shot = self.cmd("screen", {"desk": "desk-a", "max_width": 400})
        self.assertEqual(shot["op"], "ack", shot)
        self.assertIn(shot["data"]["format"], ("jpeg", "png"))
        r = self.cmd("input", {"action": "click", "x": 50, "y": 30, "width": 500, "height": 300, "desk": "desk-a"})
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual((r["data"]["x"], r["data"]["y"]), (100, 60), "a point in a picture lands on the desktop's own pixels")
        self.assertEqual(d.calls[-1][:2], ["xdotool", "mousemove"])
        self.assertEqual(self.cmd("input", {"action": "type", "text": "echo hi", "desk": "desk-a"})["op"], "ack")
        self.assertEqual(d.calls[-1][:2], ["xdotool", "type"])
        r = self.cmd("browser", {"action": "open", "url": "https://example.org/", "desk": "desk-a"})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "unsupported"), "its browser is a window on the desktop")
        for kind, value in (("exec", {"argv": ["id"], "desk": "desk-a"}), ("screen_stream", {"action": "start", "desk": "desk-a"}),
                            ("screen", {}), ("fs", {"op": "list", "path": "/"})):
            self.assertEqual(self.cmd(kind, value)["op"], "nack", kind)
        self.assertEqual(self.cmd("desk", {"action": "stop", "desk": "desk-a"})["op"], "ack")
        self.assertEqual(self.started(), [], "stopping the desk ends its sandbox")

    def test_a_browser_desk_beside_it_is_unchanged(self):
        self.boot(desk_shared_kinds=["browser", "desktop"])
        self.assertEqual(self.cmd("desk", {"action": "start", "desk": "desk-b", "kind": "browser"})["op"], "ack")
        self.assertEqual(self.cmd("screen", {"desk": "desk-b"})["op"], "ack")
        self.assertEqual(self.started(), [], "no desktop for a browser desk")

    def test_what_a_lent_desktop_must_be(self):
        self.boot(desk_shared_kinds=["browser", "desktop"])
        r = self.cmd("desk", {"action": "start", "kind": "desktop"})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), "never the machine's own private desk")
        self.assertEqual(self.started(), [])
        # Without what a desktop needs, the host lends browsers only and says what is missing.
        caps = self.boot(missing=("Xvfb", "openbox"), desk_shared_kinds=["browser", "desktop"])[0]["capabilities"]
        self.assertEqual(caps["desk"]["kinds"], ["browser"])
        self.assertEqual(caps["desk"]["method"]["rung"], 3, "a single-kind host keeps its single method label")
        r = self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "desktop"})
        self.assertEqual(r["fault_code"], "unsupported")
        self.assertIn("Xvfb, openbox", r["message"])
        # Without the owner's yes, browsers only, as before.
        caps = self.boot()[0]["capabilities"]
        self.assertEqual(caps["desk"]["kinds"], ["browser"])
        self.assertNotIn("desktop_limits", caps["desk"])
        self.assertIn("browser desks only", self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "desktop"})["message"])
        # Desktops alone.
        caps = self.boot(desk_shared_kinds=["desktop"])[0]["capabilities"]
        self.assertEqual(caps["desk"]["kinds"], ["desktop"])
        self.assertIn("desktop desks only", self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser"})["message"])
        for bad in ([], ["vm"], "desktop"):
            out = Out()
            Runtime(Computer(env={}, platform="linux"), infile=io.StringIO(""), outfile=out).dispatch(
                {"op": "hello", "config": {"level": "trusted", "desk_isolation": "sandbox", "desk_shared_kinds": bad}})
            self.assertEqual(out.msgs()[-1]["op"], "fault", bad)

    def test_methods_with_native_input_off_match_receipts(self):
        # Native input off: a lent browser desk still acts through the browser command (rung 3, as its receipt says);
        # a lent desktop takes native input only, so it advertises nothing and its input stays refused.
        class ReceiptBrowser(FakePageBrowser):
            def press(self, key):
                self.calls.append(("press", key))
                return {"done": True, "receipt": {"outcome": "input_sent"}}

        page = {"rung": 3, "id": "exact_browser", "name": "Exact browser route", "pointer": False, "focus": False,
                "clipboard": False, "visible": False, "needs_screen": False}
        for kinds in (None, ["browser", "desktop"]):
            with self.subTest(kinds=kinds):
                config = {"allow_input": False}
                if kinds:
                    config["desk_shared_kinds"] = kinds
                desk = self.boot(**config)[0]["capabilities"]["desk"]
                self.assertEqual(desk["kinds"], kinds or ["browser"])
                self.assertEqual(desk["methods"], {"browser": page}, "the browser desk only: no lent native input")
                self.assertEqual(desk["method"], page)
                # main's rule (input follows allow_input) and this item's (no agent seat) both hold on a lent desk.
                self.assertEqual((desk["input"], desk["agent_seat"]), (False, False))
                self.plugin.browser_factory = lambda b, p, h, env=None: ReceiptBrowser(b, p, h, env)
                self.assertEqual(self.cmd("desk", {"action": "start", "desk": "desk-b", "kind": "browser"})["op"], "ack")
                got = self.cmd("browser", {"action": "press", "key": "Enter", "desk": "desk-b"})
                self.assertEqual(got["op"], "ack", got)
                self.assertEqual(got["data"]["receipt"]["method"], desk["methods"]["browser"])
                if kinds:
                    self.assertEqual(self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "desktop"})["op"], "ack")
                    r = self.cmd("input", {"action": "click", "x": 1, "y": 1, "desk": "desk-a"})
                    self.assertEqual((r["op"], r["fault_code"]), ("nack", "unsupported"), "native input stays off")
                    r = self.cmd("browser", {"action": "open", "url": "https://example.org/", "desk": "desk-a"})
                    self.assertEqual((r["op"], r["fault_code"]), ("nack", "unsupported"), "still no browser command there")
                    [d] = self.started()
                    self.assertEqual(d.calls, [])

    @unittest.skipIf(os.name == "nt", "paths of a Linux desk host")
    def test_the_desktop_sandbox_command(self):
        self.boot(desk_shared_kinds=["browser", "desktop"], desk_desktop_memory_mb=4096, desk_desktop_pids=2000)
        argv = self.plugin._desktop_sandbox_argv()
        self.assertEqual(argv[:10], [NODE, "desk-sandbox", "--memory-mb", "4096", "--cpu-millis", "2000", "--disk-mb", "1024", "--pids", "2000"])
        self.assertEqual(argv[10], "--ptys", "its terminal needs pseudo-terminals of its own")
        pairs = list(zip(argv[11:-1:2], argv[12:-1:2]))
        self.assertIn(("--egress", "public"), pairs)
        self.assertIn(("--setenv", "HOME=/tmp/desk"), pairs)
        self.assertEqual(argv[-1], "--")
        apps = self.plugin._desktop_apps(1280, 800)
        self.assertEqual([a[0] for a in apps], ["wm", "ground", "browser", "terminal"])
        browser = apps[2][1]
        term = apps[3][1]
        self.assertEqual(term[:3], ["/usr/bin/xterm", "-geometry", "141x9+0-0"], "the terminal along the bottom, in view")
        self.assertEqual(term[term.index("-e") + 1:][-1], "/bin/bash" if os.path.exists("/bin/bash") else "/bin/sh",
                         "with a shell of its own: the sandbox user's login shell is nologin")
        self.assertIn("--window-size=1280,605", browser)
        self.assertIn("--user-data-dir=/tmp/desk/profile", browser)
        self.assertIn("--no-sandbox", browser, "the desk's sandbox replaces Chrome's own")
        self.assertNotIn("--headless=new", browser, "a window on the desktop")


    @unittest.skipIf(os.name == "nt", "paths of a Linux desk host")
    def test_a_cloud_desktop_goes_out_through_its_plan_only(self):
        """A lent desktop Run assigned (a cloud desk, desk-s…) starts with its plan's bridge and no --egress public, its
        browser app told of the bridge; describe says so (desktop_egress: plan), which Bot waits for (Bot #973) before it
        lends a desktop on a machine kept for its owner. Any other desktop starts as before."""
        cloud = "desk-s0123456789abcdef"
        desk = self.boot(desk_shared_kinds=["browser", "desktop"])[0]["capabilities"]["desk"]
        self.assertEqual(desk["desktop_egress"], "plan")
        argv = self.plugin._desktop_sandbox_argv(cloud)
        pairs = list(zip(argv[11:-1:2], argv[12:-1:2]))
        self.assertIn(("--link-egress-desk", cloud), pairs)
        self.assertIn(("--link-egress-app", "browser"), pairs)
        self.assertNotIn("--egress", argv, "the bridge is its only way out")
        self.assertEqual(argv[-1], "--")
        for other in (None, "desk-a"):
            argv = self.plugin._desktop_sandbox_argv(other)
            self.assertIn("--egress", argv)
            self.assertNotIn("--link-egress-desk", argv)
        # The desktop the plugin builds reads its own name when it starts: Desks sets it before the start.
        built = self.plugin._new_sandbox_desktop()
        built.desk = cloud
        self.assertIn("--link-egress-desk", built.sandbox_argv())
        self.assertEqual(self.cmd("desk", {"action": "start", "desk": cloud, "kind": "desktop"})["op"], "ack")
        [d] = self.started()
        self.assertEqual(d.desk, cloud)

    def test_desktop_egress_is_said_only_where_it_holds(self):
        for config in ({"desk_shared_kinds": ["browser"]}, {"desk_shared_kinds": ["browser", "desktop"], "desk_egress": "none"}):
            desk = self.boot(**config)[0]["capabilities"]["desk"]
            self.assertNotIn("desktop_egress", desk, config)
        argv = self.plugin._desktop_sandbox_argv("desk-s0123456789abcdef")
        self.assertNotIn("--link-egress-desk", argv, "desk_egress none: no network at all, not even the bridge")
        self.assertNotIn("--egress", argv)
        desk = self.boot(desk_shared_kinds=["browser", "desktop"], missing=["xdotool"])[0]["capabilities"]["desk"]
        self.assertNotIn("desktop_egress", desk, "no desktop lent here")


@unittest.skipIf(os.name == "nt", "a lent desktop is a Linux desk host's; its pipe ends are fds 3 and 4")
class HelperPipeTest(unittest.TestCase):
    """SandboxDesktop's side of the pipe, against a stand-in helper: hello, pictures, xdotool, stop, and bad answers."""

    def stand_in(self, body):
        d = tempfile.mkdtemp(prefix="ov-helper-")
        self.addCleanup(lambda: shutil.rmtree(d, ignore_errors=True))
        path = os.path.join(d, "helper.py")
        with open(path, "w") as f:
            f.write(textwrap.dedent("""\
                import base64, json, os, sys
                rd, wr = os.fdopen(3, "rb", buffering=0), os.fdopen(4, "wb", buffering=0)
                def say(o):
                    wr.write((json.dumps(o) + "\\n").encode())
                PNG = base64.b64decode(%r)
                """ % base64.b64encode(tiny_png()).decode()) + textwrap.dedent(body))
        return SandboxDesktop(sandbox_argv=lambda: [sys.executable, path, "--"], apps=lambda w, h: [["wm", ["/usr/bin/openbox"]]],
                              which=lambda n: "/usr/bin/" + n, exists=lambda p: True)

    def test_it_speaks_one_line_each_way(self):
        d = self.stand_in("""
            assert sys.argv[2:5] == [sys.argv[2], "-I", "-S"] and json.loads(sys.argv[-1]) == [["wm", ["/usr/bin/openbox"]]]
            say({"ready": True, "apps": ["wm"]})
            for line in rd:
                req = json.loads(line)
                if req["op"] == "shot":
                    say({"note": "not an answer"})
                    say({"id": req["id"], "ok": True, "png": base64.b64encode(PNG).decode()})
                elif req["op"] == "xdotool":
                    say({"id": req["id"], "ok": req["argv"][1] == "key", "out": "", "err": "" if req["argv"][1] == "key" else "no"})
                elif req["op"] == "stop":
                    say({"id": req["id"], "ok": True})
                    sys.exit(0)
            """)
        st = d.start(800, 600)
        self.assertEqual((st["running"], st["width"], st["sandboxed"]), (True, 800, True))
        self.assertEqual(d.shot(), ("png", tiny_png()))
        self.assertEqual(d.xdotool(["xdotool", "key", "--", "Return"])["ok"], True)
        self.assertEqual(d.xdotool(["xdotool", "type", "--", "x"])["ok"], False)
        with self.assertRaises(Fault):
            d.xdotool(["sh", "-c", "id"])
        with self.assertRaises(Fault):
            d.env()
        self.assertEqual(d.stop(), {"running": False, "stopped": True})
        self.assertFalse(d.running())

    def test_the_go_helper_answers_a_jpeg_at_size(self):
        jpeg = b"\xff\xd8\xff\xe0" + b"x" * 20
        d = self.stand_in("""
            say({"ready": True, "native": True})
            for line in rd:
                req = json.loads(line)
                if req["op"] == "shot":
                    ok = req.get("max_width") == 640 and req.get("max_bytes") == 1000
                    say({"id": req["id"], "ok": ok, "jpeg": base64.b64encode(%r).decode(), "width": 640, "height": 400})
                    say({"id": -1, "ok": True})
                    break
            """ % jpeg)
        d.start()
        self.assertEqual(d.shot(640, 1000), ("jpeg", jpeg, 640, 400), "the size and the budget go to the helper; its JPEG comes back whole")
        d.stop()

    def test_it_trusts_no_answer(self):
        d = self.stand_in("""
            say({"ready": True})
            for line in rd:
                req = json.loads(line)
                say({"id": req["id"], "ok": True, "png": base64.b64encode(b"GIF89a not a png").decode()})
            """)
        d.start()
        with self.assertRaises(Fault) as e:
            d.shot()
        self.assertIn("not a PNG", e.exception.message)
        d.stop()

    def test_a_helper_that_never_starts(self):
        d = self.stand_in("""
            say({"ready": False, "error": "the display did not start"})
            """)
        with self.assertRaises(Fault) as e:
            d.start()
        self.assertIn("the display did not start", e.exception.message)
        self.assertFalse(d.running())
        with self.assertRaises(Fault):
            d.shot()

    def test_only_a_helper_of_its_own_protocol_on_the_asked_screen(self):
        serve = """
            for line in rd:
                req = json.loads(line)
                say({"id": req["id"], "ok": True})
                if req["op"] == "stop":
                    sys.exit(0)
            """
        d = self.stand_in('\n            say({"ready": True, "native": True, "proto": 1, "width": 800, "height": 600})' + serve)
        st = d.start(800, 600)
        self.assertEqual((st["width"], st["screen"]), (800, "verified"), "its own protocol on the screen asked for")
        d.stop()
        d = self.stand_in('\n            say({"ready": True, "native": True})' + serve)
        st = d.start(800, 600)
        self.assertEqual((st["running"], st["screen"]), (True, "unknown"), "a helper from before the protocol: its screen is not known")
        d.stop()
        unsaid = "did not say the screen it opened"
        for hello, why in (({"proto": 2, "width": 800, "height": 600}, "desk protocol 2"),
                           ({"proto": "1"}, "desk protocol 1 and this Link speaks 1"),
                           ({"proto": 1, "width": 1280, "height": 800}, "opened a 1280x800 screen, not the 800x600"),
                           ({"proto": 1}, unsaid),
                           ({"proto": 1, "width": 800}, unsaid),
                           ({"proto": 1, "height": 600}, unsaid),
                           ({"proto": 1, "width": 800, "height": None}, unsaid),
                           ({"proto": 1, "width": "800", "height": 600}, unsaid),
                           ({"proto": 1, "width": True, "height": 600}, unsaid),
                           ({"proto": 1, "width": 0, "height": 0}, unsaid)):
            d = self.stand_in("\n            say(%r)" % dict(hello, ready=True) + serve)
            with self.assertRaises(Fault) as e:
                d.start(800, 600)
            self.assertIn(why, e.exception.message)
            self.assertFalse(d.running(), "a helper it cannot trust is ended: %r" % hello)
            with self.assertRaises(Fault):
                d.shot()

    def test_legacy_and_modern_geometry(self):
        """Only a helper that says nothing of its screen is taken as legacy; a size it does report must be whole and the
        one asked for, with or without a protocol."""
        serve = """
            for line in rd:
                req = json.loads(line)
                say({"id": req["id"], "ok": True})
                if req["op"] == "stop":
                    sys.exit(0)
            """
        for hello, screen in (({}, "unknown"),
                              ({"proto": 1, "width": 800, "height": 600}, "verified"),
                              ({"width": 800, "height": 600}, "unknown")):
            d = self.stand_in("\n            say(%r)" % dict(hello, ready=True, native=True) + serve)
            st = d.start(800, 600)
            self.assertEqual((st["running"], st["width"], st["height"], st["screen"]), (True, 800, 600, screen), hello)
            d.stop()
        unsaid = "did not say the screen it opened"
        for hello, why in (({"width": 1280, "height": 800}, "opened a 1280x800 screen, not the 800x600"),
                           ({"proto": 1, "width": 1280, "height": 800}, "opened a 1280x800 screen, not the 800x600"),
                           ({"width": 800}, unsaid),
                           ({"height": 600}, unsaid),
                           ({"width": None, "height": None}, unsaid),
                           ({"width": 800, "height": "600"}, unsaid),
                           ({"width": 0, "height": 0}, unsaid),
                           ({"width": True, "height": 600}, unsaid),
                           ({"proto": 1, "width": 800}, unsaid)):
            d = self.stand_in("\n            say(%r)" % dict(hello, ready=True, native=True) + serve)
            with self.assertRaises(Fault) as e:
                d.start(800, 600)
            self.assertIn(why, e.exception.message, hello)
            self.assertFalse(d.running(), "a helper whose screen does not add up is ended: %r" % hello)
            self.assertEqual(d.status()["running"], False)

    def real_helper(self, geometry):
        """The real HELPER on the pipe, with Xvfb, the apps and xdotool stood in for: xdotool getdisplaygeometry answers
        geometry ("fail": it fails)."""
        d = tempfile.mkdtemp(prefix="ov-helper-")
        self.addCleanup(lambda: shutil.rmtree(d, ignore_errors=True))
        path = os.path.join(d, "sandbox.py")
        with open(path, "w") as f:
            f.write(textwrap.dedent("""\
                import os, subprocess, sys, time
                geometry, home = sys.argv[1], sys.argv[2]
                i = sys.argv.index("-c")
                source, sys.argv = sys.argv[i + 1], ["-c"] + sys.argv[i + 2:]
                os.environ["HOME"] = home
                class Proc:
                    pid = 0
                    def __init__(self, argv, **kw):
                        pass
                    def poll(self):
                        return None
                    def terminate(self):
                        pass
                    def wait(self, timeout=None):
                        return 0
                    def kill(self):
                        pass
                class Done:
                    def __init__(self, code, out):
                        self.returncode, self.stdout, self.stderr = code, out, b""
                def run(argv, **kw):
                    if argv == ["xdotool", "getdisplaygeometry"]:
                        return Done(1, b"") if geometry == "fail" else Done(0, geometry.encode())
                    return Done(0, b"")
                subprocess.Popen, subprocess.run = Proc, run
                X = "/tmp/.X11-unix"
                exists, makedirs, chmod = os.path.exists, os.makedirs, os.chmod
                os.path.exists = lambda p: p == X + "/X0" or exists(p)
                os.makedirs = lambda p, *a, **k: None if p == X else makedirs(p, *a, **k)
                os.chmod = lambda p, *a, **k: None if p == X else chmod(p, *a, **k)
                time.sleep = lambda s: None
                exec(compile(source, "<helper>", "exec"), {"__name__": "__main__"})
                """))
        home = os.path.join(d, "home")
        os.mkdir(home)
        return SandboxDesktop(sandbox_argv=lambda: [sys.executable, path, geometry, home, "--"],
                              apps=lambda w, h: [["wm", ["/usr/bin/openbox"]]], which=lambda n: "/usr/bin/" + n, exists=lambda p: True)

    def test_the_python_helper_says_the_screen_x_opened(self):
        d = self.real_helper("800 600\n")
        st = d.start(800, 600)
        self.assertEqual((st["running"], st["width"], st["height"], st["screen"]), (True, 800, 600, "verified"))
        self.assertEqual(d.xdotool(["xdotool", "key", "--", "Return"])["ok"], True)
        self.assertEqual(d.stop(), {"running": False, "stopped": True})
        d = self.real_helper("1024 768\n")
        with self.assertRaises(Fault) as e:
            d.start(800, 600)
        self.assertIn("opened a 1024x768 screen, not the 800x600", e.exception.message)
        self.assertFalse(d.running())
        for geometry in ("fail", "800\n", "wide tall\n"):
            d = self.real_helper(geometry)
            with self.assertRaises(Fault) as e:
                d.start(800, 600)
            self.assertIn("the display's size could not be read", e.exception.message, geometry)
            self.assertFalse(d.running())

    def test_every_helper_says_the_same_protocol(self):
        self.assertEqual(PROTO, 1)
        self.assertIn('"proto": 1', HELPER)
        root = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "..")
        for path, line in (("internal/deskdisplay/serve.go", "const Proto = %d" % PROTO),
                           ("desk/src/serve.rs", "pub const PROTO: u32 = %d;" % PROTO)):
            full = os.path.join(root, path)
            if not os.path.exists(full):
                self.skipTest("the plugin runs outside the Link's tree")
            with open(full, encoding="utf-8") as f:
                self.assertIn(line, f.read(), path)

    def test_what_the_machine_lacks(self):
        d = SandboxDesktop(sandbox_argv=lambda: [], apps=lambda w, h: [], which=lambda n: None, exists=lambda p: False)
        self.assertEqual(d.missing(), ["python3", "Xvfb", "xdotool", "imagemagick", "openbox"])
        with self.assertRaises(Fault) as e:
            d.start()
        self.assertIn("apt install xvfb", e.exception.message)
        home = SandboxDesktop(sandbox_argv=lambda: [], apps=lambda w, h: [], which=lambda n: "/home/me/bin/" + n, exists=lambda p: True)
        self.assertIn("Xvfb", home.missing(), "a program outside /usr is not in the sandbox")

    def test_the_helper_is_plain_python(self):
        compile(HELPER, "<helper>", "exec")


SEARCH_TRIES = 10


def visible_windows(lent, cls, tries=SEARCH_TRIES):
    """A desktop's visible windows of that class. xdotool search answers not ok, with nothing, both when there are none
    and when some other window went away while it walked the window tree (an X BadWindow error ends it: a browser that
    has just shown opens and closes windows of its own). So a not-ok answer is asked again at once, up to tries times,
    before it counts as none; an ok answer is the answer."""
    for _ in range(tries):
        r = lent.xdotool(["xdotool", "search", "--onlyvisible", "--class", cls])
        if r["ok"]:
            return r["out"].split()
    return []


class VisibleWindowsTest(unittest.TestCase):
    """What RealLentDesktopTest reads a desktop's windows with: a search that X ended is not read as no windows."""

    class Searches:
        def __init__(self, answers):
            self.answers, self.argvs = list(answers), []

        def xdotool(self, argv):
            self.argvs.append(argv)
            return self.answers.pop(0)

    def test_a_search_x_ended_is_asked_again(self):
        # CI, 12-26: the terminal had the keyboard, but the one search after the click ended in BadWindow while the
        # browser that had just shown changed its windows, and the test read that as "no terminal on this desktop".
        bad = {"ok": False, "out": "", "err": "xdotool: exit status: 1 (xdotool search --onlyvisible --class xterm)"}
        lent = self.Searches([bad, bad, {"ok": True, "out": "6291468\n6291470\n", "err": ""}])
        self.assertEqual(visible_windows(lent, "xterm"), ["6291468", "6291470"])
        self.assertEqual(lent.argvs, [["xdotool", "search", "--onlyvisible", "--class", "xterm"]] * 3)

    def test_none_after_every_try_and_no_more(self):
        bad = {"ok": False, "out": "", "err": "xdotool: exit status: 1"}
        lent = self.Searches([bad] * (SEARCH_TRIES + 1))
        self.assertEqual(visible_windows(lent, "chrom"), [])
        self.assertEqual(len(lent.argvs), SEARCH_TRIES, "a desktop that has none is asked a bounded number of times")

    def test_an_ok_answer_is_the_answer(self):
        lent = self.Searches([{"ok": True, "out": "", "err": ""}])
        self.assertEqual(visible_windows(lent, "xterm"), [])
        self.assertEqual(len(lent.argvs), 1)


@unittest.skipUnless(os.environ.get("OPENVIBE_DESK_SANDBOX_TESTS"), "a real lent desktop needs root, a delegated cgroup and the Node")
class RealLentDesktopTest(unittest.TestCase):
    def host(self, **config):
        """A real desk host lending desktops: the plugin, as root, each desktop in its own `openvibe-link desk-sandbox`. Its cmd."""
        self.assertTrue(os.environ.get("OPENVIBE_LINK_EXE"), "CI's root step builds the Node")
        out = Out()
        self.plugin = plugin = Computer(platform="linux")
        tmp = tempfile.TemporaryDirectory(prefix="ov-desks-")
        self.addCleanup(tmp.cleanup)
        self.addCleanup(plugin.stop)
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        rt.dispatch({"op": "hello", "config": {"level": "trusted", "notify": False, "desk_isolation": "sandbox", "desk_egress": "none",
                                                "desk_shared_kinds": ["desktop"], "desk_dir": tmp.name, **config}})
        self.assertEqual(out.msgs()[-1]["op"], "ready", out.msgs())
        self.assertEqual(out.msgs()[0]["capabilities"]["desk"]["kinds"], ["desktop"],
                         "CI's root step installs Xvfb, xdotool, ImageMagick, openbox and xterm: %r" % plugin.sandbox_desktop_factory().missing())
        n = [0]

        def cmd(kind, value):
            n[0] += 1
            cid = "d%d" % n[0]
            rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 60000})
            return out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"), timeout=120)
        return cmd

    def test_a_real_desktop_in_the_sandbox(self):
        measure = desk_measure_enabled()
        cmd = self.host(**({"max_desks": 2} if measure else {}))
        plugin = self.plugin

        def exercise(desk, shot):
            lent = plugin.desks.get(desk)
            self.assertEqual(shot["op"], "ack", "%r\nthe sandbox said: %s" % (shot, "\n".join(lent.stderr_tail)))
            self.assertIn(shot["data"]["format"], ("jpeg", "png"))
            self.assertEqual(cmd("input", {"action": "click", "x": 400, "y": 300, "desk": desk})["op"], "ack")
            self.assertEqual(cmd("input", {"action": "type", "text": "echo sandboxed", "desk": desk})["op"], "ack")
            self.assertEqual(lent.xdotool(["xdotool", "getdisplaygeometry"])["out"].split(), ["800", "600"], "its own display")
            # Its programs run (the terminal needs the desk's own ptys, Link v0.65.1), and say why when they do not.
            self.assertTrue(lent.native, "CI installs the Link under /usr: a native helper runs (Link v0.67)")
            if os.path.exists("/usr/local/bin/ov-desk"):
                self.assertEqual(lent.helper, "ov-desk", "CI installs ov-desk under /usr too: the Rust helper runs (Link v0.74)")
            # Link v0.68: the screen read through MIT-SHM inside the sandbox, and libjpeg-turbo (CI installs it) encoding.
            self.assertEqual(lent.paths, {"capture": "shm", "encoder": "libjpeg-turbo"}, "the fast picture path")
            info = lent.logs()
            self.assertTrue(info["running"].get("display") and info["running"].get("wm"), info)
            self.assertTrue(info["running"].get("terminal"), "the terminal runs: %r" % info)
            return lent.proc

        exercise_desks(self, "desktop", cmd, exercise, measure=measure)

    def test_two_tasks_on_one_host_keep_their_own_files_and_typing(self):
        """DESK-01, as RealSharedDeskTest does for browser desks: two desktops lent on the same host, the same steps on
        each. Both have the same paths (HOME /tmp/desk, display :0), yet each task's typing reaches only its own terminal
        and each sees only its own files; stopping one task leaves the other running and taking input."""
        roots = set(Path("/tmp").glob("openvibe-desk-*"))   # the sandboxes' roots before these two
        cmd = self.host(max_desks=2)
        desks = {"desk-a": "a", "desk-b": "b"}
        lent = {}
        for desk in desks:
            r = cmd("desk", {"action": "start", "desk": desk, "kind": "desktop", "width": 800, "height": 600})
            self.assertEqual(r["op"], "ack", r)
            lent[desk] = self.plugin.desks.get(desk)
        procs = {desk: d.proc for desk, d in lent.items()}   # each desktop's sandbox (a desktop forgets its own on stop)
        self.assertNotEqual(procs["desk-a"].pid, procs["desk-b"].pid)
        for desk in desks:
            shot = cmd("screen", {"desk": desk, "max_width": 400})
            self.assertEqual(shot["op"], "ack", "%r\nthe sandbox said: %s" % (shot, "\n".join(lent[desk].stderr_tail)))

        def shown(desk, cls):
            return visible_windows(lent[desk], cls)

        def type_line(desk, x, line):
            """What a task's agent does: once its terminal (along the bottom) and its browser (which takes the focus when
            it shows) are on its screen, a click on the terminal, a line typed there, Return."""
            want = ["xterm"] + (["chrom"] if "browser" in lent[desk].logs()["running"] else [])
            deadline = time.monotonic() + 60
            while not all(shown(desk, c) for c in want):
                if time.monotonic() > deadline:
                    self.fail("desk %s never showed %s: %r" % (desk, want, lent[desk].logs()))
                time.sleep(0.2)
            r = cmd("input", {"action": "click", "x": x, "y": 580, "desk": desk})
            self.assertEqual((r["op"], r.get("data", {}).get("x"), r.get("data", {}).get("y")), ("ack", x, 580), r)
            focus = lent[desk].xdotool(["xdotool", "getwindowfocus"])["out"].strip()
            self.assertIn(focus, shown(desk, "xterm"), "desk %s: the click gave its own terminal the keyboard" % desk)
            for value in ({"action": "type", "text": line}, {"action": "key", "keys": "Return"}):
                r = cmd("input", dict(value, desk=desk))
                self.assertEqual(r["op"], "ack", r)

        def files(desk, want=None, timeout=20):
            """The task files in the desktop's own /tmp/desk ({name: text}), read inside its sandbox by its helper; with
            want, once that file is there (a typed line runs a moment after its Return) or timeout s have passed."""
            deadline = time.monotonic() + timeout
            while True:
                r = lent[desk].xdotool(["xdotool", "exec", "--sync", "/bin/sh", "-c",
                                        'for f in /tmp/desk/task-*.txt; do [ -e "$f" ] && echo "${f##*/}=$(cat "$f")"; done; true'])
                self.assertTrue(r["ok"], r)
                got = dict(line.split("=", 1) for line in r["out"].splitlines() if "=" in line)
                if want is None or want in got or time.monotonic() > deadline:
                    return got
                time.sleep(0.2)

        for desk, t in desks.items():
            type_line(desk, 700, "echo task %s > /tmp/desk/task-%s.txt" % (t, t))
        for desk, t in desks.items():
            files(desk, "task-%s.txt" % t)
        for desk, t in desks.items():
            self.assertEqual(files(desk), {"task-%s.txt" % t: "task " + t},
                             "desk %s: its own typing made its own file, and nothing of the other task's is there" % desk)

        r = cmd("desk", {"action": "stop", "desk": "desk-a"})
        self.assertEqual(r["op"], "ack", r)
        self.assertIsNotNone(procs["desk-a"].poll(), "desk a's sandbox ended with it")
        self.assertIsNone(procs["desk-b"].poll(), "desk b runs on")
        listed = cmd("desk", {"action": "list"})
        self.assertEqual([d["desk"] for d in listed["data"]["desks"]], ["desk-b"], listed)
        r = cmd("input", {"action": "type", "text": "echo late", "desk": "desk-a"})
        self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_ready"), "typing for the stopped task lands nowhere: %r" % r)
        type_line("desk-b", 660, "echo still b > /tmp/desk/task-b2.txt")
        files("desk-b", "task-b2.txt")
        self.assertEqual(files("desk-b"), {"task-b.txt": "task b", "task-b2.txt": "still b"}, "desk b still takes its own input")
        self.assertEqual(cmd("screen", {"desk": "desk-b", "max_width": 400})["op"], "ack")

        r = cmd("desk", {"action": "stop", "desk": "desk-b"})
        self.assertEqual(r["op"], "ack", r)
        self.assertIsNotNone(procs["desk-b"].poll())
        self.assertEqual(set(Path("/tmp").glob("openvibe-desk-*")) - roots, set(), "both sandboxes removed their roots")



@unittest.skipIf(os.name == "nt", "lent desktops are Linux: these are POSIX paths")
class NativeHelperChoiceTest(unittest.TestCase):
    """Link v0.74: ov-desk (Rust) is the first native helper, the Link's own binary the second; only where the sandbox
    sees it (under /usr, /bin or /opt)."""

    def plugin(self, found, env=None):
        return Computer(env=env or {}, platform="linux", which=lambda n: found.get(n))

    def test_ov_desk_first_then_the_link(self):
        both = {"ov-desk": "/usr/local/bin/ov-desk", "openvibe-link": "/usr/local/bin/openvibe-link"}
        self.assertEqual(self.plugin(both)._native_display(), os.path.realpath("/usr/local/bin/ov-desk"))
        self.assertEqual(self.plugin({"openvibe-link": "/usr/local/bin/openvibe-link"})._native_display(),
                         os.path.realpath("/usr/local/bin/openvibe-link"))

    def test_only_where_the_sandbox_sees_it(self):
        self.assertEqual(self.plugin({"ov-desk": "/home/me/ov-desk", "openvibe-link": "/opt/openvibe-link/openvibe-link"})._native_display(),
                         os.path.realpath("/opt/openvibe-link/openvibe-link"), "a helper in a home folder is skipped")
        self.assertIsNone(self.plugin({})._native_display())
        self.assertEqual(self.plugin({}, env={"OPENVIBE_DESK_EXE": "/usr/bin/ov-desk"})._native_display(), os.path.realpath("/usr/bin/ov-desk"))

if __name__ == "__main__":
    unittest.main()
