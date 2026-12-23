"""What a desk's picture shows (plan item 170): a change counter, and whether it is one flat colour.

The live view of a desk is a still asked for about once a second (Run's session still, Computer's screen). A picture
with a width and a height is not yet a picture of anything: in the 12-13 checks the view loaded and stayed white. So
every picture of a desk (a browser desk, a display desk, a lent desktop) says, beside its pixels:

* ``seq``: the number of the picture. It moves (by one) only when the picture changes (or may have: see below), so a
  viewer can tell a fresh frame from the same one sent again. A new run of a desk goes on above every number handed
  out before (by any desk, in this run of the Link), never from one again, and a run of the Link (or of this plugin)
  starts at a random number below 2**52, not at one: a number names one picture, so input aimed at a picture of an
  ended run, or of the Link before it restarted, can never match a picture of the next one.
* ``changed``: whether this picture differs from the desk's last one (the first one of a run always has). Its pixels
  are compared, not its bytes: the same picture at another size, in another format or encoded at another JPEG quality
  is the same picture. At the same size and encoding, any other pixel is another picture; across encodings, the two
  are compared on a small grid of averages, past the encoding's noise, and a picture that turns blank or stops being
  blank (a white page that shows a thin loading bar) is always another picture. Without Pillow a picture at another size or in
  another format cannot be compared, so ``changed`` is left out and ``seq`` moves: it may be another picture, and a
  number names one.
* ``blank``: every pixel is the same colour (a white page, a black display). Only with Pillow; an answer without
  Pillow leaves it out rather than guessing.

A picture asked for before the desk's current one and answered after it (a slow capture beside a quick one) may show
what the desk showed before: it is returned without ``frame`` and not counted, never made the current picture.

It is bounded: one record per desk (a digest, a 64 x 40 thumbnail and the sizes its current picture was handed out
at), at most ``MAX_DESKS`` desks, the oldest forgotten first.

Input aimed at a picture (``aimed``): a click on a desk may name the ``seq`` of the picture it was aimed at. Its point
is then mapped with that picture's own size, never a size the agent guessed, and it is refused when the desk has shown
another picture since (or none in this run): a point on an old picture lands on whatever is there now.
"""
from __future__ import annotations

import base64
import binascii
import hashlib
import io
import itertools
import secrets
import threading
from collections import OrderedDict

MAX_DESKS = 32
# The largest spread of a colour channel that still counts as one colour. A flat picture decodes to exactly one colour
# (JPEG too), and a light grey loading bar on a white page (240 on 255) is a visible picture, not a blank one.
BLANK_SPREAD = 2
# The same picture at another size or quality is compared on a 64 x 40 grid of averages: encoding noise stays within
# 6 there (320 px at quality 50 against a 1280 px PNG), and a page that loads, navigates or scrolls moves it far more.
GRID = (64, 40)
CHANGE_TOLERANCE = 24
# The sizes one picture was handed out at (the same picture at several max_width), the newest kept.
MAX_SIZES = 4


def _first():
    """The number a run of the Link starts its pictures above: at random, so a run before it (the Link or this plugin
    restarted) never handed out this run's numbers, and below 2**52 so every number stays exact in a JSON number."""
    return secrets.randbelow(1 << 52)


class Stale(ValueError):
    """Input aimed at a picture the desk no longer shows (or never showed in this run)."""


def _decode(data):
    """(the picture as RGB, how it was encoded), or (None, None) without Pillow or for bytes that are not a picture.

    How it was encoded is the format, the size and, for a JPEG, its quantization tables and sampling: two pictures
    encoded alike decode to the same pixels exactly when they are the same picture."""
    try:
        from PIL import Image
    except ImportError:
        return None, None
    try:
        with Image.open(io.BytesIO(data)) as im:
            tables = getattr(im, "quantization", None) or {}
            how = (im.format, im.size, tuple(getattr(im, "layer", None) or ()),
                   tuple(sorted((k, tuple(v)) for k, v in tables.items())))
            # The whole picture: a thin bar must not be averaged away before it is looked at.
            return im.convert("RGB"), how
    except Exception:
        return None, None


def _flat(pic):
    return all(hi - lo <= BLANK_SPREAD for lo, hi in pic.getextrema())


def _grid(pic):
    from PIL import Image
    return pic.resize(GRID, Image.BOX).tobytes()


def blank(data):
    """True when the picture is one flat colour, False when it shows something, None when it cannot tell."""
    pic, _ = _decode(data)
    return None if pic is None else _flat(pic)


class _Seen:
    __slots__ = ("life", "seq", "form", "digest", "grid", "flat", "sizes", "asked")

    def __init__(self, life, seq=0):
        self.life, self.seq, self.form, self.digest, self.grid, self.flat = life, seq, None, None, None, None
        self.asked = 0    # when the current picture was asked for (Frames.asks): an answer asked for earlier is older
        self.sizes = []   # (width, height) the current picture was answered at, oldest first


class Frames:
    """Each desk's last picture and change counter, for the current run of the desk."""

    def __init__(self, max_desks=MAX_DESKS):
        self.mu = threading.Lock()
        self.max_desks = max_desks
        self.last = OrderedDict()   # desk -> _Seen
        self.lives = itertools.count(1)
        self.asks = itertools.count(1)   # the order pictures were asked for in
        self.top = _first()         # the highest picture number handed out: a new run goes on above it

    def _seen(self, desk):
        seen = self.last.get(desk)
        if seen is None:
            # Above every number handed out before: a number of an ended run is never one of this run's pictures.
            seen = self.last[desk] = _Seen(next(self.lives), self.top)
            while len(self.last) > self.max_desks:
                self.last.popitem(last=False)
        return seen

    def life(self, desk):
        """A picture of a desk asked for now: the desk's current run and the order it was asked in. It is counted
        only if the desk is still in that run and no picture asked for after it has been counted."""
        with self.mu:
            return self._seen(desk).life, next(self.asks)

    def note(self, desk, shot, life=None):
        """Add ``frame`` to a picture answer ({content_b64, ...}) of a desk and return it.

        ``life`` is what ``life`` said when the picture was asked for; a picture that comes back after that run ended
        (the desk stopped, or stopped and started again), or after a picture asked for later, is returned as it is and
        not counted."""
        if not isinstance(shot, dict) or not isinstance(shot.get("content_b64"), str):
            return shot
        try:
            data = base64.b64decode(shot["content_b64"], validate=True)
        except (binascii.Error, ValueError):
            return shot
        pic, form = _decode(data)
        if pic is not None:
            digest, grid, flat = hashlib.sha256(pic.tobytes()).digest(), _grid(pic), _flat(pic)
        else:   # without Pillow: the bytes, and the size and format the answer gives
            digest, grid = hashlib.sha256(data).digest(), None
            form = (shot.get("format"), shot.get("width"), shot.get("height"))
            flat = None
        with self.mu:
            if life is None:
                seen, asked = self._seen(desk), next(self.asks)
            else:
                run, asked = life
                seen = self.last.get(desk)
                if seen is None or seen.life != run:
                    return shot
                if asked < seen.asked:
                    return shot    # older than the desk's current picture: it may show what the desk showed before
            seen.asked = asked
            self.last.move_to_end(desk)
            if seen.digest is None:
                changed = True
            elif digest == seen.digest:
                changed = False
            elif form == seen.form:
                changed = True     # encoded alike: other pixels are another picture
            elif flat is not None and seen.flat is not None and flat != seen.flat:
                changed = True     # blank turned into content or back: a thin bar is lost in the grid, not here
            elif grid is not None and seen.grid is not None:
                changed = max(abs(a - b) for a, b in zip(grid, seen.grid)) > CHANGE_TOLERANCE
            else:
                changed = None     # encoded otherwise, and no pixels to compare
            if changed is not False:   # another picture, or one that may be: a number names one picture
                seen.seq += 1
                self.top = max(self.top, seen.seq)
                seen.sizes = []
            seen.form, seen.digest, seen.grid, seen.flat = form, digest, grid, flat
            size = (shot.get("width"), shot.get("height"))
            if all(isinstance(n, int) and n > 0 for n in size):
                if size in seen.sizes:
                    seen.sizes.remove(size)
                seen.sizes = (seen.sizes + [size])[-MAX_SIZES:]
            seq = seen.seq
        frame = {"seq": seq}
        if changed is not None:
            frame["changed"] = changed
        if flat is not None:
            frame["blank"] = flat
        return dict(shot, frame=frame)

    def aimed(self, desk, seq, width=None, height=None):
        """The (width, height) of picture ``seq`` of a desk, for input aimed at it.

        Stale when the desk has shown another picture since, or none with that number in this run; ValueError when the
        size given is not one the picture was answered at, or it was answered at several and none is given."""
        with self.mu:
            seen = self.last.get(desk)
            # No picture of this run yet: a run starts above the numbers before it, so none of them is current.
            current = seen.seq if seen is not None and seen.digest is not None else 0
            sizes = list(seen.sizes) if seen is not None else []
        if current == 0 or seq > current:
            raise Stale("this desk has shown no picture %d: take a picture (screen) and aim at it" % seq)
        if seq != current:
            raise Stale("picture %d is out of date: the desk shows picture %d now; take a new one" % (seq, current))
        if width is not None or height is not None:
            if (width, height) not in sizes:
                raise ValueError("picture %d was not %s×%s: give its own width and height, or none" % (seq, width, height))
            return width, height
        if len(sizes) != 1:
            raise ValueError("picture %d was answered at several sizes: give the width and height of yours" % seq)
        return sizes[0]

    def forget(self, desk):
        """A desk that stops (or starts again) starts a new count, above the old one's; a picture of its old run is not counted."""
        with self.mu:
            self.last.pop(desk, None)

    def forget_all(self):
        with self.mu:
            self.last.clear()
