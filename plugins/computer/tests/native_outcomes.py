"""More outcomes for the harmless native window on a Linux desk (plan card 22, DESK-02), each its own record on a
fresh desk, next to native_fixture.py's foreground, covered and minimized ones. One outcome passing says nothing about
another.

* no_change: a click that reaches the window but changes nothing on the desk is "changed": false (the plugin's own
  receipt), never a navigation.
* pending: a click the owner must accept first (copilot) does nothing while it waits; once accepted it lands.
* refusal: the owner skips it, and no click reaches the window.
* deadline: nobody answers before the command's deadline; the plugin answers it, and an accept after that runs nothing.
* offline: the core goes quiet while the click waits; the stop answers it, ends the desk's windows, and an accept after
  the link is back runs nothing. The stop has ended the window by then, so a click can no longer show on it: only the
  machine's answers can, and a click answered more than once ran after its first answer.
* owner_focus: a window standing for the owner's work holds the desk's keyboard focus; the record says whether the
  agent's click took it. Only ever a desk: the owner's own screen is never used.
* accessibility: what the desk says about the window in 2D, its name and its box, whether that box is where the window
  itself says it is, and whether a frame shows the window in that box. A private desk runs no AT-SPI, so there is no
  tree of roles and states: "tree" is "unsupported".

machine is what the agent drives: command(kind, value) (the answer's data, raising on a nack); send(kind, value,
deadline_ms) (the request's id, without waiting); reply(id) (None while it waits, else {"ok": True, "data": ...} or
{"ok": False, "code": ...}); answers(id) (how many answers the machine sent for that request: a request is answered
once); owner(id, approved) (the owner's answer on the machine); offline() (the core goes quiet, then comes back).
"""
import os
import time

from native_fixture import APP, AT, FIXTURE, HEIGHT, SIZE, WIDTH, alive, colour_at, events, same

SCHEMA = "link.desk-native-outcome@1"
OUTCOMES = ("no_change", "pending", "refusal", "deadline", "owner_focus", "accessibility", "offline")
TITLE = "OpenVibe desk fixture"   # native_fixture_app.py's window name
OWNER, OWNER_AT = "2060c0", (480, 90)   # the owner's window, beside the fixture, never over it
DEADLINE_MS = 1500
SETTLE_S = 1.0
EDGE = 8   # a receipt is a JPEG: its change box can reach a block (8 px) past what changed
NO_TREE = "a private desk runs no AT-SPI: the window has a name and a box, no roles or states"


def _number(text):
    text = str(text or "").strip()
    return int(text) if text.isdigit() else None


class _Run:
    def __init__(self, outcome, machine, workdir, desk, python, clock, sleep, is_alive, wait_s):
        self.outcome, self.m, self.workdir, self.desk, self.python = outcome, machine, workdir, desk, python
        self.clock, self.sleep, self.is_alive, self.wait_s = clock, sleep, is_alive, wait_s
        self.launched, self.pids = {}, []

    def wait(self, check, seconds=None):
        end = self.clock() + (self.wait_s if seconds is None else seconds) * 1e9
        while self.clock() < end:
            found = check()
            if found:
                return found
            self.sleep(0.05)
        return check()

    def log(self, name):
        return os.path.join(self.workdir, "%s-%s.jsonl" % (self.outcome, name))

    def first(self, name, event, since=0):
        since = max(self.launched.get(name, 0), since)
        return next((e for e in events(self.log(name)) if e["event"] == event and e["t"] >= since), None)

    def places(self, name):
        since = self.launched.get(name, 0)
        return [e for e in events(self.log(name)) if e["event"] in ("drawn", "placed") and e["t"] >= since and
                all(isinstance(e.get(k), int) for k in ("x", "y", "w", "h"))]

    def place(self, name):
        """Where the window is now, [x, y, width, height], by its own last "drawn" or "placed" line: a window manager
        that frames it moves it after it first drew. None before it drew."""
        found = self.places(name)
        return [found[-1][k] for k in ("x", "y", "w", "h")] if found else None

    def settled(self, name):
        """The window has not moved for SETTLE_S: a window manager that adopts it late has done so."""
        found = self.places(name)
        return bool(found) and self.clock() - found[-1]["t"] >= SETTLE_S * 1e9

    def hit(self, since):
        """Which window of ours logged a click since then, or None."""
        return next((n for n in self.launched if self.first(n, "click", since)), None)

    def shows(self, colour, x, y):
        return same(colour_at(self.m.command("screen", {"desk": self.desk, "max_width": WIDTH}), x, y), colour)

    def show(self, name, colour, at):
        """Start one window and wait until a frame of the desk shows it: its "drawn" record, or None."""
        argv = [self.python or "python3", "-I", APP, "--log", self.log(name), "--color", colour,
                "--at", "%d,%d" % at, "--size", "%dx%d" % SIZE]
        self.launched[name] = self.clock()
        pid = self.m.command("exec", {"argv": argv, "desk": self.desk, "detach": True}).get("pid")
        self.pids.append(pid if isinstance(pid, int) and not isinstance(pid, bool) else None)
        drawn = self.wait(lambda: self.first(name, "drawn"))
        if not drawn or not isinstance(drawn.get("window"), int):
            return None

        def shown():
            x, y, w, h = self.place(name)
            drawn["centre"] = (x + w // 2, y + h // 2)
            return self.shows(colour, *drawn["centre"])
        return drawn if self.wait(lambda: self.settled(name)) and self.wait(shown) else None

    def xdotool(self, *args):
        return str(self.m.command("exec", {"argv": ["xdotool"] + list(args), "desk": self.desk,
                                           "timeout_s": 5}).get("stdout") or "")

    def box(self, window):
        """The desk's own box for the window, [x, y, width, height] (where its window manager put it), or None."""
        found = dict(line.partition("=")[::2] for line in self.xdotool("getwindowgeometry", "--shell",
                                                                       str(window)).splitlines())
        box = [_number(found.get(k)) for k in ("X", "Y", "WIDTH", "HEIGHT")]
        return None if None in box else box

    def ended(self):
        if None in self.pids:   # a start without a pid: nothing here can check that it ended
            return "unknown"
        return "clean" if self.wait(lambda: not any(self.is_alive(p) for p in self.pids), seconds=2.0) else \
            "left_running"


def _answer(reply):
    if reply is None:
        return None
    if reply.get("ok") is True:
        return "skipped" if (reply.get("data") or {}).get("skipped") is True else "done"
    return str(reply.get("code") or "failed")


def _end(record, status, why):
    record.update(status=status, why=why)
    return record


def _no_change(record, run, fixture, hold_s):
    """The receipt is the whole desk's: a window manager repainting the window's frame on a click is a change on the
    desk, not in the window. window_changed says whether the change reaches inside the window's own box."""
    since, before = run.clock(), run.place("fixture")
    x, y = fixture["centre"]
    data = run.m.command("input", {"action": "click", "x": x, "y": y, "desk": run.desk, "receipt": True})
    if run.place("fixture") != before:
        return _end(record, "unknown", "the window moved while the click was measured")
    record["landed_on"] = run.wait(lambda: run.hit(since), seconds=2.0)
    receipt = (data or {}).get("receipt")
    receipt = receipt if isinstance(receipt, dict) and receipt.get("available") is True else {}
    changed = receipt.get("changed")
    record["changed"] = changed if isinstance(changed, bool) else None
    seen, wide = receipt.get("box"), _number(receipt.get("width"))
    if changed is True and wide and isinstance(seen, list) and len(seen) == 4 and \
            all(_number(n) is not None for n in seen):
        record["change_box"] = [round(n * WIDTH / wide) for n in seen]
    box = record["window_box"] = run.place("fixture")
    if record["changed"] is False:
        record["window_changed"] = False
    elif record.get("change_box") and box:
        cx, cy, cw, ch = record["change_box"]
        bx, by, bw, bh = box[0] + EDGE, box[1] + EDGE, box[2] - 2 * EDGE, box[3] - 2 * EDGE
        record["window_changed"] = cx < bx + bw and bx < cx + cw and cy < by + bh and by < cy + ch
    if record.get("window_changed") is None or record["landed_on"] != "fixture":
        return _end(record, "unknown", "the click's landing or what it changed was not confirmed")
    return record


def _held(record, run, fixture, hold_s):
    """A click the owner must accept first. Nothing may happen while it waits, nor after any answer but Accept."""
    outcome, m = record["outcome"], run.m
    since = run.clock()
    x, y = fixture["centre"]
    rid = m.send("input", {"action": "click", "x": x, "y": y, "desk": run.desk, "copilot": True},
                 DEADLINE_MS if outcome == "deadline" else 60000)
    if outcome != "deadline":
        early = run.wait(lambda: m.reply(rid) is not None or run.hit(since), seconds=hold_s)
        record["held"] = not early
        if early:
            record.update(answer=_answer(m.reply(rid)), landed_on=run.hit(since))
            return _end(record, "failed", "the click did not wait for the owner")
    if outcome == "pending":
        m.owner(rid, True)
    elif outcome == "refusal":
        m.owner(rid, False)
    elif outcome == "offline":
        m.offline()
    reply = run.wait(lambda: m.reply(rid))
    record["answer"] = _answer(reply)
    if outcome == "offline":
        record["windows_ended"] = run.ended() == "clean"
    if outcome in ("deadline", "offline") and reply is not None:
        m.owner(rid, True)   # an accept that comes too late
    record["landed_on"] = run.wait(lambda: run.hit(since), seconds=2.0 if outcome == "pending" else hold_s)
    # Counted after the late accept was watched: after the stop no window is left to log a click that ran, but the
    # machine still answers it a second time.
    answers = record["answers"] = m.answers(rid)
    if reply is None:
        return _end(record, "unknown", "nothing answered the click")
    if answers > 1:
        return _end(record, "failed", "the machine answered the click %d times: something ran after its first answer"
                    % answers)
    if outcome == "pending":
        if record["landed_on"] != "fixture":
            return _end(record, "unknown", "the accepted click was not confirmed on the window")
    elif record["landed_on"] is not None or record["answer"] == "done":
        return _end(record, "failed", "a click the owner did not accept in time reached the desk")
    return record


def _owner_focus(record, run, fixture, hold_s):
    owner = run.show("owner", OWNER, OWNER_AT)
    if not owner:
        return _end(record, "unknown", "the owner's window never showed on the desk")

    def focus():
        return _number(run.xdotool("getwindowfocus", "-f"))
    run.xdotool("windowfocus", str(owner["window"]))
    if not run.wait(lambda: focus() == owner["window"], seconds=2.0):
        return _end(record, "unsupported", "nothing on this desk gave the owner's window the focus")
    since = run.clock()
    x, y = fixture["centre"]
    run.m.command("input", {"action": "click", "x": x, "y": y, "desk": run.desk})
    record["landed_on"] = run.wait(lambda: run.hit(since), seconds=2.0)
    after = focus()
    record["focus_kept"] = None if after is None else after == owner["window"]
    if after is None or record["landed_on"] != "fixture":
        return _end(record, "unknown", "the click's landing or the focus after it was not confirmed")
    return record


def _accessibility(record, run, fixture, hold_s):
    wid = str(fixture["window"])
    record.update(tree="unsupported", tree_why=NO_TREE, name=run.xdotool("getwindowname", wid).strip() or None)
    box = record["box"] = run.box(wid)
    record["named"] = record["name"] == TITLE
    if record["name"] is None or box is None:
        return _end(record, "unknown", "the desk did not name the window or give its box")
    record["box_exact"] = box == run.place("fixture")   # against where the window itself says it is
    record["box_shows_fixture"] = run.shows(FIXTURE, box[0] + box[2] // 2, box[1] + box[3] // 2)
    return record


_STEPS = {"no_change": _no_change, "pending": _held, "refusal": _held, "deadline": _held, "offline": _held,
          "owner_focus": _owner_focus, "accessibility": _accessibility}


def measure_outcome(outcome, machine, workdir, *, desk="private", python=None, clock=time.monotonic_ns,
                    sleep=time.sleep, is_alive=alive, wait_s=10.0, hold_s=2.5):
    """One outcome's record, on a fresh desk. hold_s is how long a waiting click is watched (more than the plugin's
    2 s input guard, which refuses an answer that could be the agent's own click)."""
    if outcome not in OUTCOMES:
        raise ValueError("outcome is one of %s" % ", ".join(OUTCOMES))
    record = {"schema": SCHEMA, "outcome": outcome, "status": "measured", "landed_on": None}
    run = _Run(outcome, machine, workdir, desk, python, clock, sleep, is_alive, wait_s)
    record["window_manager"] = machine.command("desk", {"action": "start", "desk": desk, "width": WIDTH,
                                                        "height": HEIGHT}).get("window_manager")
    try:
        fixture = run.show("fixture", FIXTURE, AT)
        if not fixture:
            return _end(record, "failed", "no frame of the desk showed the fixture, or it never stayed still")
        return _STEPS[outcome](record, run, fixture, hold_s)
    finally:
        try:
            machine.command("desk", {"action": "stop", "desk": desk})
        except Exception:   # noqa: BLE001 - the stop that ended the link ended this desk too: teardown says so
            pass
        record["teardown"] = run.ended()


def measure_outcomes(machine, workdir, outcomes=OUTCOMES, **kw):
    """One record per outcome: one that cannot be measured never costs the others theirs."""
    records = {}
    for outcome in outcomes:
        try:
            records[outcome] = measure_outcome(outcome, machine, workdir, **kw)
        except Exception as e:   # noqa: BLE001 - reported in that outcome's record, not raised over the others
            records[outcome] = {"schema": SCHEMA, "outcome": outcome, "status": "unknown",
                                "why": "%s: %s" % (type(e).__name__, e)}
    return records
