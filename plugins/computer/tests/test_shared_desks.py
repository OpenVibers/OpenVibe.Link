"""A desk host for other people (desk_isolation: sandbox, Node v0.32, Desks plan D5): browser desks only, each one's
browser under `openvibe-link desk-sandbox`, its profile and downloads inside the sandbox, and nothing of the machine
itself offered. The last two tests run real desks through the sandbox (one, then two tasks side by side); they need
root, a delegated cgroup and the Node (OPENVIBE_DESK_SANDBOX_TESTS=require with OPENVIBE_LINK_EXE, as CI's root step
runs them) and are skipped otherwise."""
import io
import json
import os
import re
import shutil
import sys
import tempfile
import threading
import unittest
from pathlib import Path
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import SANDBOX_DOWNLOADS, SANDBOX_PROFILE, Computer  # noqa: E402
from openvibe_computer import browser as browser_module  # noqa: E402
from openvibe_computer.browser import Browser  # noqa: E402
from openvibe_plugin import Fault, Runtime  # noqa: E402
from desk_measure import enabled as desk_measure_enabled, exercise_desks  # noqa: E402
from test_computer import Out, reply  # noqa: E402
from test_desk import FakePageBrowser  # noqa: E402

NODE = "/usr/local/bin/openvibe-link"


class SharedDeskHostTest(unittest.TestCase):
    def boot(self, level="trusted", env=None, **config):
        self.out = Out()
        self.desk_dir = tempfile.mkdtemp(prefix="ov-desks-")
        self.addCleanup(lambda: shutil.rmtree(self.desk_dir, ignore_errors=True))
        self.made = []

        def factory(binary, profile, headless, env=None):
            b = FakePageBrowser(binary, profile, headless, env)
            self.made.append(b)
            return b
        self.plugin = Computer(env={"OPENVIBE_LINK_EXE": NODE} if env is None else env, platform="linux",
                               which=lambda n: "/usr/bin/" + n, browser_factory=factory,
                               resolve=lambda host: ["93.184.216.34"])  # fake browser: no external DNS
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "notify": False, "desk_dir": self.desk_dir,
                                                    "desk_isolation": "sandbox", **config}})
        self.n = 0
        return self.out.msgs()

    def cmd(self, kind, value):
        self.n += 1
        cid = "s%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        return reply(self.out, cid)

    def test_it_offers_browser_desks_and_nothing_of_the_machine(self):
        msgs = self.boot(desk_memory_mb=768, desk_pids=99999)
        caps = msgs[0]["capabilities"]
        self.assertEqual(list(caps), ["desk", "platform"], "no files, terminal, screen, input, probe or main browser")
        self.assertEqual({k: s["status"] for k, s in caps["platform"]["surfaces"].items()}, {"desk_browser": "limited"},
                         "what the OS allows, for the lent desk only")
        self.assertEqual((caps["desk"]["kinds"], caps["desk"]["isolation"], caps["desk"]["profiles"], caps["desk"]["egress"]),
                         (["browser"], "sandbox", False, "public"))
        self.assertEqual(caps["desk"]["limits"], {"memory_mb": 768, "cpu_millis": 1000, "disk_mb": 512, "pids": 8192})
        self.assertEqual(msgs[-1]["op"], "ready")
        for kind, value in (("exec", {"argv": ["id"]}), ("fs", {"op": "list", "path": "/"}),
                            ("probe", {"target": "http://192.168.1.1/"}), ("screen", {}), ("input", {"action": "click", "x": 1, "y": 1}),
                            ("browser", {"action": "open", "url": "https://example.org/"}),
                            ("screen_stream", {"action": "start", "desk": "desk-a"})):
            r = self.cmd(kind, value)
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), (kind, r))
        self.assertIn("pictures", self.cmd("screen_stream", {"action": "start", "desk": "desk-a"})["message"])
        r = self.cmd("desk", {"action": "start", "desk": "desk-a"})
        self.assertEqual((r["fault_code"], "browser desks only" in r["message"]), ("unsupported", True), r)
        r = self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser", "profile": "agent"})
        self.assertEqual(r["fault_code"], "unsupported", "no kept profiles: a desk's sign-ins end with it")
        self.assertEqual(self.made, [])

    def test_a_desk_keeps_its_profile_and_downloads_inside_its_sandbox(self):
        self.boot()
        r = self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser", "width": 1000, "height": 600})
        self.assertEqual(r["op"], "ack", r)
        r = self.cmd("browser", {"action": "open", "url": "https://example.org/", "desk": "desk-a"})
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(self.cmd("screen", {"desk": "desk-a"})["data"]["format"], "jpeg")
        self.assertEqual(self.cmd("input", {"action": "type", "text": "hi", "desk": "desk-a"})["op"], "ack")
        b = self.made[0]
        self.assertEqual((b.profile, b.download_dir, b.headless), (SANDBOX_PROFILE, SANDBOX_DOWNLOADS, True))
        self.assertEqual(os.listdir(self.desk_dir), [], "nothing of the desk's on the host's disk")
        self.cmd("desk", {"action": "stop", "desk": "desk-a"})
        self.assertFalse(b.alive())

    def test_what_a_shared_host_must_be(self):
        for config, why in (({"level": "ask"}, "approve"), ({"level": "full"}, "approve"), ({"desk_egress": "lan"}, "desk_egress"),
                            ({"desk_isolation": "vm"}, "desk_isolation")):
            out = Out()
            rt = Runtime(Computer(env={}, platform="linux"), infile=io.StringIO(""), outfile=out)
            rt.dispatch({"op": "hello", "config": {"level": "trusted", "desk_isolation": "sandbox", **config}})
            self.assertEqual(out.msgs()[-1]["op"], "fault", config)
            self.assertIn(why, out.msgs()[-1]["message"])
        out = Out()
        Runtime(Computer(env={}, platform="darwin"), infile=io.StringIO(""), outfile=out).dispatch(
            {"op": "hello", "config": {"level": "trusted", "desk_isolation": "sandbox"}})
        self.assertIn("needs Linux", out.msgs()[-1]["message"])

    @unittest.skipUnless(hasattr(os, "geteuid"), "no root on this system")
    def test_root_only_on_a_shared_host(self):
        with mock.patch("os.geteuid", return_value=0):
            plugin = Computer(env={}, platform="linux")
            plugin.setup({"level": "trusted", "desk_isolation": "sandbox"})
            with self.assertRaises(Fault) as e:
                Computer(env={}, platform="linux").setup({"level": "trusted"})
            self.assertIn("never runs as root", e.exception.message)

    @unittest.skipIf(os.name == "nt", "paths of a Linux desk host")
    def test_the_sandbox_command(self):
        self.boot(desk_memory_mb=1536, desk_cpu_millis=500, desk_disk_mb=256, desk_pids=300)
        argv = self.plugin._sandbox_argv("/opt/google/chrome/google-chrome")
        self.assertEqual(argv[:10], [NODE, "desk-sandbox", "--memory-mb", "1536", "--cpu-millis", "500", "--disk-mb", "256", "--pids", "300"])
        self.assertEqual(argv[-1], "--")
        pairs = list(zip(argv[10:-1:2], argv[11:-1:2]))
        self.assertIn(("--egress", "public"), pairs)
        self.assertIn(("--bind", "/opt/google/chrome"), pairs)
        self.assertIn(("--setenv", "HOME=/tmp/desk"), pairs)
        under_usr = self.plugin._sandbox_argv("/usr/lib/ov-test-browser/chrome")   # (no such file: not a link elsewhere)
        self.assertEqual([b for f, b in zip(under_usr, under_usr[1:]) if f == "--bind" and b != "/etc/fonts"], [],
                         "a browser under /usr binds nothing: /usr is the system's, bound already")
        self.assertEqual(self.plugin._browser_args(), ["--no-sandbox", "--no-zygote", "--disable-dev-shm-usage", "--disable-gpu"],
                         "no egress proxy: 127.0.0.1 is the sandbox's own there")
        for bad in ("/snap/bin/chromium", "/home/someone/chrome/chrome"):
            with self.assertRaises(Fault) as e:
                self.plugin._sandbox_argv(bad)
            self.assertEqual(e.exception.code, "unsupported", bad)
        self.boot(desk_egress="none")
        self.assertNotIn("--egress", self.plugin._sandbox_argv("/usr/bin/chromium"))
        self.boot(env={})
        self.assertEqual(self.plugin._sandbox_argv("/usr/bin/chromium")[0], "/usr/bin/openvibe-link", "on the PATH")
        self.plugin.which = lambda n: None
        with self.assertRaises(Fault):
            self.plugin._sandbox_argv("/usr/bin/chromium")

    @unittest.skipIf(os.name == "nt", "a Linux desk host")
    def test_the_browser_runs_inside_it_and_ends_it_gently(self):
        started = []

        class Proc:
            pid, stderr = 4321, None

            def __init__(self):
                self.signals = []

            def poll(self):
                return None if not self.signals else 0

            def terminate(self):
                self.signals.append("TERM")

            def wait(self, timeout=None):
                return 0

        def popen(argv, **kw):
            started.append(argv)
            raise OSError("not starting a browser here")
        prefix = [NODE, "desk-sandbox", "--memory-mb", "512", "--"]
        b = Browser("/opt/google/chrome/chrome", SANDBOX_PROFILE, True, popen=popen, extra_args=["--no-sandbox"], sandbox=prefix)
        with self.assertRaises(OSError):
            b.start()
        argv = started[0]
        self.assertEqual(argv[:5], prefix)
        self.assertEqual(argv[5], "/opt/google/chrome/chrome")
        self.assertIn("--user-data-dir=" + SANDBOX_PROFILE, argv)
        self.assertIn("--no-sandbox", argv)
        self.assertFalse(os.path.exists(SANDBOX_PROFILE), "the profile is made inside the sandbox, never on the host")
        p = b.proc = Proc()
        b.close()
        self.assertEqual(p.signals, ["TERM"], "SIGTERM first: the sandbox removes its cgroup, network and root")


class DownloadEvents:
    """What the desks' browsers say about their downloads (Browser.downloadWillBegin and Browser.downloadProgress, with
    their params). The plugin keeps only an event's name, so this reads each message as the browser module parses it.
    A test waits on the condition for a download's last state: no sleeps, no guessing how long a browser takes."""

    def __init__(self):
        self.cv = threading.Condition()
        self.names = {}    # guid -> the file name the page asked for
        self.states = {}   # guid -> its last state: inProgress, completed or canceled

    def __getattr__(self, name):   # the browser module's json: dumps and the rest unchanged
        return getattr(json, name)

    def loads(self, raw, *args, **kwargs):
        msg = json.loads(raw, *args, **kwargs)
        if isinstance(msg, dict) and msg.get("method") in ("Browser.downloadWillBegin", "Browser.downloadProgress"):
            params = msg.get("params") or {}
            with self.cv:
                if params.get("suggestedFilename"):
                    self.names[params.get("guid")] = params["suggestedFilename"]
                if params.get("state"):
                    self.states[params.get("guid")] = params["state"]
                self.cv.notify_all()
        return msg

    def ended(self, name, timeout):
        """The end states of every download of that file name, once all of them have ended ([] if none began in time)."""
        def ends():
            got = [self.states.get(g) for g, n in self.names.items() if n == name]
            return got if got and all(s in ("completed", "canceled") for s in got) else None
        with self.cv:
            return self.cv.wait_for(ends, timeout) or []


@unittest.skipUnless(os.environ.get("OPENVIBE_DESK_SANDBOX_TESTS"), "a real sandboxed desk needs root, a delegated cgroup and the Node")
class RealSharedDeskTest(unittest.TestCase):
    def host(self, **config):
        """A real desk host: the plugin, as root, with every browser desk under `openvibe-link desk-sandbox`. Its cmd."""
        from openvibe_computer.browser import find_binary
        # Google Chrome's .deb, as a desk host installs it (a runner's chromium-browser may be a snap's launcher).
        binary = "/opt/google/chrome/chrome" if os.path.exists("/opt/google/chrome/chrome") else find_binary()
        self.assertTrue(binary and os.environ.get("OPENVIBE_LINK_EXE"), "CI's root step has Chrome and builds the Node")
        out = Out()
        self.plugin = plugin = Computer(platform="linux")
        tmp = tempfile.TemporaryDirectory(prefix="ov-desks-")
        self.addCleanup(tmp.cleanup)
        self.addCleanup(plugin.stop)
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        rt.dispatch({"op": "hello", "config": {"level": "trusted", "notify": False, "desk_isolation": "sandbox", "desk_egress": "none",
                                                "browser_path": binary, "desk_dir": tmp.name, **config}})
        self.assertEqual(out.msgs()[-1]["op"], "ready", out.msgs())
        n = [0]

        def cmd(kind, value):
            n[0] += 1
            cid = "r%d" % n[0]
            rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 60000})
            return out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"), timeout=120)   # the browser gets STARTUP_S (90 s) for a first start
        return cmd

    def test_a_real_desk_in_the_sandbox(self):
        measure = desk_measure_enabled()
        cmd = self.host(**({"max_desks": 2} if measure else {}))
        plugin = self.plugin

        def exercise(desk, shot):
            b = plugin.desk_browsers.get(desk)
            self.assertEqual(shot["op"], "ack", "%r\nthe sandbox said: %s" % (shot, "\n".join(b.stderr_tail) if b else "(no browser)"))
            self.assertEqual(shot["data"]["format"], "jpeg")
            self.assertEqual(b.sandbox[1], "desk-sandbox")
            page = cmd("browser", {"action": "read", "desk": desk})
            self.assertEqual(page["op"], "ack", page)
            return b.proc

        exercise_desks(self, "browser", cmd, exercise, measure=measure)

    def test_two_tasks_on_one_host_keep_their_own_cookies_downloads_and_typing(self):
        """DESK-01: two tasks on the same host, the same steps on each. Each desk's browser runs in its own sandbox with
        the same paths (/tmp/desk/profile, /tmp/desk/downloads), yet sees only its own cookies, files and typing; one
        task ending leaves the other running. A shared desk denies downloads; the test allows them into each desk's own
        folder (as a desk at level full would) only to show where a file lands."""
        events = DownloadEvents()
        patcher = mock.patch.object(browser_module, "json", events)
        patcher.start()
        self.addCleanup(patcher.stop)
        cmd = self.host(max_desks=2)
        desks = {"desk-a": "a", "desk-b": "b"}
        b = {}
        for desk in desks:
            r = cmd("desk", {"action": "start", "desk": desk, "kind": "browser", "width": 800, "height": 600})
            self.assertEqual(r["op"], "ack", r)
        for desk in desks:
            shot = cmd("screen", {"desk": desk, "max_width": 400})   # starts the desk's browser in its sandbox
            b[desk] = page = self.plugin.desk_browsers.get(desk)
            self.assertEqual(shot["op"], "ack", "%r\nthe sandbox said: %s" % (shot, "\n".join(page.stderr_tail) if page else "(no browser)"))
            self.assertEqual((page.sandbox[1], page.profile, page.download_dir), ("desk-sandbox", SANDBOX_PROFILE, SANDBOX_DOWNLOADS))
            self.assertEqual(page._downloads_state, "deny", "a desk for other people downloads nothing")
        procs = {desk: page.proc for desk, page in b.items()}   # each desk's sandbox (a browser forgets its own on close)
        self.assertNotEqual(procs["desk-a"].pid, procs["desk-b"].pid)

        save = "(()=>{const a=document.createElement('a');a.href=URL.createObjectURL(new Blob(['task %s']));" \
               "a.download='%s';document.body.append(a);a.click();return true})()"

        def show(url):
            """The desk's page at url, once loaded: its text."""
            page._mark()
            nav = page.call("Page.navigate", {"url": url})
            self.assertNotIn("errorText", nav, nav)
            self.assertTrue(page._wait_for(("Page.loadEventFired",), 20), "desk %s did not load %s" % (desk, url))
            return page._eval("document.body.innerText") or ""

        for desk, t in desks.items():
            page = b[desk]
            page._eval("document.body.innerHTML='<input id=f>';document.getElementById('f').focus();true")
            r = cmd("input", {"action": "type", "text": "task " + t, "desk": desk})
            self.assertEqual(r["op"], "ack", r)
            # What a site's sign-in leaves: a cookie of the same name on the same site, a different value per task.
            self.assertEqual(page.restore_cookies([{"name": "sid", "value": "task-" + t, "domain": "shop.example", "path": "/"}]), 1)
            # The desk's own refusal, told to report what it refuses: the download ends canceled before anything else.
            page.call("Browser.setDownloadBehavior", {"behavior": "deny", "eventsEnabled": True}, session=False)
            page._eval(save % (t, "refused-%s.txt" % t))
            self.assertEqual(events.ended("refused-%s.txt" % t, 20), ["canceled"], "desk %s refused its download" % desk)
            page.call("Browser.setDownloadBehavior", {"behavior": "allow", "downloadPath": SANDBOX_DOWNLOADS, "eventsEnabled": True}, session=False)
            page._eval(save % (t, "task-%s.txt" % t))
            self.assertEqual(events.ended("task-%s.txt" % t, 20), ["completed"], "desk %s saved its file" % desk)

        for desk, t in desks.items():
            page = b[desk]
            self.assertEqual(page._eval("document.getElementById('f').value"), "task " + t, "typing went to its own desk only")
            self.assertEqual([(c["name"], c["value"]) for c in page.session_cookies() if c["domain"] == "shop.example"],
                             [("sid", "task-" + t)], "each desk has its own cookies")
            listing = show("file://%s/" % SANDBOX_DOWNLOADS)   # a completed download has its final name already
            files = sorted(re.findall(r"^([\w.-]+\.(?:txt|crdownload))\t", listing, re.M))   # a part-written one too
            self.assertEqual(files, ["task-%s.txt" % t], "desk %s: only its own download, the refused one nowhere\n%s" % (desk, listing))
            self.assertEqual(show("file://%s/task-%s.txt" % (SANDBOX_DOWNLOADS, t)).strip(), "task " + t, "the file holds its own task's text")

        r = cmd("desk", {"action": "stop", "desk": "desk-a"})
        self.assertEqual(r["op"], "ack", r)
        self.assertIsNotNone(procs["desk-a"].poll(), "desk a's sandbox ended with it")
        self.assertIsNone(procs["desk-b"].poll(), "desk b runs on")
        self.assertEqual([c["value"] for c in b["desk-b"].session_cookies() if c["domain"] == "shop.example"], ["task-b"])
        listed = cmd("desk", {"action": "list"})
        self.assertEqual([d["desk"] for d in listed["data"]["desks"]], ["desk-b"], listed)
        r = cmd("desk", {"action": "stop", "desk": "desk-b"})
        self.assertEqual(r["op"], "ack", r)
        self.assertIsNotNone(procs["desk-b"].poll())
        self.assertEqual([d.name for d in Path("/tmp").glob("openvibe-desk-*")], [], "both sandboxes removed their roots")


if __name__ == "__main__":
    unittest.main()
