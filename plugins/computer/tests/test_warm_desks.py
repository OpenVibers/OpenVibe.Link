"""Warm browsers on a desk host for other people (desk_warm, Link v0.95, warm.py): a browser started ahead in its own
sandbox, taken by ONE new browser desk so its first page does not wait for the browser's cold start; it gives way to a
desk that needs its room, and a desk with nothing warm starts its own browser as before."""
import io
import os
import shutil
import sys
import tempfile
import threading
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import SANDBOX_DOWNLOADS, SANDBOX_PROFILE, Computer  # noqa: E402
from openvibe_computer import browser as browser_module  # noqa: E402
from openvibe_computer.browser import Browser, BrowserError  # noqa: E402
from openvibe_computer import Fault  # noqa: E402
from openvibe_computer import link_egress  # noqa: E402
from openvibe_computer.link_egress import LATE, LinkComputer  # noqa: E402
from openvibe_computer.warm import NEXT_S, RENEW_S, WarmBrowsers  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402
from test_desk import FakePageBrowser  # noqa: E402
from test_lent_desktops import FakeLent  # noqa: E402

NODE = "/usr/local/bin/openvibe-link"


class LateSandbox:
    """`openvibe-link desk-sandbox --link-egress-late` as the plugin sees it (its Go side: TestBindLateDesk...): the
    plugin writes the desk's name on its stdin, it answers on its stdout (None: it never answers)."""

    def __init__(self, page, answer):
        r_in, w_in = os.pipe()
        r_out, w_out = os.pipe()
        self.stdin, self.stdout, self.named = os.fdopen(w_in, "wb"), os.fdopen(r_out, "rb"), []

        def run():
            with os.fdopen(r_in, "rb") as name, os.fdopen(w_out, "wb") as out:
                line = name.readline().decode().strip()
                if line:
                    self.named.append(line)
                    page.calls.append(("bound", line))
                if answer is not None:
                    out.write(answer)
                    out.flush()
                name.read()   # held open until the plugin closes its end
        threading.Thread(target=run, daemon=True).start()


class Page(FakePageBrowser):
    """A browser desk's browser, recorded, that also says what size a desk gave it and runs its start hook."""
    late_answer = b"bound\n"   # what a warm cloud browser's sandbox answers when a lease names its desk

    def __init__(self, *a, **kw):
        super().__init__(*a, **kw)
        self.sizes, self.after_start, self.start_s = [], None, 0.0
        self.sandbox = None    # the desk-sandbox argv it runs under (the plugin's, as _new_browser gives it)
        self.spawned = None    # that argv as it was when the process started: later changes reach no process
        self.wont_end = False  # its exit cannot be confirmed (Browser.close's "browser exit could not be confirmed")

    def _started(self):   # the real one starts on its first page or open, then runs its hook once
        if self.spawned is None:
            self.spawned = list(self.sandbox or [])
            if getattr(self, "egress_late", False):   # spawned with pipes to its sandbox (browser.py)
                self.proc = LateSandbox(self, self.late_answer)
        hook, self.after_start = self.after_start, None
        if hook:
            hook()

    def close(self, graceful=False):
        if self.wont_end:
            raise BrowserError("hardware", "browser exit could not be confirmed")
        super().close(graceful)

    def page(self):
        super().page()
        self._started()

    def open(self, url):
        self._started()
        return super().open(url)

    def resize(self, width, height):
        self.sizes.append((width, height))
        self.window = self.page_size = (width, height)


@unittest.skipUnless(sys.platform.startswith("linux"),
                     "a warm desk is only for a desk host with desk_isolation sandbox, which is Linux only")
class WarmDeskTest(unittest.TestCase):
    def boot(self, free_mb=64000, cls=Computer, **config):
        self.out = Out()
        self.desk_dir = tempfile.mkdtemp(prefix="ov-desks-")
        self.addCleanup(lambda: shutil.rmtree(self.desk_dir, ignore_errors=True))
        self.made, self.lent, self.logs, self.now = [], [], [], [1000.0]
        memory = mock.patch("openvibe_computer.mem_available_mb", return_value=free_mb)
        self.free = memory.start()
        self.addCleanup(memory.stop)

        def factory(binary, profile, headless, env=None):
            b = Page(binary, profile, headless, env)
            b.sandbox = self.plugin._sandbox_argv(binary)
            self.made.append(b)
            return b

        def lent():
            d = FakeLent()
            self.lent.append(d)
            return d
        self.plugin = cls(env={"OPENVIBE_LINK_EXE": NODE}, platform="linux", which=lambda n: "/usr/bin/" + n,
                               browser_factory=factory, sandbox_desktop_factory=lent,
                               resolve=lambda host: ["93.184.216.34"])
        self.plugin.log = lambda fmt, *a: self.logs.append(fmt % a)
        self.plugin.warm.clock = lambda: self.now[0]
        self.plugin.warm.spawn = lambda fn: fn()   # starts and ends in the test's own thread
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": "trusted", "notify": False, "desk_dir": self.desk_dir,
                                                    "desk_isolation": "sandbox", **config}})
        self.n = 0

    def cmd(self, kind, value):
        self.n += 1
        cid = "w%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        return reply(self.out, cid)

    def start(self, name, kind="browser", **size):
        r = self.cmd("desk", dict({"action": "start", "desk": name, "kind": kind}, **size))
        self.assertEqual(r["op"], "ack", r)

    def later(self, s=NEXT_S + 1):
        self.now[0] += s
        self.plugin.poll()

    def test_two_leases_never_share_a_browser_sandbox_profile_or_port(self):
        self.boot(max_desks=4)
        self.assertEqual(self.plugin.warm.want, 1, "one by default on a desk host with room")
        self.plugin.poll()
        [w1] = self.made
        self.assertEqual(w1.calls, [("page",)], "started, blank and unused")
        self.assertEqual((w1.profile, w1.headless, w1.download_dir, w1.allow_downloads, w1.window),
                         (SANDBOX_PROFILE, True, SANDBOX_DOWNLOADS, False, (1280, 800)), "a fresh profile in its own sandbox")
        self.assertEqual(self.cmd("desk", {"action": "list"})["data"]["desks"], [], "a warm browser is nobody's desk")

        self.start("desk-a", width=1000, height=600)
        self.assertEqual(w1.sizes, [(1000, 600)], "resized to what was asked")
        self.plugin.poll()
        self.assertEqual(len(self.made), 1, "the next one starts a few seconds later")
        self.later()
        [_, w2] = self.made
        self.start("desk-b")
        for desk, url in (("desk-a", "https://a.example/"), ("desk-b", "https://b.example/")):
            self.assertEqual(self.cmd("browser", {"action": "open", "url": url, "desk": desk})["op"], "ack")
        self.assertIs(self.plugin.desk_browsers["desk-a"], w1)
        self.assertIs(self.plugin.desk_browsers["desk-b"], w2)
        self.assertEqual(len(self.made), 2, "each desk took its own warm browser and started none of its own")
        self.assertNotIn(("open", "https://b.example/"), w1.calls)
        self.assertNotIn(("open", "https://a.example/"), w2.calls)
        self.assertFalse([a for a in self.plugin._browser_args() if "remote-debugging-port" in a], "a pipe, never a port")

        self.cmd("desk", {"action": "stop", "desk": "desk-a"})
        self.assertFalse(w1.alive(), "used by one lease, then it ends like any other")
        self.later()
        self.start("desk-c")
        self.assertIs(self.plugin.desk_browsers["desk-c"], self.made[2], "a new one, never the last desk's")
        self.assertEqual(len({id(b) for b in self.made}), 3)
        self.assertTrue(any("desk desk-a: its browser was ready" in m and "warm" in m for m in self.logs), self.logs)

    def test_a_warm_browser_gives_way_to_a_desk_that_needs_its_room(self):
        self.boot(max_desks=2, desk_shared_kinds=["browser", "desktop"])
        self.plugin.poll()
        [w1] = self.made
        self.start("desk-d", kind="desktop")
        self.start("desk-e", kind="desktop")   # 2 + 2 of 4: only without the warm one
        self.assertFalse(w1.alive(), "it gave way at once")
        self.assertEqual(self.plugin.warm.cost(), 0)
        self.later()
        self.assertEqual(len(self.made), 1, "no room: none starts while both desktops run")
        self.cmd("desk", {"action": "stop", "desk": "desk-e"})
        self.later()
        self.assertEqual(len(self.made), 2, "room again: the next one starts")

    def test_a_cloud_desk_never_takes_a_warm_browser_its_egress_is_in_its_own_start(self):
        # The live plugin is LinkComputer (__main__.py): a cloud desk's browser is spawned with --link-egress-desk, so it
        # browses through the Network's plan and caps. A warm one was spawned without it and would browse directly.
        self.boot(cls=LinkComputer, max_desks=4)
        self.plugin.poll()
        [w1] = self.made
        cloud = "desk-s0123456789abcdef"
        self.start(cloud)
        self.assertNotIn(cloud, self.plugin.desk_browsers, "no warm browser handed to a cloud desk")
        self.assertEqual(self.cmd("browser", {"action": "open", "url": "https://a.example/", "desk": cloud})["op"], "ack")
        b = self.plugin.desk_browsers[cloud]
        self.assertIsNot(b, w1)
        self.assertEqual(b.spawned[b.spawned.index("--link-egress-desk"):][:2], ["--link-egress-desk", cloud],
                         "its own browser, spawned with the Network's egress")
        self.assertNotIn("--link-egress-desk", w1.spawned)
        self.assertTrue(w1.alive() and self.plugin.warm.cost() == 1, "the warm one stays for a desk it fits")
        self.start("desk-a")   # not a cloud desk: its browser starts as a warm one did
        self.assertIs(self.plugin.desk_browsers["desk-a"], w1)

    CLOUD_A, CLOUD_B = "desk-s0123456789abcdef", "desk-sfedcba9876543210"

    def cloud_host(self):
        """A desk host whose desks are cloud desks: after its first one (cold), warm browsers start as a cloud desk's."""
        self.boot(cls=LinkComputer, max_desks=4)
        self.plugin.poll()
        [plain] = self.made
        self.start("desk-s000000000000000f")
        self.cmd("browser", {"action": "open", "url": "https://first.example/", "desk": "desk-s000000000000000f"})
        self.later()
        self.assertFalse(plain.alive(), "the plain warm browser ended: no cloud desk would take it")
        warm = self.made[-1]
        self.assertIn(LATE, warm.spawned[:warm.spawned.index("--")], "spawned with its bridge in place, unbound")
        self.assertNotIn("--link-egress-desk", warm.spawned)
        self.assertEqual((warm.calls, warm.proc.named), ([("page",)], []), "blank, unused, and named to no lease")
        return warm

    def test_a_cloud_desk_takes_a_warm_browser_started_as_one_its_plan_bound_before_its_first_command(self):
        warm = self.cloud_host()
        self.start(self.CLOUD_A)
        self.assertIs(self.plugin.desk_browsers[self.CLOUD_A], warm)
        self.assertEqual(warm.proc.named, [], "taken, but nothing goes through it before its first command")
        url = "https://a.example/"
        self.assertEqual(self.cmd("browser", {"action": "open", "url": url, "desk": self.CLOUD_A})["op"], "ack")
        self.assertEqual(warm.proc.named, [self.CLOUD_A], "its sandbox was told the lease's desk, once")
        self.assertLess(warm.calls.index(("bound", self.CLOUD_A)), warm.calls.index(("open", url)),
                        "the lease's plan was bound before its first page")
        self.assertIs(self.plugin.desk_browsers[self.CLOUD_A], warm)
        self.assertEqual(warm.sandbox[-3:], ["--link-egress-desk", self.CLOUD_A, "--"],
                         "a restart of it starts as this cloud desk's own browser")
        self.assertNotIn(LATE, warm.sandbox)
        self.cmd("browser", {"action": "open", "url": "https://a.example/2", "desk": self.CLOUD_A})
        self.assertEqual(warm.proc.named, [self.CLOUD_A], "bound once")
        self.assertTrue(any("desk %s: its browser was ready" % self.CLOUD_A in m and "warm" in m for m in self.logs))
        self.assertTrue(any("desk %s: its warm browser took this desk's browsing plan in" % self.CLOUD_A in m
                            for m in self.logs), self.logs)

    def test_two_cloud_leases_never_share_a_warm_browser_or_its_bridge(self):
        w1 = self.cloud_host()
        self.start(self.CLOUD_A)
        self.later()
        w2 = self.made[-1]
        self.assertIsNot(w1, w2)
        self.start(self.CLOUD_B)
        for desk in (self.CLOUD_A, self.CLOUD_B):
            self.assertEqual(self.cmd("browser", {"action": "open", "url": "https://x.example/", "desk": desk})["op"], "ack")
        self.assertEqual((w1.proc.named, w2.proc.named), ([self.CLOUD_A], [self.CLOUD_B]), "each sandbox bound its own lease")
        self.assertIsNot(w1.proc, w2.proc)
        self.assertEqual((self.plugin.desk_browsers[self.CLOUD_A], self.plugin.desk_browsers[self.CLOUD_B]), (w1, w2))

    def test_a_plan_that_cannot_be_bound_ends_the_warm_browser_and_a_cold_one_starts(self):
        for answer in (b"refused\n", None):   # the Link refused it (and ended it), or no answer in time
            with mock.patch.object(Page, "late_answer", answer), mock.patch.object(link_egress, "BIND_S", 0.2):
                warm = self.cloud_host()
                self.start(self.CLOUD_A)
                self.assertEqual(self.cmd("browser", {"action": "open", "url": "https://a.example/", "desk": self.CLOUD_A})["op"],
                                 "ack", answer)
            self.assertFalse(warm.alive(), "ended: it never carried anything")
            self.assertNotIn(("open", "https://a.example/"), warm.calls)
            b = self.plugin.desk_browsers[self.CLOUD_A]
            self.assertIsNot(b, warm)
            self.assertEqual(b.spawned[b.spawned.index("--link-egress-desk"):][:2], ["--link-egress-desk", self.CLOUD_A],
                             "the desk's own browser, with its egress from its start")
            self.assertNotIn(LATE, b.spawned)
            self.assertTrue(any("could not take this desk's browsing plan" in m for m in self.logs), self.logs)

    def test_a_cloud_warm_browser_goes_to_no_other_desk_nor_to_a_special_lease(self):
        warm = self.cloud_host()
        with mock.patch.object(self.plugin, "_set_task_origins",
                               lambda b, origins: setattr(b, "allowed_origins", tuple(origins or ()))):
            r = self.cmd("desk", {"action": "start", "desk": self.CLOUD_A, "kind": "browser", "profile": "kept"})
            self.assertEqual(r["op"], "nack", "a desk host keeps no profiles")
            self.assertEqual((self.plugin.warm.cost(), warm.proc.named), (1, []), "untouched by a refused lease")
            self.start(self.CLOUD_B)
            self.assertIs(self.plugin.desk_browsers[self.CLOUD_B], warm)
            # Exact origins are fixed in a browser's start: the warm one ends unbound, the task's own starts.
            warm.allowed_origins = None   # as a real Browser started for no task
            r = self.cmd("browser", {"action": "open", "url": "https://b.example/", "desk": self.CLOUD_B,
                                     "origins": ["https://b.example"]})
            self.assertEqual(r["op"], "ack", r)
        self.assertFalse(warm.alive())
        self.assertEqual(warm.proc.named, [], "never bound: it carried nothing")
        self.assertIsNot(self.plugin.desk_browsers[self.CLOUD_B], warm)
        self.later()
        late = self.made[-1]
        self.assertTrue(late.egress_late)
        self.start("desk-a")   # not a cloud desk: never one whose bridge waits for a cloud desk's plan
        self.assertNotIn("desk-a", self.plugin.desk_browsers)
        self.assertTrue(late.alive())
        self.later()
        self.assertFalse(late.alive(), "the next warm ones start as this host's desks now do")
        self.assertNotIn(LATE, self.made[-1].spawned)

    def test_what_gives_way_has_ended_before_the_desk_that_needs_its_room_starts(self):
        self.boot(max_desks=2, desk_shared_kinds=["browser", "desktop"])
        later = []
        self.plugin.warm.spawn = later.append   # in the background, as on a host: run only when the test says
        self.plugin.poll()
        later.pop()()
        [w1] = self.made
        seen = []
        real = FakeLent.start

        def start(lent, width=1280, height=800):
            seen.append([b.alive() for b in self.made])
            return real(lent, width, height)
        with mock.patch.object(FakeLent, "start", start):
            self.start("desk-d", kind="desktop")
            self.start("desk-e", kind="desktop")   # 2 + 2 of 4: only without the warm one
        self.assertEqual(seen, [[True], [False]], "the warm browser had ended when the second desktop started")
        self.assertEqual(later, [], "nothing left to end in the background")

    def test_a_taken_warm_browser_that_will_not_end_stays_counted_and_is_ended_later(self):
        self.boot(max_desks=4)
        self.plugin.poll()
        [w1] = self.made
        w1.wont_end = True

        def resize(width, height):
            raise BrowserError("hardware", "the page did not answer")
        w1.resize = resize
        self.start("desk-a", width=1000, height=600)   # the desk starts; its first command starts its own browser
        self.assertNotIn("desk-a", self.plugin.desk_browsers)
        self.assertEqual(self.plugin.warm.stuck, [w1], "not forgotten: the next stop reaches it")
        self.assertEqual(self.plugin.warm.cost(), 1, "it still holds its share of the machine")
        w1.wont_end = False
        self.plugin.warm.stop_all()
        self.assertFalse(w1.alive())
        self.assertEqual((self.plugin.warm.stuck, self.plugin.warm.cost()), ([], 0))

    def test_none_starts_while_the_machine_is_short_of_memory(self):
        self.boot(free_mb=1024, max_desks=4)   # a desk's 1024 MB and the machine's spare do not fit
        self.plugin.poll()
        self.assertEqual(self.made, [])
        self.free.return_value = 8192
        self.later()
        self.assertEqual(len(self.made), 1)

    def test_with_nothing_warm_a_desk_starts_its_own_browser_and_says_so(self):
        self.boot(max_desks=4, desk_warm=0)
        self.plugin.poll()
        self.assertEqual(self.made, [])
        self.start("desk-a", width=1000, height=600)
        self.assertEqual(self.cmd("browser", {"action": "open", "url": "https://a.example/", "desk": "desk-a"})["op"], "ack")
        [b] = self.made
        self.assertEqual((b.window, b.sizes), ((1000, 600), []), "started at the desk's size, as before")
        self.assertTrue(any("desk desk-a: its browser started in" in m and "cold" in m for m in self.logs), self.logs)

    def test_desk_warm_is_off_everywhere_else(self):
        self.boot(max_desks=1)
        self.assertEqual(self.plugin.warm.want, 0, "a host with room for one desk keeps none by default")
        self.boot(max_desks=4, desk_warm=5)
        self.assertEqual(self.plugin.warm.want, 2, "at most two")
        plugin = Computer(env={}, platform="linux", which=lambda n: "/usr/bin/" + n)
        plugin.setup({"level": "trusted", "desk_warm": 2, "max_desks": 4})
        self.assertEqual(plugin.warm.want, 0, "never on a machine that is not a desk host for other people")


class NoWarmOffLinuxTest(unittest.TestCase):
    """Runs on every platform: nothing warm ever starts on Windows or macOS."""

    def plugin(self, platform):
        self.made = []

        def factory(binary, profile, headless, env=None):
            b = Page(binary, profile, headless, env)
            self.made.append(b)
            return b
        return Computer(env={"OPENVIBE_LINK_EXE": NODE}, platform=platform, which=lambda n: "/usr/bin/" + n,
                        browser_factory=factory, resolve=lambda host: ["93.184.216.34"])

    def test_a_desk_host_is_refused_off_linux_and_keeps_nothing_warm(self):
        for platform in ("win32", "darwin"):
            p = self.plugin(platform)
            with self.assertRaises(Fault, msg=platform) as e:
                p.setup({"level": "trusted", "desk_isolation": "sandbox", "max_desks": 4, "desk_warm": 2})
            self.assertIn("needs Linux", e.exception.message)
            self.assertEqual(p.warm.want, 0, platform)
            p.poll()
            self.assertEqual(self.made, [], platform)

    def test_nothing_warm_starts_off_linux_even_if_the_pool_is_told_to(self):
        for platform in ("win32", "darwin"):
            p = self.plugin(platform)
            p.desk_isolation, p.desk_shared_kinds = "sandbox", ("browser",)   # as if configured: the code must still say no
            p.warm.want = 2
            p.warm.spawn = lambda fn: fn()
            with mock.patch("openvibe_computer.mem_available_mb", return_value=64000):
                self.assertFalse(p._warm_room(), platform)
                p.poll()
                p.poll()
            self.assertEqual(self.made, [], platform)
            self.assertEqual(p.warm.cost(), 0, platform)


class WarmPoolTest(unittest.TestCase):
    def pool(self):
        self.now, self.stamp, self.logs, self.made, self.fail = [0.0], ["v1"], [], [], [False]

        def start(made):
            if self.fail[0]:
                raise BrowserError("hardware", "it did not start")
            b = Page("/usr/bin/chromium", SANDBOX_PROFILE, True)
            self.made.append(b)
            return b
        p = WarmBrowsers(start=start, stamp=lambda: self.stamp[0], room=lambda: True,
                         log=lambda fmt, *a: self.logs.append(fmt % a), clock=lambda: self.now[0], spawn=lambda fn: fn())
        p.want = 1
        return p

    def test_renewed_after_an_hour_and_after_a_browser_update(self):
        p = self.pool()
        p.tick()
        [b1] = self.made
        self.now[0] = RENEW_S - 1
        p.tick()
        self.assertEqual(len(self.made), 1)
        self.now[0] = RENEW_S
        p.tick()
        self.assertFalse(b1.alive())
        [_, b2] = self.made
        self.stamp[0] = "v2"
        p.tick()
        self.assertFalse(b2.alive(), "a browser update renews it")
        self.assertEqual(len(self.made), 3)

    def test_one_still_starting_ends_at_once_when_it_gives_way_and_is_no_failure(self):
        p = self.pool()
        seen = []

        def start(made):
            b = Page("/usr/bin/chromium", SANDBOX_PROFILE, True)
            made(b)
            self.assertEqual(p.cost(), 1, "the one starting is counted")
            p.give_way(1)   # a desk needs its room while it is still starting (another thread, on a host)
            seen.append((b.alive(), p.cost()))
            raise BrowserError("not_ready", "this browser was stopped")   # what its start answers once it was closed
        p.start = start
        p.tick()
        self.assertEqual(seen, [(False, 0)], "ended before give_way returned, and no longer counted")
        self.assertEqual((p.starting, p.fails, p.not_before), (False, 0, 0.0), "ended on purpose: no pause")
        stopped = []

        def start_then_stop(made):
            b = Page("/usr/bin/chromium", SANDBOX_PROFILE, True)
            made(b)
            p.stop_all()
            stopped.append(b.alive())
            return b   # its start came up all the same
        p.start = start_then_stop
        p.tick()
        self.assertEqual(stopped, [False], "a stop while it starts ends it at once too")
        self.assertEqual((p.starting, p.cost(), p.ready, p.stuck), (False, 0, [], []))

    def test_one_that_keeps_dying_is_replaced_with_growing_pauses(self):
        p = self.pool()
        pauses = []
        for _ in range(4):
            p.tick()
            self.made[-1].on = False   # it died
            p.tick()
            pauses.append(p.not_before - self.now[0])
            self.now[0] = p.not_before
        self.assertEqual(pauses, [5.0, 10.0, 20.0, 40.0])
        self.fail[0] = True
        p.tick()
        self.assertEqual(p.not_before - self.now[0], 80.0, "a start that fails counts the same")
        self.assertIsNone(p.take())


class FirstOpenTest(unittest.TestCase):
    def test_a_first_page_that_could_not_open_is_tried_once_more(self):
        b = Browser("/usr/bin/chromium", "/nonexistent")
        answers = [{"errorText": "net::ERR_NETWORK_CHANGED"}, {"frameId": "f"}, {"errorText": "net::ERR_NAME_NOT_RESOLVED"}]
        sent = []

        def call(method, params=None, **kw):
            sent.append(method)
            return answers.pop(0)
        with mock.patch.object(b, "start"), mock.patch.object(b, "_mark", return_value="s"), \
                mock.patch.object(b, "_wait_for"), mock.patch.object(b, "summary", return_value={"url": "u"}), \
                mock.patch.object(b, "call", side_effect=call), mock.patch.object(browser_module.time, "sleep"):
            self.assertEqual(b.open("https://example.org/"), {"url": "u"})
            self.assertEqual(sent, ["Page.navigate", "Page.navigate"])
            with self.assertRaises(BrowserError) as e:
                b.open("https://example.org/")
        self.assertIn("could not open", e.exception.message)
        self.assertEqual(sent, ["Page.navigate"] * 3, "only a browser's first page is tried twice")


if __name__ == "__main__":
    unittest.main()
