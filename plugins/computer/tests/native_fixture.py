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
"""
import base64
import io
import json
import os
import time

SCHEMA = "link.desk-native-fixture@1"
STATES = ("foreground", "covered", "minimized")
APP = os.path.join(os.path.dirname(os.path.abspath(__file__)), "native_fixture_app.py")
FIXTURE, COVER = "20c060", "c02090"
WIDTH, HEIGHT = 800, 600
AT, SIZE = (120, 90), (200, 150)   # off the middle: a fresh Xvfb's pointer starts there, and xdotool --sync waits for a move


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
            is_alive=alive, wait_s=10.0):
    """One state's record. command(kind, value) is the plugin's answer data, raising on a nack."""
    if state not in STATES:
        raise ValueError("state is one of %s" % ", ".join(STATES))
    record = {"schema": SCHEMA, "state": state, "status": "measured", "visible": None, "landed_on": None,
              "app_drawn_ms": None, "first_frame_ms": None, "click_ms": None}
    logs = {name: os.path.join(workdir, "%s-%s.jsonl" % (state, name)) for name in ("fixture", "cover")}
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
        return next((e for e in events(logs[name]) if e["event"] == event and e["t"] >= since), None)

    def minimized_since(asked):
        """Unmapped after the request and not mapped again since: a window manager that adopts the window late
        unmaps it and maps it straight back, which is no minimize."""
        marks = [e["event"] for e in events(logs["fixture"]) if e["event"] in ("unmapped", "mapped") and
                 e["t"] >= max(launched.get("fixture", 0), asked)]
        return bool(marks) and marks[-1] == "unmapped"

    def launch(name, colour, at, size):
        argv = [python or "python3", "-I", APP, "--log", logs[name], "--color", colour, "--at", "%d,%d" % at,
                "--size", "%dx%d" % size]
        launched[name] = clock()
        pid = command("exec", {"argv": argv, "desk": desk, "detach": True}).get("pid")
        pid_of[name] = pid if isinstance(pid, int) and not isinstance(pid, bool) else None
        pids.append(pid_of[name])
        return launched[name]

    def shows(colour):
        return same(colour_at(command("screen", {"desk": desk, "max_width": WIDTH}), cx, cy), colour)

    started = command("desk", {"action": "start", "desk": desk, "width": WIDTH, "height": HEIGHT})
    record["window_manager"] = started.get("window_manager")
    try:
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
            done = command("exec", {"argv": ["xdotool", "windowminimize", str(drawn["window"])], "desk": desk,
                                    "timeout_s": 5})
            code = (done or {}).get("exit_code")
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
                pid = pid_of.get(name)
                gone = pid is None or not is_alive(pid)
                if not gone and not (state == "minimized" and name == "fixture"):
                    marks = [e for e in events(logs[name]) if e["event"] in ("unmapped", "mapped") and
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
            under = pointer_window(command("exec", {"argv": ["xdotool", "getmouselocation", "--shell"],
                                                    "desk": desk, "timeout_s": 5}))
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
    finally:
        command("desk", {"action": "stop", "desk": desk})
        if None in pids:   # a start without a pid: nothing here can check that it ended
            record["teardown"] = "unknown"
        else:
            ended = wait(lambda: not any(is_alive(pid) for pid in pids), seconds=2.0)   # SIGKILL is not instant
            record["teardown"] = "clean" if ended else "left_running"


def measure_all(command, workdir, states=STATES, **kw):
    """One record per state, each on its own desk: one state that cannot be measured never costs the others theirs."""
    records = {}
    for state in states:
        try:
            records[state] = measure(state, command, workdir, **kw)
        except Exception as e:   # noqa: BLE001 - reported in that state's record, not raised over the others
            records[state] = {"schema": SCHEMA, "state": state, "status": "unknown", "why": "%s: %s" % (
                type(e).__name__, e)}
    return records
