import io
import os
import subprocess
import sys
import unittest
from types import SimpleNamespace
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
from openvibe_computer import Computer
from openvibe_computer.browser import Browser
from openvibe_computer.link_egress import LATE, LinkComputer, bind_late
from openvibe_plugin import Fault

CLOUD = "desk-s0123456789abcdef"


class LinkEgressTest(unittest.TestCase):
    def test_cloud_browser_gets_its_own_desk_before_start(self):
        plugin = LinkComputer()
        browser = SimpleNamespace(sandbox=["node", "desk-sandbox", "--egress", "public", "--"])
        desk = "desk-s0123456789abcdef"
        with mock.patch.object(Computer, "_desk_browser", return_value=browser), mock.patch.object(plugin, "_shared", return_value=True):
            self.assertIs(plugin._desk_browser(desk), browser)
            self.assertEqual(browser.sandbox[-3:], ["--link-egress-desk", desk, "--"])
            plugin._desk_browser(desk)
            self.assertEqual(browser.sandbox.count("--link-egress-desk"), 1)
        self.assertFalse(any("credential" in arg for arg in browser.sandbox))

    def test_a_browser_command_on_a_desk_passes_its_task_origins(self):
        # The browser command calls _desk_browser(desk, binary, env, origins, fence=fence); this override must take all
        # of them (12-13: origins; plan item 22: the takeover fence) and pass each on.
        plugin = LinkComputer()
        browser = SimpleNamespace(sandbox=None)

        def fence():
            return None
        with mock.patch.object(Computer, "_desk_browser", return_value=browser) as base, mock.patch.object(plugin, "_shared", return_value=False):
            self.assertIs(plugin._desk_browser("desk-a", "/usr/bin/chromium", {"DISPLAY": ":5"}, ["https://example.org"],
                                               fence=fence), browser)
            base.assert_called_once_with("desk-a", binary="/usr/bin/chromium", env={"DISPLAY": ":5"},
                                         origins=["https://example.org"], fence=fence, start=True)
            base.reset_mock()
            plugin._desk_browser("desk-a", "/usr/bin/chromium", {"DISPLAY": ":5"}, ["https://example.org"],
                                 fence=fence, start=False)
            base.assert_called_once_with("desk-a", binary="/usr/bin/chromium", env={"DISPLAY": ":5"},
                                         origins=["https://example.org"], fence=fence, start=False)

    def test_a_guide_never_binds_or_starts_a_warm_browser(self):
        # A warm browser still waiting for its plan has had no command: no page is open in it. A guide (start=False)
        # is refused there, and neither binds it nor ends it for a cold one.
        plugin = LinkComputer()
        warm = SimpleNamespace(sandbox=["desk-sandbox", LATE, "--"], egress_late=True)
        with mock.patch.object(Computer, "_desk_browser", return_value=warm), \
                mock.patch.object(plugin, "_shared", return_value=True), mock.patch.object(plugin, "_bind_warm") as bind:
            with self.assertRaises(Fault) as got:
                plugin._desk_browser(CLOUD, start=False)
            self.assertEqual(got.exception.code, "not_ready")
            self.assertIn("open a URL first", got.exception.message)
            bind.assert_not_called()
            self.assertTrue(warm.egress_late, "it still waits for the desk's first real command")
            plugin._desk_browser(CLOUD)
            bind.assert_called_once()

    def test_personal_desks_keep_their_normal_start(self):
        plugin = LinkComputer()
        browser = SimpleNamespace(sandbox=None)
        with mock.patch.object(Computer, "_desk_browser", return_value=browser), mock.patch.object(plugin, "_shared", return_value=False):
            self.assertIs(plugin._desk_browser("desk-personal"), browser)
            self.assertIsNone(browser.sandbox)


class BindLateTest(unittest.TestCase):
    """The plugin's half of desk-sandbox --link-egress-late (the Go half: TestBindLateDeskBindsOneCloudDeskOrEndsIt)."""

    def sandbox(self, script):
        proc = subprocess.Popen([sys.executable, "-I", "-c", script], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        self.addCleanup(lambda: (proc.kill(), proc.wait()))
        return proc

    def test_bound_only_when_the_sandbox_says_so_for_that_desk(self):
        echo = ("import sys; d = sys.stdin.readline().strip(); "
                "sys.stdout.write('bound\\n' if d == %r else 'refused\\n'); sys.stdout.flush()" % CLOUD)
        self.assertTrue(bind_late(self.sandbox(echo), CLOUD))
        self.assertFalse(bind_late(self.sandbox(echo), "desk-s00000000000000ff"))
        silent = "import sys, time; sys.stdin.readline(); time.sleep(30)"
        self.assertFalse(bind_late(self.sandbox(silent), CLOUD, timeout_s=0.2), "no answer in time is no bind")
        done = self.sandbox(echo)
        bind_late(done, CLOUD)
        self.assertTrue(done.stdin.closed and done.stdout.closed, "one desk, once: both pipes are closed after")
        self.assertFalse(bind_late(done, CLOUD), "never bound a second time")

    def test_bound_where_pipes_cannot_be_selected(self):
        # Windows' select takes only sockets (WinError 10038 on a pipe): the bind waited on select there, so every bind
        # was refused and the review's Windows jobs failed the test above. Here select fails as it does on Windows.
        echo = ("import sys; d = sys.stdin.readline().strip(); "
                "sys.stdout.write('bound\\n' if d == %r else 'refused\\n'); sys.stdout.flush()" % CLOUD)
        import select
        with mock.patch.object(select, "select", side_effect=OSError(10038, "not a socket")):
            self.assertTrue(bind_late(self.sandbox(echo), CLOUD))
            self.assertFalse(bind_late(self.sandbox(echo), "desk-s00000000000000ff"))
            silent = "import sys, time; sys.stdin.readline(); time.sleep(30)"
            self.assertFalse(bind_late(self.sandbox(silent), CLOUD, timeout_s=0.2), "no answer in time is no bind")

    def test_only_a_late_browsers_sandbox_gets_pipes(self):
        seen = []

        def popen(argv, **kw):
            seen.append((argv, kw["stdin"], kw["stdout"]))
            return mock.Mock(stderr=io.BytesIO(b""))
        for late in (False, True):
            b = Browser("/usr/bin/chromium", "/tmp/desk/profile", sandbox=["openvibe-link", "desk-sandbox", "--"], popen=popen)
            b.egress_late = late
            if late:
                b.sandbox[2:2] = [LATE]
            b._spawn_and_attach_pipes()
            b.out.close()
        (plain, plain_in, plain_out), (warm, warm_in, warm_out) = seen
        self.assertEqual((plain_in, plain_out), (subprocess.DEVNULL, subprocess.DEVNULL))
        self.assertEqual((warm_in, warm_out), (subprocess.PIPE, subprocess.PIPE))
        self.assertEqual(warm[:4], ["openvibe-link", "desk-sandbox", LATE, "--"])
        self.assertNotIn(LATE, plain)


if __name__ == "__main__":
    unittest.main()
