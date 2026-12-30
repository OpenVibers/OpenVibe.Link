"""How a lent desktop looks (desk_look, 2026-12-29): a dark terminal in a scalable 15 px font, a dark ground, slim
dark title bars, a local start page, the browser and the terminal meeting without a gap.

The argv tests run anywhere. The picture test starts the desktop's own window manager, ground and terminal on a private
Xvfb and reads the screen back: the terminal's text at least 7:1 against its ground, and no pure black or pure white
over 2 % of the screen. It needs Xvfb, openbox, xterm, ImageMagick, xdotool and xwininfo; skipped without them, unless
OPENVIBE_EXPECT_X11=1 (CI), which makes that a failure.
"""
import io
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from collections import Counter

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer, desk_look  # noqa: E402
from openvibe_computer.sandbox_desk import SandboxDesktop  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_computer import Out  # noqa: E402

REQUIRED = os.environ.get("OPENVIBE_EXPECT_X11") == "1"
TOOLS = ("Xvfb", "openbox", "xterm", "display", "import", "xdotool", "xwininfo")


def luminance(rgb):
    c = [v / 255 for v in rgb]
    c = [v / 12.92 if v <= 0.03928 else ((v + 0.055) / 1.055) ** 2.4 for v in c]
    return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2]


def contrast(a, b):
    lo, hi = sorted((luminance(a), luminance(b)))
    return (hi + 0.05) / (lo + 0.05)


def rgb(hex_colour):
    return tuple(int(hex_colour[i:i + 2], 16) for i in (1, 3, 5))


def host(which):
    plugin = Computer(env={"OPENVIBE_LINK_EXE": "/usr/bin/openvibe-link"}, platform="linux", which=which)
    Runtime(plugin, infile=io.StringIO(""), outfile=Out()).dispatch({"op": "hello", "config": {
        "level": "trusted", "notify": False, "desk_isolation": "sandbox", "desk_shared_kinds": ["browser", "desktop"],
        "desk_dir": tempfile.mkdtemp(prefix="ov-look-")}})
    return plugin


class DeskLookArgvTest(unittest.TestCase):
    def setUp(self):
        self.plugin = host(lambda n: "/usr/bin/" + n)
        self.plugin._desktop_browser = lambda: "/usr/bin/chromium"

    @unittest.skipIf(os.name == "nt", "paths of a Linux desk host: realpath under /usr, /bin/bash")
    def test_the_desktop_in_openvibes_look(self):
        apps = dict(self.plugin._desktop_apps(1280, 800))
        self.assertEqual(list(apps), ["wm", "ground", "browser", "terminal"])
        term = apps["terminal"]
        for flag, value in (("-fa", "Monospace:pixelsize=15"), ("-bg", "#0a0f1c"), ("-fg", "#e8eefc"), ("-cr", "#3b82f6")):
            self.assertEqual(term[term.index(flag) + 1], value, flag)
        self.assertIn("-u8", term)
        self.assertIn("XTerm*color4: #3b82f6", term)
        self.assertEqual(term[term.index("-e") + 1:], ["/usr/bin/env", "PS1=" + desk_look.PROMPT, "/bin/bash"],
                         "bash with a prompt that shows the folder")
        self.assertIn(r"\w", desk_look.PROMPT)
        browser = apps["browser"]
        self.assertEqual(browser[-1], "file:///tmp/desk/.openvibe/start.html", "a local start page, not about:blank")
        self.assertNotIn("about:blank", browser)
        self.assertIn("--force-dark-mode", browser)
        self.assertEqual(browser[browser.index("--") + 1], "/usr/bin/chromium", "the browser itself runs, after the page is written")
        self.assertIn("--window-size=1280,605", browser)
        wm = apps["wm"]
        self.assertEqual(wm[-2:], ["--", "/usr/bin/openbox"])
        self.assertIn(".themes/OpenVibe/openbox-3/themerc", wm)
        self.assertIn(".config/openbox/rc.xml", wm)
        for argv in apps.values():
            self.assertFalse([a for a in argv if re.search(r'(?<!xmlns=")https?://', a)], "nothing is fetched")

    def test_the_browser_and_the_terminal_meet_without_a_gap(self):
        for w, h in ((640, 480), (800, 600), (1280, 800), (1920, 1080), (3840, 2160)):
            top = desk_look.terminal_top(h)
            term = desk_look.terminal_argv("/usr/bin/xterm", w, h, top)
            cols, rows = map(int, re.match(r"(\d+)x(\d+)\+0-0$", term[term.index("-geometry") + 1]).groups())
            self.assertEqual(top + desk_look.TITLE_PX + 4 + rows * desk_look.CELL_H, h, (w, h))
            self.assertGreaterEqual(top, h * 3 // 4 - 1, "the browser keeps the top three quarters")
            self.assertLessEqual(w - (cols * desk_look.CELL_W + 4 + 2), desk_look.CELL_W, (w, h))
            self.assertGreaterEqual(rows, 3)

    def test_colours_a_person_and_a_model_can_read(self):
        bg = rgb(desk_look.BG)
        self.assertGreaterEqual(contrast(rgb(desk_look.TEXT), bg), 7)
        for i, c in enumerate(desk_look.PALETTE[1:], 1):
            self.assertGreaterEqual(contrast(rgb(c), bg), 4.5, "colour %d %s" % (i, c))

    def test_the_start_page_is_quiet_and_local(self):
        page = desk_look.start_page_html()
        self.assertIn("Where to?", page)
        self.assertIn(desk_look.MARK_SVG, page)
        self.assertIn("background:var(--bg)", page)
        self.assertNotRegex(page, r"src=|href=|url\((?!#)|@import", "nothing to fetch")

    def test_the_button_masks_are_what_x_reads(self):
        # XReadBitmapFileData reads the numbers from the line after the brace: on that line they would be lost.
        text = desk_look.xbm("close", desk_look._BUTTONS["close"])
        self.assertRegex(text, r"\{\n0x")
        bits = [int(b, 16) for b in re.findall(r"0x([0-9a-f]{2})", text)]
        self.assertEqual(len(bits), 20)
        self.assertEqual(bits[:2], [0x03, 0x03], "row 0: ##......##")

    def test_another_window_manager_or_terminal_runs_as_before(self):
        self.assertEqual(desk_look.wm_argv("/usr/bin/fluxbox"), ["/usr/bin/fluxbox"])
        self.assertEqual(desk_look.terminal_argv("/usr/bin/lxterminal", 1280, 800, 605), ["/usr/bin/lxterminal"])
        self.assertEqual(desk_look.shell_argv("/bin/sh"), ["/bin/sh"])
        self.assertIsNone(desk_look.ground_app(None), "no ImageMagick: no ground, as before")

    @unittest.skipIf(os.name == "nt", "paths of a Linux desk host: on Windows there is never a ground to leave out")
    def test_without_imagemagick_the_desktop_starts_as_before(self):
        plugin = host(lambda n: None if n == "display" else "/usr/bin/" + n)
        self.assertNotIn("ground", [a[0] for a in plugin._desktop_apps(1280, 800)])

    @unittest.skipUnless(os.name == "posix", "the scripts are /bin/sh")
    def test_files_are_written_then_the_program_runs(self):
        home = tempfile.mkdtemp(prefix="ov-look-home-")
        self.addCleanup(shutil.rmtree, home, True)
        out = subprocess.run(["/bin/sh", "-c", desk_look.WRITE_THEN_RUN, "sh", "a/b/c.txt", "one", "d.txt", "two", "--",
                              "/bin/sh", "-c", 'cat "$HOME/a/b/c.txt" "$HOME/d.txt"'], env={"HOME": home, "PATH": "/usr/bin:/bin"},
                             capture_output=True, text=True, timeout=10)
        self.assertEqual(out.stdout, "onetwo")

    def test_the_ground_is_openvibes_background_and_costs_nothing(self):
        # An 8x8 picture X tiles: a whole-screen one stays in the X server twice (+8 MB at 1280x800).
        self.assertEqual(desk_look.ground_app("/usr/bin/display"),
                         ["ground", ["/usr/bin/display", "-window", "root", "-size", "8x8", "xc:#0a0f1c"]])

def pixels(width, height, env):
    """The whole screen of env's DISPLAY, its RGB pixels row by row."""
    raw = subprocess.run(["import", "-silent", "-window", "root", "-depth", "8", "rgb:-"], env=env, capture_output=True,
                         timeout=30).stdout
    if len(raw) != width * height * 3:
        return []
    return [tuple(raw[i:i + 3]) for i in range(0, len(raw), 3)]


def _missing():
    if not sys.platform.startswith("linux"):
        return "X11 is Linux here"
    return ", ".join(t for t in TOOLS if not shutil.which(t)) or None


@unittest.skipIf(_missing() and not REQUIRED, "needs %s" % _missing())
class DeskLookPictureTest(unittest.TestCase):
    """The desktop's window manager, ground and terminal as a lent desktop starts them, on a private Xvfb."""
    W, H = 1280, 800

    def setUp(self):
        missing = _missing()
        if missing:
            raise AssertionError("OPENVIBE_EXPECT_X11=1 but this machine lacks %s" % missing)
        self.home = tempfile.mkdtemp(prefix="ov-look-home-")
        self.addCleanup(shutil.rmtree, self.home, True)
        r, w = os.pipe()
        x = subprocess.Popen(["Xvfb", "-displayfd", str(w), "-screen", "0", "%dx%dx24" % (self.W, self.H), "-nolisten", "tcp"],
                             pass_fds=(w,), stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        os.close(w)
        self.addCleanup(lambda: (x.terminate(), x.wait(5)))
        with os.fdopen(r) as f:
            number = f.readline().strip()
        self.assertTrue(number.isdigit(), "Xvfb did not start")
        self.env = {"DISPLAY": ":" + number, "HOME": self.home, "PATH": "/usr/bin:/bin", "LANG": "C.UTF-8", "TERM": "xterm-256color"}
        self.procs = []

    def run_app(self, argv):
        p = subprocess.Popen(argv, env=self.env, cwd=self.home, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                             stderr=subprocess.DEVNULL, start_new_session=True)
        self.procs.append(p)
        self.addCleanup(lambda: (p.poll() is None and p.kill(), p.wait(5)))
        return p

    def wait(self, ok, seconds=15):
        end = time.monotonic() + seconds
        while time.monotonic() < end:
            got = ok()
            if got:
                return got
            time.sleep(0.2)
        return None

    def window(self, pid):
        out = subprocess.run(["xdotool", "search", "--onlyvisible", "--pid", str(pid)], env=self.env, capture_output=True,
                             text=True, timeout=5).stdout.split()
        return out[0] if out else None

    def box(self, wid):
        """(x0, y0, x1, y1) of a window's own area on the screen (inside the frame openbox draws round it)."""
        info = subprocess.run(["xwininfo", "-id", wid], env=self.env, capture_output=True, text=True, timeout=5).stdout
        x, y, w, h = (int(re.search(k + r":\s+(-?\d+)", info).group(1)) for k in
                      ("Absolute upper-left X", "Absolute upper-left Y", "Width", "Height"))
        return x, y, x + w, y + h

    def test_a_desktop_you_like_to_look_at(self):
        plugin = host(shutil.which)
        plugin._desktop_browser = lambda: None   # the browser's page is DeskLookArgvTest's; here the ground shows there
        plugin.sandbox_desktop_factory = lambda: SandboxDesktop(sandbox_argv=lambda: [], apps=None, which=shutil.which)
        apps = dict(plugin._desktop_apps(self.W, self.H))
        self.assertEqual(sorted(apps), ["ground", "terminal", "wm"])
        self.run_app(apps["wm"])
        time.sleep(0.5)
        self.run_app(apps["ground"])
        term = apps["terminal"]
        text = "OpenVibe desk: readable text 0123456789"
        shell = self.run_app(term[:term.index("-e")] + ["-e", "/bin/sh", "-c", "printf '%s\\n'; exec sleep 60" % text])
        self.assertTrue(self.wait(lambda: self.window(shell.pid)), "the terminal never showed")
        top = desk_look.terminal_top(self.H)
        bg = rgb(desk_look.BG)

        def settled():
            px = pixels(self.W, self.H, self.env)
            if not px or px[5 * self.W + 5] != bg:   # the ground is set
                return None
            rows = range(top + desk_look.TITLE_PX + 2, self.H - 2)
            region = [px[y * self.W + x] for y in rows for x in range(2, self.W - 12)]
            return px if any(contrast(p, bg) > 7 for p in region) else None
        px = self.wait(settled)
        self.assertTrue(px, "the ground and the terminal's text never showed")

        # The terminal: OpenVibe's background, its text at least 7:1 against it.
        region = [px[y * self.W + x] for y in range(top + desk_look.TITLE_PX + 2, self.H - 2) for x in range(2, self.W - 12)]
        ground = Counter(region).most_common(1)[0][0]
        self.assertEqual(ground, bg)
        best = max(contrast(p, ground) for p in region)
        self.assertGreaterEqual(best, 7, "the terminal's text is %.1f:1" % best)
        # No pure black and no pure white over 2 % of the screen.
        n = len(px)
        for colour, name in (((0, 0, 0), "black"), ((255, 255, 255), "white")):
            share = px.count(colour) / n
            self.assertLessEqual(share, 0.02, "%.1f %% of the screen is pure %s" % (share * 100, name))
        # A slim dark title bar over the terminal, its buttons readable on it.
        title = [px[(top + 10) * self.W + x] for x in range(self.W - 90, self.W - 4)]
        self.assertTrue({rgb(desk_look.RAISED), rgb(desk_look.SURFACE)} & set(title), "the title bar is OpenVibe's")
        self.assertTrue(any(contrast(p, rgb(desk_look.SURFACE)) >= 4.5 for p in title), "close, maximise and minimise show")
        # The terminal along the bottom, whole and across the screen, its frame starting where the browser's window
        # ends: above its own area a border, the title and the separator; round it openbox's one-pixel border.
        b = desk_look.BORDER_PX
        box = self.box(self.window(shell.pid))
        self.assertEqual(box[:2], (b, top + desk_look.TITLE_PX - b), box)
        self.assertEqual(box[3], self.H - b, box)
        self.assertGreaterEqual(box[2], self.W - desk_look.CELL_W - b, box)

        # A window an agent opens larger than the screen is placed on it whole.
        big = self.run_app(["xterm", "-fa", "Monospace:pixelsize=60", "-e", "/bin/sh", "-c", "exec sleep 60"])
        wid = self.wait(lambda: self.window(big.pid))
        self.assertTrue(wid, "the agent's window never showed")
        time.sleep(0.5)
        x0, y0, x1, y1 = self.box(wid)
        self.assertTrue(x0 >= b and y0 >= desk_look.TITLE_PX - b and x1 <= self.W - b and y1 <= self.H - b, (x0, y0, x1, y1))


if __name__ == "__main__":
    unittest.main()
