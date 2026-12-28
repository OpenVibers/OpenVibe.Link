"""An app the person already has open, attached with their yes for each app (plan 129, the ``attach`` placement).

The person names on the machine each app an agent may attach to (config ``attach_apps``: X11 WM_CLASS names, empty by
default, so nothing can be attached). An agent can then ask which of those apps are open (never any other app, and no
window titles) and see one of them: a picture of that app's window alone, not the rest of the screen. With the
person's level, the mouse and keyboard act inside that same window and nowhere else: a point must fall inside the
window's own box (``box``) and on the screen (``screen``), and a step with no point (typing, a key, a scroll
without one) needs the pointer inside the window (``pointer``), so nothing lands on another window.

The picture is taken only while that app's window is the front one and no other window lies over it, because X11
hands back whatever covers a window (focus alone is not enough: a window kept above others, a panel or a popup can lie
over the focused one). The window's app and what lies over it are read again after the picture, and a window that
changed hands or got covered in between gives no picture at all.
"""
from __future__ import annotations

import re
import subprocess

APP_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")
MAX_APPS = 10
TIMEOUT_S = 2
MAX_DEPTH = 8
NO_FOCUS = "XGetWindowProperty[_NET_ACTIVE_WINDOW] failed"
_ROOT_CHILD = re.compile(r"^\s+(0x[0-9a-fA-F]+)\s.*\s(\d+)x(\d+)\+-?\d+\+-?\d+\s+\+(-?\d+)\+(-?\d+)\s*$")
_CHILDREN = re.compile(r"^\s+(\d+) child(?:ren)?[:.]")
_BAD_WINDOW = "BadWindow (invalid Window parameter)"
_NO_CLASS = re.compile(r"^WM_CLASS:\s+not found\.$")
_MOUSE = re.compile(r"^x:(-?\d+) y:(-?\d+)\b")   # xdotool getmouselocation: "x:12 y:34 screen:0 window:56"
_QUOTED = r'"((?:[^"\\]|\\.)*)"'   # xprop escapes a quote or backslash inside a name
_CLASS = re.compile(r"^WM_CLASS\(\w+\) = %s(?:, %s)*$" % (_QUOTED, _QUOTED))


class AttachError(Exception):
    """A lookup that failed (not one that found nothing): never read as "not open"."""


def parse_apps(raw):
    """The person's list of apps, lowercased and in order; ValueError when it is not one."""
    if raw is None:
        return ()
    if not isinstance(raw, list) or len(raw) > MAX_APPS or not all(isinstance(a, str) and APP_RE.match(a) for a in raw):
        raise ValueError("attach_apps is a list of up to %d app names (their WM_CLASS, like firefox or code)" % MAX_APPS)
    return tuple(dict.fromkeys(a.lower() for a in raw))


def _said(out):
    return (out.stderr or "").strip().splitlines()[-1][:120] if (out.stderr or "").strip() else "nothing said"


def _run(run, argv, env):
    try:
        return run(argv, capture_output=True, text=True, timeout=TIMEOUT_S, env=env)
    except (OSError, subprocess.SubprocessError) as e:
        raise AttachError("%s failed: %s" % (argv[0], e))


def windows(run, env, app):
    """The visible windows of app, as xdotool lists them (its --class is a case-blind POSIX regex, and an app name
    holds no regex character but the dot). xdotool answers 1 with no output when none match."""
    out = _run(run, ["xdotool", "search", "--onlyvisible", "--class", "^%s$" % app.replace(".", "\\.")], env)
    ids = [w for w in (out.stdout or "").split() if w.isdigit()]
    # Finding nothing is exit 1 with nothing said; a display it cannot open is exit 1 too, but it says so on stderr.
    if out.returncode not in (0, 1) or (out.returncode == 1 and ((out.stdout or "").strip() or (out.stderr or "").strip())):
        raise AttachError("xdotool search answered %s: %s" % (out.returncode, _said(out)))
    return ids


def front(run, env):
    """The focused window's id, or "" when nothing has focus."""
    out = _run(run, ["xdotool", "getactivewindow"], env)
    wid = (out.stdout or "").strip()
    if out.returncode != 0:
        # Nothing has focus: the window manager's _NET_ACTIVE_WINDOW is empty. Anything else (no display, a window
        # manager that does not say which window is active) is a lookup that failed, not "nothing in front".
        # xdotool says that with exit 1; another exit (a signal, a crash) is a failure whatever it printed.
        err = (out.stderr or "").strip()
        if out.returncode == 1 and (not err or NO_FOCUS in err):
            return ""
        raise AttachError("xdotool getactivewindow answered %s: %s" % (out.returncode, _said(out)))
    if not wid.isdigit():
        raise AttachError("xdotool getactivewindow answered %r" % wid[:40])
    return wid


def app_of(run, env, wid):
    """The app a window belongs to: its WM_CLASS class, lowercased, or "" when it has none or the window is gone (both
    answers). A lookup that failed (no display, an answer it cannot read) is an AttachError, never "another app": read
    as one, a display that cannot be reached would come back as "not open" or "not in front"."""
    out = _run(run, ["xprop", "-id", wid, "WM_CLASS"], env)
    if out.returncode != 0:
        # The window closed since it was found: X answers BadWindow (exit 1). Anything else failed to look.
        if out.returncode == 1 and _BAD_WINDOW in (out.stderr or ""):
            return ""
        raise AttachError("xprop answered %s: %s" % (out.returncode, _said(out)))
    text = (out.stdout or "").strip()
    if _NO_CLASS.match(text):
        return ""
    if not _CLASS.match(text):
        raise AttachError("xprop answered %r" % text[:40])
    return re.findall(_QUOTED, text)[-1].lower()


def _xwininfo(run, env, args):
    """xwininfo's answer as its lines; a window or display it cannot read is an AttachError."""
    out = _run(run, ["xwininfo"] + args, env)
    if out.returncode != 0:
        raise AttachError("xwininfo answered %s: %s" % (out.returncode, _said(out)))
    return (out.stdout or "").splitlines()


def _field(lines, name):
    for line in lines:
        line = line.strip()
        if line.startswith(name + ":"):
            return line[len(name) + 1:].strip()
    raise AttachError("xwininfo said no %s" % name)


def _window_id(text):
    return int(text.split()[0], 16)


def _place(lines):
    """A window's own place on the screen and whether it is shown, from xwininfo's lines."""
    return {"x": int(_field(lines, "Absolute upper-left X")), "y": int(_field(lines, "Absolute upper-left Y")),
            "width": int(_field(lines, "Width")), "height": int(_field(lines, "Height")),
            "viewable": _field(lines, "Map State") == "IsViewable"}


def box(run, env, wid):
    """Where a window is on the screen: {x, y, width, height, viewable}. The numbers a picture of that window and a point
    inside it are measured in, so a step aimed at the picture lands inside the window and nowhere else. A window or
    display xwininfo cannot read is an AttachError, never a box."""
    return _place(_xwininfo(run, env, ["-id", wid, "-tree", "-stats"]))


def pointer(run, env):
    """Where the mouse pointer is on the screen: (x, y). A lookup that failed is an AttachError, never a point."""
    out = _run(run, ["xdotool", "getmouselocation"], env)
    if out.returncode != 0:
        raise AttachError("xdotool getmouselocation answered %s: %s" % (out.returncode, _said(out)))
    m = _MOUSE.match((out.stdout or "").strip())
    if not m:
        raise AttachError("xdotool getmouselocation answered %r" % (out.stdout or "")[:40])
    return int(m.group(1)), int(m.group(2))


def screen(run, env):
    """The size of the screen the windows are on: (width, height). A lookup that failed is an AttachError, never a size."""
    out = _run(run, ["xdotool", "getdisplaygeometry"], env)
    parts = (out.stdout or "").split()
    if out.returncode != 0 or len(parts) != 2 or not all(p.isdigit() for p in parts):
        raise AttachError("xdotool getdisplaygeometry answered %s: %s" % (out.returncode, _said(out)))
    return int(parts[0]), int(parts[1])


def covered(run, env, wid):
    """True when another window lies over wid, or wid is not shown at all. X11 hands back, in a picture of one window,
    whatever lies over it: the top-level windows above wid's own (top-most first in xwininfo -root -children) are
    compared with wid's place on the screen, and one that is shown and overlaps it covers it. Windows of the same app
    count too: a picture of the app alone has nothing over it. Window names are never kept or sent."""
    me = _xwininfo(run, env, ["-id", wid, "-tree", "-stats"])
    place = _place(me)
    if not place["viewable"]:
        return True
    x, y, w, h = place["x"], place["y"], place["width"], place["height"]
    root = _window_id(_field(me, "Root window id"))
    top, parent = int(wid), _window_id(_field(me, "Parent window id"))
    for _ in range(MAX_DEPTH):
        if parent == root:
            break
        top = parent
        parent = _window_id(_field(_xwininfo(run, env, ["-id", str(top), "-tree"]), "Parent window id"))
    else:
        raise AttachError("the window sits deeper than %d windows under the root" % MAX_DEPTH)
    lines = _xwininfo(run, env, ["-root", "-children"])
    want = next((int(m.group(1)) for m in map(_CHILDREN.match, lines) if m), None)
    tops = []
    for line in lines:
        if re.match(r"^\s+0x[0-9a-fA-F]+\s", line):
            m = _ROOT_CHILD.match(line)
            if not m:
                raise AttachError("xwininfo listed a window it did not place")
            tops.append((int(m.group(1), 16), int(m.group(4)), int(m.group(5)), int(m.group(2)), int(m.group(3))))
    if want is None or want != len(tops):
        raise AttachError("xwininfo listed %s windows, not the %s it said" % (len(tops), want))
    ids = [t[0] for t in tops]
    if top not in ids:
        raise AttachError("the window is not among the windows on the screen")
    for oid, ox, oy, ow, oh in tops[:ids.index(top)]:
        if ox < x + w and x < ox + ow and oy < y + h and y < oy + oh:
            if _field(_xwininfo(run, env, ["-id", str(oid), "-stats"]), "Map State") == "IsViewable":
                return True
    return False
