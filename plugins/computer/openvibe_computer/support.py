"""What this machine's OS really lets the computer plugin do, one surface at a time (plan DESK-02).

Every surface has exactly one status:
- native: the plugin drives the OS's own screen or input with a tool it found here;
- emulated: the work happens on a display or page the plugin made (a desk), not on the person's own screen;
- unsupported: this OS or session has no way the plugin uses (and it does not look for a workaround);
- unknown: it may work, but depends on something the plugin cannot see before trying (an OS permission).

It says what the OS and the tools installed here allow, whatever the owner's switches: they decide what is offered.
Background work (a covered or minimized window, or while the person uses the machine) is never native: the plugin
captures and clicks the visible screen only, so only a desk works in the background.
"""

STATUSES = ("native", "emulated", "unsupported", "unknown")


def session(platform, env):
    """The kind of desktop session: windows, macos, wayland, x11, mobile or none."""
    if platform == "win32":
        return "windows"
    if platform == "darwin":
        return "macos"
    if platform in ("android", "ios"):
        return "mobile"
    if env.get("WAYLAND_DISPLAY"):
        return "wayland"
    if env.get("DISPLAY"):
        return "x11"
    return "none"


def _s(status, why):
    return {"status": status, "why": why}


def _screen(kind, tool):
    if kind == "macos":
        if tool:
            return _s("unknown", "needs the Screen Recording permission, which is checked only by trying")
        return _s("unsupported", "screencapture is missing")
    if tool:
        return _s("native", tool)
    return _s("unsupported", {
        "windows": "no screen tool on Windows yet",
        "mobile": "the phone app shows presence only, never the screen",
        "wayland": "install grim to see a Wayland screen",
        "x11": "install ImageMagick, scrot or gnome-screenshot",
        "none": "no display",
    }[kind])


def _input(kind, tool):
    if kind == "macos":
        if tool:
            return _s("unknown", "needs the Accessibility permission, which is checked only by trying")
        return _s("unsupported", "install cliclick")
    if tool:
        return _s("native", tool)
    return _s("unsupported", {
        "windows": "no input tool on Windows yet",
        "mobile": "the phone app never controls the phone",
        "wayland": "Wayland has no general input tool",
        "x11": "install xdotool",
        "none": "no display",
    }[kind])


def describe(platform, env, screen_tool, input_tool, desk_kinds):
    """The platform block of describe: the OS, its session and one status per surface. desk_kinds are the desks this
    OS can run with what is installed (desktop, browser), switches aside."""
    kind = session(platform, env)
    desk = "desktop" in desk_kinds or "browser" in desk_kinds
    surfaces = {
        "screen": _screen(kind, screen_tool),
        "input": _input(kind, input_tool),
        "background": _s("emulated", "on a desk of its own") if desk else
        _s("unsupported", "a covered or minimized window is not seen or clicked"),
        "desk_desktop": _s("emulated", "Xvfb") if "desktop" in desk_kinds else
        _s("unsupported", "whole desks need Linux with Xvfb"),
        "desk_browser": _s("emulated", "a browser page of its own") if "browser" in desk_kinds else
        _s("unsupported", "no browser desk on Windows yet" if kind == "windows" else "no Chromium-family browser"),
    }
    return {"os": platform, "session": kind, "surfaces": surfaces}
