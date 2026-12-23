"""What this machine's OS really lets the computer plugin do, one surface at a time (plan DESK-02).

Every surface has exactly one status:
- native: verified native support. The plugin drives the OS's own screen or input with a tool it found here, on a
  session where that tool is known to work (X11 with import/scrot/gnome-screenshot and xdotool).
- limited: a limited fallback, with the limit in `why`. The work happens on a desk the plugin made (its own display
  or browser page), never the person's own screen or windows, or an X11 tool on Wayland sees only XWayland windows.
- unknown: it may work, but depends on something the plugin sees only by trying: a macOS permission (Screen
  Recording, Accessibility), or whether a Wayland compositor allows screencopy (grim).
- unavailable: no way here: this OS or session, a missing tool, a phone, or the owner's switch is off.

The statuses follow what describe actually offers: a tool or a browser that is installed but turned off, or that this
OS never uses, is unavailable. Background work (a covered or minimized window, or while the person uses the machine)
is never native: the plugin captures and clicks the visible screen only, so only a desk works in the background.
A phone is presence only: every surface is unavailable there, whatever is installed, and describe offers nothing else
(no files, terminal or probe either). The owner's allow_input holds on desks too: with it off, no mouse or keyboard
command reaches a desk. A desk is then seen only where nothing else acts on it; where browser steps (allow_browser) or
programs (allow_exec, a whole desk's display) still do, its `why` names them.
"""

STATUSES = ("native", "limited", "unknown", "unavailable")
SURFACES = ("screen", "input", "background", "desk_desktop", "desk_browser")
MOBILE = ("android", "ios")


def is_mobile(platform):
    """A phone: presence only, never its screen, input or a desk."""
    return platform in MOBILE


def session(platform, env):
    """The kind of desktop session: windows, macos, wayland, x11, mobile or none."""
    if platform == "win32":
        return "windows"
    if platform == "darwin":
        return "macos"
    if is_mobile(platform):
        return "mobile"
    if env.get("WAYLAND_DISPLAY"):
        return "wayland"
    if env.get("DISPLAY"):
        return "x11"
    return "none"


def _s(status, why):
    return {"status": status, "why": why}


OFF = "turned off on this machine (%s)"
PHONE = "a phone shows presence only, never its screen, input or a desk"
NO_INPUT = "; seen only: mouse and keyboard are turned off on this machine (allow_input)"
STILL = "; mouse and keyboard are turned off on this machine (allow_input), but %s still act on it"
BROWSER_STEPS = "browser steps (click, fill, press)"
PROGRAMS = "programs run on its display (exec)"


def _input_note(switches, still=()):
    """The owner's allow_input holds on a desk too (handle refuses input there). The desk is seen only when nothing else
    acts on it; still names what does: browser steps on its page, programs on its display (their own switches)."""
    if switches.get("allow_input", True):
        return ""
    return STILL % " and ".join(still) if still else NO_INPUT


def _screen(kind, tool):
    if kind == "mobile":
        return _s("unavailable", PHONE)
    if kind == "macos":
        if tool:
            return _s("unknown", "needs the Screen Recording permission, which is checked only by trying")
        return _s("unavailable", "screencapture is missing")
    if kind == "wayland":
        if tool == "grim":
            return _s("unknown", "grim works only where the compositor allows screencopy, checked only by trying")
        if tool:
            return _s("limited", "%s sees only X11 (XWayland) windows, not the Wayland screen" % tool)
        return _s("unavailable", "install grim to see a Wayland screen")
    if tool:
        return _s("native", tool)
    return _s("unavailable", {
        "windows": "no screen tool on Windows yet",
        "x11": "install ImageMagick, scrot or gnome-screenshot",
        "none": "no display",
    }[kind])


def _input(kind, tool, allowed):
    if kind == "mobile":
        return _s("unavailable", PHONE)
    if not allowed:
        return _s("unavailable", OFF % "allow_input")
    if kind == "macos":
        if tool:
            return _s("unknown", "needs the Accessibility permission, which is checked only by trying")
        return _s("unavailable", "install cliclick")
    if tool:
        return _s("native", tool)
    return _s("unavailable", {
        "windows": "no input tool on Windows yet",
        "wayland": "Wayland has no general input tool",
        "x11": "install xdotool",
        "none": "no display",
    }[kind])


def _desk_desktop(platform, kind, offered, switches, missing, browser):
    if offered:
        why = "on a display of its own (Xvfb), never your screen"
        if missing:
            why += "".join("; without %s it cannot be %s" % (tool, what) for tool, what in missing)
        # browser and exec take a desk's name (handle): a browser on its display, a program with its DISPLAY.
        still = ([BROWSER_STEPS] if browser else []) + ([PROGRAMS] if switches.get("allow_exec", True) else [])
        return _s("limited", why + _input_note(switches, still))
    if kind == "mobile":
        return _s("unavailable", PHONE)
    if not switches.get("allow_desk", True):
        return _s("unavailable", OFF % "allow_desk")
    if not platform.startswith("linux"):
        return _s("unavailable", "whole desks need Linux with Xvfb")
    return _s("unavailable", "install Xvfb")


def _desk_browser(kind, offered, switches):
    if offered:
        # Its page takes the browser's click, fill and press whatever allow_input says (they are not the OS's input).
        return _s("limited", "a browser page of its own, never your windows" + _input_note(switches, [BROWSER_STEPS]))
    if kind == "mobile":
        return _s("unavailable", PHONE)
    if kind == "windows":
        return _s("unavailable", "no browser desk on Windows yet")
    for name in ("allow_desk", "allow_browser"):
        if not switches.get(name, True):
            return _s("unavailable", OFF % name)
    return _s("unavailable", "no Chromium-family browser")


def describe(platform, env, screen_tool, input_tool, desk_kinds, switches=None, desk_missing=()):
    """The platform block of describe: the OS, its session and one status per surface.

    desk_kinds are the desks describe actually offers (desktop, browser), after the owner's switches; switches
    (allow_input, allow_desk, allow_browser, allow_exec: False when off) say why something installed is not offered and
    what still acts on a desk with input off; desk_missing
    lists (tool, what it would do) a whole desk lacks, e.g. ("xdotool", "clicked")."""
    switches = switches or {}
    kind = session(platform, env)
    mobile = kind == "mobile"
    kinds = () if mobile else tuple(desk_kinds)
    surfaces = {
        "screen": _screen(kind, screen_tool),
        "input": _input(kind, input_tool, switches.get("allow_input", True)),
        "background": _s("unavailable", PHONE) if mobile else
        _s("limited", "only on a desk of its own, never your own screen") if kinds else
        _s("unavailable", "a covered or minimized window is not seen or clicked, and no desk is offered"),
        # A browser desk is offered exactly where the browser is (_desk_kinds): then one also opens on a whole desk.
        "desk_desktop": _desk_desktop(platform, kind, "desktop" in kinds, switches, desk_missing, "browser" in kinds),
        "desk_browser": _desk_browser(kind, "browser" in kinds, switches),
    }
    return {"os": platform, "session": kind, "surfaces": surfaces}


def describe_lent(platform, desk_kinds, allow_input=True):
    """The platform block of a desk host for other people: only the isolated desks it lends, each in a sandbox of its
    own. Nothing of the machine's own session, screen or input is described: none of it is offered. With the owner's
    allow_input off, handle refuses a lent desk's mouse and keyboard: a lent desktop is then seen only (it takes no
    browser step or program either), while a lent browser desk's page still takes browser steps."""
    switches = {"allow_input": allow_input}
    surfaces = {}
    if "browser" in desk_kinds:
        surfaces["desk_browser"] = _s("limited", "a browser page in a sandbox of its own"
                                      + _input_note(switches, [BROWSER_STEPS]))
    if "desktop" in desk_kinds:
        surfaces["desk_desktop"] = _s("limited", "a display in a sandbox of its own" + _input_note(switches))
    return {"os": platform, "session": "sandbox", "isolation": "sandbox", "surfaces": surfaces}
