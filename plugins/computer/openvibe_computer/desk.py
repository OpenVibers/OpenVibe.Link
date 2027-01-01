"""The private desk: a display of the machine's own where an agent works without touching its owner's screen.

An Xvfb display with a window manager (when one is installed) and a D-Bus session of its own. The session matters:
apps already open on the owner's desktop (most browsers and GNOME apps) are single-instance over D-Bus, and without a
separate bus "open it on the private desk" would quietly open a window on the owner's screen instead. The owner watches
it through the plugin's live screen (``screen_stream`` with ``desk: private``) and takes over by driving it the same way.

Every process the desk starts is its own process group, kept by handle and ended by handle (never by name), so stopping
the desk ends exactly what it started. Nothing here touches the owner's display; its address is never read.

Brought in from the owner's desktop-mcp (``desks.py``), plan track K step 2 (Vibe's desk on Node).
"""
from __future__ import annotations

import os
import re
import shutil
import stat
import tempfile
import signal
import subprocess
import sys
import threading
import time
import weakref
from urllib.parse import quote, unquote

from openvibe_plugin import Fault

WINDOW_MANAGERS = ("metacity", "openbox", "xfwm4", "fluxbox")
# AT-SPI's registry: not on PATH, in the distribution's libexec folder (Debian/Ubuntu, Fedora, Arch).
REGISTRYD = ("/usr/libexec/at-spi2-registryd", "/usr/lib/at-spi2-core/at-spi2-registryd",
             "/usr/lib/at-spi2/at-spi2-registryd")
REGISTRY_NAME = "org.a11y.atspi.Registry"
DISPLAYS = range(90, 100)
START_TIMEOUT_S = 8.0
# How long a start waits for its window manager to take windows. One mapped before that can be lost: on Ubuntu 24.04
# openbox left about one in four windows mapped in its first milliseconds unmapped for good, the app never drawn.
WM_READY_S = 5.0


# A Unix socket's path: at most 108 bytes on Linux, 104 on macOS (sockaddr_un.sun_path, with its NUL).
SOCKET_PATH_MAX = 104 if sys.platform == "darwin" else 108
# What Chrome adds under TMPDIR for its SingletonSocket.
CHROME_SOCKET_TAIL = "/.com.google.Chrome.XXXXXX/SingletonSocket"


def short_tmp_root(name, base=None):
    """Where a desk's temp folder goes: the system's temp folder, unless Chrome's SingletonSocket under it would not fit
    a Unix socket path (macOS's TMPDIR is /var/folders/…/T/, long enough that it did not, 2026-10-27); then /tmp, which
    every Unix has. The folder itself is made 0700 by mkdtemp either way."""
    base = base or tempfile.gettempdir()
    longest = len(os.path.join(base, "ov-%s-XXXXXXXX" % name)) + len(CHROME_SOCKET_TAIL)
    if longest < SOCKET_PATH_MAX or not os.path.isdir("/tmp"):
        return base
    return "/tmp"


# A named Linux desk must not inherit endpoints that locate the owner's desktop.
BASE_SESSION = frozenset(("DISPLAY", "XAUTHORITY", "WAYLAND_DISPLAY", "DBUS_SESSION_BUS_ADDRESS"))
OWNER_SESSION = BASE_SESSION | frozenset((
    "WAYLAND_SOCKET", "XDG_RUNTIME_DIR", "SESSION_MANAGER", "ICEAUTHORITY",
    "SWAYSOCK", "I3SOCK", "HYPRLAND_INSTANCE_SIGNATURE", "NIRI_SOCKET", "WAYFIRE_SOCKET",
    "DBUS_STARTER_ADDRESS", "DBUS_STARTER_BUS_TYPE",
    "AT_SPI_BUS_ADDRESS", "ATSPI_BUS_ADDRESS",
    "PIPEWIRE_RUNTIME_DIR", "PIPEWIRE_REMOTE", "OPENVIBE_PIPEWIRE_NODE",
    "PULSE_SERVER", "PULSE_RUNTIME_PATH", "PULSE_COOKIE", "PULSE_CLIENTCONFIG",
    "GDK_BACKEND", "QT_QPA_PLATFORM", "SDL_VIDEODRIVER", "XDG_SESSION_TYPE",
))


# Where Linux lists this process's mounts; the desk's apps can mount inside the desk's own folders (gvfs puts a FUSE
# mount at $XDG_RUNTIME_DIR/gvfs as soon as an app opens a file dialog or a `gio` call on the desk's bus).
MOUNTINFO = "/proc/self/mountinfo"
UNMOUNT_TIMEOUT_S = 3


def _mounts_under(root, mountinfo=None):
    """The mount points at root or below it, deepest first ([] when the list can't be read: not Linux)."""
    try:
        with open(mountinfo or MOUNTINFO, "rb") as f:
            lines = f.read().splitlines()
    except OSError:
        return []
    found = set()
    for line in lines:
        fields = line.split(b" ")
        if len(fields) > 4:
            point = os.fsdecode(re.sub(rb"\\([0-7]{3})", lambda m: bytes((int(m.group(1), 8),)), fields[4]))
            if point == root or point.startswith(root + os.sep):
                found.add(point)
    return sorted(found, key=lambda p: (-p.count(os.sep), p))


def _unmount(path):
    """Detach a FUSE mount the desk's apps made (lazily, so a busy or dead one goes too); True when a tool said yes."""
    for tool in ("fusermount3", "fusermount"):
        exe = shutil.which(tool)
        if not exe:
            continue
        try:
            if subprocess.run([exe, "-u", "-z", path], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                              stderr=subprocess.DEVNULL, timeout=UNMOUNT_TIMEOUT_S).returncode == 0:
                return True
        except (OSError, subprocess.SubprocessError):
            pass
    return False


# The most paths a stop answer names: a folder an app filled with what can't go must not make the answer too large for
# the core to read (it reads a plugin's lines up to 4 MiB, and stops reading at a longer one).
LEFT_MAX = 20


def remove_desk_folder(root):
    """Remove a folder the desk owns, and never raise: unmount what its apps mounted there, never delete through a
    mount or a symlink (the folder's own name included), and keep what can't go. The paths left behind ([] when it is
    all gone; at most LEFT_MAX, the folder itself standing for the rest)."""
    root = os.path.abspath(root)
    # Only the folder's parent is resolved (the mount list names real paths): an app on the desk can swap the folder
    # itself for a link, and what the link points to is not the desk's.
    root = os.path.join(os.path.realpath(os.path.dirname(root)), os.path.basename(root))
    if not hasattr(os, "O_DIRECTORY") or not {os.open, os.stat, os.unlink, os.rmdir} <= os.supports_dir_fd:
        shutil.rmtree(root, ignore_errors=True)   # desks run on Linux and macOS, which both have these
        return [root] if os.path.lexists(root) else []
    for _ in range(3):   # a mount can sit over another one
        points = _mounts_under(root)
        if not points or not any([_unmount(point) for point in points]):
            break
    kept = set(_mounts_under(root))
    left = []
    flags = os.O_RDONLY | os.O_DIRECTORY | getattr(os, "O_NOFOLLOW", 0)

    def writable(fd, op):
        # A folder an app made read-only (a module cache, chmod -R a-w): make the open folder the desk's own writable
        # again and try once more, as TemporaryDirectory's cleanup did.
        try:
            op()
        except PermissionError:
            os.fchmod(fd, stat.S_IRWXU)
            op()

    def opened(name, dir_fd, path, st):
        """The folder open (and its names), or None when it is kept: a mount, another device, a swap, unreadable."""
        if path in kept or st.st_dev != dev:
            return None   # a mount: what is inside belongs to someone else
        fd = os.open(name, flags, dir_fd=dir_fd)
        try:
            if os.path.samestat(st, os.fstat(fd)):
                return [fd, path, [e.name for e in os.scandir(fd)], True]
        except OSError:
            pass
        os.close(fd)
        return None

    try:
        top = os.lstat(root)
    except FileNotFoundError:
        return []
    except OSError:
        return [root]
    if root in kept:
        return [root]
    if not stat.S_ISDIR(top.st_mode):
        try:
            os.unlink(root)   # a link (or a file) in the folder's place: the name goes, what it points to stays
            return []
        except FileNotFoundError:
            return []
        except OSError:
            return [root]
    dev = top.st_dev
    try:
        frame = opened(root, None, root, top)
    except OSError:
        frame = None
    if frame is None:
        return [root]
    # Depth first without recursion: a folder nested past the recursion limit must not raise RecursionError (which
    # would end the kill switch's stop_all before the rest of its work).
    stack = [frame]
    while stack:
        fd, path, names, _ = frame = stack[-1]
        if not names:
            stack.pop()
            os.close(fd)
            if not stack:
                break
            parent = stack[-1]
            if frame[3]:
                try:
                    writable(parent[0], lambda: os.rmdir(os.path.basename(path), dir_fd=parent[0]))
                    continue
                except FileNotFoundError:
                    continue
                except OSError:
                    left.append(path)
            parent[3] = False
            continue
        name = names.pop()
        sub = os.path.join(path, name)
        try:
            st = os.stat(name, dir_fd=fd, follow_symlinks=False)
            if stat.S_ISDIR(st.st_mode):
                inner = opened(name, fd, sub, st)
                if inner is None:
                    left.append(sub)
                    frame[3] = False
                else:
                    stack.append(inner)
            else:
                writable(fd, lambda: os.unlink(name, dir_fd=fd))
        except FileNotFoundError:
            pass
        except OSError:
            left.append(sub)
            frame[3] = False
    if frame[3]:
        try:
            os.rmdir(root)
        except FileNotFoundError:
            pass
        except OSError:
            left.append(root)
    elif not left:
        left.append(root)
    if len(left) > LEFT_MAX:
        left = [path for path in left if path != root][:LEFT_MAX - 1] + [root]
    return left


class _RuntimeDir:
    """A desk's runtime folder ($XDG_RUNTIME_DIR): mode 0700, made per start, removed once by remove_desk_folder (on
    stop, or when a desk that was never stopped is collected or the plugin exits)."""

    def __init__(self, name):
        self.name = name
        self._remove = weakref.finalize(self, remove_desk_folder, name)

    def cleanup(self):
        return self._remove() or []


def _new_runtime():
    # A short, mode-0700, per-start directory, not a link to the user's runtime.
    return _RuntimeDir(tempfile.mkdtemp(prefix="ov-desk-run-", dir=short_tmp_root("desk-run")))


def _session_env(base, runtime=None, display=None, bus=None, a11y=None):
    blocked = OWNER_SESSION if runtime else BASE_SESSION
    env = {k: v for k, v in base.items() if k not in blocked}
    # An unset D-Bus address can enable platform discovery/autolaunch.
    env["DBUS_SESSION_BUS_ADDRESS"] = bus or "disabled:"
    if runtime:
        env["XDG_RUNTIME_DIR"] = runtime
        env["PIPEWIRE_RUNTIME_DIR"] = runtime
        # Use the private runtime rather than a server read from user configuration or X11 properties.
        env["PULSE_RUNTIME_PATH"] = os.path.join(runtime, "pulse")
        env["PULSE_SERVER"] = "unix:" + os.path.join(runtime, "pulse", "native")
        env["NO_AT_BRIDGE"] = "1"  # AT-SPI needs an explicitly authorized desk-owned bridge, not the host's
    if runtime and a11y:
        # The desk's own accessibility bus (desk_accessibility): its toolkits publish their windows there, and only there.
        del env["NO_AT_BRIDGE"]
        env["AT_SPI_BUS_ADDRESS"] = a11y
    if display is not None:
        env["DISPLAY"] = ":%d" % display
        env["XDG_SESSION_TYPE"] = "x11"
    return env


def _wm_ready(display, sleep=time.sleep, seconds=0.25):
    """True once a window manager on display :N takes windows: a 1×1 probe window mapped there gets WM_STATE (ICCCM:
    every manager sets it on a window it manages) within `seconds`; the probe is destroyed either way. A root property
    says too little: openbox sets _NET_SUPPORTING_WM_CHECK before it loads its theme and only then reads events, and a
    window mapped in between was never managed. Also True when nothing can be asked (no libX11, the display does not
    answer): then there is nothing to wait for."""
    try:
        import ctypes
        import ctypes.util
        x11 = ctypes.CDLL(ctypes.util.find_library("X11") or "libX11.so.6")
        vp, ul, ui, i = ctypes.c_void_p, ctypes.c_ulong, ctypes.c_uint, ctypes.c_int
        x11.XOpenDisplay.restype, x11.XOpenDisplay.argtypes = vp, [ctypes.c_char_p]
        x11.XDefaultRootWindow.restype, x11.XDefaultRootWindow.argtypes = ul, [vp]
        x11.XInternAtom.restype, x11.XInternAtom.argtypes = ul, [vp, ctypes.c_char_p, i]
        x11.XCreateSimpleWindow.restype = ul
        x11.XCreateSimpleWindow.argtypes = [vp, ul, i, i, ui, ui, ui, ul, ul]
        x11.XStoreName.argtypes = [vp, ul, ctypes.c_char_p]
        x11.XGetWindowProperty.argtypes = [vp, ul, ul, ctypes.c_long, ctypes.c_long, i, ul, ctypes.POINTER(ul),
                                           ctypes.POINTER(i), ctypes.POINTER(ul), ctypes.POINTER(ul), ctypes.POINTER(vp)]
        x11.XMapWindow.argtypes = [vp, ul]
        x11.XSync.argtypes = [vp, i]
        x11.XFree.argtypes, x11.XCloseDisplay.argtypes = [vp], [vp]
    except (OSError, AttributeError):
        return True
    dpy = x11.XOpenDisplay((":%d" % display).encode())
    if not dpy:
        return True
    try:
        state = x11.XInternAtom(dpy, b"WM_STATE", 0)
        probe = x11.XCreateSimpleWindow(dpy, x11.XDefaultRootWindow(dpy), 0, 0, 1, 1, 0, 0, 0)
        x11.XStoreName(dpy, probe, b"OpenVibe desk check")
        x11.XMapWindow(dpy, probe)
        x11.XSync(dpy, 0)
        for _ in range(max(1, int(seconds / 0.01))):
            kind, fmt, n, after, data = ul(), i(), ul(), ul(), vp()
            got = x11.XGetWindowProperty(dpy, probe, state, 0, 2, 0, 0, ctypes.byref(kind), ctypes.byref(fmt),
                                         ctypes.byref(n), ctypes.byref(after), ctypes.byref(data))
            if data.value:
                x11.XFree(data)
            if got == 0 and n.value > 0:
                return True
            sleep(0.01)
        return False
    finally:
        x11.XCloseDisplay(dpy)   # destroys the probe with the connection


def _owns_bus_address(address, socket):
    parts = address.split(",")
    # Require the exact Unix path requested from our child; no alternate addresses or transports.
    return (1 <= len(parts) <= 2 and ";" not in address and parts[0].startswith("unix:path=")
            and unquote(parts[0][len("unix:path="):]) == socket
            and (len(parts) == 1 or re.fullmatch(r"guid=[0-9a-fA-F]{32}", parts[1]) is not None))


class PrivateDesk:
    kind = "desktop"

    def __init__(self, which=shutil.which, popen=subprocess.Popen, clock=time.time, sleep=time.sleep,
                 exists=os.path.exists, base_env=None, displays=DISPLAYS, accessibility=False, run=subprocess.run,
                 wm_ready=_wm_ready):
        self.which = which
        self.wm_ready = wm_ready
        self.popen = popen
        self.run = run
        # Whether a start brings up AT-SPI on the desk's own bus: a bool, or a callable read at each start (the
        # plugin's desk_accessibility, off by default).
        self.accessibility = accessibility
        self.clock = clock
        self.sleep = sleep
        self.exists = exists
        self.base_env = dict(os.environ if base_env is None else base_env)
        self.displays = displays
        self.mu = threading.Lock()
        self.procs = []          # (name, Popen) in start order: Xvfb, then the bus, then the window manager
        self.display = None
        self.width = None
        self.height = None
        self.since = None
        self.bus = None
        self.wm = None
        self.runtime = None
        self.a11y = None         # the desk's own AT-SPI bus address, once its registry answers there
        # The run whose start waits for its registry, without the lock (a token, else None). A stop ends that run at
        # once; the start then finds it gone and answers that the desk was stopped.
        self.starting = None

    # ---- what this machine has -------------------------------------------------------------------------------------
    def available(self):
        return bool(self.which("Xvfb"))

    def window_manager(self):
        for name in WINDOW_MANAGERS:
            if self.which(name):
                return name
        return None

    def registryd(self):
        """AT-SPI's registry on this machine, or None. A desk's accessibility also needs dbus-daemon and dbus-send."""
        if not (self.which("dbus-daemon") and self.which("dbus-send")):
            return None
        return self.which("at-spi2-registryd") or next((p for p in REGISTRYD if self.exists(p)), None)

    def running(self):
        with self.mu:
            return self._running()

    def _running(self):
        return bool(self.procs) and self.procs[0][1].poll() is None

    # ---- start, stop, status --------------------------------------------------------------------------------------
    def status(self):
        with self.mu:
            if not self._running():
                return {"running": False, "available": self.available()}
            return self._status_locked()

    def start(self, width=1280, height=800):
        with self.mu:
            if self.starting is not None:
                raise Fault("not_ready", "the private desk is still starting: ask again once its start answers")
            if self._running():
                return self._status_locked()
            self._end_locked()
            if not self.available():
                raise Fault("unsupported", "a private desk needs Xvfb on this machine (Debian/Ubuntu: apt install xvfb)")
            n = self._free_display()
            self.runtime = _new_runtime()
            try:
                xvfb = self.popen(["Xvfb", ":%d" % n, "-screen", "0", "%dx%dx24" % (width, height), "-nolisten", "tcp",
                                   "-noreset"], env=self._env_locked(display=n), stdin=subprocess.DEVNULL,
                                  stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
                self.procs = [("Xvfb", xvfb)]
                if not self._wait_for(lambda: self.exists("/tmp/.X11-unix/X%d" % n) or xvfb.poll() is not None):
                    raise Fault("hardware", "the private desk did not start in %d s" % START_TIMEOUT_S)
                if xvfb.poll() is not None:
                    raise Fault("hardware", "Xvfb ended as it started (display :%d)" % n)
                self.display, self.width, self.height, self.since = n, width, height, self.clock()
                self.bus = self._start_bus()
                wanted = self.accessibility() if callable(self.accessibility) else self.accessibility
                pending = self._spawn_a11y() if wanted is True and self.bus else None
                if pending is None:
                    return self._finish_start_locked()
                run = self.starting = object()
            except BaseException:
                self._end_locked()
                raise
        # The registry is waited for without the desk's lock (DESK-02): telemetry, a status and the kill switch run on
        # the plugin's main thread, and they never wait out START_TIMEOUT_S behind a registry that does not answer. A
        # stop meanwhile ends this run (and the registry with it); the start then answers that it was stopped.
        address, proc, before, env = pending
        try:
            ready = self._registry_ready(run, address, proc, env)
        except BaseException:
            with self.mu:
                if self.starting is run:
                    self._end_locked()
            raise
        with self.mu:
            if self.starting is not run:
                raise Fault("not_ready", "the private desk was stopped as it started")
            self.starting = None
            try:
                if ready:
                    self.a11y = address
                else:   # a desk without accessibility, never a failed desk: its bus and registry end here
                    self._end_procs_locked(before)
                return self._finish_start_locked()
            except BaseException:
                self._end_locked()
                raise

    def _finish_start_locked(self):
        n = self.display
        self.wm = self.window_manager()
        if self.wm:
            wm = self.popen([self.wm], env=self._env_locked(), stdin=subprocess.DEVNULL,
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
            self.procs.append((self.wm, wm))
            # The desk is handed out once its window manager takes windows: an app started on it at once must
            # not be lost. One that never says so (or ends) costs WM_READY_S, never the start.
            self._wait_for(lambda: wm.poll() is not None or self.wm_ready(n), WM_READY_S)
        return self._status_locked()

    def stop(self):
        with self.mu:
            was = self._running()
            left = self._end_locked()
            return dict({"running": False, "stopped": was}, **({"left": left} if left else {}))

    def env(self):
        """The environment for a tool or app that should run on the desk (its display and its own bus)."""
        with self.mu:
            if not self._running():
                raise Fault("not_ready", "start the private desk first (desk start)")
            if self.starting is not None:   # no window manager and no accessibility yet: an app now could be lost
                raise Fault("not_ready", "the private desk is still starting: ask again once its start answers")
            return self._env_locked()

    # ---- internals ------------------------------------------------------------------------------------------------
    def _status_locked(self):
        return {"running": True, "display": ":%d" % self.display, "width": self.width, "height": self.height,
                "window_manager": self.wm, "since": int(self.since), "accessibility": bool(self.a11y)}

    def _env_locked(self, display=None):
        return _session_env(self.base_env, self.runtime.name, self.display if display is None else display, self.bus,
                            self.a11y)

    def _free_display(self):
        for n in self.displays:
            if not self.exists("/tmp/.X%d-lock" % n) and not self.exists("/tmp/.X11-unix/X%d" % n):
                return n
        raise Fault("not_ready", "no free display number for a private desk (:%d to :%d are taken)" % (self.displays[0], self.displays[-1]))

    def _wait_for(self, ready, seconds=START_TIMEOUT_S):
        end = self.clock() + seconds
        while self.clock() < end:
            if ready():
                return True
            self.sleep(0.05)
        return ready()

    def _start_bus(self, name="bus"):
        """A D-Bus session on this desk's own Unix socket, or None (never autolaunch)."""
        daemon = self.which("dbus-daemon")
        if not daemon:
            return None
        socket = os.path.join(self.runtime.name, name)
        address = "unix:path=" + quote(socket, safe="/-._")
        proc = self.popen([daemon, "--session", "--address=" + address, "--nofork", "--print-address=1"],
                          env=self._env_locked(), stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                          stderr=subprocess.DEVNULL, start_new_session=True, text=True)
        self.procs.append(("dbus-daemon", proc))
        got = []

        def read_address():
            with proc.stdout as pipe:
                got.append(pipe.readline(1024).strip())

        reader = threading.Thread(target=read_address, daemon=True)
        reader.start()
        reader.join(3.0)
        if got and proc.poll() is None and _owns_bus_address(got[0], socket):
            return got[0]
        self._kill(proc)
        self.procs.pop()
        return None

    def _spawn_a11y(self):
        """AT-SPI on a second bus of the desk's own: its registry, started and ended by handle. (address, registry,
        where its processes begin in procs, the env to ask it in), or None with what it started ended: a bus or a
        registry that cannot start (or a missing one) is a desk without accessibility, never a failed desk."""
        registryd = self.registryd()
        if not registryd:
            return None
        before = len(self.procs)
        try:
            address = self._start_bus("a11y")
            if address:
                env = dict(self._env_locked(), AT_SPI_BUS_ADDRESS=address)
                proc = self.popen([registryd], env=env, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                  stderr=subprocess.DEVNULL, start_new_session=True)
                self.procs.append(("at-spi2-registryd", proc))
                return address, proc, before, self._env_locked()
        except OSError:
            pass
        self._end_procs_locked(before)
        return None

    def _registry_ready(self, run, address, proc, env):
        """Whether the registry of this run owns its name, asked until START_TIMEOUT_S without the desk's lock. A stop
        (the run is gone) or a registry that ended is no at once."""
        gone = lambda: self.starting is not run or proc.poll() is not None  # noqa: E731
        return self._wait_for(lambda: gone() or self._has_registry(address, env)) and not gone()

    def _end_procs_locked(self, before):
        for _, proc in reversed(self.procs[before:]):
            self._kill(proc)
        del self.procs[before:]

    def _has_registry(self, address, env):
        """Whether the registry owns its name on that bus. A failed or unclear answer is no."""
        try:
            got = self.run([self.which("dbus-send"), "--bus=" + address, "--print-reply", "--dest=org.freedesktop.DBus",
                            "/org/freedesktop/DBus", "org.freedesktop.DBus.NameHasOwner", "string:" + REGISTRY_NAME],
                           env=env, stdin=subprocess.DEVNULL, capture_output=True, text=True,
                           timeout=2)
        except (OSError, subprocess.SubprocessError):
            return False
        return got.returncode == 0 and got.stdout.split()[-2:] == ["boolean", "true"]

    def _end_locked(self):
        for _, proc in reversed(self.procs):
            self._kill(proc)
        self.procs = []
        self.display = self.width = self.height = self.since = self.bus = self.wm = self.a11y = self.starting = None
        if self.runtime:
            runtime, self.runtime = self.runtime, None
            return runtime.cleanup()
        return []

    @staticmethod
    def _kill(proc):
        if proc.poll() is not None:
            return
        try:
            if hasattr(os, "killpg"):
                os.killpg(proc.pid, signal.SIGTERM)
            else:
                proc.terminate()
            proc.wait(timeout=3)
        except Exception:  # noqa: BLE001 - still running or already gone: make sure it is gone
            try:
                if hasattr(os, "killpg"):
                    os.killpg(proc.pid, signal.SIGKILL)
                else:
                    proc.kill()
            except Exception:  # noqa: BLE001
                pass


class BrowserDesk:
    """A browser desk (Desks plan D2): a browser alone, with no display, on Linux or macOS.

    Nothing runs here. The plugin starts the desk's headless browser (its own profile, downloads and temp folder) on
    the desk's first command and closes it when the desk stops. Its screen, mouse and keyboard and its live view are
    the page's own, over the browser's debugging pipe. The desk is its size, its start time and an environment
    without the owner's session (OWNER_SESSION). It costs about half of a whole desk: no display, no window manager,
    nothing drawn on a screen.
    """
    kind = "browser"

    def __init__(self, clock=time.time, base_env=None):
        self.clock = clock
        self.base_env = dict(os.environ if base_env is None else base_env)
        self.mu = threading.Lock()
        self.on = False
        self.width = self.height = self.since = None
        self.runtime = None

    def available(self):
        return True   # the plugin checks for a browser before it starts one

    def window_manager(self):
        return None

    def running(self):
        return self.on

    def status(self):
        with self.mu:
            if not self.on:
                return {"running": False, "available": True}
            return {"running": True, "width": self.width, "height": self.height, "since": int(self.since)}

    def start(self, width=1280, height=800):
        with self.mu:
            if not self.on:
                if sys.platform.startswith("linux"):
                    self.runtime = _new_runtime()
                self.on, self.width, self.height, self.since = True, width, height, self.clock()
        return self.status()

    def stop(self):
        with self.mu:
            was, self.on = self.on, False
            left = []
            if self.runtime:
                runtime, self.runtime = self.runtime, None
                left = runtime.cleanup()
            self.width = self.height = self.since = None
        return dict({"running": False, "stopped": was}, **({"left": left} if left else {}))

    def env(self):
        with self.mu:
            if not self.on:
                raise Fault("not_ready", "start the desk first (desk start)")
            return _session_env(self.base_env, self.runtime.name if self.runtime else None)


# A browser desk counts as half a desk against max_desks (a whole desk counts 2 of 2 * max_desks).
DESK_COST = {"desktop": 2, "browser": 1}


def kind_of(d):
    """A desk's kind; a desk object without one is a whole desk (desktop)."""
    return getattr(d, "kind", "desktop")


# A desk's name: `private` (the first desk, as before) or `desk-<name>` (Desks plan D1: several desks on one machine,
# one per agent task). Lower case, digits and dashes, so a name is also a safe path part.
DESK_NAME = re.compile(r"^(private|desk-[a-z0-9][a-z0-9-]{0,23})$")
MAX_DESKS_CAP = len(DISPLAYS)


def default_max_desks(meminfo="/proc/meminfo"):
    """How many desks this machine runs at once by default: one per 2 GiB of memory, 1 to 8 (a desk with a browser
    open uses about 0.5 to 1.5 GiB)."""
    try:
        with open(meminfo) as f:
            for line in f:
                if line.startswith("MemTotal:"):
                    return max(1, min(8, int(line.split()[1]) // (2 * 1024 * 1024)))
    except (OSError, ValueError, IndexError):
        pass
    return 2


class Desks:
    """The machine's desks by name: each a PrivateDesk (kind desktop: a display, a bus and, in the plugin, a browser
    shown there) or a BrowserDesk (kind browser: a headless browser alone).

    Two desks never share a display, a bus, a browser profile or a temp folder, so two agents working at once cannot
    see or drive each other's screen. At most `max_desks` whole desks run at once (a browser desk counts as half);
    starting one more is refused, never queued.
    Starts are serialized (start_mu), so two desks starting together cannot pick the same display number. A start
    holds the collection's lock (mu) only to pick and count its desk, never while the desk comes up: telemetry, a
    status and the kill switch take mu on the plugin's main thread, and a desk whose start waits (its registry, up to
    START_TIMEOUT_S) must not hold them up.
    """

    def __init__(self, factory, private=None, max_desks=2, base_dir=None, browser_factory=None):
        self.factory = factory
        self.browser_factory = browser_factory or BrowserDesk
        self.max_desks = max_desks
        self.base_dir = base_dir
        self.mu = threading.Lock()
        self.start_mu = threading.Lock()
        self.stops = 0   # how many stop_all ran: a desk whose start began before one is stopped when its start ends
        # Desks whose start has not answered yet (name -> desk). The main thread never calls into one (its lock may be
        # held, its fields half set): it is no running desk to telemetry, a status or a list, and it has no env yet.
        self.starting = {}
        self.desks = {}
        self.tmpdirs = {}   # desk name -> its own temp folder (short: under the system's temp folder)
        # Warm browsers kept ready on a desk host (warm.py): each counts as a browser desk, and they give way at once to
        # a desk that needs their room. They are no desk here: no list shows them.
        self.spare = None
        if private is not None:
            self.desks["private"] = private

    @staticmethod
    def check(name):
        if not isinstance(name, str) or not DESK_NAME.match(name):
            raise Fault("bad_value", "desk is main, private or desk-<name> (lower-case letters, digits and dashes, at most 29 characters)")
        return name

    def get(self, name):
        """The desk object of that name, or None."""
        with self.mu:
            return self.desks.get(name)

    def kind(self, name):
        """The kind of desk that name is now (desktop or browser), or None when there is no such desk."""
        with self.mu:
            d = self.desks.get(name)
        return kind_of(d) if d is not None else None

    def available(self):
        d = self.desks.get("private") or self.factory()
        return d.available()

    def window_manager(self):
        d = self.desks.get("private") or self.factory()
        return d.window_manager()

    def registryd(self):
        d = self.desks.get("private") or self.factory()
        return getattr(d, "registryd", lambda: None)()

    def running_names(self):
        with self.mu:
            return [n for n, d in self.desks.items() if n not in self.starting and d.running()]

    def start(self, name, width=1280, height=800, kind="desktop"):
        self.check(name)
        if kind not in DESK_COST:
            raise Fault("bad_value", "kind is desktop or browser")
        if name == "private" and kind != "desktop":
            raise Fault("bad_value", "private is a whole desk: name a browser desk desk-<name>")
        with self.start_mu:
            with self.mu:
                d, stops = self._pick(name, kind), self.stops
                self.starting[name] = d
            try:
                st = d.start(width, height)
            finally:
                with self.mu:
                    self.starting.pop(name, None)
                    stopped = self.stops != stops
            if stopped:   # the kill switch ran while it came up, and may have looked before this desk ran: end it
                d.stop()
                raise Fault("not_ready", "desk %s was stopped on the machine as it started" % name)
        return dict(st, desk=name, kind=kind_of(d))

    def _pick(self, name, kind):
        """The desk a start of that name and kind uses, made when needed and counted against max_desks. Under mu."""
        d = self.desks.get(name)
        if d is not None and d.running() and kind_of(d) != kind:
            raise Fault("not_ready", "desk %s already runs as a %s desk: stop it first" % (name, kind_of(d)))
        if d is None or kind_of(d) != kind:
            d = self.desks[name] = self.factory() if kind == "desktop" else self.browser_factory()
            if getattr(d, "sandboxed", False):
                d.desk = name   # a lent desktop's sandbox follows its desk's name (a cloud desk's: its plan's bridge)
        if not d.running():
            busy = sorted((n, kind_of(other)) for n, other in self.desks.items() if n != name and other.running())
            need = sum(DESK_COST[k] for _, k in busy) + DESK_COST[kind]
            spare = self.spare.cost() if self.spare else 0
            if spare and need + spare > 2 * self.max_desks:
                self.spare.give_way(need + spare - 2 * self.max_desks)
                spare = self.spare.cost()
            if need + spare > 2 * self.max_desks:
                raise Fault("not_ready", "this machine already runs %s, its limit (max_desks %d; a browser desk counts "
                            "as half): stop one first" % (", ".join("%s (%s)" % b for b in busy), self.max_desks))
        return d

    def used(self):
        """What the running desks take of 2 * max_desks (a whole desk 2, a browser desk 1)."""
        with self.mu:
            return sum(DESK_COST[kind_of(d)] for n, d in self.desks.items() if n in self.starting or d.running())

    def stop(self, name):
        self.check(name)
        with self.mu:
            d = self.desks.get(name)
        if d is None:
            return {"running": False, "stopped": False, "desk": name}
        out = dict(d.stop(), desk=name)
        left = out.pop("left", []) + self._drop_tmp(name)
        return dict(out, left=left) if left else out

    def stop_all(self):
        # The kill switch. A desk whose start waits for its registry holds no lock meanwhile: its stop ends it now. One
        # whose start began before this look and ends after it is stopped by that start (stops).
        with self.mu:
            self.stops += 1
            desks = list(self.desks.items())
        stopped = [n for n, d in desks if d.stop().get("stopped")]
        for n, _ in desks:
            self._drop_tmp(n)
        return stopped

    def status(self, name):
        self.check(name)
        with self.mu:
            d = self.desks.get(name)
        if d is None:
            return {"running": False, "available": self.available(), "desk": name}
        if self._starting(name, d):
            return {"running": False, "starting": True, "desk": name, "kind": kind_of(d)}
        return dict(d.status(), desk=name, kind=kind_of(d))

    def _starting(self, name, d):
        with self.mu:
            return self.starting.get(name) is d

    def list(self):
        with self.mu:
            desks = sorted((n, d) for n, d in self.desks.items() if n not in self.starting)
        running = [dict(d.status(), desk=n, kind=kind_of(d)) for n, d in desks if d.running()]
        return {"desks": running, "max_desks": self.max_desks, "available": self.available()}

    def env(self, name):
        """The environment for a tool or app on that desk: its display and bus, and a temp folder of its own."""
        self.check(name)
        with self.mu:
            d = self.desks.get(name)
        if d is None:
            raise Fault("not_ready", "start the desk first (desk start, desk %s)" % name)
        if self._starting(name, d):
            raise Fault("not_ready", "desk %s is still starting: send it again once its start answers" % name)
        env = d.env()
        # A temp folder of the desk's own, made once per run of the desk (0700) and removed when it stops. It sits in
        # the system's temp folder, not under desk_dir: Chrome puts its SingletonSocket in TMPDIR, and a Unix socket's
        # path must fit 108 bytes (a desk_dir path on a desk host, /var/lib/…/desks/<name>/tmp/.com.google.Chrome.…,
        # did not, and Chrome closed as it started).
        with self.mu:
            tmp = self.tmpdirs.get(name)
            if tmp is None or not os.path.isdir(tmp):
                tmp = self.tmpdirs[name] = tempfile.mkdtemp(prefix="ov-%s-" % name, dir=short_tmp_root(name))
        env["TMPDIR"] = tmp
        return env

    def _drop_tmp(self, name):
        with self.mu:
            tmp = self.tmpdirs.pop(name, None)
        return remove_desk_folder(tmp) if tmp else []

    def dir(self, name, part):
        """A folder of the desk's own (downloads, …), 0700, under base_dir; None without one."""
        if not self.base_dir:
            return None
        path = os.path.join(self.base_dir, self.check(name), part)
        os.makedirs(path, mode=0o700, exist_ok=True)
        return path
