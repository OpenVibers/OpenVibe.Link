"""Copilot (Link automations step 2, 2026-12-10): the agent proposes each step, the person accepts, edits or skips it.

A proposal is an acting command held before it runs, like an approval at level ``ask``, with three things added: the
place it will act on is outlined on the screen, what it will do is said in plain words ("Click 'Save'", "Type 'hello'
into the focused field", "Press ctrl+s"), and the person may change the text of a typing step.

The outline is four thin windows around the point or the area, drawn through Xlib with ctypes (as ``curtain.py`` grabs
its hotkey): no extra dependency. They are override-redirect windows, so no window manager frames, moves or focuses
them, and the plugin never gives them focus; with the X Shape extension their input region is empty, so a click on one
falls through to the window under it. They belong to their own connection to the display, so they also go away if the
plugin itself ends. Anything other than an X11 display (none at all, macOS, a browser desk's page) is not drawn on, and
the answer says so.
"""

import ctypes
import sys
import threading

THICKNESS = 3                 # px, each side of the outline
POINT_HALF = 18               # a point is outlined as a square this far from it on every side
COLOR = (0xff, 0x8a, 0x00)    # amber: the tray's colour for "something waits for you"
WINDOW_NAME = b"OpenVibe copilot"

SKIPPED = {"done": False, "skipped": True, "reason": "the person skipped this step"}

POINT_VERBS = {"move": "Move the mouse to", "click": "Click", "double_click": "Double-click", "right_click": "Right-click"}


class OutlineUnavailable(Exception):
    """The outline cannot be drawn here; the message says why, in words the agent is given."""


def unavailable(display, platform):
    """Why an outline cannot be drawn on this display, or None when it can be tried."""
    if not str(platform or "").startswith("linux"):
        return "the outline is drawn on X11 only"
    if not display:
        return "no X11 display"
    return None


def point_box(x, y, half=POINT_HALF):
    """The square outlined around a point: the point itself stays uncovered in its middle."""
    return (x - half, y - half, 2 * half, 2 * half)


def frame(box, t=THICKNESS):
    """The four bars (x, y, w, h) drawn just outside a box, so nothing inside the box is covered."""
    x, y, w, h = box
    w, h = max(1, int(w)), max(1, int(h))
    return [(x - t, y - t, w + 2 * t, t),    # top
            (x - t, y + h, w + 2 * t, t),    # bottom
            (x - t, y, t, h),                # left
            (x + w, y, t, h)]                # right


class Plan:
    """A prepared proposal: what runs on Accept, the words shown, how an edit is applied, and the place to outline.

    run()        the step as proposed: its answer is the normal answer of the command
    say          what it will do, in plain words
    edit(text)   a run for the same step with the person's text instead (None: the step has no text to change)
    box          (x, y, w, h) on the real screen to outline, or None when the step has no place there
    display      the X11 display the step acts on (None: not an X11 display)
    unplaced     why a step that has a place cannot be outlined at all (a browser desk's page, a browser step)
    finish(out)  adds what the normal answer of this step carries (a found target), or None
    """

    def __init__(self, run, say, edit=None, box=None, display=None, unplaced=None, finish=None):
        self.run, self.say, self.edit = run, say, edit
        self.box, self.display, self.unplaced, self.finish = box, display, unplaced, finish


class Proposal:
    """One proposal on the machine, from the moment it is accepted for preparing until it is answered."""

    def __init__(self, cid):
        self.cid = cid
        self.plan = None
        self.outline = None
        self.note = None          # why nothing was outlined, for the answer
        self._mu = threading.Lock()

    def set_outline(self, outline, note):
        with self._mu:
            self.outline, self.note = outline, note

    def take_down(self):
        """Remove the outline (idempotent): on an answer, at expiry and on every stop."""
        with self._mu:
            outline, self.outline = self.outline, None
        if outline is not None:
            try:
                outline.remove()
            except Exception:  # noqa: BLE001 - taking the outline down must never fail an answer or a stop
                pass


# ---- the outline on X11 ------------------------------------------------------------------------------------------------
class _XSetWindowAttributes(ctypes.Structure):
    _fields_ = [("background_pixmap", ctypes.c_ulong), ("background_pixel", ctypes.c_ulong),
                ("border_pixmap", ctypes.c_ulong), ("border_pixel", ctypes.c_ulong),
                ("bit_gravity", ctypes.c_int), ("win_gravity", ctypes.c_int), ("backing_store", ctypes.c_int),
                ("backing_planes", ctypes.c_ulong), ("backing_pixel", ctypes.c_ulong), ("save_under", ctypes.c_int),
                ("event_mask", ctypes.c_long), ("do_not_propagate_mask", ctypes.c_long),
                ("override_redirect", ctypes.c_int), ("colormap", ctypes.c_ulong), ("cursor", ctypes.c_ulong)]


class _XColor(ctypes.Structure):
    _fields_ = [("pixel", ctypes.c_ulong), ("red", ctypes.c_ushort), ("green", ctypes.c_ushort),
                ("blue", ctypes.c_ushort), ("flags", ctypes.c_char), ("pad", ctypes.c_char)]


_CW_BACK_PIXEL = 1 << 1
_CW_BORDER_PIXEL = 1 << 3
_CW_OVERRIDE_REDIRECT = 1 << 9
_CW_SAVE_UNDER = 1 << 10
_INPUT_OUTPUT = 1
_SHAPE_SET = 0
_SHAPE_INPUT = 2
_UNSORTED = 0

_libs = {}
_libs_mu = threading.Lock()
_error_handler = None


def _xlib():
    """libX11 and libXext (None when absent), their calls declared once. Xlib's default error handler ends the
    process, so a handler that only notes the error is installed: a window that vanished must not end the plugin."""
    global _error_handler
    with _libs_mu:
        if "x11" in _libs:
            return _libs["x11"], _libs["xext"]
        try:
            x11 = ctypes.CDLL("libX11.so.6")
        except OSError:
            raise OutlineUnavailable("libX11 is not installed")
        vp, ul = ctypes.c_void_p, ctypes.c_ulong
        x11.XOpenDisplay.restype, x11.XOpenDisplay.argtypes = vp, [ctypes.c_char_p]
        x11.XDefaultScreen.restype, x11.XDefaultScreen.argtypes = ctypes.c_int, [vp]
        x11.XRootWindow.restype, x11.XRootWindow.argtypes = ul, [vp, ctypes.c_int]
        x11.XDefaultColormap.restype, x11.XDefaultColormap.argtypes = ul, [vp, ctypes.c_int]
        x11.XWhitePixel.restype, x11.XWhitePixel.argtypes = ul, [vp, ctypes.c_int]
        x11.XAllocColor.restype, x11.XAllocColor.argtypes = ctypes.c_int, [vp, ul, ctypes.POINTER(_XColor)]
        x11.XCreateWindow.restype = ul
        x11.XCreateWindow.argtypes = [vp, ul, ctypes.c_int, ctypes.c_int, ctypes.c_uint, ctypes.c_uint, ctypes.c_uint,
                                      ctypes.c_int, ctypes.c_uint, vp, ul, ctypes.POINTER(_XSetWindowAttributes)]
        x11.XStoreName.argtypes = [vp, ul, ctypes.c_char_p]
        x11.XMapRaised.argtypes = [vp, ul]
        x11.XDestroyWindow.argtypes = [vp, ul]
        x11.XSync.argtypes = [vp, ctypes.c_int]
        x11.XCloseDisplay.restype, x11.XCloseDisplay.argtypes = ctypes.c_int, [vp]
        handler_t = ctypes.CFUNCTYPE(ctypes.c_int, vp, vp)
        x11.XSetErrorHandler.restype, x11.XSetErrorHandler.argtypes = vp, [handler_t]
        if _error_handler is None:
            _error_handler = handler_t(lambda dpy, event: 0)
            x11.XSetErrorHandler(_error_handler)
        try:
            xext = ctypes.CDLL("libXext.so.6")
            xext.XShapeQueryExtension.restype = ctypes.c_int
            xext.XShapeQueryExtension.argtypes = [vp, ctypes.POINTER(ctypes.c_int), ctypes.POINTER(ctypes.c_int)]
            xext.XShapeCombineRectangles.argtypes = [vp, ul, ctypes.c_int, ctypes.c_int, ctypes.c_int, vp, ctypes.c_int,
                                                     ctypes.c_int, ctypes.c_int]
        except (OSError, AttributeError):
            xext = None
        _libs["x11"], _libs["xext"] = x11, xext
        return x11, xext


class Outline:
    """Four thin amber windows around a box on an X11 display, on their own connection to it."""

    def __init__(self, display, box, color=COLOR, thickness=THICKNESS):
        self.display = display
        self.box = tuple(int(round(v)) for v in box)
        self.color = color
        self.thickness = thickness
        self.windows = []
        self.click_through = False
        self._dpy = None
        self._x11 = None
        self._mu = threading.Lock()

    def show(self):
        if not sys.platform.startswith("linux"):
            raise OutlineUnavailable("the outline is drawn on X11 only")
        x11, xext = _xlib()
        with self._mu:
            dpy = x11.XOpenDisplay(str(self.display).encode())
            if not dpy:
                raise OutlineUnavailable("the X11 display %s could not be opened" % self.display)
            self._x11, self._dpy = x11, dpy
            screen = x11.XDefaultScreen(dpy)
            root = x11.XRootWindow(dpy, screen)
            pixel = x11.XWhitePixel(dpy, screen)
            c = _XColor(red=self.color[0] * 257, green=self.color[1] * 257, blue=self.color[2] * 257)
            if x11.XAllocColor(dpy, x11.XDefaultColormap(dpy, screen), ctypes.byref(c)):
                pixel = c.pixel
            attrs = _XSetWindowAttributes(override_redirect=1, background_pixel=pixel, border_pixel=0, save_under=1)
            mask = _CW_BACK_PIXEL | _CW_BORDER_PIXEL | _CW_OVERRIDE_REDIRECT | _CW_SAVE_UNDER
            shape = False
            if xext is not None:
                ev, er = ctypes.c_int(), ctypes.c_int()
                shape = bool(xext.XShapeQueryExtension(dpy, ctypes.byref(ev), ctypes.byref(er)))
            for (x, y, w, h) in frame(self.box, self.thickness):
                win = x11.XCreateWindow(dpy, root, x, y, max(1, w), max(1, h), 0, 0, _INPUT_OUTPUT, None, mask,
                                        ctypes.byref(attrs))
                if not win:
                    continue
                x11.XStoreName(dpy, win, WINDOW_NAME)
                if shape:
                    # An empty input region: the pointer and its clicks go through to what is under the bar.
                    xext.XShapeCombineRectangles(dpy, win, _SHAPE_INPUT, 0, 0, None, 0, _SHAPE_SET, _UNSORTED)
                x11.XMapRaised(dpy, win)
                self.windows.append(win)
            self.click_through = shape
            x11.XSync(dpy, 0)
            if not self.windows:
                self._close_locked()
                raise OutlineUnavailable("the X11 display %s refused the outline's windows" % self.display)
        return self

    def remove(self):
        with self._mu:
            self._close_locked()

    def _close_locked(self):
        dpy, x11 = self._dpy, self._x11
        self._dpy = None
        if not dpy:
            return
        for win in self.windows:
            x11.XDestroyWindow(dpy, win)
        self.windows = []
        x11.XSync(dpy, 0)
        x11.XCloseDisplay(dpy)


def say_input(action, v, at=None, found=None, where="", hide_text=False, digest=None, plain=str):
    """An input step in plain words: "Click 'Save'", "Type 'hello' into the focused field", "Press ctrl+s"."""
    if action in POINT_VERBS:
        if found is not None:
            place = "'%s'" % plain(found)[:80]
        else:
            place = ("%d, %d" if action == "move" else "at %d, %d") % tuple(at)
        return "%s %s%s" % (POINT_VERBS[action], place, where)
    if action == "scroll":
        dy = v["dy"]
        return "Scroll %s %d%s%s" % ("up" if dy < 0 else "down", abs(dy), " at %d, %d" % tuple(at) if at else "", where)
    if action == "type":
        text = v["text"]
        if hide_text:
            return "Type %d characters into the focused field%s" % (len(text), where)
        shown = plain(text)
        if len(shown) <= 120:
            return "Type %r into the focused field%s" % (shown, where)
        return "Type %d characters into the focused field%s (sha256 %s)" % (len(text), where, digest(text.encode("utf-8")))
    return "Press %s%s" % (plain(v["keys"]), where)


def say_browser(action, v, where="", digest=None, plain=str):
    """A browser step in plain words."""
    if action == "open":
        return "Open %s in the browser%s" % (plain(v["url"]), where)
    if action == "page_check":
        return "Check %s in the browser%s" % (plain(v["url"]), where)
    if action == "click":
        if v.get("selector") is not None:
            return "Click %s in the browser%s" % (plain(v["selector"])[:200], where)
        return "Click '%s' in the browser%s" % (plain(v["text"])[:120], where)
    if action == "fill":
        text, field = v["text"], plain(v["selector"])[:200]
        shown = plain(text)
        if len(shown) <= 120:
            return "Type %r into %s in the browser%s" % (shown, field, where)
        return "Type %d characters into %s in the browser%s (sha256 %s)" % (len(text), field, where, digest(text.encode("utf-8")))
    if action == "press":
        return "Press %s in the browser%s" % (plain(v["key"]), where)
    return "Go back in the browser%s" % where
