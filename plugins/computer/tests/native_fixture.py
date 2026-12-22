"""A harmless native window on a Linux desk, measured through the computer plugin's own commands (plan card 22, DESK-02).

Each state is its own run on a fresh desk, and its own record: foreground, covered (another window on top of it) and
minimized (the desk's window manager iconifies it). A record says what the desk's frame showed where the fixture is and
where a click there landed. A passing foreground run says nothing about the covered or minimized one. Where nothing on
the desk minimizes a window (no window manager), the minimized record is "unsupported", never a pass.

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


def events(path):
    try:
        with open(path, encoding="utf-8") as f:
            return [json.loads(line) for line in f if line.endswith("\n")]
    except FileNotFoundError:
        return []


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
    pids = []

    def ms(start, end):
        return round((end - start) / 1e6, 3)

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

    def first(name, event, since=0):
        return next((e for e in events(logs[name]) if e["event"] == event and e["t"] >= since), None)

    def launch(name, colour, at, size):
        argv = [python or "python3", "-I", APP, "--log", logs[name], "--color", colour, "--at", "%d,%d" % at,
                "--size", "%dx%d" % size]
        pids.append(command("exec", {"argv": argv, "desk": desk, "detach": True})["pid"])

    def shows(colour):
        return same(colour_at(command("screen", {"desk": desk, "max_width": WIDTH}), cx, cy), colour)

    started = command("desk", {"action": "start", "desk": desk, "width": WIDTH, "height": HEIGHT})
    record["window_manager"] = started.get("window_manager")
    try:
        t0 = clock()
        launch("fixture", FIXTURE, AT, SIZE)
        drawn = wait(lambda: first("fixture", "drawn"))
        if not drawn:
            return stop_here("failed", "the fixture never drew on the desk")
        record["app_drawn_ms"] = ms(t0, drawn["t"])
        cx, cy = drawn["x"] + drawn["w"] // 2, drawn["y"] + drawn["h"] // 2
        if not wait(lambda: shows(FIXTURE)):
            return stop_here("failed", "no frame of the desk showed the fixture")
        record["first_frame_ms"] = ms(t0, clock())

        if state == "covered":
            launch("cover", COVER, (0, 0), (WIDTH, HEIGHT))
            if not wait(lambda: first("cover", "drawn")) or not wait(lambda: shows(COVER)):
                return stop_here("unsupported", "the cover window did not cover the fixture")
        elif state == "minimized":
            asked = clock()   # a window manager that adopts the window unmaps it once too: only what follows counts
            command("exec", {"argv": ["xdotool", "windowminimize", str(drawn["window"])], "desk": desk,
                             "timeout_s": 5})
            if not wait(lambda: first("fixture", "unmapped", since=asked)):
                return stop_here("unsupported", "nothing on this desk minimized the window")

        record["visible"] = shows(FIXTURE)
        clicked = clock()
        command("input", {"action": "click", "x": cx, "y": cy, "desk": desk})
        hit = wait(lambda: next((n for n in ("fixture", "cover") if first(n, "click")), None), seconds=2.0)
        record["landed_on"] = hit or "nothing"   # "nothing": the desk's background, not a window of the fixture's
        if hit:
            record["click_ms"] = ms(clicked, first(hit, "click")["t"])
        return record
    finally:
        command("desk", {"action": "stop", "desk": desk})
        ended = wait(lambda: not any(is_alive(pid) for pid in pids), seconds=2.0)   # SIGKILL is not instant
        record["teardown"] = "clean" if ended else "left_running"
