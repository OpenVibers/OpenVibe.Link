"""An app the person already has open, attached with their yes for each app (plan 129, the ``attach`` placement).

The person names on the machine each app an agent may attach to (config ``attach_apps``: X11 WM_CLASS names, empty by
default, so nothing can be attached). An agent can then ask which of those apps are open (never any other app, and no
window titles) and see one of them: a picture of that app's window alone, not the rest of the screen.

The picture is taken only while that app's window is the front one, because X11 hands back whatever covers a window
that is behind others. The window's app is read again after the picture, and a window that changed hands in between
gives no picture at all.
"""
from __future__ import annotations

import re
import subprocess

APP_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$")
MAX_APPS = 10
TIMEOUT_S = 2


class AttachError(Exception):
    """A lookup that failed (not one that found nothing): never read as "not open"."""


def parse_apps(raw):
    """The person's list of apps, lowercased and in order; ValueError when it is not one."""
    if raw is None:
        return ()
    if not isinstance(raw, list) or len(raw) > MAX_APPS or not all(isinstance(a, str) and APP_RE.match(a) for a in raw):
        raise ValueError("attach_apps is a list of up to %d app names (their WM_CLASS, like firefox or code)" % MAX_APPS)
    return tuple(dict.fromkeys(a.lower() for a in raw))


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
    if out.returncode not in (0, 1) or (out.returncode == 1 and (out.stdout or "").strip()):
        raise AttachError("xdotool search answered %s" % out.returncode)
    return ids


def front(run, env):
    """The focused window's id, or "" when nothing has focus."""
    out = _run(run, ["xdotool", "getactivewindow"], env)
    wid = (out.stdout or "").strip()
    if out.returncode != 0:
        return ""
    if not wid.isdigit():
        raise AttachError("xdotool getactivewindow answered %r" % wid[:40])
    return wid


def app_of(run, env, wid):
    """The app a window belongs to: its WM_CLASS class, lowercased ("" when it has none or the window is gone)."""
    out = _run(run, ["xprop", "-id", wid, "WM_CLASS"], env)
    if out.returncode != 0:
        return ""
    names = re.findall(r'"([^"]*)"', out.stdout or "")
    return names[-1].lower() if names else ""
