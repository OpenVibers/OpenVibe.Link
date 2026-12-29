"""A harmless native window on a Linux desk, measured through the computer plugin's own commands (plan card 22, DESK-02).

Each state is its own run on a fresh desk, and its own record: foreground, covered (another window on top of it) and
minimized (the desk's window manager iconifies it). A record says what the desk's frame showed where the fixture is and
where a click there landed. A passing foreground run says nothing about the covered or minimized one. Where nothing on
the desk minimizes a window (no window manager), the minimized record is "unsupported", never a pass. What nothing
confirmed is "unknown", never "measured": a click no window of the fixture's logged and the desk did not place
elsewhere, or a window whose ending cannot be checked.

The windows' logs are read as untrusted: a line that is not a whole record, or one older than this run's launch (a
log left by an earlier run), is skipped, so it can neither stop the record nor give it a negative time.

The window is native_fixture_app.py: one solid colour, no files, no network. It starts with `exec` (detach) on the desk,
the frames come from `screen` and the click from `input`, as an agent's would; stopping the desk ends it.

The same states run on a desk host's lent desktop (LentDesktop below): there an agent has no `exec`, so the window is
started from the desktop's own terminal by typing, and its log is read back through the desktop's helper. Each record
names its surface, "private_desk" or "lent_desktop": one surface's pass is never the other's.
"""
import base64
import io
import json
import os
import shlex
import time

SCHEMA = "link.desk-native-fixture@1"
STATES = ("foreground", "covered", "minimized")
APP = os.path.join(os.path.dirname(os.path.abspath(__file__)), "native_fixture_app.py")
FIXTURE, COVER = "20c060", "c02090"
WIDTH, HEIGHT = 800, 600
AT, SIZE = (120, 90), (200, 150)   # off the middle: a fresh Xvfb's pointer starts there, and xdotool --sync waits for a move
# Where a desk host's test machine installs the window, so a lent desktop's sandbox (which sees /usr) can run it.
LENT_APP = "/usr/local/lib/openvibe-desk-fixture/native_fixture_app.py"
LENT_LOGS = "/tmp/desk/.logs"   # the desktop's HOME/.logs: what its helper's "logs" answers (each file's last 2 KB)
FRAME, TITLE = 12, 32   # round a window's own area: what a window manager's frame (its border, its title) may add


class NotStarted(Exception):
    """The window could not be started the way an agent starts it: no claim about what the desk draws (unknown)."""


def colour_at(shot, x, y):
    from PIL import Image
    image = Image.open(io.BytesIO(base64.b64decode(shot["content_b64"]))).convert("RGB")
    scale = image.width / WIDTH
    return "%02x%02x%02x" % image.getpixel((min(image.width - 1, int(x * scale)), min(image.height - 1, int(y * scale))))


def same(colour, want, slack=48):
    """The frame may be a JPEG: near enough, channel by channel."""
    return all(abs(int(colour[i:i + 2], 16) - int(want[i:i + 2], 16)) <= slack for i in (0, 2, 4))


def _record(line):
    """One whole log line as a record, or None: not JSON, not an object, no event name or no whole-number time."""
    try:
        e = json.loads(line)
    except ValueError:
        return None
    if not isinstance(e, dict) or not isinstance(e.get("event"), str):
        return None
    t = e.get("t")
    return e if isinstance(t, int) and not isinstance(t, bool) else None


def events(path):
    try:
        with open(path, encoding="utf-8", errors="replace") as f:
            found = [_record(line) for line in f if line.endswith("\n")]
    except FileNotFoundError:
        return []
    return [e for e in found if e is not None]


class PrivateDesk:
    """The machine's own desk: the window starts with `exec` (detach), its log is a file here, and its pid shows it ended."""
    surface, start = "private_desk", {}

    def __init__(self, python=None, workdir="."):
        self.python, self.workdir = python or "python3", workdir

    def app(self):
        return [self.python, "-I", APP]

    def log(self, state, name):
        return os.path.join(self.workdir, "%s-%s.jsonl" % (state, name))

    def events(self, path):
        return events(path)

    def started(self, desk, wait):
        pass

    def launch(self, command, desk, argv, mark):
        mark()
        pid = command("exec", {"argv": argv, "desk": desk, "detach": True}).get("pid")
        return pid if isinstance(pid, int) and not isinstance(pid, bool) else None

    def minimize(self, command, desk, window, wait):
        """xdotool's exit code, None when the desk did not give one."""
        done = command("exec", {"argv": ["xdotool", "windowminimize", str(window)], "desk": desk, "timeout_s": 5})
        return (done or {}).get("exit_code")

    def runs(self, pid, window, is_alive):
        """The window's process still runs: one that ended took its window with it."""
        return pid is not None and is_alive(pid)

    def pointer(self, command, desk):
        return command("exec", {"argv": ["xdotool", "getmouselocation", "--shell"], "desk": desk, "timeout_s": 5})

    def teardown(self, pids, wait, is_alive):
        if None in pids:   # a start without a pid: nothing here can check that it ended
            return "unknown"
        ended = wait(lambda: not any(is_alive(pid) for pid in pids), seconds=2.0)   # SIGKILL is not instant
        return "clean" if ended else "left_running"


class LentDesktop:
    """A desk host's lent desktop (desk_shared_kinds desktop): its own sandbox, display, window manager and terminal.

    An agent there has the screen, the mouse and the keyboard only, so the window starts as it would start it: a click
    on the desktop's terminal (along the bottom) and the command typed there. What the harness reads (the window's log,
    the pointer's window, whether the sandbox ended) comes from the desktop's helper, found with lookup(desk): the
    plugin's SandboxDesktop. Its answers are the desk user's and read as untrusted, as the private desk's log is."""
    surface, start = "lent_desktop", {"kind": "desktop"}

    def __init__(self, lookup, python="/usr/bin/python3", app=LENT_APP, show_s=60.0):
        self.lookup, self.python, self.app_path, self.show_s = lookup, python, app, show_s
        self.proc, self.clicks, self.wait, self.opened = None, 0, None, []

    def app(self):
        return [self.python, "-I", self.app_path]

    def log(self, state, name):
        return "%s/%s.log" % (LENT_LOGS, name)   # a fresh desktop each state: a name of its own is enough

    def _helper(self):
        lent = self.lookup(self.desk)
        if lent is None:   # a desktop that is gone is no empty log: the state is not measured
            raise RuntimeError("the lent desktop %s is gone" % self.desk)
        return lent

    def _logs(self):
        answer = self._helper().logs()
        # Every helper (Python, Go, Rust) names its display among what runs. SandboxDesktop.logs() hands on an error
        # answer (or none of the right shape) as no logs at all: that is no empty log either.
        if "display" not in answer["running"]:
            raise RuntimeError("the lent desktop %s did not answer with its logs" % self.desk)
        return answer

    def _tail(self, name):
        return self._logs()["logs"].get(name) or ""

    def _shown(self, cls):
        """The ids of the desktop's visible windows of that class; none while it has none (xdotool then exits 1)."""
        answer = self._helper().xdotool(["xdotool", "search", "--onlyvisible", "--class", cls])
        return str(answer.get("out") or "").split() if answer.get("ok") else []

    def _terminal_has_keys(self):
        focus = self._helper().xdotool(["xdotool", "getwindowfocus"])
        return focus.get("ok") is True and str(focus.get("out") or "").strip() in self._shown("xterm")

    def events(self, path):
        text = self._tail(os.path.basename(path)[:-4])
        found = [_record(line) for line in text.splitlines(True) if line.endswith("\n")]
        return [e for e in found if e is not None]

    def started(self, desk, wait):
        """What an agent waits for before it types: the desktop's terminal on its screen, and its browser too when it
        has one, since the browser takes the keyboard when it shows (CI, 12-27: a click at once typed into nothing)."""
        self.desk, self.clicks, self.wait, self.opened = desk, 0, wait, []
        self.proc = getattr(self._helper(), "proc", None)
        want = ["xterm"] + (["chrom"] if "browser" in self._logs()["running"] else [])
        if not wait(lambda: all(self._shown(cls) for cls in want), seconds=self.show_s):
            raise NotStarted("the lent desktop never showed its %s in %g s" % (" and ".join(
                {"xterm": "terminal", "chrom": "browser"}[cls] for cls in want), self.show_s))

    def _boxes(self):
        """Where the windows the fixture opened are (x0, y0, x1, y1), each by the last place its own log gave, with
        room for the frame a window manager draws round it. A line without whole numbers there places nothing."""
        boxes = []
        for name in self.opened:
            placed = [e for e in self.events(name + ".log") if e["event"] in ("drawn", "placed") and
                      all(isinstance(e.get(k), int) and not isinstance(e.get(k), bool) for k in "xywh")]
            if placed:
                e = placed[-1]
                boxes.append((e["x"] - FRAME, e["y"] - TITLE, e["x"] + e["w"] + FRAME, e["y"] + e["h"] + FRAME))
        return boxes

    def _spot(self):
        """A point on the terminal's bottom line, of its own each time (xdotool --sync waits for a move, and the
        pointer may already be on the last one), beside every window of the fixture's: openbox puts a new window under
        the pointer when the browser and the terminal fill the screen, so the fixture sits on the very spot the last
        click met (CI on 948f1632: the covered and minimized states' second click gave the fixture the keyboard).
        None when no such point is left."""
        boxes, y = self._boxes(), HEIGHT - 20
        while True:
            self.clicks += 1
            x = WIDTH - 40 - 24 * self.clicks
            if x < 20:
                return None
            if not any(x0 <= x < x1 and y0 <= y < y1 for x0, y0, x1, y1 in boxes):
                return x, y

    def _type(self, command, desk, text, mark=None):
        """Typed into the desktop's terminal; False, and nothing typed, when the click did not give it the keyboard
        (or the fixture's windows leave no point of the terminal's line to click)."""
        spot = self._spot()
        if spot is None:
            return False
        command("input", {"action": "click", "x": spot[0], "y": spot[1], "desk": desk})
        if not self.wait(self._terminal_has_keys, seconds=2.0):
            return False
        command("input", {"action": "type", "text": text, "desk": desk})
        if mark:
            mark()
        command("input", {"action": "key", "keys": "Return", "desk": desk})
        return True

    def launch(self, command, desk, argv, mark):
        if not self._type(command, desk, shlex.join(argv) + " &", mark):
            raise NotStarted("the click on the lent desktop's terminal did not give it the keyboard: nothing was typed")
        self.opened.append(os.path.basename(argv[argv.index("--log") + 1])[:-4])
        return None   # no pid from a terminal: teardown asks the sandbox instead

    def minimize(self, command, desk, window, wait):
        """Typed into the terminal, which also writes xdotool's exit code to the desktop's logs: a typed command gives
        no answer of its own, and one that never ran (the typing did not reach the terminal) is None, not a refusal."""
        if not self._type(command, desk, "xdotool windowminimize %d; echo $? > %s/minimize.log" % (int(window), LENT_LOGS)):
            return None
        code = wait(lambda: self._tail("minimize").strip())
        return int(code) if code and code.isdigit() else None

    def runs(self, pid, window, is_alive):
        """No pid from a terminal: the window is asked for on the desktop's display. A process that ended took its
        window with it; an id the log did not give as a whole number cannot be asked for."""
        if not isinstance(window, int) or isinstance(window, bool):
            return False
        return self._helper().xdotool(["xdotool", "getwindowgeometry", str(window)]).get("ok") is True

    def pointer(self, command, desk):
        lent = self.lookup(desk)
        if lent is None:
            return None
        answer = lent.xdotool(["xdotool", "getmouselocation", "--shell"])
        return {"stdout": answer.get("out")} if answer.get("ok") else None

    def teardown(self, pids, wait, is_alive):
        """Stopping a lent desktop ends its whole sandbox: clean when that process has ended."""
        proc = self.proc
        if proc is None:
            return "unknown"
        return "clean" if wait(lambda: proc.poll() is not None, seconds=2.0) else "left_running"


def pointer_window(answer):
    """The window `xdotool getmouselocation --shell` names under the pointer, or None when it does not say."""
    for line in str((answer or {}).get("stdout") or "").splitlines():
        key, _, value = line.partition("=")
        if key.strip() == "WINDOW" and value.strip().isdigit():
            return int(value.strip())
    return None


def alive(pid):
    """Still running: a killed fixture the plugin has not reaped yet (a zombie) has ended."""
    try:
        with open("/proc/%d/stat" % pid, encoding="ascii", errors="replace") as f:
            return f.read().rsplit(")", 1)[1].split()[0] not in ("Z", "X")
    except (FileNotFoundError, ProcessLookupError, IndexError):
        return False


def measure(state, command, workdir, *, desk="private", python=None, clock=time.monotonic_ns, sleep=time.sleep,
            is_alive=alive, wait_s=10.0, via=None):
    """One state's record. command(kind, value) is the plugin's answer data, raising on a nack. via is the surface:
    PrivateDesk (the default) or LentDesktop."""
    if state not in STATES:
        raise ValueError("state is one of %s" % ", ".join(STATES))
    via = via or PrivateDesk(python, workdir)
    record = {"schema": SCHEMA, "surface": via.surface, "state": state, "status": "measured", "visible": None,
              "landed_on": None, "app_drawn_ms": None, "first_frame_ms": None, "click_ms": None}
    logs = {name: via.log(state, name) for name in ("fixture", "cover")}
    pids, pid_of = [], {}

    def ms(start, end):
        return round((end - start) / 1e6, 3) if end >= start else None   # never a negative time

    def stop_here(status, why):
        record.update(status=status, why=why)
        return record

    def wait(check, seconds=wait_s):
        end = clock() + seconds * 1e9
        while clock() < end:
            found = check()
            if found:
                return found
            sleep(0.05)
        return check()

    launched = {}

    def first(name, event, since=None):
        """This run's first such event: nothing logged before the window was launched (an earlier run's) counts."""
        since = max(launched.get(name, 0), since or 0)
        return next((e for e in via.events(logs[name]) if e["event"] == event and e["t"] >= since), None)

    def minimized_since(asked):
        """Unmapped after the request and not mapped again since: a window manager that adopts the window late
        unmaps it and maps it straight back, which is no minimize."""
        marks = [e["event"] for e in via.events(logs["fixture"]) if e["event"] in ("unmapped", "mapped") and
                 e["t"] >= max(launched.get("fixture", 0), asked)]
        return bool(marks) and marks[-1] == "unmapped"

    def launch(name, colour, at, size):
        argv = via.app() + ["--log", logs[name], "--color", colour, "--at", "%d,%d" % at, "--size", "%dx%d" % size]
        pid_of[name] = via.launch(command, desk, argv, lambda: launched.__setitem__(name, clock()))
        pids.append(pid_of[name])
        return launched[name]

    def shows(colour):
        return same(colour_at(command("screen", {"desk": desk, "max_width": WIDTH}), cx, cy), colour)

    started = command("desk", dict(via.start, action="start", desk=desk, width=WIDTH, height=HEIGHT))
    record["window_manager"] = started.get("window_manager")
    try:
        via.started(desk, wait)
        t0 = launch("fixture", FIXTURE, AT, SIZE)
        drawn = wait(lambda: first("fixture", "drawn"))
        if not drawn:
            return stop_here("failed", "the fixture never drew on the desk")
        record["app_drawn_ms"] = ms(t0, drawn["t"])
        cx, cy = drawn["x"] + drawn["w"] // 2, drawn["y"] + drawn["h"] // 2
        if not wait(lambda: shows(FIXTURE)):
            return stop_here("failed", "no frame of the desk showed the fixture")
        record["first_frame_ms"] = ms(t0, clock())

        cover = None
        if state == "covered":
            launch("cover", COVER, (0, 0), (WIDTH, HEIGHT))
            cover = wait(lambda: first("cover", "drawn"))
            if not cover or not wait(lambda: shows(COVER)):
                return stop_here("unsupported", "the cover window did not cover the fixture")
        elif state == "minimized":
            asked = clock()   # a window manager that adopts the window unmaps it once too: only what follows counts
            code = via.minimize(command, desk, drawn["window"], wait)
            if code != 0:   # the request itself failed: that says nothing about what this desk can minimize
                return stop_here("unknown", "xdotool windowminimize did not run (exit code %r)" % (code,))
            if not wait(lambda: minimized_since(asked)):
                return stop_here("unsupported", "nothing on this desk minimized the window")

        def remapped():
            """A minimized window mapped again before the record was done: what the click met is not its result."""
            if state == "minimized" and not minimized_since(asked):
                record.update(landed_on="unknown", click_ms=None)
                return stop_here("unknown", "the minimized window was mapped again before the click was measured")
            return None

        def held(hit, clicked):
            """Every window of this state was still there while the click was measured. One that logged the click was;
            any other must still run (a process that ended took its window with it: a click then meets nothing, or the
            fixture a cover no longer hides) and, but for the minimized fixture, stayed mapped from the click on."""
            for name in launched:
                if name == hit:
                    continue
                window = {"fixture": drawn, "cover": cover}[name] or {}
                gone = not via.runs(pid_of.get(name), window.get("window"), is_alive)
                if not gone and not (state == "minimized" and name == "fixture"):
                    marks = [e for e in via.events(logs[name]) if e["event"] in ("unmapped", "mapped") and
                             e["t"] >= launched[name]]
                    before = [e["event"] for e in marks if e["t"] < clicked]
                    gone = (before[-1:] == ["unmapped"] or
                            any(e["event"] == "unmapped" for e in marks if e["t"] >= clicked))
                if gone:
                    record.update(landed_on="unknown", click_ms=None)
                    return stop_here("unknown", "the %s window ended or was unmapped before the click was measured"
                                     % name)
            return None

        record["visible"] = shows(FIXTURE)
        clicked = clock()
        command("input", {"action": "click", "x": cx, "y": cy, "desk": desk})
        hit = wait(lambda: next((n for n in ("fixture", "cover") if first(n, "click", since=clicked)), None),
                   seconds=2.0)
        if hit:
            record["landed_on"] = hit
            record["click_ms"] = ms(clicked, first(hit, "click", since=clicked)["t"])
            return remapped() or held(hit, clicked) or record
        # No window of the fixture's logged the click. "nothing" needs the desk to say the pointer is over a window
        # that is not one of them (its background); a silence alone is not a result.
        try:
            under = pointer_window(via.pointer(command, desk))
        except Exception:   # noqa: BLE001 - an unanswered question leaves the click unconfirmed
            under = None
        # Our windows by their logged ids: one that logged no whole-number id could be the one under the pointer.
        ours = [w.get("window") for w in (drawn, cover) if w]
        named = all(isinstance(i, int) and not isinstance(i, bool) for i in ours)
        if under is None or not named or under in ours:
            record["landed_on"] = "unknown"
            return stop_here("unknown", "no window confirmed the click and the desk did not say where it landed")
        record["landed_on"] = "nothing"   # the desk's background, not a window of the fixture's
        return remapped() or held(None, clicked) or record
    except NotStarted as e:   # the window was never started as an agent starts it: that says nothing of the desk
        return stop_here("unknown", str(e))
    finally:
        command("desk", {"action": "stop", "desk": desk})
        record["teardown"] = via.teardown(pids, wait, is_alive)


def measure_all(command, workdir, states=STATES, **kw):
    """One record per state, each on its own desk: one state that cannot be measured never costs the others theirs."""
    records = {}
    for state in states:
        try:
            records[state] = measure(state, command, workdir, **kw)
        except Exception as e:   # noqa: BLE001 - reported in that state's record, not raised over the others
            surface = (kw.get("via") or PrivateDesk).surface
            records[state] = {"schema": SCHEMA, "surface": surface, "state": state, "status": "unknown",
                              "why": "%s: %s" % (type(e).__name__, e)}
    return records
