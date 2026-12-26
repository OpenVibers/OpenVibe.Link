"""A harmless native X11 window for desk fixtures: one solid colour, no files, no network, no input of its own.

It writes what happened to it as JSON lines to --log: "drawn" (its first Expose, with where it is on the screen),
"placed" (where it is after a window manager framed or moved it), "click", "unmapped" and "mapped", each with
time.monotonic_ns() (CLOCK_MONOTONIC, the same clock as the harness).
It ends when its display goes away, or after --ttl seconds whatever happens. libX11 through ctypes: no Python package.
"""
import argparse
import ctypes
import ctypes.util
import json
import signal
import sys
import time
from ctypes import POINTER, Structure, Union, byref, c_char_p, c_int, c_long, c_uint, c_ulong, c_void_p

BUTTON_PRESS, EXPOSE, UNMAP_NOTIFY, MAP_NOTIFY, REPARENT_NOTIFY, CONFIGURE_NOTIFY = 4, 12, 18, 19, 21, 22
BUTTON_PRESS_MASK, EXPOSURE_MASK, STRUCTURE_NOTIFY_MASK = 1 << 2, 1 << 15, 1 << 17


class XAnyEvent(Structure):
    _fields_ = [("type", c_int), ("serial", c_ulong), ("send_event", c_int), ("display", c_void_p), ("window", c_ulong)]


class XButtonEvent(Structure):
    _fields_ = XAnyEvent._fields_ + [("root", c_ulong), ("subwindow", c_ulong), ("time", c_ulong), ("x", c_int),
                                     ("y", c_int), ("x_root", c_int), ("y_root", c_int), ("state", c_uint),
                                     ("button", c_uint), ("same_screen", c_int)]


class XEvent(Union):
    _fields_ = [("type", c_int), ("xany", XAnyEvent), ("xbutton", XButtonEvent), ("pad", c_long * 24)]


def main(argv=None):
    p = argparse.ArgumentParser()
    p.add_argument("--log", required=True)
    p.add_argument("--color", default="20c060")
    p.add_argument("--size", default="200x150")
    p.add_argument("--at", default=None, help="x,y on the screen; the middle without it")
    p.add_argument("--ttl", type=int, default=60)
    a = p.parse_args(argv)
    signal.alarm(a.ttl)   # never outlives a fixture run, even when nothing stops it

    x11 = ctypes.CDLL(ctypes.util.find_library("X11") or "libX11.so.6")
    x11.XOpenDisplay.restype = c_void_p
    x11.XOpenDisplay.argtypes = [c_char_p]
    for name in ("XDefaultScreen", "XDisplayWidth", "XDisplayHeight"):
        getattr(x11, name).argtypes = [c_void_p] + ([c_int] if name != "XDefaultScreen" else [])
    x11.XDefaultRootWindow.restype = c_ulong
    x11.XDefaultRootWindow.argtypes = [c_void_p]
    x11.XCreateSimpleWindow.restype = c_ulong
    x11.XCreateSimpleWindow.argtypes = [c_void_p, c_ulong, c_int, c_int, c_uint, c_uint, c_uint, c_ulong, c_ulong]
    x11.XStoreName.argtypes = [c_void_p, c_ulong, c_char_p]
    x11.XSelectInput.argtypes = [c_void_p, c_ulong, c_long]
    x11.XMapRaised.argtypes = [c_void_p, c_ulong]
    x11.XNextEvent.argtypes = [c_void_p, POINTER(XEvent)]
    x11.XTranslateCoordinates.argtypes = [c_void_p, c_ulong, c_ulong, c_int, c_int, POINTER(c_int), POINTER(c_int),
                                          POINTER(c_ulong)]

    dpy = x11.XOpenDisplay(None)
    if not dpy:
        sys.exit("no display")
    screen = x11.XDefaultScreen(dpy)
    root = x11.XDefaultRootWindow(dpy)
    w, h = (int(n) for n in a.size.split("x"))
    if a.at:
        x, y = (int(n) for n in a.at.split(","))
    else:
        x, y = (x11.XDisplayWidth(dpy, screen) - w) // 2, (x11.XDisplayHeight(dpy, screen) - h) // 2
    # A 24-bit TrueColor desk (Xvfb's): the pixel is the colour itself.
    win = x11.XCreateSimpleWindow(dpy, root, x, y, w, h, 0, 0, int(a.color, 16))
    x11.XStoreName(dpy, win, b"OpenVibe desk fixture")
    x11.XSelectInput(dpy, win, BUTTON_PRESS_MASK | EXPOSURE_MASK | STRUCTURE_NOTIFY_MASK)
    x11.XMapRaised(dpy, win)

    with open(a.log, "a", encoding="utf-8") as log:
        def note(event, **fields):
            log.write(json.dumps(dict(fields, event=event, t=time.monotonic_ns())) + "\n")
            log.flush()

        def where():
            ax, ay, child = c_int(), c_int(), c_ulong()
            x11.XTranslateCoordinates(dpy, win, root, 0, 0, byref(ax), byref(ay), byref(child))
            return {"x": ax.value, "y": ay.value, "w": w, "h": h}

        ev, drawn = XEvent(), False
        while True:
            x11.XNextEvent(dpy, byref(ev))   # a lost display ends the process (libX11's I/O error handler)
            if ev.type == EXPOSE and not drawn:
                drawn = True
                note("drawn", window=win, **where())
            elif ev.type in (REPARENT_NOTIFY, CONFIGURE_NOTIFY) and drawn:
                note("placed", **where())   # the size is fixed: the fixture never asks for another
            elif ev.type == BUTTON_PRESS:
                note("click", x=ev.xbutton.x_root, y=ev.xbutton.y_root)
            elif ev.type in (UNMAP_NOTIFY, MAP_NOTIFY):
                note("unmapped" if ev.type == UNMAP_NOTIFY else "mapped")


if __name__ == "__main__":
    main()
