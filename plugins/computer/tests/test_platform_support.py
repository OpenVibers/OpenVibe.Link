"""The platform block of describe (plan DESK-02): one exact status per surface for each OS, never a promise the OS
does not keep (background work on the owner's own screen, a macOS permission the plugin cannot see, a phone).

Hermetic: every tool comes from the fixture's which, and the macOS app and headless-shell paths the plugin would look
for on this machine's disk are emptied, so a browser installed on the machine running the tests is never seen."""
import os
import sys
import tempfile
import time
import unittest
from types import SimpleNamespace
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer  # noqa: E402
from openvibe_plugin import Fault  # noqa: E402
from openvibe_computer import browser as browser_mod  # noqa: E402
from openvibe_computer.support import STATUSES  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402
from test_desk import FakeDesk, FakePageBrowser, FakeProc  # noqa: E402

ALL = {"import", "xdotool", "grim", "Xvfb", "metacity", "chromium", "screencapture", "cliclick"}
NODE = "/usr/local/bin/openvibe-link"
REAL_ISFILE = os.path.isfile


class FakeLentDesktop:
    """A desk host's sandboxed desktop: available when nothing it needs is missing."""

    def __init__(self, ok=True):
        self.ok = ok

    def available(self):
        return self.ok

    def window_manager(self):
        return "openbox"


def hermetic():
    """No browser or headless shell from this machine's own disk: only what the fixture's which names."""
    return mock.patch.multiple(browser_mod, MAC_APPS=(), HEADLESS_SHELL_PATHS=())


def plugin_for(platform, env, tools=ALL, lent_desktop=True, **config):
    which = lambda name: "/usr/bin/" + name if name in tools else None  # noqa: E731
    plugin = Computer(env=env, platform=platform, which=which,
                      sandbox_desktop_factory=lambda: FakeLentDesktop(lent_desktop))
    with hermetic():
        caps = plugin.describe({"level": "trusted", "roots": [tempfile.gettempdir()], "notify": False, **config})
    return plugin, caps


def caps_for(platform, env, tools=ALL, lent_desktop=True, **config):
    return plugin_for(platform, env, tools, lent_desktop, **config)[1]


def statuses(block):
    for name, s in block["surfaces"].items():
        assert s["status"] in STATUSES and s["why"], (name, s)
    return {name: s["status"] for name, s in block["surfaces"].items()}


def surfaces(platform, env, tools=ALL, **config):
    caps = caps_for(platform, env, tools, **config)
    block = caps["platform"]
    return caps, block["session"], statuses(block)


class PlatformSupportTest(unittest.TestCase):
    def test_four_statuses_verified_native_limited_fallback_unknown_unavailable(self):
        self.assertEqual(STATUSES, ("native", "limited", "unknown", "unavailable"))

    def test_linux_x11_drives_its_screen_and_works_in_the_background_on_a_desk(self):
        caps, session, st = surfaces("linux", {"DISPLAY": ":0"})
        self.assertEqual(session, "x11")
        self.assertEqual(st, {"screen": "native", "input": "native", "background": "limited",
                              "desk_desktop": "limited", "desk_browser": "limited"})
        self.assertIn("screen", caps)
        self.assertIn("input", caps)

    def test_wayland_has_no_input_and_its_screen_is_not_verified(self):
        caps, session, st = surfaces("linux", {"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"})
        self.assertEqual((session, st["screen"], st["input"]), ("wayland", "unknown", "unavailable"),
                         "grim works only on a compositor that allows screencopy: seen only by trying")
        self.assertNotIn("input", caps, "the capability and the status agree")
        _, _, st = surfaces("linux", {"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"}, tools={"import"})
        self.assertEqual(st["screen"], "limited", "an X11 tool on Wayland sees only XWayland windows: a fallback")
        _, _, st = surfaces("linux", {"WAYLAND_DISPLAY": "wayland-0"}, tools=set())
        self.assertEqual(st["screen"], "unavailable")

    def test_macos_waits_on_permissions_it_cannot_see(self):
        _, session, st = surfaces("darwin", {})
        self.assertEqual(session, "macos")
        self.assertEqual((st["screen"], st["input"]), ("unknown", "unknown"))
        self.assertEqual(st["desk_desktop"], "unavailable", "whole desks are Linux only")
        _, _, st = surfaces("darwin", {}, tools={"screencapture"})
        self.assertEqual(st["input"], "unavailable", "no cliclick")

    def test_windows_is_honest_about_what_is_missing(self):
        _, session, st = surfaces("win32", {})
        self.assertEqual(session, "windows")
        self.assertEqual(st, {"screen": "unavailable", "input": "unavailable", "background": "unavailable",
                              "desk_desktop": "unavailable", "desk_browser": "unavailable"})

    def test_a_phone_is_presence_not_control_whatever_is_installed(self):
        for platform in ("android", "ios"):
            caps, session, st = surfaces(platform, {"DISPLAY": ":0"})
            self.assertEqual(session, "mobile")
            self.assertEqual(set(st.values()), {"unavailable"}, (platform, st))
            for key in ("screen", "input", "browser", "desk", "desk.stream"):
                self.assertNotIn(key, caps, (platform, "an installed browser makes no desk on a phone"))
            self.assertFalse(caps.get("terminal", {}).get("desks"), platform)

    def test_a_phone_offers_nothing_but_its_presence_and_runs_no_command(self):
        # Presence only means the whole descriptor, not just the screen: files, terminal and probe are switched on by
        # default, and a phone still offers none of them, nor runs one.
        env = {"DISPLAY": ":0", "OPENVIBE_LINK_EXE": NODE}
        for platform in ("android", "ios"):
            _, lent = plugin_for(platform, env, desk_isolation="sandbox", desk_shared_kinds=["browser", "desktop"])
            self.assertEqual(lent, {}, "lending desks needs Linux: refused, nothing offered")
            plugin, caps = plugin_for(platform, env, allow_exec=True, probe=True)
            self.assertEqual(sorted(caps), ["platform"], platform)
            self.assertEqual(caps["platform"]["session"], "mobile")
            self.assertEqual(set(statuses(caps["platform"]).values()), {"unavailable"}, platform)
            for kind, value in (("fs", {"op": "list", "path": tempfile.gettempdir()}), ("exec", {"argv": ["true"]}),
                                ("probe", {"url": "http://192.168.1.1/"}), ("screen", {}), ("input", {"action": "move"}),
                                ("desk", {"op": "list"})):
                with self.assertRaises(Fault) as got:
                    plugin.handle(SimpleNamespace(id="c1", kind=kind, value=value, deadline=time.monotonic() + 30))
                self.assertEqual(got.exception.code, "unsupported", (platform, kind))

    def test_input_off_is_not_offered_on_a_private_desk(self):
        caps, _, st = surfaces("linux", {"DISPLAY": ":0"}, allow_input=False)
        self.assertNotIn("input", caps)
        self.assertEqual(caps["desk"]["kinds"], ["desktop", "browser"])
        self.assertIs(caps["desk"]["input"], False, "handle refuses input on every desk when allow_input is off")
        self.assertIs(caps["desk"]["screen"], True, "the desk is still seen")
        self.assertEqual((st["desk_desktop"], st["desk_browser"]), ("limited", "limited"))
        for name in ("desk_desktop", "desk_browser"):
            self.assertIn("allow_input", caps["platform"]["surfaces"][name]["why"], name)
        self.assertNotIn("xdotool", caps["platform"]["surfaces"]["desk_desktop"]["why"],
                         "no tool is missing for input the owner turned off")
        caps = caps_for("linux", {"DISPLAY": ":0"})
        self.assertIs(caps["desk"]["input"], True, "on by default")
        for name in ("desk_desktop", "desk_browser"):
            self.assertNotIn("allow_input", caps["platform"]["surfaces"][name]["why"], name)

    def test_input_off_is_not_offered_on_a_lent_desk(self):
        env = {"DISPLAY": ":0", "OPENVIBE_LINK_EXE": NODE}
        for kinds in (["browser"], ["browser", "desktop"], ["desktop"]):
            config = {"desk_isolation": "sandbox", "desk_shared_kinds": kinds}
            caps = caps_for("linux", env, allow_input=False, **config)
            self.assertIs(caps["desk"]["input"], False, kinds)
            self.assertIs(caps["desk"]["screen"], True, kinds)
            for name, s in caps["platform"]["surfaces"].items():
                self.assertEqual(s["status"], "limited", (kinds, name))
                self.assertIn("allow_input", s["why"], (kinds, name))
            caps = caps_for("linux", env, **config)
            self.assertIs(caps["desk"]["input"], True, kinds)
            for name, s in caps["platform"]["surfaces"].items():
                self.assertNotIn("allow_input", s["why"], (kinds, name))

    def test_background_is_never_native_on_the_owners_screen(self):
        for platform, env in (("linux", {"DISPLAY": ":0"}), ("darwin", {}), ("win32", {})):
            _, _, st = surfaces(platform, env, tools={"import", "xdotool", "screencapture", "cliclick"})
            self.assertEqual(st["background"], "unavailable", platform)

    def test_installed_helpers_alone_offer_nothing_the_owner_turned_off(self):
        caps, _, st = surfaces("linux", {"DISPLAY": ":0"}, allow_input=False, allow_desk=False)
        self.assertNotIn("input", caps)
        self.assertNotIn("desk", caps)
        self.assertEqual(st, {"screen": "native", "input": "unavailable", "background": "unavailable",
                              "desk_desktop": "unavailable", "desk_browser": "unavailable"})
        caps, _, st = surfaces("linux", {"DISPLAY": ":0"}, allow_browser=False)
        self.assertEqual(caps["desk"]["kinds"], ["desktop"])
        self.assertEqual((st["desk_desktop"], st["desk_browser"], st["background"]),
                         ("limited", "unavailable", "limited"))
        caps, _, st = surfaces("darwin", {}, allow_browser=False)
        self.assertNotIn("desk", caps)
        self.assertEqual((st["desk_browser"], st["background"]), ("unavailable", "unavailable"),
                         "a browser installed but turned off is no background desk")

    def test_no_display_is_unavailable(self):
        _, session, st = surfaces("linux", {}, tools=set())
        self.assertEqual(session, "none")
        self.assertEqual(st, {"screen": "unavailable", "input": "unavailable", "background": "unavailable",
                              "desk_desktop": "unavailable", "desk_browser": "unavailable"})

    def test_a_desk_host_for_other_people_describes_only_the_isolated_desks_it_lends(self):
        env = {"DISPLAY": ":0", "OPENVIBE_LINK_EXE": NODE}
        for kinds, lent_desktop, offered in ((None, True, {"desk_browser"}),
                                             (["browser", "desktop"], True, {"desk_browser", "desk_desktop"}),
                                             (["browser", "desktop"], False, {"desk_browser"}),
                                             (["desktop"], True, {"desk_desktop"})):
            config = {"desk_isolation": "sandbox"}
            if kinds is not None:
                config["desk_shared_kinds"] = kinds
            caps = caps_for("linux", env, lent_desktop=lent_desktop, **config)
            self.assertEqual(sorted(caps), ["desk", "platform"], kinds)
            block = caps["platform"]
            self.assertEqual((block["os"], block["session"], block["isolation"]), ("linux", "sandbox", "sandbox"),
                             "nothing of the host's own session")
            self.assertEqual(set(statuses(block).values()), {"limited"}, kinds)
            self.assertEqual(set(block["surfaces"]), offered, kinds)
            self.assertEqual({"desk_" + k for k in caps["desk"]["kinds"]}, offered, "the block and the desk agree")

    def test_the_fixture_does_not_see_a_browser_installed_on_this_machine(self):
        # As on a macOS runner with Google Chrome in /Applications: the fixture's which names no browser, so none.
        seen = lambda path: path.startswith("/Applications/") or REAL_ISFILE(path)  # noqa: E731
        with mock.patch("os.path.isfile", side_effect=seen):
            caps, _, st = surfaces("darwin", {}, tools={"screencapture", "cliclick"})
        self.assertNotIn("browser", caps)
        self.assertEqual((st["desk_browser"], st["background"]), ("unavailable", "unavailable"))


class ActingPage(FakePageBrowser):
    """A desk's browser that takes the browser steps, recorded."""

    def click(self, selector=None, text=None):
        self.calls.append(("click", selector, text))
        return {"url": "https://example.org/", "title": "Example", "text": "", "links": []}

    def fill(self, selector, text):
        self.calls.append(("fill", selector, text))
        return {"done": True, "selector": selector, "chars": len(text)}

    def press(self, key):
        self.calls.append(("press", key))
        return {"url": "https://example.org/", "title": "Example", "text": "", "links": []}


class InputOffDeskTest(unittest.TestCase):
    """allow_input off refuses a desk's mouse and keyboard, not its browser steps or programs: the platform block says
    "seen only" exactly where nothing acts on the desk, and names what still does elsewhere (run against handle)."""

    def boot(self, env, **config):
        self.out, self.made, self.started = Out(), [], []
        desk_dir = tempfile.mkdtemp(prefix="ov-desks-")
        self.addCleanup(lambda: __import__("shutil").rmtree(desk_dir, ignore_errors=True))

        def browser(binary, profile, headless, env=None):
            b = ActingPage(binary, profile, headless, env)
            self.made.append(b)
            return b

        def popen(argv, **kw):
            self.started.append((argv, (kw.get("env") or {}).get("DISPLAY")))
            return FakeProc(argv, kw)
        made = []
        self.plugin = Computer(env=env, platform="linux", which=lambda n: "/usr/bin/" + n, browser_factory=browser,
                               desk_factory=lambda: made.append(FakeDesk(display=92 + len(made))) or made[-1],
                               popen=popen, resolve=lambda host: ["93.184.216.34"],
                               sandbox_desktop_factory=lambda: FakeLentDesktop(True))
        self.rt = Runtime(self.plugin, infile=__import__("io").StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [tempfile.gettempdir()], "notify": False,
                                                    "desk_dir": desk_dir, "allow_input": False, **config}})
        self.n = 0
        return self.out.msgs()[0]["capabilities"]

    def cmd(self, kind, value):
        self.n += 1
        cid = "p%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        return reply(self.out, cid)

    def browser_steps_act(self, desk):
        self.assertEqual(self.cmd("browser", {"action": "open", "url": "https://example.org/", "desk": desk})["op"], "ack")
        for step in ({"action": "click", "text": "More"}, {"action": "fill", "selector": "#q", "text": "hi"},
                     {"action": "press", "key": "Enter"}):
            self.assertEqual(self.cmd("browser", dict(step, desk=desk))["op"], "ack", step)
        self.assertEqual([c[0] for c in self.made[-1].calls if c[0] in ("click", "fill", "press")],
                         ["click", "fill", "press"], "the page was acted on with allow_input off")

    def test_a_browser_desk_still_takes_browser_steps(self):
        caps = self.boot({"DISPLAY": ":0"})
        why = caps["platform"]["surfaces"]["desk_browser"]["why"]
        self.assertEqual(self.cmd("desk", {"action": "start", "desk": "desk-b", "kind": "browser"})["op"], "ack")
        self.assertEqual(self.cmd("input", {"action": "type", "text": "hi", "desk": "desk-b"})["fault_code"], "unsupported")
        self.browser_steps_act("desk-b")
        self.assertNotIn("seen only", why)
        self.assertIn("allow_input", why)
        self.assertIn("browser steps", why)

    def test_a_whole_desk_still_takes_browser_steps_and_programs(self):
        caps = self.boot({"DISPLAY": ":0"})
        why = caps["platform"]["surfaces"]["desk_desktop"]["why"]
        self.assertEqual(self.cmd("desk", {"action": "start", "desk": "desk-w", "kind": "desktop"})["op"], "ack")
        self.assertEqual(self.cmd("input", {"action": "click", "x": 1, "y": 1, "desk": "desk-w"})["fault_code"], "unsupported")
        self.assertEqual(self.cmd("exec", {"argv": ["xdotool", "click", "1"], "desk": "desk-w", "detach": True})["op"], "ack")
        display = self.plugin.desks.env("desk-w")["DISPLAY"]
        self.assertNotEqual(display, ":0")
        self.assertIn((["xdotool", "click", "1"], display), self.started, "a program clicked on the desk's display")
        self.browser_steps_act("desk-w")
        self.assertNotIn("seen only", why)
        self.assertIn("browser steps", why)
        self.assertIn("programs", why)

    def test_a_whole_desk_with_nothing_else_acting_is_seen_only(self):
        caps = self.boot({"DISPLAY": ":0"}, allow_exec=False, allow_browser=False)
        self.assertEqual(caps["desk"]["kinds"], ["desktop"])
        why = caps["platform"]["surfaces"]["desk_desktop"]["why"]
        self.assertEqual(self.cmd("desk", {"action": "start", "desk": "desk-w", "kind": "desktop"})["op"], "ack")
        for kind, value in (("input", {"action": "click", "x": 1, "y": 1}), ("exec", {"argv": ["xdotool"], "detach": True}),
                            ("browser", {"action": "open", "url": "https://example.org/"})):
            self.assertEqual(self.cmd(kind, dict(value, desk="desk-w"))["fault_code"], "unsupported", kind)
        self.assertEqual((self.started, self.made), ([], []))
        self.assertIn("seen only", why)
        caps = self.boot({"DISPLAY": ":0"}, allow_browser=False)
        self.assertNotIn("browser steps", caps["platform"]["surfaces"]["desk_desktop"]["why"], "no browser is offered")

    def test_a_lent_browser_desk_still_takes_browser_steps_and_a_lent_desktop_is_seen_only(self):
        caps = self.boot({"DISPLAY": ":0", "OPENVIBE_LINK_EXE": NODE}, desk_isolation="sandbox",
                         desk_shared_kinds=["browser", "desktop"])
        lent = caps["platform"]["surfaces"]
        self.assertEqual(self.cmd("desk", {"action": "start", "desk": "desk-b", "kind": "browser"})["op"], "ack")
        self.browser_steps_act("desk-b")
        self.assertNotIn("seen only", lent["desk_browser"]["why"])
        self.assertIn("browser steps", lent["desk_browser"]["why"])
        self.assertIn("seen only", lent["desk_desktop"]["why"], "a lent desktop takes no browser step or program")


if __name__ == "__main__":
    unittest.main()
