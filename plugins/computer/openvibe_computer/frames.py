"""What a desk's picture shows (plan item 170): a change counter, and whether it is one flat colour.

The live view of a desk is a still asked for about once a second (Run's session still, Computer's screen). A picture
with a width and a height is not yet a picture of anything: in the 12-13 checks the view loaded and stayed white. So
every picture of a desk (a browser desk, a display desk, a lent desktop) says, beside its pixels:

* ``seq``: how many different pictures this run of the desk has shown. It moves only when the picture changes, so a
  viewer can tell a fresh frame from the same one sent again, and it starts again with each run of the desk.
* ``changed``: whether this picture differs from the desk's last one (the first one of a run always has). Its pixels
  are compared, not its bytes: the same picture at another size, in another format or encoded at another JPEG quality
  is the same picture. At the same size and encoding, any other pixel is another picture; across encodings, the two
  are compared on a small grid of averages, past the encoding's noise, and a picture that turns blank or stops being
  blank (a white page that shows a thin loading bar) is always another picture. Without Pillow a picture at another size or in
  another format cannot be compared, so ``changed`` is left out and ``seq`` does not move.
* ``blank``: every pixel is the same colour (a white page, a black display). Only with Pillow; an answer without
  Pillow leaves it out rather than guessing.

It is bounded: one record per desk (a digest and a 64 x 40 thumbnail), at most ``MAX_DESKS`` desks, the oldest
forgotten first.
"""
from __future__ import annotations

import base64
import binascii
import hashlib
import io
import itertools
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
    __slots__ = ("life", "seq", "form", "digest", "grid", "flat")

    def __init__(self, life):
        self.life, self.seq, self.form, self.digest, self.grid, self.flat = life, 0, None, None, None, None


class Frames:
    """Each desk's last picture and change counter, for the current run of the desk."""

    def __init__(self, max_desks=MAX_DESKS):
        self.mu = threading.Lock()
        self.max_desks = max_desks
        self.last = OrderedDict()   # desk -> _Seen
        self.lives = itertools.count(1)

    def _seen(self, desk):
        seen = self.last.get(desk)
        if seen is None:
            seen = self.last[desk] = _Seen(next(self.lives))
            while len(self.last) > self.max_desks:
                self.last.popitem(last=False)
        return seen

    def life(self, desk):
        """The current run of a desk: a picture asked for now is counted only if the desk is still in that run."""
        with self.mu:
            return self._seen(desk).life

    def note(self, desk, shot, life=None):
        """Add ``frame`` to a picture answer ({content_b64, ...}) of a desk and return it.

        ``life`` is the desk's run when the picture was asked for (``life``); a picture that comes back after that run
        ended (the desk stopped, or stopped and started again) is returned as it is and not counted."""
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
                seen = self._seen(desk)
            else:
                seen = self.last.get(desk)
                if seen is None or seen.life != life:
                    return shot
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
            if changed:
                seen.seq += 1
            seen.form, seen.digest, seen.grid, seen.flat = form, digest, grid, flat
            seq = seen.seq
        frame = {"seq": seq}
        if changed is not None:
            frame["changed"] = changed
        if flat is not None:
            frame["blank"] = flat
        return dict(shot, frame=frame)

    def forget(self, desk):
        """A desk that stops (or starts again) starts its count again; a picture of its old run is not counted."""
        with self.mu:
            self.last.pop(desk, None)

    def forget_all(self):
        with self.mu:
            self.last.clear()
