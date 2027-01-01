"""The private desk (openvibe_computer/desk.py and the plugin's desk kind, plan track K step 2): it starts an Xvfb display
with its own bus and window manager and stops exactly what it started; the plugin starts and stops it under the
machine's level (refused at observe), reports it at every level, and sends screen, input and the browser there with
desk: private (refused until it runs), never to the owner's screen. A real desk runs where Xvfb is installed."""
import base64
import io
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock
from urllib.parse import unquote

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer.browser import Browser, BrowserError  # noqa: E402
from openvibe_computer.desk import BrowserDesk, Desks, PrivateDesk, default_max_desks  # noqa: E402
from openvibe_plugin import Fault, Runtime  # noqa: E402
from test_computer import Out, reply  # noqa: E402


HOST_SESSION = {
    "DISPLAY": ":0", "XAUTHORITY": "/fixture/owner/Xauthority", "HOME": "/fixture/owner",
    "WAYLAND_DISPLAY": "/fixture/owner/wayland", "WAYLAND_SOCKET": "5", "XDG_RUNTIME_DIR": "/fixture/owner/runtime",
    "SESSION_MANAGER": "local/fixture-only.invalid:@/fixture/owner/ice", "ICEAUTHORITY": "/fixture/owner/ICEauthority",
    "SWAYSOCK": "/fixture/owner/sway", "I3SOCK": "/fixture/owner/i3", "NIRI_SOCKET": "/fixture/owner/niri",
    "HYPRLAND_INSTANCE_SIGNATURE": "owner-session", "WAYFIRE_SOCKET": "/fixture/owner/wayfire",
    "DBUS_SESSION_BUS_ADDRESS": "unix:path=/fixture/owner/bus", "DBUS_STARTER_ADDRESS": "unix:path=/fixture/owner/bus",
    "DBUS_STARTER_BUS_TYPE": "session", "AT_SPI_BUS_ADDRESS": "unix:path=/fixture/owner/atk",
    "ATSPI_BUS_ADDRESS": "unix:path=/fixture/owner/atk", "PIPEWIRE_RUNTIME_DIR": "/fixture/owner/pipewire",
    "PIPEWIRE_REMOTE": "/fixture/owner/pipewire-0", "OPENVIBE_PIPEWIRE_NODE": "42",
    "PULSE_SERVER": "tcp:fixture-only.invalid", "PULSE_RUNTIME_PATH": "/fixture/owner/pulse",
    "PULSE_COOKIE": "/fixture/owner/pulse-cookie", "PULSE_CLIENTCONFIG": "/fixture/owner/pulse.conf",
    "GDK_BACKEND": "wayland", "QT_QPA_PLATFORM": "wayland", "SDL_VIDEODRIVER": "wayland", "XDG_SESSION_TYPE": "wayland",
}
OWNED_OVERRIDE = {"DISPLAY", "HOME", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS",
                  "PIPEWIRE_RUNTIME_DIR", "PULSE_RUNTIME_PATH", "PULSE_SERVER", "XDG_SESSION_TYPE"}


class FakeProc:
    def __init__(self, argv, kw):
        self.argv, self.kw = argv, kw
        self.pid = 4242
        self.code = None
        address = next((arg[len("--address="):] for arg in argv if arg.startswith("--address=")), "")
        self.stdout = io.StringIO(address + ",guid=" + "a" * 32 + "\n")

    def poll(self):
        return self.code

    def wait(self, timeout=None):
        self.code = 0
        return 0

    def terminate(self):
        self.code = -15

    kill = terminate


class DeskModuleTest(unittest.TestCase):
    def make(self, have=("Xvfb", "dbus-daemon", "metacity"), displays=range(90, 100), bus_address=None, break_wm=False,
             **kw):
        self.started = []
        sockets = set()

        def popen(argv, **kw):
            if break_wm and argv[0] == "metacity":
                raise OSError("fixture window manager failed")
            p = FakeProc(argv, kw)
            self.started.append(p)
            if argv[0] == "Xvfb":
                sockets.add("/tmp/.X11-unix/X%s" % argv[1][1:])
            if os.path.basename(argv[0]) == "dbus-daemon" and bus_address is not None:
                address = next(arg[len("--address="):] for arg in argv if arg.startswith("--address="))
                p.stdout = io.StringIO(bus_address(address) + "\n")
            return p
        desk = PrivateDesk(which=lambda n: "/usr/bin/" + n if n in have else None, popen=popen, sleep=lambda s: None,
                           exists=lambda path: path in sockets, base_env=HOST_SESSION, displays=displays,
                           **{"wm_ready": lambda n: True, **kw})
        desk._kill = lambda proc: setattr(proc, "code", -15)
        self.addCleanup(desk.stop)
        return desk

    def test_start_status_env_stop(self):
        desk = self.make()
        st = desk.start(1024, 768)
        self.assertEqual(st["display"], ":90")
        self.assertEqual((st["width"], st["height"], st["window_manager"]), (1024, 768, "metacity"))
        xvfb = self.started[0]
        self.assertEqual(xvfb.argv, ["Xvfb", ":90", "-screen", "0", "1024x768x24", "-nolisten", "tcp", "-noreset"])
        self.assertTrue(xvfb.kw["start_new_session"], "its own process group")
        self.assertEqual([os.path.basename(p.argv[0]) for p in self.started], ["Xvfb", "dbus-daemon", "metacity"])
        env = desk.env()
        runtime = env["XDG_RUNTIME_DIR"]
        address = next(arg[len("--address="):] for arg in self.started[1].argv if arg.startswith("--address="))
        self.assertEqual((env["DISPLAY"], env["DBUS_SESSION_BUS_ADDRESS"]), (":90", address + ",guid=" + "a" * 32))
        self.assertEqual(xvfb.kw["env"]["DBUS_SESSION_BUS_ADDRESS"], "disabled:")
        self.assertEqual(xvfb.kw["env"]["XDG_RUNTIME_DIR"], runtime)
        self.assertEqual(self.started[2].kw["env"]["DBUS_SESSION_BUS_ADDRESS"], env["DBUS_SESSION_BUS_ADDRESS"])
        self.assertNotIn("WAYLAND_DISPLAY", env, "nothing goes to the owner's session")
        self.assertEqual(self.started[2].kw["env"]["DISPLAY"], ":90", "the window manager runs on the desk")
        self.assertEqual(desk.start(1024, 768)["display"], ":90", "starting again keeps the running desk")
        self.assertEqual(len(self.started), 3)
        self.assertEqual(desk.stop(), {"running": False, "stopped": True})
        self.assertTrue(all(p.code is not None for p in self.started), "every process it started has ended")
        self.assertFalse(os.path.exists(runtime), "stopping the desk owns and removes its own runtime directory")
        self.assertEqual(desk.status(), {"running": False, "available": True})
        with self.assertRaises(Fault) as e:
            desk.env()
        self.assertEqual(e.exception.code, "not_ready")

    def test_without_xvfb_or_a_window_manager(self):
        with self.assertRaises(Fault) as e:
            self.make(have=()).start()
        self.assertEqual(e.exception.code, "unsupported")
        desk = self.make(have=("Xvfb",))
        st = desk.start()
        self.assertIsNone(st["window_manager"])
        self.assertEqual(desk.env()["DBUS_SESSION_BUS_ADDRESS"], "disabled:", "no host discovery when the desk has no bus")

    def test_a_start_returns_once_its_window_manager_takes_windows(self):
        # A desk handed out before its window manager read events: openbox (Ubuntu 24.04) never managed about one in
        # four windows mapped in its first milliseconds, and the native fixture's covered run never drew. The start now
        # waits until the window manager takes windows.
        asked = []

        def wm_ready(n):
            asked.append((n, [os.path.basename(p.argv[0]) for p in self.started]))
            return len(asked) == 3
        st = self.make(wm_ready=wm_ready).start()
        self.assertEqual(st["window_manager"], "metacity")
        self.assertEqual(asked, [(90, ["Xvfb", "dbus-daemon", "metacity"])] * 3,
                         "asked about its own display, after the window manager started, until it said so")

    def test_a_window_manager_that_never_says_so_costs_a_bounded_wait_not_the_start(self):
        from openvibe_computer import desk as desk_module
        now = [0.0]
        never = self.make(wm_ready=lambda n: False, clock=lambda: now[0])
        never.sleep = lambda s: now.__setitem__(0, now[0] + s)
        self.assertTrue(never.start()["running"])
        self.assertGreaterEqual(now[0], desk_module.WM_READY_S)
        self.assertLess(now[0], desk_module.WM_READY_S + 1)
        never.stop()
        asked = []
        ended = self.make(wm_ready=lambda n: asked.append(n) or False)
        real_popen = ended.popen

        def popen(argv, **kw):
            p = real_popen(argv, **kw)
            if argv[0] == "metacity":
                p.code = 1   # the window manager ended as it started
            return p
        ended.popen = popen
        self.assertTrue(ended.start()["running"])
        self.assertEqual(asked, [], "a window manager that ended is not waited for")
        ended.stop()
        self.make(have=("Xvfb", "dbus-daemon"), wm_ready=lambda n: self.fail("no window manager: nothing to wait for")).start()
        with mock.patch("ctypes.CDLL", side_effect=OSError("no libX11")):
            self.assertTrue(desk_module._wm_ready(90), "nothing to ask with: never a wait")

    def test_rejects_foreign_bus_and_cleans_up_start_failure(self):
        for publish in (lambda _: "tcp:host=fixture-only.invalid", lambda _: "unix:path=/fixture/host/bus",
                        lambda wanted: wanted + ";unix:path=/fixture/host/bus"):
            desk = self.make(bus_address=publish)
            desk.start()
            self.assertEqual(desk.env()["DBUS_SESSION_BUS_ADDRESS"], "disabled:")
            self.assertIsNotNone(self.started[1].code, "only the rejected child bus is stopped")
            desk.stop()
        failing = self.make(break_wm=True)
        with self.assertRaisesRegex(OSError, "fixture window manager"):
            failing.start()
        self.assertFalse(os.path.exists(self.started[0].kw["env"]["XDG_RUNTIME_DIR"]))
        self.assertTrue(all(p.code is not None for p in self.started))

    A11Y_TOOLS = ("Xvfb", "dbus-daemon", "dbus-send", "metacity", "at-spi2-registryd")

    def registry(self, answer="   boolean true\n", code=0):
        """dbus-send's answer to NameHasOwner(org.a11y.atspi.Registry), recorded; an exception is raised as is."""
        self.asked = []

        def run(argv, **kw):
            self.asked.append((argv, kw))
            if isinstance(answer, BaseException):
                raise answer
            return subprocess.CompletedProcess(argv, code, answer, "")
        return run

    def test_accessibility_runs_on_the_desks_own_bus_only_when_asked(self):
        desk = self.make(have=self.A11Y_TOOLS, run=self.registry())
        self.assertFalse(desk.start()["accessibility"], "off by default")
        self.assertEqual([os.path.basename(p.argv[0]) for p in self.started], ["Xvfb", "dbus-daemon", "metacity"])
        env = desk.env()
        self.assertEqual(env["NO_AT_BRIDGE"], "1")
        self.assertNotIn("AT_SPI_BUS_ADDRESS", env)
        desk.stop()

        wanted = [True]
        desk = self.make(have=self.A11Y_TOOLS, run=self.registry(), accessibility=lambda: wanted[0])
        # A temp folder whose name D-Bus must escape (a space and a comma, as a Windows runner's C:\ path has its own).
        odd = tempfile.mkdtemp(prefix="ov fixture,tmp-")
        self.addCleanup(shutil.rmtree, odd, True)
        with mock.patch("openvibe_computer.desk.short_tmp_root", return_value=odd):
            st = desk.start()
        self.assertTrue(st["accessibility"], st)
        self.assertEqual([os.path.basename(p.argv[0]) for p in self.started],
                         ["Xvfb", "dbus-daemon", "dbus-daemon", "at-spi2-registryd", "metacity"])
        env = desk.env()
        runtime = env["XDG_RUNTIME_DIR"]
        self.assertEqual(os.path.dirname(runtime), odd)
        own = env["AT_SPI_BUS_ADDRESS"]
        endpoint, guid = own.split(",")
        # The desk's own socket, written as a D-Bus address: a byte that would end or split the value is escaped.
        self.assertEqual(unquote(endpoint), "unix:path=" + os.path.join(runtime, "a11y"),
                         "the desk's apps publish to the desk's own bus")
        self.assertNotRegex(endpoint[len("unix:path="):], r"[\s,;=:\\]|%(?![0-9A-F]{2})", "escaped as D-Bus needs")
        self.assertEqual(guid, "guid=" + "a" * 32)
        self.assertNotIn("NO_AT_BRIDGE", env)
        self.assertNotIn("ATSPI_BUS_ADDRESS", env, "never the owner's")
        registryd = self.started[3]
        self.assertEqual(registryd.argv, ["/usr/bin/at-spi2-registryd"])
        self.assertTrue(registryd.kw["start_new_session"], "its own process group, ended by handle")
        self.assertEqual(registryd.kw["env"]["AT_SPI_BUS_ADDRESS"], own)
        self.assertEqual(registryd.kw["env"]["DISPLAY"], env["DISPLAY"])
        argv, _ = self.asked[0]
        self.assertEqual(argv[1], "--bus=" + own, "readiness is asked of the desk's own bus")
        self.assertEqual(argv[-1], "string:org.a11y.atspi.Registry")
        self.assertEqual(desk.start()["accessibility"], True)
        self.assertEqual(len(self.started), 5, "a second start keeps the running desk's registry, not a second one")
        desk.stop()
        self.assertTrue(all(p.code is not None for p in self.started), "the registry and its bus end with the desk")
        self.assertFalse(os.path.exists(runtime))

        wanted[0] = False   # the switch is read at each start
        self.assertFalse(desk.start()["accessibility"])
        self.assertEqual(desk.env()["NO_AT_BRIDGE"], "1")

    def test_a_registry_that_does_not_answer_is_no_accessibility(self):
        for run in (self.registry("   boolean false\n"), self.registry("", code=1),
                    self.registry(OSError("no dbus-send")), self.registry(subprocess.TimeoutExpired("dbus-send", 2))):
            ticks = iter(range(10 ** 6))   # each look at the clock is a second later: the wait runs out, not hangs
            desk = self.make(have=self.A11Y_TOOLS, run=run, accessibility=True, clock=lambda: next(ticks))
            st = desk.start()
            self.assertTrue(st["running"])
            self.assertFalse(st["accessibility"], "an error or a no is never read as a running registry")
            self.assertEqual([name for name, _ in desk.procs], ["Xvfb", "dbus-daemon", "metacity"])
            self.assertTrue(all(p.code is not None for p in self.started[2:4]), "its bus and registry were ended")
            env = desk.env()
            self.assertEqual(env["NO_AT_BRIDGE"], "1")
            self.assertNotIn("AT_SPI_BUS_ADDRESS", env)
            desk.stop()
        def popen(argv, **kw):
            if argv[0].endswith("at-spi2-registryd"):
                raise OSError("fixture registry cannot start")
            return real(argv, **kw)
        desk = self.make(have=self.A11Y_TOOLS, run=self.registry(), accessibility=True)
        real, desk.popen = desk.popen, popen
        st = desk.start()
        self.assertEqual((st["running"], st["accessibility"]), (True, False))
        self.assertIsNotNone(self.started[2].code, "the accessibility bus it started for the registry was ended")
        desk.stop()
        for missing in ("at-spi2-registryd", "dbus-send"):
            desk = self.make(have=tuple(t for t in self.A11Y_TOOLS if t != missing), run=self.registry(), accessibility=True)
            self.assertFalse(desk.start()["accessibility"], missing)
            self.assertEqual(len(self.started), 3, missing)
            desk.stop()

    def during_registry_wait(self, desk, then, start):
        """Start a desk whose registry never answers and, while the start asks it the first time, run then() on
        another thread (the plugin's main thread, which dispatches stop and heartbeat and sends telemetry). The fake
        clock moves only when the desk sleeps. Answers (whether then() answered while the start still waited, what it
        answered, how often the registry was asked, the fake seconds the start waited, the start's answer or Fault)."""
        now = [0.0]
        desk.clock = lambda: now[0]
        desk.sleep = lambda s: now.__setitem__(0, now[0] + s)
        asked, got, done, in_time = [], [], [], []
        main = threading.Thread(target=lambda: done.append(then()), daemon=True)

        def run(argv, **kw):
            asked.append(now[0])
            if len(asked) == 1:
                main.start()
                main.join(5)   # never longer: a main thread stuck behind the start fails the test, not hangs it
                in_time.append(not main.is_alive())
            return subprocess.CompletedProcess(argv, 0, "   boolean false\n", "")
        desk.run = run

        def go():
            try:
                got.append(start())
            except Fault as error:
                got.append(error)
        starter = threading.Thread(target=go)
        starter.start()
        starter.join(30)
        main.join(30)
        self.assertFalse(starter.is_alive() or main.is_alive())
        return in_time == [True], done[0], len(asked), now[0], got[0]

    def test_the_main_thread_never_waits_for_a_registry(self):
        # DESK-02 review: the start held the desk's lock and the desks' own through the registry wait (up to 8 s), and
        # telemetry (running_names), a status, a list and the kill switch wait for those on the main thread, which
        # also dispatches stop and heartbeat: desk programs kept running after the owner pressed stop.
        for through_desks in (False, True):
            desk = self.make(have=self.A11Y_TOOLS, accessibility=True)
            desks = Desks(lambda: desk, private=desk)
            if through_desks:   # the plugin's own path: what poll and the kill switch call, while Desks.start runs
                def then():
                    seen = (desks.running_names(), desks.used(), desks.status("private"), desks.list()["desks"])
                    with self.assertRaises(Fault) as e:
                        desks.env("private")
                    return seen, e.exception.code, desks.stop_all()
                start = lambda: desks.start("private")  # noqa: E731
            else:
                then, start = desk.stop, desk.start
            in_time, seen, asked, waited, st = self.during_registry_wait(desk, then, start)
            self.assertTrue(in_time, "the main thread answered while the start waited for its registry (%s)" % through_desks)
            if through_desks:
                (names, used, status, listed), env_code, stopped = seen
                self.assertEqual((names, listed), ([], []), "a desk still starting is no running desk to telemetry")
                self.assertEqual(used, 2, "but it counts against max_desks")
                self.assertEqual(status, {"running": False, "starting": True, "desk": "private", "kind": "desktop"})
                self.assertEqual(env_code, "not_ready", "nothing is started on a desk without its window manager")
                self.assertEqual(stopped, ["private"], "the kill switch stopped it")
            else:
                self.assertTrue(seen["stopped"])
            self.assertIsInstance(st, Fault, "a desk stopped as it started is no started desk")
            self.assertEqual(st.code, "not_ready")
            self.assertIn("stopped", st.message)
            self.assertEqual(asked, 1, "no question to the registry after the stop")
            self.assertLess(waited, 1.0)
            self.assertFalse(desk.running())
            self.assertEqual(desk.procs, [])
            self.assertTrue(all(p.code is not None for p in self.started), "Xvfb, both buses and the registry ended")
            self.assertEqual([os.path.basename(p.argv[0]) for p in self.started],
                             ["Xvfb", "dbus-daemon", "dbus-daemon", "at-spi2-registryd"], "no window manager after it")
            self.assertTrue(desk.start()["running"], "the desk starts again after it")
            desk.stop()

    def test_the_plugins_stop_and_telemetry_run_while_a_registry_does_not_answer(self):
        # The same through the plugin and its runtime: a desk start command at trusted (its own thread), and on the
        # main thread the telemetry poll and the owner's stop while its registry does not answer.
        desk = self.make(have=self.A11Y_TOOLS, accessibility=True)

        def popen(argv, **kw):
            p = FakeProc(argv, kw)
            p.returncode = 0
            p.communicate = lambda timeout=None: (b"", b"")
            return p
        plugin = Computer(env={"DISPLAY": ":0"}, platform="linux", desk=desk, desk_factory=lambda: desk, popen=popen,
                          which=lambda n: "/usr/bin/" + n, screen_size=lambda tool: (2000, 1000))
        out = Out()
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [tempfile.gettempdir()], "notify": False}})

        def then():
            sensors = plugin.poll()["sensors"]
            rt.dispatch({"op": "stop", "cause": "local_stop"})
            return sensors

        def start():
            rt.dispatch({"op": "command", "id": "s1", "kind": "desk", "value": {"action": "start"}, "deadline_ms": 30000})
            return reply(out, "s1")
        in_time, sensors, asked, waited, answer = self.during_registry_wait(desk, then, start)
        self.assertTrue(in_time, "telemetry and the stop ran while the start waited for its registry")
        self.assertEqual(sensors["computer_desks"], 0)
        self.assertEqual(answer["op"], "nack", answer)
        self.assertEqual(asked, 1)
        self.assertLess(waited, 1.0)
        self.assertFalse(desk.running())
        self.assertTrue(all(p.code is not None for p in self.started), "Xvfb, both buses and the registry ended")

    def test_a_kill_switch_while_a_desk_starts_leaves_no_desk(self):
        # The kill switch may look at the desks before a start that began earlier has a running desk: that start then
        # ends what it started and says so, rather than hand out a desk after the stop.
        desk = self.make()
        desks = Desks(lambda: desk, private=desk)
        real, stops = desk.start, []

        def start(*a):
            # The kill switch, on the main thread, while the desk comes up (joined at most 5 s: one stuck behind the
            # start fails the test, never hangs it).
            t = threading.Thread(target=lambda: stops.append(desks.stop_all()), daemon=True)
            t.start()
            t.join(5)
            stops.append(not t.is_alive())
            return real(*a)
        desk.start = start
        with self.assertRaises(Fault) as e:
            desks.start("private")
        self.assertEqual(stops, [[], True], "the kill switch answered while the desk came up")
        self.assertIn("stopped on the machine", e.exception.message)
        self.assertFalse(desk.running())
        self.assertEqual(desks.status("private")["running"], False)

    def test_an_accessibility_bus_that_cannot_spawn_keeps_the_desk(self):
        # DESK-02 review: the second dbus-daemon's OSError escaped before the handler, and the start then tore down
        # Xvfb and the desk's working session bus: the owner lost the whole desk for an optional bridge.
        desk = self.make(have=self.A11Y_TOOLS, run=self.registry(), accessibility=True)
        real = desk.popen

        def popen(argv, **kw):
            # The desk's own a11y socket as the desk names it (os.path.join: backslashes on Windows), never "/a11y".
            a11y = "--address=unix:path=" + os.path.join(desk.runtime.name, "a11y")
            if any(unquote(a) == a11y for a in argv):
                raise OSError("fixture: no second dbus-daemon")
            return real(argv, **kw)
        desk.popen = popen
        st = desk.start()
        self.assertEqual((st["running"], st["accessibility"]), (True, False), st)
        self.assertEqual([name for name, _ in desk.procs], ["Xvfb", "dbus-daemon", "metacity"])
        self.assertTrue(all(p.code is None for p in self.started), "Xvfb, its bus and its window manager still run")
        env = desk.env()
        self.assertEqual(env["NO_AT_BRIDGE"], "1")
        self.assertNotIn("AT_SPI_BUS_ADDRESS", env)
        self.assertEqual(self.asked, [], "no registry was asked for on a bus that never started")

    @unittest.skipUnless(sys.platform.startswith("linux") and shutil.which("dbus-daemon") and shutil.which("dbus-send"),
                         "needs the Linux D-Bus test tools (not a host display)")
    def test_real_bus_answers_only_at_its_own_test_socket(self):
        # No X server, desktop session or app is opened. Only the new daemon is real.
        # Some executors forbid Unix sockets even in a fixture-owned temporary directory.
        with tempfile.TemporaryDirectory(prefix="ov-bus-probe-", dir="/tmp") as probe:
            try:
                with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as sock:
                    sock.bind(os.path.join(probe, "socket"))
            except PermissionError:
                self.skipTest("this executor disallows a fixture-owned Unix socket")
        started = []
        ready = set()
        bus_procs = []
        daemon = shutil.which("dbus-daemon")

        def popen(argv, **kw):
            if argv[0] == daemon:
                proc = subprocess.Popen(argv, **dict(kw, stderr=subprocess.PIPE))
                bus_procs.append(proc)
                self.addCleanup(proc.stderr.close)
                return proc
            self.assertEqual(argv[0], "Xvfb")
            ready.add("/tmp/.X11-unix/X91")
            proc = FakeProc(argv, kw)
            started.append(proc)
            return proc

        desk = PrivateDesk(which=lambda n: n if n == "Xvfb" else daemon if n == "dbus-daemon" else None,
                           popen=popen, exists=lambda f: f in ready, base_env=HOST_SESSION, displays=(91,))
        real_kill = desk._kill
        desk._kill = lambda proc: setattr(proc, "code", -15) if proc in started else real_kill(proc)
        self.addCleanup(desk.stop)
        desk.start()
        env = desk.env()
        runtime = env["XDG_RUNTIME_DIR"]
        if not os.path.exists(os.path.join(runtime, "bus")):
            detail = bus_procs[0].stderr.read().strip() if bus_procs and bus_procs[0].poll() is not None else ""
            self.fail("the expected desk-owned Unix socket is missing: " + detail)
        endpoint = env["DBUS_SESSION_BUS_ADDRESS"].split(",", 1)[0]
        self.assertEqual(unquote(endpoint), "unix:path=" + os.path.join(runtime, "bus"))
        got = subprocess.run([shutil.which("dbus-send"), "--bus=" + env["DBUS_SESSION_BUS_ADDRESS"], "--print-reply",
                              "--dest=org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus.GetId"],
                             env=env, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=5, check=True)
        self.assertIn('string "', got.stdout, "the existing D-Bus capability works only on the new test bus")
        desk.stop()
        self.assertFalse(os.path.exists(runtime))

    def test_five_named_desk_profiles_never_inherit_host_endpoints(self):
        n = iter(range(90, 93))
        desks = Desks(lambda: self.make(displays=(next(n),)), max_desks=5,
                      browser_factory=lambda: BrowserDesk(base_env=HOST_SESSION))
        with mock.patch("openvibe_computer.desk.sys.platform", "linux"):
            self.addCleanup(desks.stop_all)
            names = ["desk-x0", "desk-x1", "desk-x2", "desk-b0", "desk-b1"]
            for i, name in enumerate(names):
                desks.start(name, kind="desktop" if i < 3 else "browser")
            envs = [desks.env(name) for name in names]
            runtimes = [e["XDG_RUNTIME_DIR"] for e in envs]
            self.assertEqual(len(set(runtimes)), 5)
            self.assertEqual(len({e["TMPDIR"] for e in envs}), 5)
            self.assertEqual([e.get("DISPLAY") for e in envs], [":90", ":91", ":92", None, None])
            for i, (e, runtime) in enumerate(zip(envs, runtimes)):
                self.assertTrue(os.path.isdir(runtime))
                if os.name != "nt":
                    self.assertEqual(os.stat(runtime).st_mode & 0o777, 0o700)
                self.assertTrue((set(HOST_SESSION) - OWNED_OVERRIDE).isdisjoint(e), "inherited host transports")
                self.assertEqual(e["NO_AT_BRIDGE"], "1")
                self.assertEqual(e["PIPEWIRE_RUNTIME_DIR"], runtime)
                self.assertEqual(e["PULSE_SERVER"], "unix:" + os.path.join(runtime, "pulse", "native"))
                self.assertEqual(e["HOME"], HOST_SESSION["HOME"], "personal desk is not a filesystem sandbox")
                if i < 3:
                    endpoint = e["DBUS_SESSION_BUS_ADDRESS"].split(",", 1)[0]
                    self.assertEqual(unquote(endpoint), "unix:path=" + os.path.join(runtime, "bus"))
                else:
                    self.assertEqual(e["DBUS_SESSION_BUS_ADDRESS"], "disabled:")
            desks.stop(names[0])
            self.assertFalse(os.path.exists(runtimes[0]))
            self.assertTrue(all(os.path.isdir(runtime) for runtime in runtimes[1:]))
            desks.stop(names[-1])
            desks.start(names[-1], kind="browser")
            self.assertNotIn(desks.env(names[-1])["XDG_RUNTIME_DIR"], runtimes, "restart gets fresh endpoints")


class FakeDesk:
    def __init__(self, display=91):
        self.on = False
        self.display = display

    def available(self):
        return True

    def window_manager(self):
        return "metacity"

    def running(self):
        return self.on

    def start(self, width, height):
        self.on, self.size = True, (width, height)
        return self.status()

    def stop(self):
        was, self.on = self.on, False
        return {"running": False, "stopped": was}

    def status(self):
        return {"running": True, "display": ":%d" % self.display, "width": 1000, "height": 500} if self.on else {"running": False, "available": True}

    def env(self):
        if not self.on:
            raise Fault("not_ready", "start the private desk first (desk start)")
        return {"DISPLAY": ":%d" % self.display}


class FakePageBrowser:
    """A browser desk's browser, recorded: its page is the desk's screen, mouse, keyboard and live view."""

    def __init__(self, binary, profile, headless, env=None):
        self.profile, self.headless, self.env, self.download_dir = profile, headless, env, None
        self.window = (1280, 900)
        self.calls = []
        self.on = True

    def alive(self):
        return self.on

    def page(self):
        self.calls.append(("page",))

    def viewport(self):
        return self.window

    def open(self, url):
        self.calls.append(("open", url))
        return {"url": url, "title": "Example", "text": "", "links": []}

    def mouse(self, action, x, y):
        self.calls.append(("mouse", action, x, y))
        return {"done": True, "receipt": {"url_changed": False, "appeared": ["Row added"], "gone": 0}}

    def wheel(self, x, y, dy):
        self.calls.append(("wheel", x, y, dy))
        return {"done": True}

    def insert(self, text):
        self.calls.append(("insert", text))
        return {"done": True}

    def keys(self, chord):
        self.calls.append(("keys", chord))
        return {"done": True}

    def screenshot(self, max_width):
        self.calls.append(("screenshot", max_width))
        return {"format": "jpeg", "width": 1000, "height": 500, "content_b64": "/9j/"}

    def frame(self, path, max_width, quality):
        self.calls.append(("frame", max_width, quality))
        with open(path, "wb") as f:
            f.write(b"\xff\xd8\xff")

    def close(self, graceful=False):
        self.on = False
        self.calls.append(("close",))


class ProfileBrowser:
    """A desk's browser that keeps one cookie in its profile folder, like a site's sign-in."""
    made = []

    def __init__(self, binary, profile, headless, env=None):
        self.profile, self.download_dir, self.window, self.page_size = profile, None, (1280, 900), None
        self.on, self.graceful = True, None
        path = os.path.join(profile, "Default", "Cookies")
        self.found = None   # what the desk started with
        if os.path.exists(path):
            with open(path) as handle:
                self.found = handle.read()
        self.after_start, self.session, self.restored = None, [], None
        ProfileBrowser.made.append(self)

    def alive(self):
        return self.on

    def sign_in(self, who, cache_mb=0):
        os.makedirs(os.path.join(self.profile, "Default", "Cache"), exist_ok=True)
        with open(os.path.join(self.profile, "Default", "Cookies"), "w") as f:
            f.write(who)
        with open(os.path.join(self.profile, "Default", "Cache", "data"), "wb") as f:
            f.write(b"x" * (cache_mb * 1024 * 1024 or 10))

    def open(self, url):
        if self.after_start:
            hook, self.after_start = self.after_start, None
            hook()
        return {"url": url}

    def session_cookies(self):
        return self.session

    def restore_cookies(self, cookies):
        self.restored = cookies
        return len(cookies)

    def close(self, graceful=False):
        self.on, self.graceful = False, graceful


class SignInWindowBrowser(FakePageBrowser):
    """The agent's browser shown in a window (a whole desk's, or the person's screen with browser_headless off), for the
    sign-in check of keys typed with xdotool or cliclick (plan 315). Its check is the real Browser's, over a pipe that
    lists two pages, the one the agent drives and a tab opened from the keyboard, and answers each page's focus."""
    signin_anywhere, _signin_guard = Browser.signin_anywhere, Browser._signin_guard

    def __init__(self, *a, **kw):
        super().__init__(*a, **kw)
        self.follow_mu = threading.Lock()
        self.target, self.session, self.behind = "T-ours", "S-ours", []
        self.focus = {"S-ours": "ok", "S-other": "signin"}
        self.asked, self.detached = [], []

    def call(self, method, params=None, session=True, timeout_s=None, target_session=None):
        if method == "Target.getTargets":
            return {"targetInfos": [{"targetId": "T-ours", "type": "page"}, {"targetId": "T-other", "type": "page"},
                                    {"targetId": "T-worker", "type": "service_worker"}]}
        if method == "Target.attachToTarget":
            return {"sessionId": "S-other"}
        if method == "Target.detachFromTarget":
            self.detached.append(params["sessionId"])
            return {}
        if method == "Runtime.evaluate":
            self.asked.append(target_session)
            return {"result": {"type": "string", "value": self.focus[target_session]}}
        return {"frameTree": {"frame": {"id": "top"}}, "executionContextId": 5}


class DeskPluginTest(unittest.TestCase):
    def boot(self, level, **config):
        self.out = Out()
        self.desk = FakeDesk()
        self.made_desks = []
        self.calls = []

        def desk_factory():
            d = FakeDesk(display=92 + len(self.made_desks))
            self.made_desks.append(d)
            return d
        self.desk_dir = tempfile.mkdtemp(prefix="ov-desks-")
        self.addCleanup(lambda: shutil.rmtree(self.desk_dir, ignore_errors=True))

        def popen(argv, **kw):
            self.calls.append((argv, kw.get("env")))
            p = FakeProc(argv, kw)
            p.returncode = 0
            p.communicate = lambda timeout=None: (b"", b"")
            return p
        self.plugin = Computer(env={"DISPLAY": ":0"}, platform="linux", desk=self.desk, desk_factory=desk_factory, popen=popen,
                               resolve=lambda host: ["93.184.216.34"],  # fake browsers do not use network DNS
                               which=lambda n: "/usr/bin/" + n, screen_size=lambda tool: (2000, 1000))
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [tempfile.gettempdir()], "notify": False,
                                                    "desk_dir": self.desk_dir, **config}})
        self.n = 0
        return self.out.msgs()

    def cmd(self, kind, value):
        self.n += 1
        cid = "d%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 30000})
        return cid

    def test_describe_offers_the_desk(self):
        caps = self.boot("trusted")[0]["capabilities"]
        self.assertEqual(caps["desk"], {"level": "trusted", "window_manager": "metacity", "input": True, "screen": True,
                                        "named": True, "max_desks": default_max_desks(), "kinds": ["desktop", "browser"],
                                        "agent_seat": False,
                                        "method": {"rung": 1, "id": "own_space", "name": "Own space, own input",
                                                   "pointer": False, "focus": False, "clipboard": False,
                                                   "visible": False, "needs_screen": False},
                                        "methods": {"desktop": {"rung": 1, "id": "own_space", "name": "Own space, own input",
                                                                "pointer": False, "focus": False, "clipboard": False,
                                                                "visible": False, "needs_screen": False},
                                                    "browser": {"rung": 3, "id": "exact_browser", "name": "Exact browser route",
                                                                "pointer": False, "focus": False, "clipboard": False,
                                                                "visible": False, "needs_screen": False}},
                                        "profiles": True})

    def test_browser_receipt_keeps_both_isolated_desk_displays_off_the_host(self):
        class ReceiptBrowser(FakePageBrowser):
            def press(self, key):
                self.calls.append(("press", key))
                return {"done": True, "receipt": {"outcome": "input_sent"}}

        self.boot("trusted", browser_headless=False)
        self.plugin.browser_factory = ReceiptBrowser
        expected = {"rung": 3, "id": "exact_browser", "name": "Exact browser route",
                    "pointer": False, "focus": False, "clipboard": False,
                    "visible": False, "needs_screen": False}
        for kind, headless in (("desktop", False), ("browser", True)):
            desk = "desk-method-" + kind
            with self.subTest(kind=kind):
                start = reply(self.out, self.cmd("desk", {"action": "start", "kind": kind, "desk": desk}))
                self.assertEqual(start["op"], "ack", start)
                got = reply(self.out, self.cmd("browser", {"action": "press", "key": "Enter", "desk": desk}))
                self.assertEqual(got["op"], "ack", got)
                self.assertEqual(got["data"], {"done": True, "method": expected,
                                               "receipt": {"outcome": "input_sent", "method": expected}})
                self.assertIs(self.plugin.desk_browsers[desk].headless, headless)
        self.assertEqual(self.calls, [], "no native display commands ran")

    def test_describe_methods_follow_input_support(self):
        # Each advertised rung is the one that kind's receipts carry. Native input disabled: both private kinds still
        # act through the browser command (rung 3) and say so; native input stays refused and unadvertised.
        # No xdotool for the desktop: the same browser command, rung 3, not an unusable rung 1.
        class ReceiptBrowser(FakePageBrowser):
            def press(self, key):
                self.calls.append(("press", key))
                return {"done": True, "receipt": {"outcome": "input_sent"}}

        page = {"rung": 3, "id": "exact_browser", "name": "Exact browser route", "pointer": False, "focus": False,
                "clipboard": False, "visible": False, "needs_screen": False}

        def receipts_match(caps, tag):
            for kind in ("desktop", "browser"):
                desk = "desk-%s-%s" % (tag, kind)
                start = reply(self.out, self.cmd("desk", {"action": "start", "kind": kind, "desk": desk}))
                self.assertEqual(start["op"], "ack", start)
                got = reply(self.out, self.cmd("browser", {"action": "press", "key": "Enter", "desk": desk}))
                self.assertEqual(got["op"], "ack", got)
                self.assertEqual(got["data"]["receipt"]["method"], caps["methods"][kind], (tag, kind))
                self.assertEqual(got["data"]["method"], caps["methods"][kind], (tag, kind))

        caps = self.boot("trusted", allow_input=False)[0]["capabilities"]
        self.assertNotIn("input", caps, "native input is off")
        self.assertEqual(caps["desk"]["methods"], {"desktop": page, "browser": page},
                         "the browser command still acts on both kinds")
        self.assertEqual(caps["desk"]["method"], page)
        self.plugin.browser_factory = ReceiptBrowser
        receipts_match(caps["desk"], "noinput")
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 1, "y": 1, "desk": "desk-noinput-desktop"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "unsupported"), "native input stays off")

        self.boot("trusted")
        real_which = self.plugin.which
        self.plugin.which = lambda n: None if n == "xdotool" else real_which(n)
        caps = self.plugin.describe({"level": "trusted"})["desk"]
        self.assertEqual(caps["methods"], {"desktop": page, "browser": page}, "no xdotool: no rung 1 for the desktop")
        self.assertEqual(caps["method"], page)
        self.plugin.browser_factory = ReceiptBrowser
        receipts_match(caps, "noxdotool")

        # The browser off and native input on: the desktop's native rung 1 only.
        caps = self.boot("trusted", allow_browser=False)[0]["capabilities"]["desk"]
        self.assertEqual(caps["kinds"], ["desktop"])
        self.assertEqual(list(caps["methods"]), ["desktop"])
        self.assertEqual(caps["methods"]["desktop"]["rung"], 1)
        # Neither: nothing to act through, nothing advertised.
        caps = self.boot("trusted", allow_browser=False, allow_input=False)[0]["capabilities"]["desk"]
        self.assertEqual(caps["methods"], {})
        self.assertNotIn("method", caps)

    def test_desk_accessibility_is_off_by_default_and_never_for_a_lent_desk(self):
        caps = self.boot("trusted")[0]["capabilities"]
        self.assertNotIn("accessibility", caps["desk"])
        self.assertFalse(self.plugin.desk_accessibility)
        caps = self.boot("trusted", desk_accessibility=True)[0]["capabilities"]
        self.assertEqual(caps["desk"]["accessibility"], "unavailable", "asked for, but this machine has no registry")
        self.desk.registryd = lambda: "/usr/libexec/at-spi2-registryd"
        config = {"level": "trusted", "roots": [tempfile.gettempdir()], "notify": False, "desk_accessibility": True}
        self.assertEqual(self.plugin.describe(config)["desk"]["accessibility"], "at-spi")
        for bad in ("yes", 1):
            with self.assertRaises(Fault) as e:
                self.plugin._configure(dict(config, desk_accessibility=bad))
            self.assertEqual(e.exception.code, "bad_value")
        with self.assertRaises(Fault) as e:
            self.plugin._configure(dict(config, desk_isolation="sandbox"))
        self.assertIn("lent", e.exception.message)
        # The plugin's own desks read the switch when they start, not when they were made.
        plugin = Computer(env={"DISPLAY": ":0"}, platform="linux", which=lambda n: None)
        self.assertFalse(plugin.desk.accessibility())
        plugin._configure(config)
        self.assertTrue(plugin.desk.accessibility())
        self.assertTrue(plugin.desk_factory().accessibility())

    def test_observe_reports_but_does_not_start(self):
        self.boot("observe")
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "status"}))["data"], {"running": False, "available": True, "desk": "private", "kind": "desktop"})
        r = reply(self.out, self.cmd("desk", {"action": "start"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"))
        self.assertFalse(self.desk.on)

    def test_private_desk_input_screen_and_refusals(self):
        self.boot("trusted")
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 10, "y": 10, "desk": "private"}))
        self.assertEqual(r["fault_code"], "not_ready", "the desk has to run first")
        r = reply(self.out, self.cmd("desk", {"action": "start", "width": 1000, "height": 500}))
        self.assertEqual(r["data"]["running"], True)
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 50, "y": 50, "width": 100, "height": 100, "desk": "private"}))
        self.assertEqual(r["op"], "ack")
        argv, env = self.calls[-1]
        self.assertEqual(argv, ["xdotool", "mousemove", "500", "250", "click", "1"], "scaled to the desk's own 1000×500")
        self.assertEqual(env["DISPLAY"], ":91", "on the desk, never the owner's :0")
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 50, "y": 50, "width": 100, "height": 100}))
        argv, env = self.calls[-1]
        self.assertEqual(argv[2:4], ["1000", "500"], "desk main is the owner's 2000×1000 screen")
        self.assertIsNone(env)
        r = reply(self.out, self.cmd("screen", {"desk": "neighbour"}))
        self.assertEqual(r["fault_code"], "bad_value")
        r = reply(self.out, self.cmd("desk", {"action": "stop"}))
        self.assertEqual(r["data"], {"running": False, "stopped": True, "desk": "private"})

    def test_unknown_fields_are_refused_for_screen_stream_desk_and_desk_stream(self):
        # Plan item 13: a field these kinds do not read is refused with bad_value, before the owner is asked or anything
        # starts, never ignored (a "widht" started a 1280 px desk; a "secconds" streamed for the default ten minutes).
        self.boot("ask")
        self.plugin._screen_tool = lambda: ("scrot", lambda out: ["true"])
        refused = [
            ("desk", {"action": "start", "desk": "desk-a", "widht": 1000}, "widht"),
            ("desk", {"action": "stop", "desk": "desk-a", "force": True}, "force"),
            ("desk", {"action": "status", "programs": ["xterm"]}, "programs"),
            ("screen_stream", {"action": "start", "secconds": 60}, "secconds"),
            ("screen_stream", {"action": "stop", "stream": "s1"}, "stream"),
            ("screen_stream", {"action": "take", "desk": "desk-a", "force": True}, "force"),
            ("desk.stream", {"action": "start", "desk": "desk-a", "sid": "cast-a", "allow_site": ["https://a.example"]}, "allow_site"),
            ("desk.stream", {"action": "curtain", "up": True, "sid": "cast-a", "password": "s3cret"}, "password"),
        ]
        for kind, value, field in refused:
            r = reply(self.out, self.cmd(kind, value))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), (kind, value))
            self.assertIn("%s does not take %s:" % (kind, field), r["message"], (kind, value))
        r = reply(self.out, self.cmd("desk", {"action": "start", "a": 1, "b": 2, "c": 3, "\x1b[2Jd": 4}))
        self.assertIn("desk does not take \\x1b[2Jd, a, b …", r["message"], "named escaped, at most three")
        self.assertNotIn("s3cret", "".join(m.get("message", "") for m in self.out.msgs()), "a value is never repeated")
        self.assertFalse([m for m in self.out.msgs() if m.get("op") == "event"], "nobody was asked")
        self.assertEqual((self.made_desks, self.desk.on, self.calls), ([], False, []), "no desk started, nothing ran")
        self.assertIsNone(self.plugin.stream, "no screen stream started")
        self.assertIsNone(self.plugin.desk_stream, "no desk stream started")

        # Every field they read still gets through: bot.command@1's desk (pinned from OpenVibe.Contracts,
        # contracts/bot/command.v1.json) and exactly what the core sends for screen_stream and desk.stream, the sid
        # of the stream it registered or did not publish and a grant's "by" included (internal/agent/screen.go and
        # stream.go).
        sent = [
            ("desk", {"action": None, "desk": None, "kind": None, "width": None, "height": None, "profile": None}),
            ("screen_stream", {"action": "start", "seconds": 600, "fps": 2}),
            ("screen_stream", {"action": "start", "seconds": 600, "fps": 2, "desk": "desk-a", "by": "machine"}),
            ("screen_stream", {"action": "stop"}),
            ("screen_stream", {"action": "stop", "sid": "s1"}),   # the capture of a start it did not publish
            ("screen_stream", {"action": "stop", "by": "machine"}),   # another machine's grant (plan item 22)
            ("screen_stream", {"action": "take", "desk": "desk-a"}),
            ("screen_stream", {"action": "give", "desk": "desk-a"}),
            ("desk.stream", {"action": "start", "desk": "desk-a", "allow_sites": [], "visibility": "private",
                             "title": "AI agent", "sid": "cast-a"}),
            ("desk.stream", {"action": "stop", "sid": "cast-a"}),
            ("desk.stream", {"action": "curtain", "up": True, "reason": "manual", "sid": "cast-a"}),
            ("exec", {"anything": 1}),   # exec is checked by its own EXEC_FIELDS, not here
        ]
        for kind, value in sent:
            Computer._known_fields(kind, value)
        r = reply(self.out, self.cmd("desk", {"action": "status", "desk": "desk-a"}))
        self.assertEqual(r["op"], "ack")
        cid = self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "desktop", "width": 1000, "height": 500})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.plugin.on_approval(cid, False)
        self.assertEqual(reply(self.out, cid)["op"], "nack")

    def test_a_running_desk_comes_back_only_at_its_own_size(self):
        self.boot("trusted")
        r = reply(self.out, self.cmd("desk", {"action": "start", "width": 1000, "height": 500}))
        self.assertEqual((r["op"], r["data"]["width"]), ("ack", 1000))
        r = reply(self.out, self.cmd("desk", {"action": "start", "width": 1000, "height": 500}))
        self.assertEqual(r["op"], "ack", "the same size takes the running desk")
        r = reply(self.out, self.cmd("desk", {"action": "start"}))
        self.assertEqual((r["op"], r["data"]["height"]), ("ack", 500), "no size takes the desk as it runs")
        r = reply(self.out, self.cmd("desk", {"action": "start", "height": 800}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.assertIn("already runs at 1000x500", r["message"])
        self.assertTrue(self.desk.on, "the running desk is left as it was")

    @unittest.skipIf(os.name == "nt", "Unix socket paths: desks run on Linux and macOS")
    def test_a_desk_temp_folder_fits_chromes_socket(self):
        # macOS's TMPDIR (/var/folders/…/T/) left Chrome's SingletonSocket at 109 bytes, over the 104 a Unix socket
        # path takes there (2026-10-27): a temp folder whose socket would not fit goes under /tmp instead.
        from openvibe_computer.desk import CHROME_SOCKET_TAIL, SOCKET_PATH_MAX, short_tmp_root
        mac = "/var/folders/8x/kq4w0qz12n59p3v2fdwm5hzr0000gn/T"
        root = short_tmp_root("desk-a", base=mac)
        fits = len(os.path.join(mac, "ov-desk-a-XXXXXXXX")) + len(CHROME_SOCKET_TAIL) < SOCKET_PATH_MAX
        self.assertEqual(root, mac if fits else "/tmp")
        self.assertEqual(short_tmp_root("desk-a", base="/tmp"), "/tmp")
        self.assertEqual(short_tmp_root("desk-a", base="/var/tmp"), "/var/tmp", "a short one stays")

    def test_several_desks_each_with_its_own_display_temp_folder_and_browser(self):
        # Desks plan D1: two agents at once on one machine, each on a desk of its own.
        self.boot("trusted", max_desks=2)
        for name in ("desk-a", "desk-b"):
            r = reply(self.out, self.cmd("desk", {"action": "start", "desk": name, "width": 1000, "height": 500}))
            self.assertEqual((r["op"], r["data"]["desk"], r["data"]["running"]), ("ack", name, True))
        self.assertEqual([d.display for d in self.made_desks], [92, 93], "a display each")
        # A third is refused while two run (max_desks 2), and the private desk counts like any other.
        r = reply(self.out, self.cmd("desk", {"action": "start", "desk": "private"}))
        self.assertEqual(r["fault_code"], "not_ready")
        self.assertIn("max_desks", r["message"])
        # Input goes to the named desk's own display.
        reply(self.out, self.cmd("input", {"action": "click", "x": 1, "y": 1, "width": 100, "height": 100, "desk": "desk-a"}))
        self.assertEqual(self.calls[-1][1]["DISPLAY"], ":92")
        reply(self.out, self.cmd("input", {"action": "click", "x": 1, "y": 1, "width": 100, "height": 100, "desk": "desk-b"}))
        self.assertEqual(self.calls[-1][1]["DISPLAY"], ":93")
        # A temp folder each, 0700, short enough for a Unix socket in it (Chrome's SingletonSocket: 108 bytes).
        tmp_a = self.calls[-2][1]["TMPDIR"]
        tmp_b = self.calls[-1][1]["TMPDIR"]
        self.assertNotEqual(tmp_a, tmp_b)
        self.assertTrue(os.path.isdir(tmp_a) and os.path.basename(tmp_a).startswith("ov-desk-a-"))
        if os.name != "nt":   # POSIX permissions and Unix socket paths (Windows keeps them private by the profile's ACL)
            self.assertEqual(os.stat(tmp_a).st_mode & 0o777, 0o700)
            # Chrome's SingletonSocket fits a Unix socket path: 104 bytes on macOS, 108 on Linux.
            from openvibe_computer.desk import SOCKET_PATH_MAX
            self.assertLess(len(os.path.join(tmp_a, ".com.google.Chrome.XXXXXX", "SingletonSocket")), SOCKET_PATH_MAX)
        # list reports both; a desk that never started is not_ready; names are checked.
        listed = reply(self.out, self.cmd("desk", {"action": "list"}))["data"]
        self.assertEqual(([d["desk"] for d in listed["desks"]], listed["max_desks"]), (["desk-a", "desk-b"], 2))
        self.assertEqual(reply(self.out, self.cmd("screen", {"desk": "desk-c"}))["fault_code"], "not_ready")
        for bad in ("desk-", "Desk-A", "desk-a/../b", "desk-" + "x" * 30, "other"):
            self.assertEqual(reply(self.out, self.cmd("screen", {"desk": bad}))["fault_code"], "bad_value", bad)
        # Stopping one leaves the other running; the kill switch stops every desk.
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "stop", "desk": "desk-a"}))["data"]["stopped"], True)
        self.assertEqual([d.on for d in self.made_desks], [False, True])
        self.assertFalse(os.path.exists(tmp_a), "a stopped desk's temp folder is removed")
        self.plugin.stop()
        self.assertEqual([d.on for d in self.made_desks], [False, False])

    def test_a_desk_nobody_uses_stops_by_itself(self):
        # An agent that crashed or restarted mid-task never stops its desk: desk_idle_s does.
        self.boot("trusted", max_desks=2, desk_idle_s=60)
        now = [time.monotonic()]   # the real clock's value: the commands' own deadlines are counted on it
        self.plugin.clock = lambda: now[0]
        self.rt.clock = self.plugin.clock   # and the runtime counts their deadlines on the same clock
        reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a"}))
        reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-b"}))
        now[0] += 40
        reply(self.out, self.cmd("input", {"action": "move", "x": 1, "y": 1, "width": 10, "height": 10, "desk": "desk-b"}))
        now[0] += 30
        self.plugin.poll()
        self.assertEqual([d.on for d in self.made_desks], [False, True], "a, 70 s without a command, stopped; b was used 30 s ago")
        self.assertTrue(any(m.get("op") == "event" and m.get("name") == "desk_idle_stopped" and m.get("desk") == "desk-a" for m in self.out.msgs()))
        now[0] += 61
        self.plugin.poll()
        self.assertEqual([d.on for d in self.made_desks], [False, False])

    def test_a_commands_deadline_is_read_on_the_clock_it_was_counted_on(self):
        # A command's deadline is an instant on the runtime's clock, not on the plugin's own (a test's, a host's):
        # read on the wrong clock it means nothing, and on a machine whose uptime is short (a fresh CI runner) the
        # plugin's clock reads past the deadline and the work it belongs to never runs.
        self.boot("trusted", max_desks=1)
        self.rt.clock = lambda: 61.0            # a machine that booted a minute ago
        self.plugin.clock = lambda: 1000.0      # the plugin's own clock is another one
        r = reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a"}))
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual([d.on for d in self.made_desks], [True], "the desk started")

    def test_each_desk_has_a_browser_profile_and_downloads_of_its_own(self):
        made = []

        class FakeBrowser:
            def __init__(self, binary, profile, headless, env=None):
                self.profile, self.headless, self.env, self.download_dir = profile, headless, env, None
                made.append(self)

            def alive(self):
                return True

            def open(self, url):
                return {"url": url}

            def close(self, graceful=False):
                pass
        self.boot("trusted", max_desks=3)
        self.plugin.browser_factory = FakeBrowser
        for name in ("private", "desk-a"):
            reply(self.out, self.cmd("desk", {"action": "start", "desk": name}))
            r = reply(self.out, self.cmd("browser", {"action": "open", "url": "https://example.org/", "desk": name}))
            self.assertEqual(r["op"], "ack", r)
        self.assertEqual(len(made), 2)
        self.assertTrue(made[0].profile.endswith("-desk"), "the private desk keeps its profile from before v0.9.0")
        self.assertTrue(made[1].profile.endswith("-desk-a"))
        self.assertEqual([b.headless for b in made], [False, False], "shown on the desk")
        self.assertEqual(made[1].download_dir, os.path.realpath(os.path.join(self.desk_dir, "desk-a", "downloads")),
                         "the folder it resolves to (a link out of the roots is not used)")
        self.assertNotEqual(made[0].download_dir, made[1].download_dir)
        self.assertNotEqual(made[0].env["DISPLAY"], made[1].env["DISPLAY"])

    def test_browser_desks_their_page_is_the_screen(self):
        # Desks plan D2: a browser alone, with no display. Its page is its screen, mouse, keyboard and live view.
        self.boot("trusted", max_desks=1)
        made = []

        def factory(binary, profile, headless, env=None):
            b = FakePageBrowser(binary, profile, headless, env)
            made.append(b)
            return b
        self.plugin.browser_factory = factory
        before = len(self.calls)
        r = reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser", "width": 1000, "height": 500}))
        self.assertEqual((r["op"], r["data"]["kind"], r["data"]["running"], r["data"]["width"]), ("ack", "browser", True, 1000), r)
        r = reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-b", "kind": "browser"}))
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual((self.made_desks, len(self.calls)), ([], before), "no display, no process started")
        # Two browser desks fill max_desks 1 (each counts as half): a whole desk more is refused.
        r = reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-c"}))
        self.assertEqual(r["fault_code"], "not_ready")
        self.assertIn("counts as half", r["message"])
        listed = reply(self.out, self.cmd("desk", {"action": "list"}))["data"]["desks"]
        self.assertEqual([(d["desk"], d["kind"]) for d in listed], [("desk-a", "browser"), ("desk-b", "browser")])
        # Its browser: headless, the desk's size, a profile of its own, and never the owner's display.
        r = reply(self.out, self.cmd("browser", {"action": "open", "url": "https://example.org/", "desk": "desk-a"}))
        self.assertEqual(r["op"], "ack", r)
        a = made[0]
        self.assertEqual((a.headless, a.window), (True, (1000, 500)))
        self.assertTrue(a.profile.endswith("-desk-a"))
        self.assertNotIn("DISPLAY", a.env)
        self.assertEqual(a.env["DBUS_SESSION_BUS_ADDRESS"], "disabled:", "never the owner's session bus, and none started")
        self.assertTrue(os.path.basename(a.env["TMPDIR"]).startswith("ov-desk-a-"))
        # The mouse and keyboard are the page's: a point in a 100×100 picture lands on the 1000×500 page.
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 50, "y": 50, "width": 100, "height": 100, "desk": "desk-a"}))
        self.assertEqual((r["op"], r["data"]["x"], r["data"]["y"], r["data"]["receipt"]["appeared"]), ("ack", 500, 250, ["Row added"]), r)
        self.assertIn(("mouse", "click", 500, 250), a.calls)
        reply(self.out, self.cmd("input", {"action": "scroll", "dy": 3, "desk": "desk-a"}))
        reply(self.out, self.cmd("input", {"action": "type", "text": "hello", "desk": "desk-a"}))
        _, summary = self.plugin._input_op("page", {"action":"type", "text":"synthetic sign-in"}, env={}, desk="desk-a")
        self.assertEqual(summary, "type 17 characters")
        reply(self.out, self.cmd("input", {"action": "key", "keys": "ctrl+a", "desk": "desk-a"}))
        self.assertEqual([c for c in a.calls if c[0] in ("wheel", "insert", "keys")],
                         [("wheel", 500, 250, 3), ("insert", "hello"), ("keys", "ctrl+a")], "a scroll with no point is at the middle")
        self.assertEqual(len(self.calls), before, "never xdotool")
        # A look and the live view are pictures of the page.
        shot = reply(self.out, self.cmd("screen", {"desk": "desk-a", "max_width": 800}))
        self.assertEqual(shot["data"]["format"], "jpeg")
        self.assertIn(("screenshot", 800), a.calls)
        live = reply(self.out, self.cmd("screen_stream", {"action": "start", "seconds": 30, "desk": "desk-a"}))
        self.assertEqual((live["data"]["streaming"], live["data"]["desk"], live["data"]["tool"]), (True, "desk-a", "page"), live)
        reply(self.out, self.cmd("screen_stream", {"action": "stop"}))
        frame = os.path.join(self.desk_dir, "frame.jpg")
        self.plugin._stream_frame(("page", None), frame, desk="desk-a")
        with open(frame, "rb") as f:
            self.assertEqual(f.read(2), b"\xff\xd8")
        # desk-b has a browser of its own.
        reply(self.out, self.cmd("screen", {"desk": "desk-b"}))
        self.assertEqual(len(made), 2)
        self.assertTrue(made[1].profile.endswith("-desk-b"))
        # Stopping a browser desk closes its browser. The private desk is always a whole desk; kinds are checked.
        reply(self.out, self.cmd("desk", {"action": "stop", "desk": "desk-a"}))
        self.assertFalse(a.alive())
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "kind": "browser"}))["fault_code"], "bad_value")
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-z", "kind": "vm"}))["fault_code"], "bad_value")
        self.plugin.stop()
        self.assertFalse(made[1].alive())

    def test_keys_typed_on_a_whole_desk_never_reach_its_browsers_sign_in(self):
        # Plan 315: a whole desk shows the agent's browser in a window, and xdotool types where its focus is. Every page
        # of that browser is asked first, a tab the agent opened from the keyboard too (on a session attached for the
        # question and detached after): a sign-in field in one refuses the words, a paste and a key that types; keys
        # that type no words still go. The person's own screen is checked the same way when the browser shows there.
        self.boot("trusted", max_desks=1)
        made = []
        self.plugin.browser_factory = lambda binary, profile, headless, env=None: made.append(
            SignInWindowBrowser(binary, profile, headless, env)) or made[-1]
        self.assertEqual(reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "width": 1000, "height": 500}))["op"], "ack")
        typed = lambda: [argv for argv, _ in self.calls if argv[:1] == ["xdotool"] and argv[1] in ("type", "key")]
        words = ({"action": "type", "text": "hunter2"}, {"action": "key", "keys": "a"}, {"action": "key", "keys": "space"},
                 {"action": "key", "keys": "ctrl+v"}, {"action": "key", "keys": "shift+Insert"}, {"action": "key", "keys": "alt+a"})
        for value in words:   # no browser on the desk yet: nothing to check, the keys go
            self.assertEqual(reply(self.out, self.cmd("input", dict(value, desk="desk-a")))["op"], "ack", value)
        self.assertEqual(len(typed()), len(words))
        self.calls.clear()
        self.assertEqual(reply(self.out, self.cmd("browser", {"action": "open", "url": "https://example.org/", "desk": "desk-a"}))["op"], "ack")
        b = made[-1]
        self.assertFalse(b.headless, "a whole desk shows its browser")
        for value in words:
            r = reply(self.out, self.cmd("input", dict(value, desk="desk-a")))
            self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_allowed"), value)
            self.assertIn("sign-in field", r["message"])
        self.assertEqual(typed(), [], "nothing typed while a page of its browser has the focus in a sign-in field")
        self.assertIn("S-other", b.asked, "the tab the agent did not open is asked too")
        self.assertEqual(set(b.detached), {"S-other"}, "and let go after")
        for keys in ("Return", "Tab", "BackSpace", "ctrl+a", "ctrl+c", "Escape"):
            self.assertEqual(reply(self.out, self.cmd("input", {"action": "key", "keys": keys, "desk": "desk-a"}))["op"], "ack", keys)
        self.assertEqual(len(typed()), 6)
        b.focus["S-other"] = "unknown"   # a frame from another site has the focus: it cannot be checked
        r = reply(self.out, self.cmd("input", {"action": "type", "text": "words", "desk": "desk-a"}))
        self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_allowed"))
        b.focus["S-other"] = "ok"
        self.assertEqual(reply(self.out, self.cmd("input", {"action": "type", "text": "words", "desk": "desk-a"}))["op"], "ack")
        self.assertEqual(typed()[-1], ["xdotool", "type", "--delay", "12", "--", "words"])
        b.call = lambda *a, **kw: (_ for _ in ()).throw(BrowserError("hardware", "the pipe closed"))
        r = reply(self.out, self.cmd("input", {"action": "type", "text": "words", "desk": "desk-a"}))
        self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_allowed"), "a check that fails refuses")
        # The person's own screen: the agent's browser shown there (browser_headless off) is checked too; headless, it
        # has no window the keys could reach.
        for headless, refused in ((False, True), (True, False)):
            main = SignInWindowBrowser("chromium", "/p", headless)
            self.plugin.browser = main
            self.calls.clear()
            r = reply(self.out, self.cmd("input", {"action": "type", "text": "hunter2"}))
            self.assertEqual((r["op"], r.get("fault_code")), ("nack", "not_allowed") if refused else ("ack", None), headless)
            self.assertEqual(typed() == [], refused)

    def test_a_browser_desk_refuses_an_unknown_key_before_approval(self):
        # A page presses only the keys it has. A name it has not ("Hello", "12", F20, hyper+s) is refused before the
        # owner is asked, as on X11 and macOS, never approved and then refused; a key it has still asks first.
        self.boot("ask", max_desks=1)
        made = []

        def factory(binary, profile, headless, env=None):
            b = FakePageBrowser(binary, profile, headless, env)
            made.append(b)
            return b
        self.plugin.browser_factory = factory
        approvals = lambda: [m for m in self.out.msgs() if m.get("op") == "event" and m.get("name") == "approval"]
        cid = self.cmd("desk", {"action": "start", "desk": "desk-a", "kind": "browser", "width": 1000, "height": 500})
        if approvals():
            self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["op"], "ack")
        asked = len(approvals())
        for keys, code in [("Hello", "unsupported"), ("12", "unsupported"), ("F20", "unsupported"), ("hyper+s", "bad_value"),
                           ("alt+alt+w", "bad_value"), ("cmd+meta+a", "bad_value")]:
            r = reply(self.out, self.cmd("input", {"action": "key", "keys": keys, "desk": "desk-a"}))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", code), keys)
        self.assertEqual(len(approvals()), asked, "refused before any approval")
        self.assertEqual([c for b in made for c in b.calls if c[0] == "keys"], [], "nothing pressed")
        cid = self.cmd("input", {"action": "key", "keys": "ctrl+Return", "desk": "desk-a"})
        ev = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("press ctrl+Return", ev["summary"])
        self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["op"], "ack")
        self.assertEqual([c for b in made for c in b.calls if c[0] == "keys"], [("keys", "ctrl+Return")])

    def test_a_named_desk_scales_points_to_its_own_size(self):
        # A click on desk-a scales to desk-a's size, not to the private desk's (which may not even run).
        self.boot("trusted", max_desks=2)
        reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "width": 1000, "height": 500}))
        reply(self.out, self.cmd("input", {"action": "click", "x": 50, "y": 50, "width": 100, "height": 100, "desk": "desk-a"}))
        self.assertEqual(self.calls[-1][0][2:4], ["500", "250"])

    def test_a_mac_runs_browser_desks(self):
        out = Out()
        plugin = Computer(env={}, platform="darwin", which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                          screen_size=lambda tool: (100, 100))
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [tempfile.gettempdir()], "notify": False,
                                                "desk_dir": tempfile.mkdtemp(prefix="ov-desks-")}})
        desk = out.msgs()[0]["capabilities"]["desk"]
        self.assertEqual((desk["kinds"], desk["window_manager"], desk["screen"], desk["input"]), (["browser"], None, True, True))
        rt.dispatch({"op": "command", "id": "m1", "kind": "desk", "value": {"action": "start", "desk": "desk-a"}, "deadline_ms": 30000})
        r = reply(out, "m1")
        self.assertEqual(r["fault_code"], "unsupported")
        self.assertIn("browser desks", r["message"])
        rt.dispatch({"op": "command", "id": "m2", "kind": "desk", "value": {"action": "start", "desk": "desk-a", "kind": "browser"}, "deadline_ms": 30000})
        self.assertEqual(reply(out, "m2")["data"]["kind"], "browser")
        plugin.stop()

    def test_a_kept_profile_follows_the_agent_from_desk_to_desk(self):
        # Node v0.24.0: sign in once. A desk started with profile "agent" starts from the kept profile and saves it back
        # when it stops; its own copy is removed; caches are never kept.
        home = tempfile.mkdtemp(prefix="ov-prof-")
        self.addCleanup(lambda: shutil.rmtree(home, ignore_errors=True))
        self.boot("trusted", max_desks=4, browser_profile=os.path.join(home, "browser"), desk_profile_max_mb=16)
        ProfileBrowser.made = []
        self.plugin.browser_factory = ProfileBrowser
        kept = os.path.join(home, "browser-kept-agent", "Default")

        def start(desk, **extra):
            return reply(self.out, self.cmd("desk", {"action": "start", "desk": desk, "kind": "browser", **extra}))

        def use(desk):
            self.assertEqual(reply(self.out, self.cmd("browser", {"action": "open", "url": "https://example.org/", "desk": desk}))["op"], "ack")
            return ProfileBrowser.made[-1]

        def stop(desk):
            return reply(self.out, self.cmd("desk", {"action": "stop", "desk": desk}))["data"]
        self.assertEqual(start("desk-a", profile="agent")["data"]["profile"], "agent")
        a = use("desk-a")
        self.assertIsNone(a.found, "nothing kept yet")
        self.assertEqual(a.profile, os.path.join(home, "browser-desk-a"))
        a.sign_in("one")
        a.session = [{"name": "sid", "value": "s1", "domain": "example.org", "path": "/"}]   # a sign-in that ends with the browser
        self.assertEqual(stop("desk-a")["profile_saved"], True)
        with open(os.path.join(os.path.dirname(kept), "ov-session-cookies.json")) as f:
            self.assertEqual(json.load(f)[0]["name"], "sid", "session cookies are kept beside the profile")
        if os.name != "nt":
            self.assertEqual(os.stat(os.path.join(os.path.dirname(kept), "ov-session-cookies.json")).st_mode & 0o777, 0o600)
        self.assertTrue(a.graceful, "closed so it writes its cookies down")
        with open(os.path.join(kept, "Cookies")) as f:
            self.assertEqual(f.read(), "one")
        self.assertFalse(os.path.exists(os.path.join(kept, "Cache")), "caches are never kept")
        self.assertFalse(os.path.exists(a.profile), "the desk's own copy is removed")
        self.assertFalse(os.path.exists(os.path.join(self.desk_dir, "desk-a")), "and its empty folders")
        if os.name != "nt":
            self.assertEqual(os.stat(os.path.dirname(kept)).st_mode & 0o777, 0o700)
        # One writer owns this profile from start through save, even before the browser first opens.
        self.assertEqual(start("desk-b", profile="agent")["op"], "ack")
        self.assertEqual(start("desk-c", profile="agent")["fault_code"], "not_ready")
        self.assertFalse(self.plugin.desks.status("desk-c")["running"])
        self.assertEqual(start("desk-b", profile="agent")["op"], "ack", "same desk, same profile is idempotent")
        self.assertEqual(start("desk-b", profile="other")["fault_code"], "not_ready")
        b = use("desk-b")
        self.assertEqual(b.found, "one")
        self.assertEqual([x["name"] for x in b.restored], ["sid"], "the session cookie is back as the browser starts")
        self.assertFalse(os.path.exists(os.path.join(b.profile, "ov-session-cookies.json")), "read once, not left in the copy")
        b.sign_in("two")
        self.assertTrue(stop("desk-b")["profile_saved"])
        self.assertEqual(start("desk-c", profile="agent")["op"], "ack")
        self.assertEqual(use("desk-c").found, "two", "successor starts from the last committed writer")
        self.assertTrue(stop("desk-c")["profile_saved"])
        # A desk whose browser never opened leaves the kept profile alone; a desk without a profile keeps its own folder.
        start("desk-d", profile="agent")
        self.assertEqual(stop("desk-d")["profile_saved"], False)
        start("desk-e")
        use("desk-e").sign_in("mine")
        self.assertNotIn("profile_saved", stop("desk-e"))
        self.assertTrue(os.path.exists(os.path.join(home, "browser-desk-e")), "as before v0.24.0")
        with open(os.path.join(kept, "Cookies")) as f:
            self.assertEqual(f.read(), "two")
        # Too large to keep (desk_profile_max_mb 16): not saved, and said.
        start("desk-f", profile="agent")
        use("desk-f").sign_in("big", cache_mb=0)
        with open(os.path.join(home, "browser-desk-f", "Default", "big"), "wb") as f:
            f.write(b"x" * (17 * 1024 * 1024))
        self.assertEqual(stop("desk-f")["profile_saved"], False)
        self.assertTrue(any(m.get("name") == "desk_profile_too_big" for m in self.out.msgs()))
        # The kill switch saves nothing and removes the desks' copies.
        start("desk-g", profile="agent")
        use("desk-g").sign_in("stopped")
        self.plugin.stop()
        self.assertFalse(os.path.exists(os.path.join(home, "browser-desk-g")))
        with open(os.path.join(kept, "Cookies")) as f:
            self.assertEqual(f.read(), "two")
        # Names are checked; the private desk keeps its own profile.
        self.assertEqual(start("desk-h", profile="../x")["fault_code"], "bad_value")
        r = reply(self.out, self.cmd("desk", {"action": "start", "profile": "agent"}))
        self.assertEqual(r["fault_code"], "bad_value")
        caps = self.plugin.describe({"level": "trusted"})
        self.assertTrue(caps["desk"]["profiles"])

    def test_failed_desk_start_releases_the_new_claim_and_failed_stop_keeps_it(self):
        self.boot("trusted", max_desks=2)
        def command(action, name):
            value = {"action": action, "desk": name}
            if action == "start":
                value.update(kind="browser", profile="fixture")
            return reply(self.out, self.cmd("desk", value))

        with mock.patch.object(self.plugin.desks, "start", side_effect=Fault("not_ready", "fixture start failed")):
            self.assertEqual(command("start", "desk-a")["fault_code"], "not_ready")
        self.assertEqual(command("start", "desk-b")["op"], "ack", "the failed start acquired no writer")
        with mock.patch.object(self.plugin.desks, "stop", side_effect=Fault("not_ready", "fixture stop failed")):
            self.assertEqual(command("stop", "desk-b")["fault_code"], "not_ready")
        self.assertEqual(command("start", "desk-c")["fault_code"], "not_ready", "do not reuse an unclosed desk")
        self.assertEqual(command("stop", "desk-b")["op"], "ack")
        self.assertEqual(command("start", "desk-c")["op"], "ack")
        self.assertEqual(command("stop", "desk-c")["op"], "ack")

    def test_only_kept_profiles_require_the_direct_pipe(self):
        for platform in ("linux", "darwin", "win32"):
            with self.subTest(platform=platform):
                self.boot("trusted", max_desks=2)
                self.plugin.platform = platform
                self.plugin._browser_relay = lambda: "/fixture/ov-desk"
                caps = self.plugin.describe({"level": "trusted", "roots": [self.desk_dir], "desk_dir": self.desk_dir})
                self.assertEqual(caps.get("desk", {}).get("profiles", False), platform != "win32")

                def start(desk, profile=None):
                    spec = {"action": "start", "desk": desk, "kind": "browser"}
                    if profile:
                        spec["profile"] = profile
                    return reply(self.out, self.cmd("desk", spec))

                kept = start("desk-kept", "fixture")
                try:
                    if platform == "win32":
                        self.assertEqual(kept["fault_code"], "unsupported")
                    else:
                        self.assertEqual(kept["op"], "ack")
                        self.assertIsNone(self.plugin._desk_browser("desk-kept").relay)
                        self.assertEqual(start("desk-other")["op"], "ack")
                        self.assertEqual(self.plugin._desk_browser("desk-other").relay, "/fixture/ov-desk")
                finally:
                    self.plugin.stop()

    def test_unconfirmed_browser_exit_keeps_the_writer_until_stop_can_finish(self):
        home = tempfile.TemporaryDirectory(prefix="ov-writer-exit-")
        self.addCleanup(home.cleanup)
        self.boot("trusted", max_desks=2, browser_profile=os.path.join(home.name, "browser"))
        self.plugin.browser_factory = ProfileBrowser

        def desk(action, name):
            value = {"action": action, "desk": name}
            if action == "start":
                value.update(kind="browser", profile="fixture")
            return reply(self.out, self.cmd("desk", value))

        self.assertEqual(desk("start", "desk-a")["op"], "ack")
        self.assertEqual(reply(self.out, self.cmd("browser", {
            "action": "open", "url": "https://example.org/", "desk": "desk-a",
        }))["op"], "ack")
        b = self.plugin.desk_browsers["desk-a"]
        b.sign_in("not-yet-saved")
        with mock.patch.object(b, "retire", side_effect=BrowserError("hardware", "browser exit could not be confirmed"),
                               create=True):
            failed = desk("stop", "desk-a")
            self.assertEqual((failed["op"], failed["fault_code"]), ("nack", "hardware"))
            self.assertIs(self.plugin.desk_browsers["desk-a"], b)
            self.assertIn("fixture", self.plugin.profile_writers)
            self.assertFalse(os.path.exists(self.plugin._kept_profile_dir("fixture")))
            self.assertEqual(desk("start", "desk-b")["fault_code"], "not_ready")
        self.assertTrue(desk("stop", "desk-a")["data"]["profile_saved"])
        self.assertNotIn("desk-a", self.plugin.desk_browsers)
        self.assertEqual(self.plugin.profile_writers, {})
        self.assertEqual(desk("start", "desk-b")["op"], "ack")
        desk("stop", "desk-b")

    def test_named_idle_and_emergency_stop_end_only_their_matching_capture(self):
        for how in ("explicit", "idle", "emergency"):
            with self.subTest(how=how):
                self.boot("trusted", max_desks=2)
                self.plugin.browser_factory = FakePageBrowser
                self.plugin._desk_stream_detectors = lambda *args, **kw: {}
                for desk in ("desk-a", "desk-b"):
                    started = self.cmd("desk", {"action": "start", "desk": desk, "kind": "browser"})
                    self.assertEqual(reply(self.out, started)["op"], "ack")
                with mock.patch("openvibe_computer.PageScreencast") as screencast:
                    cast = screencast.return_value.start.return_value
                    cast.fifo = "/tmp/fixture-only"
                    cast.finished = threading.Event()
                    started = self.cmd("desk.stream", {"action": "start", "desk": "desk-a", "sid": "cast-a"})
                    self.assertEqual(reply(self.out, started)["op"], "ack")
                    st = self.plugin.desk_stream
                    other = self.cmd("desk", {"action": "stop", "desk": "desk-b"})
                    self.assertEqual(reply(self.out, other)["op"], "ack")
                    self.assertIs(self.plugin.desk_stream, st)
                    cast.stop.assert_not_called()
                    if how == "explicit":
                        stopped = self.cmd("desk", {"action": "stop", "desk": "desk-a"})
                        self.assertEqual(reply(self.out, stopped)["op"], "ack")
                    elif how == "idle":
                        self.plugin.desk_used["desk-a"] = self.plugin.clock() - self.plugin.desk_idle_s - 1
                        self.plugin.poll()
                    else:
                        self.rt.dispatch({"op": "estop"})
                    cast.stop.assert_called_once()
                    self.assertIsNone(self.plugin.desk_stream)
                    self.assertTrue(st["heartbeat"].is_set())
                    self.assertFalse(st["heartbeat_thread"].is_alive())
                    self.assertFalse(self.plugin.desks.status("desk-a")["running"])
                    ends = [m["sid"] for m in self.out.msgs() if m.get("name") == "desk_stream_ended"]
                    self.assertEqual(ends, ["cast-a"], "only the matching publisher is told to stop")

    @unittest.skipUnless(hasattr(os, "mkfifo"), "browser desks use a named pipe")
    def test_browser_close_and_scope_change_end_only_the_bound_cast_before_retirement(self):
        for how in ("close", "replace"):
            with self.subTest(how=how):
                self.boot("trusted", max_desks=2)
                p = self.plugin
                p.browser_factory = FakePageBrowser
                p._desk_stream_detectors = lambda *args, **kw: {}
                # Only the browser identity and origin change matter here; the fake browser makes no network calls.
                p._set_task_origins = lambda b, origins: setattr(b, "allowed_origins", tuple(origins or ()))

                def run(kind, value):
                    r = reply(self.out, self.cmd(kind, value))
                    self.assertEqual(r["op"], "ack", r)
                    return r.get("data", {})

                try:
                    for desk in ("desk-a", "desk-b"):
                        run("desk", {"action": "start", "desk": desk, "kind": "browser"})
                        run("browser", {"action": "open", "desk": desk, "url": "https://example.org/"})
                    started = run("desk.stream", {"action": "start", "desk": "desk-a", "sid": "cast-a"})
                    old, cast = p.desk_browsers["desk-a"], p.desk_stream["screencast"]
                    run("browser", {"action": "close", "desk": "desk-b"})
                    self.assertIs(p.desk_stream["screencast"], cast)
                    self.assertTrue(os.path.exists(started["capture"]["pipe"]))
                    close = old.close

                    def check_closed(graceful=False):
                        self.assertTrue(cast.stop_event.is_set(), "capture writes are stopped before Chrome retires")
                        self.assertIsNone(p.desk_stream)
                        return close(graceful=graceful)

                    old.close = check_closed
                    if how == "close":
                        run("browser", {"action": "close", "desk": "desk-a"})
                        self.assertNotIn("desk-a", p.desk_browsers)
                    else:
                        current = p._desk_browser("desk-a", origins=[("https", "example.org", 443)])
                        self.assertIsNot(current, old, "the new scope uses a replacement browser")
                    self.assertFalse(run("desk.stream", {"action": "status"})["streaming"])
                    self.assertFalse(os.path.exists(started["capture"]["pipe"]))
                    ends = [m["sid"] for m in self.out.msgs() if m.get("name") == "desk_stream_ended"]
                    self.assertEqual(ends, ["cast-a"])
                    self.assertTrue(p.desks.status("desk-a")["running"], "the kept desk itself stays open")
                finally:
                    p.stop()

    def test_failed_idle_retire_keeps_the_writer_but_does_not_block_another_idle_desk(self):
        home = tempfile.TemporaryDirectory(prefix="ov-idle-writer-")
        self.addCleanup(home.cleanup)
        self.boot("trusted", max_desks=2, browser_profile=os.path.join(home.name, "browser"))
        p = self.plugin
        p.browser_factory = ProfileBrowser
        for desk in ("desk-a", "desk-b"):
            value = {"action": "start", "desk": desk, "kind": "browser"}
            if desk == "desk-a":
                value["profile"] = "fixture"
            self.assertEqual(reply(self.out, self.cmd("desk", value))["op"], "ack")
            p.desk_used[desk] = p.clock() - p.desk_idle_s - 1
        b = p._desk_browser("desk-a")
        b.sign_in("fixture-cookie")
        with mock.patch.object(b, "retire", side_effect=BrowserError("hardware", "waiting for browser exit"), create=True):
            p.poll()
            self.assertIn("fixture", p.profile_writers)
            self.assertIs(p.desk_browsers["desk-a"], b)
            self.assertTrue(p.desks.status("desk-a")["running"])
            self.assertFalse(p.desks.status("desk-b")["running"])
        p.poll()
        self.assertFalse(p.desks.status("desk-a")["running"])
        self.assertEqual(p.profile_writers, {})

    def test_profile_claim_survives_save_and_stopped_generation_cannot_publish(self):
        home = tempfile.TemporaryDirectory(prefix="ov-writer-")
        self.addCleanup(home.cleanup)
        self.boot("trusted", max_desks=3, browser_profile=os.path.join(home.name, "browser"))
        self.plugin.browser_factory = ProfileBrowser

        def operation(action, desk):
            spec = {"action": action, "desk": desk}
            if action == "start":
                spec.update(kind="browser", profile="fixture")
            return reply(self.out, self.cmd("desk", spec))

        def use(name, marker):
            self.assertEqual(operation("start", name)["op"], "ack")
            self.assertEqual(reply(self.out, self.cmd("browser", {"action": "open", "url": "https://example.org/",
                                                                   "desk": name}))["op"], "ack")
            ProfileBrowser.made[-1].sign_in(marker)

        use("desk-first", "committed")
        self.assertTrue(operation("stop", "desk-first")["data"]["profile_saved"])
        use("desk-next", "uncommitted")
        # Pause the completed temporary copy just before promotion, not for an estimated amount of time.
        copied, resume, stopping = threading.Event(), threading.Event(), threading.Event()
        copy = shutil.copytree

        def pending_copy(source, target, *args, **kw):
            value = copy(source, target, *args, **kw)
            if str(target) == self.plugin._kept_profile_dir("fixture") + ".new":
                copied.set()
                if not resume.wait(5):
                    raise AssertionError("test did not release the copy")
            return value

        result = []
        with mock.patch.object(shutil, "copytree", pending_copy):
            # Idle cleanup also uses this path outside the SDK dispatcher lock, concurrently with commands.
            def stop_idle_desk():
                with self.plugin._desk_lifecycle_lock("desk-next"):
                    result.append(self.plugin._stop_named_desk("desk-next"))
            save = threading.Thread(target=stop_idle_desk)
            save.start()
            try:
                self.assertTrue(copied.wait(5))
                self.assertEqual(operation("start", "desk-contender")["fault_code"], "not_ready")
                # stop() increments the generation before this first cleanup call.
                close_browser = self.plugin._close_browser
                def stopping_browser():
                    stopping.set()
                    close_browser()
                with mock.patch.object(self.plugin, "_close_browser", stopping_browser):
                    halt = threading.Thread(target=self.plugin.stop)
                    halt.start()
                    try:
                        self.assertTrue(stopping.wait(5))
                    finally:
                        resume.set()
                        halt.join(5)
                    self.assertFalse(halt.is_alive())
            finally:
                resume.set()
                save.join(5)
            self.assertFalse(save.is_alive())
        self.assertFalse(result[0]["profile_saved"])
        self.assertEqual(self.plugin.profile_writers, {})
        with open(os.path.join(self.plugin._kept_profile_dir("fixture"), "Default", "Cookies")) as f:
            self.assertEqual(f.read(), "committed")
        self.assertFalse(os.path.exists(self.plugin._kept_profile_dir("fixture") + ".new"))

    def test_two_kept_profiles_route_input_and_observation_to_their_own_task(self):
        # Only the browser backend is fake. Start, restore, read and input go through the real plugin protocol.
        from openvibe_computer.browser import receipt

        class ObservedProfileBrowser(ProfileBrowser):
            def __init__(self, binary, profile, headless, env=None):
                super().__init__(binary, profile, headless, env)
                self.inputs, self.url = [], None

            def page(self):
                pass

            def viewport(self):
                return self.window

            def open(self, url):
                super().open(url)
                self.url = url
                return self.read()

            def read(self):
                return {"url": self.url, "text": "\n".join([self.found or "blank profile"] + self.inputs)}

            def insert(self, text):
                before = self.read()
                self.inputs.append(text)
                return {"done": True, "receipt": receipt(before, self.read())}

        profiles = tempfile.mkdtemp(prefix="ov-test-profiles-")
        self.addCleanup(lambda: shutil.rmtree(profiles, ignore_errors=True))
        self.boot("trusted", max_desks=2, browser_profile=os.path.join(profiles, "local-browser"))
        self.addCleanup(self.plugin.stop)
        self.plugin.browser_factory = ObservedProfileBrowser
        self.plugin.resolve = lambda _: ["93.184.216.34"]  # fixture DNS never leaves the process
        # Two different kept sign-ins are harmless local marker files, not copied browser data or real credentials.
        for profile, marker in (("alpha", "Alpha page"), ("beta", "Beta page")):
            folder = os.path.join(profiles, "local-browser-kept-" + profile, "Default")
            os.makedirs(folder)
            with open(os.path.join(folder, "Cookies"), "w", encoding="utf-8") as f:
                f.write(marker)

        def command(operation, desk, **value):
            r = reply(self.out, self.cmd(operation, {"desk": desk, **value}))
            self.assertEqual(r["op"], "ack", r)
            return r["data"]

        native_before = list(self.calls)
        url = "https://example.org/profile-fixture"
        for desk, profile, marker in (("desk-task-alpha", "alpha", "Alpha page"), ("desk-task-beta", "beta", "Beta page")):
            self.assertEqual(command("desk", desk, action="start", kind="browser", profile=profile)["profile"], profile)
            self.assertEqual(command("browser", desk, action="open", url=url)["text"], marker)
        beta_before = command("browser", "desk-task-beta", action="read")
        text = "Alpha task input"
        acted = command("input", "desk-task-alpha", action="type", text=text)
        self.assertEqual(acted["receipt"], {"url_changed": False, "appeared": [text], "gone": 0,
                                            "method": {"rung": 3, "id": "exact_browser", "name": "Exact browser route",
                                                       "pointer": False, "focus": False, "clipboard": False,
                                                       "visible": False, "needs_screen": False}})
        self.assertEqual(command("browser", "desk-task-alpha", action="read")["text"], "Alpha page\n" + text)
        self.assertEqual(command("browser", "desk-task-beta", action="read"), beta_before)
        self.assertEqual(self.plugin.desk_browsers["desk-task-beta"].inputs, [])
        self.assertEqual(self.calls, native_before, "nothing ran on the person's display")

    def test_programs_on_a_desk(self):
        # Node v0.26.0: a program runs in a desk's session (its windows there); detach starts one that keeps running
        # and ends with its desk. Real processes stand in for the programs: env shows where it ran, sleep keeps running.
        self.boot("trusted", max_desks=2)
        fake = self.plugin.popen
        reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-a", "width": 1000, "height": 500}))
        started = []

        def real(argv, **kw):
            self.calls.append((argv, kw.get("env")))
            stand_in = ["env"] if kw.get("stdout") == subprocess.PIPE else ["sleep", "30"]
            proc = subprocess.Popen(stand_in, **{k: v for k, v in kw.items() if k != "cwd"})
            started.append(proc)
            return proc
        self.plugin.popen = real
        r = reply(self.out, self.cmd("exec", {"argv": ["xterm", "-version"], "desk": "desk-a"}))
        self.assertEqual(r["op"], "ack", r)
        self.assertIn("DISPLAY=:92", r["data"]["stdout"], "in the desk's session")
        r = reply(self.out, self.cmd("exec", {"argv": ["true"]}))
        self.assertNotIn("DISPLAY=:92", r["data"]["stdout"], "without desk: the person's own session, as before")
        # Detached on the desk: answered at once, still running, ended when the desk stops.
        r = reply(self.out, self.cmd("exec", {"argv": ["libreoffice", "--writer"], "desk": "desk-a", "detach": True}))
        self.assertEqual((r["data"]["started"], r["data"]["desk"]), (True, "desk-a"), r)
        office = started[-1]
        self.assertEqual(r["data"]["pid"], office.pid)
        self.assertEqual(self.calls[-1][1]["DISPLAY"], ":92")
        self.assertIsNone(office.poll(), "still running")
        self.plugin.popen = fake
        reply(self.out, self.cmd("desk", {"action": "stop", "desk": "desk-a"}))
        # Killed with its desk: SIGKILL on Linux and macOS; on Windows TerminateProcess, exit code 1.
        self.assertEqual(office.wait(timeout=5), 1 if os.name == "nt" else -9, "ended with its desk")
        # Never detached on the person's own session or a browser desk; a desk that does not run is not_ready.
        self.plugin.popen = real
        before = len(started)
        self.assertEqual(reply(self.out, self.cmd("exec", {"argv": ["xterm"], "detach": True}))["fault_code"], "not_allowed")
        reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-b", "kind": "browser"}))
        self.assertEqual(reply(self.out, self.cmd("exec", {"argv": ["xterm"], "desk": "desk-b", "detach": True}))["fault_code"], "unsupported")
        self.assertEqual(reply(self.out, self.cmd("exec", {"argv": ["xterm"], "desk": "desk-c"}))["fault_code"], "not_ready")
        self.assertEqual(reply(self.out, self.cmd("exec", {"argv": ["xterm"], "desk": "desk-a", "detach": "yes"}))["fault_code"], "bad_value")
        self.assertEqual(len(started), before, "nothing refused was started")
        # The kill switch ends every desk's programs.
        reply(self.out, self.cmd("desk", {"action": "start", "desk": "desk-d"}))
        reply(self.out, self.cmd("exec", {"argv": ["xterm"], "desk": "desk-d", "detach": True}))
        term = started[-1]
        self.plugin.popen = fake
        self.plugin.stop()
        self.assertEqual(term.wait(timeout=5), 1 if os.name == "nt" else -9)
        self.assertTrue(self.plugin.describe({"level": "trusted"})["terminal"]["desks"])

    def test_the_kill_switch_stops_the_desk(self):
        self.boot("trusted")
        reply(self.out, self.cmd("desk", {"action": "start"}))
        self.assertTrue(self.desk.on)
        self.plugin.stop()
        self.assertFalse(self.desk.on)

    def test_desk_downloads_must_resolve_inside_the_roots(self):
        # F4: a desk's downloads folder is resolved through the roots gate; outside them, downloads are off.
        self.boot("trusted")
        roots = os.path.join(self.desk_dir, "roots")
        os.makedirs(roots)
        self.plugin.roots = [os.path.realpath(roots)]
        outside = os.path.join(self.desk_dir, "outside")
        os.makedirs(outside)
        os.makedirs(os.path.join(self.desk_dir, "desk-a"))
        os.symlink(outside, os.path.join(self.desk_dir, "desk-a", "downloads"))
        self.assertIsNone(self.plugin._desk_downloads("desk-a"), "a linked downloads folder outside the roots")
        self.plugin.roots = [os.path.realpath(self.desk_dir)]
        self.assertEqual(self.plugin._desk_downloads("desk-a"),
                         os.path.realpath(os.path.join(self.desk_dir, "desk-a", "downloads")))


def _pillow():
    try:
        import PIL  # noqa: F401
        return True
    except ImportError:
        return False


@unittest.skipUnless(shutil.which("Xvfb") and sys.platform.startswith("linux") and PrivateDesk().window_manager(),
                     "needs Xvfb and a window manager")
class RealDeskWindowManagerTest(unittest.TestCase):
    def test_the_window_manager_takes_windows_when_start_returns(self):
        # Before 2026-12-24 start returned as the window manager was launched, and the first app mapped into its start
        # could lose its window (openbox: 12 in 40). Once start returns, a window mapped at once is managed.
        from openvibe_computer.desk import _wm_ready
        desk = PrivateDesk()
        self.addCleanup(desk.stop)
        self.assertTrue(desk.start(800, 600)["window_manager"])
        self.assertTrue(_wm_ready(int(desk.env()["DISPLAY"].lstrip(":"))), "a probe window mapped now gets WM_STATE")


# The screen's size comes from Pillow (without it a capture is a bare PNG): the real-desk tests need it like CI has it.
@unittest.skipUnless(all(shutil.which(t) for t in ("Xvfb", "import")) and sys.platform.startswith("linux") and _pillow(),
                     "needs Xvfb, ImageMagick and Pillow")
class RealDeskTest(unittest.TestCase):
    def test_a_real_desk_shows_its_own_screen(self):
        out = Out()
        plugin = Computer(platform="linux")
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [tempfile.gettempdir()], "notify": False}})
        self.addCleanup(plugin.desk.stop)
        rt.dispatch({"op": "command", "id": "r1", "kind": "desk", "value": {"action": "start", "width": 800, "height": 600}, "deadline_ms": 30000})
        st = reply(out, "r1")["data"]
        self.assertTrue(st["running"], st)
        rt.dispatch({"op": "command", "id": "r2", "kind": "screen", "value": {"desk": "private", "max_width": 800}, "deadline_ms": 30000})
        shot = reply(out, "r2")["data"]
        self.assertEqual((shot["width"], shot["height"]), (800, 600), "the desk's own 800×600, not the owner's screen")
        self.assertTrue(base64.b64decode(shot["content_b64"]))
        pids = [p.pid for _, p in plugin.desk.procs]
        rt.dispatch({"op": "command", "id": "r3", "kind": "desk", "value": {"action": "stop"}, "deadline_ms": 30000})
        self.assertEqual(reply(out, "r3")["data"]["stopped"], True)
        for pid in pids:
            with self.assertRaises(ProcessLookupError):
                os.kill(pid, 0)

    def test_two_real_desks_have_their_own_screens(self):
        # Desks plan D1 for real: two desks at once, each its own X display at its own size; stopping one ends only its
        # processes.
        out = Out()
        plugin = Computer(platform="linux")
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        rt.dispatch({"op": "hello", "config": {"level": "trusted", "roots": [tempfile.gettempdir()], "notify": False, "max_desks": 2}})
        self.addCleanup(plugin.desks.stop_all)
        sizes = {"desk-one": (800, 600), "desk-two": (1024, 640)}
        n = 0
        for name, (w, h) in sizes.items():
            n += 1
            rt.dispatch({"op": "command", "id": "s%d" % n, "kind": "desk", "value": {"action": "start", "desk": name, "width": w, "height": h}, "deadline_ms": 30000})
            self.assertTrue(reply(out, "s%d" % n)["data"]["running"])
        displays = {d["desk"]: d["display"] for d in plugin.desks.list()["desks"]}
        self.assertEqual(len(set(displays.values())), 2, displays)
        for name, (w, h) in sizes.items():
            n += 1
            rt.dispatch({"op": "command", "id": "s%d" % n, "kind": "screen", "value": {"desk": name, "max_width": 1280}, "deadline_ms": 30000})
            shot = reply(out, "s%d" % n)["data"]
            self.assertEqual((shot["width"], shot["height"]), (w, h), name)
        one = [p.pid for _, p in plugin.desks.desks["desk-one"].procs]
        rt.dispatch({"op": "command", "id": "end", "kind": "desk", "value": {"action": "stop", "desk": "desk-one"}, "deadline_ms": 30000})
        self.assertTrue(reply(out, "end")["data"]["stopped"])
        for pid in one:
            with self.assertRaises(ProcessLookupError):
                os.kill(pid, 0)
        self.assertEqual([d["desk"] for d in plugin.desks.list()["desks"]], ["desk-two"])


if __name__ == "__main__":
    unittest.main()


def _a_browser():
    from openvibe_computer.browser import find_binary
    return find_binary(shutil.which, sys.platform)


@unittest.skipUnless(shutil.which("Xvfb") and sys.platform.startswith("linux") and _a_browser(), "needs Xvfb and a Chromium-family browser")
class RealDeskBrowsersTest(unittest.TestCase):
    def test_two_desks_never_share_cookies(self):
        # Desks plan D1's proof: two agents signed in to the same site at once, on two desks of one machine, each with
        # its own cookie; neither browser ever sends the other's.
        import http.server
        import threading

        class Site(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                body = "cookie=[%s]" % (self.headers.get("Cookie") or "")
                self.send_response(200)
                if self.path.startswith("/set/"):
                    self.send_header("Set-Cookie", "who=%s; Path=/" % self.path[len("/set/"):])
                self.send_header("Content-Type", "text/plain")
                self.end_headers()
                self.wfile.write(body.encode())

            def log_message(self, *a):
                pass
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Site)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.shutdown)
        base = "http://127.0.0.1:%d" % server.server_address[1]
        profiles = tempfile.mkdtemp(prefix="ov-desk-browsers-")
        self.addCleanup(lambda: shutil.rmtree(profiles, ignore_errors=True))
        out = Out()
        plugin = Computer(platform="linux")
        # CI runners' Chrome crashes inside their user-namespace policy unless its sandbox is off (as RealBrowserTest).
        from openvibe_computer.browser import Browser
        extra = ["--no-sandbox"] if os.environ.get("CI") else []
        plugin.browser_factory = lambda binary, profile, headless, env=None: Browser(binary, profile, headless, env=env, extra_args=extra)
        rt = Runtime(plugin, infile=io.StringIO(""), outfile=out)
        # Level full: the test site is on this machine (lower levels refuse the machine's own network).
        rt.dispatch({"op": "hello", "config": {"level": "full", "roots": [tempfile.gettempdir()], "notify": False, "max_desks": 2,
                                               "browser_profile": os.path.join(profiles, "browser"), "desk_dir": os.path.join(profiles, "desks")}})
        self.addCleanup(plugin.stop)
        n = [0]

        def cmd(kind, value):
            n[0] += 1
            cid = "b%d" % n[0]
            rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": 60000})
            r = out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"), timeout=60)
            self.assertEqual(r["op"], "ack", r)
            return r.get("data")
        for name, who in (("desk-alpha", "alpha"), ("desk-beta", "beta")):
            cmd("desk", {"action": "start", "desk": name})
            cmd("browser", {"action": "open", "url": base + "/set/" + who, "desk": name})
        for name, who, other in (("desk-alpha", "alpha", "beta"), ("desk-beta", "beta", "alpha")):
            text = cmd("browser", {"action": "open", "url": base + "/show", "desk": name})["text"]
            self.assertIn("who=" + who, text, name)
            self.assertNotIn("who=" + other, text, name)
