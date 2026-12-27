"""What a desk's picture shows (plan item 170): a change counter, and whether it is one flat colour.

The live view of a desk is a still asked for about once a second (Run's session still, Computer's screen). A picture
with a width and a height is not yet a picture of anything: in the 12-13 checks the view loaded and stayed white. So
every picture of a desk (a browser desk, a display desk, a lent desktop) says, beside its pixels:

* ``seq``: the number of the picture. It moves (by one) only when the picture changes, so a viewer can tell a fresh
  frame from the same one sent again. A new run of a desk goes on above every number handed out before (by any desk,
  in this run of the Link), never from one again, and a run of the Link (or of this plugin) starts at a random number
  below 2**52, not at one: input aimed at a picture of an ended run, or of the Link before it restarted, can never
  match a picture of the next one.
* ``changed``: whether this picture differs from the desk's last one (the first one of a run always has). Its pixels
  are compared, not its bytes: the same picture at another size, in another format or encoded at another JPEG quality
  is the same picture. At the same size and encoding, any other pixel is another picture; across encodings, the two
  are compared on a small grid of averages, past the encoding's noise, unless the last picture at this encoding is
  still the desk's current one (two viewers at two widths asking in turn): then that one is compared exactly. A picture
  that turns blank or stops being blank (a white page that shows a thin loading bar) is another picture unless the blank one is smaller and what the other
  shows is lost when shrunk and encoded as it was (a faint line or a dot): then it is the same picture, so the same page
  asked at two widths is not fresh at every look; when that cannot be told, ``changed`` is left out and ``seq`` stays.
  Without Pillow a picture at another size or in another format cannot be compared either.
* ``blank``: every pixel is the same colour (a white page, a black display). Only with Pillow; an answer without
  Pillow leaves it out rather than guessing.
* A picture that comes back after a picture of the desk asked for later was admitted (two looks at once), or after its
  run ended, carries no ``frame``: it is not newer than the one already counted.

It is bounded: one record per desk (a digest, a 64 x 40 thumbnail, the sizes its current picture was handed out at
and, for a picture that shows something, its encoded bytes when they are no more than ``KEEP_BYTES``), at most
``MAX_DESKS`` desks, the oldest forgotten first.

Input aimed at a picture (``aimed``): a click on a desk may name the ``seq`` of the picture it was aimed at. Its point
is then mapped with that picture's own size, never a size the agent guessed, and it is refused when the desk has shown
another picture since (or none in this run): a point on an old picture lands on whatever is there now. When a picture
could not be compared (``changed`` left out, ``seq`` stays), the sizes handed out under that number before it may have
shown another picture: input aimed at one of them is refused as out of date, and one without its size must give it.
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
# A picture that shows something beside a smaller one of one colour (another max_width, PNG or JPEG): a thin line or a
# dot seen in the larger one may be lost when it is shrunk and encoded, so the larger one is shrunk and encoded as the
# smaller one was. Lost there (a spread of BLANK_SPREAD or less), it is the same picture; more than VISIBLE_SPREAD left
# (a light grey loading bar leaves 12 to 14), it is another one; in between it cannot tell, as the larger one's own
# JPEG noise is in what is left (the same faint line or dot left up to 9 across PNG and JPEG at 320 to 1280 px, quality
# 45 to 75). For this the last picture that shows something is kept encoded when it is no more than KEEP_BYTES (a page
# with only a thin line or dot encodes far smaller); a larger one is not kept, and then it cannot tell either.
VISIBLE_SPREAD = 10
KEEP_BYTES = 64 * 1024
# Two viewers at two widths ask in turn, so the desk's last picture is often at the other encoding, and the grid misses a
# small change there (a character typed in a terminal). So the last picture at each of the latest FORMS encodings is
# remembered (its digest and the count it was seen at): one at this encoding seen since the count last moved is the
# same picture exactly when its pixels are the same.
FORMS = 4
_SAMPLING = {(1, 1, 1, 1, 1, 1): 0, (2, 1, 1, 1, 1, 1): 1, (2, 2, 1, 1, 1, 1): 2}   # JPEG chroma layout -> Pillow's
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


def _spread(pic):
    return max(hi - lo for lo, hi in pic.getextrema())


def _flat(pic):
    return _spread(pic) <= BLANK_SPREAD


def _shows_as(pic, form):
    """How much ``pic`` still shows (its spread) once shrunk to the size of a picture encoded as ``form`` and encoded
    the same way (a JPEG with its quantization tables and chroma layout; a PNG as it is)."""
    from PIL import Image
    fmt, size, layer, tables = form
    if pic.size != size:
        pic = pic.resize(size, Image.BICUBIC)   # as the plugin shrinks a screen
    if fmt == "JPEG" and tables:
        sampling = _SAMPLING.get(tuple(x for c in layer[:3] for x in c[1:3]), -1) if len(layer) >= 3 else -1
        buf = io.BytesIO()
        pic.save(buf, "JPEG", qtables=[list(v) for _, v in tables], **({"subsampling": sampling} if sampling >= 0 else {}))
        buf.seek(0)
        with Image.open(buf) as im:
            pic = im.convert("RGB")
    return _spread(pic)


def _grid(pic):
    from PIL import Image
    return pic.resize(GRID, Image.BOX).tobytes()


def blank(data):
    """True when the picture is one flat colour, False when it shows something, None when it cannot tell."""
    pic, _ = _decode(data)
    return None if pic is None else _flat(pic)


class _Seen:
    __slots__ = ("life", "seq", "form", "digest", "grid", "flat", "data", "asked", "forms", "sizes", "doubt", "lost")

    def __init__(self, life, seq=0):
        self.life, self.seq, self.form, self.digest, self.grid, self.flat = life, seq, None, None, None, None
        self.sizes = []               # (width, height) the current picture was answered at, oldest first
        self.doubt = set()            # sizes handed out under an uncertain seq; None if too many to keep
        self.lost = False             # a size handed out under this seq fell out of ``sizes`` (more than MAX_SIZES)
        self.data = None              # the last picture's bytes, when it shows something and is small (see KEEP_BYTES)
        self.asked = 0                # latest admitted request in this run
        self.forms = OrderedDict()    # encoding -> (digest, seq) of the last picture at it (at most FORMS)


class Frames:
    """Each desk's last picture and change counter, for the current run of the desk."""

    def __init__(self, max_desks=MAX_DESKS):
        self.mu = threading.Lock()
        self.max_desks = max_desks
        self.last = OrderedDict()   # desk -> _Seen
        self.lives = itertools.count(1)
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
        """A picture of a desk is asked for: its ticket in the current run. Only the newest
        admitted ticket can still count a picture."""
        with self.mu:
            seen = self._seen(desk)
            seen.asked += 1
            return seen.life, seen.asked

    def wanted(self, desk, ticket):
        """The newest admitted request in this run; a check never creates a desk."""
        with self.mu:
            seen = self.last.get(desk)
            return seen is not None and ticket == (seen.life, seen.asked)

    def withdraw(self, desk, ticket):
        """A look admitted by ``life`` that never started: the one admitted before it is the newest again."""
        with self.mu:
            seen = self.last.get(desk)
            if seen is not None and ticket == (seen.life, seen.asked):
                seen.asked -= 1

    def note(self, desk, shot, life=None):
        """Add ``frame`` to a picture answer ({content_b64, ...}) of a desk and return it.

        ``life`` is the picture's ticket from ``life`` when it was asked for. A picture that comes back after its run
        ended (the desk stopped, or stopped and started again), or after a newer look was admitted, is returned as it
        is and not counted: it is not a newer picture."""
        if not isinstance(shot, dict) or not isinstance(shot.get("content_b64"), str):
            return shot
        # A desk may also be retired or another look admitted during decoding.
        if life is not None and not self.wanted(desk, life):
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
                run, turn = life
                seen = self.last.get(desk)
                if seen is None or seen.life != run or turn != seen.asked:
                    return shot
            self.last.move_to_end(desk)
            if seen.digest is None:
                changed = True
            elif digest == seen.digest:
                changed = False
            elif form == seen.form:
                changed = True     # encoded alike: other pixels are another picture
            elif seen.forms.get(form, (None, None))[1] == seen.seq:
                # The last picture at this encoding is the desk's current one (the count has not moved since): compare
                # it exactly, not on the grid, which misses a small change.
                changed = seen.forms[form][0] != digest
            elif grid is not None and seen.grid is not None:
                changed = max(abs(a - b) for a, b in zip(grid, seen.grid)) > CHANGE_TOLERANCE
                if not changed and flat != seen.flat:
                    # Blank turned into content or back, which the grid may miss (a thin loading bar).
                    changed = self._turned(pic, form, flat, seen)
            else:
                changed = None     # encoded otherwise, and no pixels to compare
            size = (shot.get("width"), shot.get("height"))
            size = size if all(type(n) is int and n > 0 for n in size) else None
            if changed:
                seen.seq += 1
                self.top = max(self.top, seen.seq)
                seen.sizes, seen.doubt, seen.lost = [], set(), False
            elif changed is None:
                # It may be another picture under the same number: what was handed out before it may not be this.
                if seen.lost:
                    # A size handed out under this seq is no longer listed, so it cannot be refused
                    # by name: refuse every size until a known change.
                    seen.doubt = None
                if seen.doubt is not None:
                    seen.doubt.update(seen.sizes)
                    if len(seen.doubt) > MAX_SIZES:
                        # Many incomparable sizes under one seq: reject every
                        # size until a known change instead of storing them all.
                        seen.doubt = None
                seen.sizes = []
            if size is not None:
                if size in seen.sizes:
                    seen.sizes.remove(size)
                seen.sizes = seen.sizes + [size]
                if len(seen.sizes) > MAX_SIZES:
                    seen.sizes, seen.lost = seen.sizes[-MAX_SIZES:], True
            seen.form, seen.digest, seen.grid, seen.flat = form, digest, grid, flat
            seen.data = data if flat is False and len(data) <= KEEP_BYTES else None
            seen.forms.pop(form, None)
            seen.forms[form] = (digest, seen.seq)
            while len(seen.forms) > FORMS:
                seen.forms.popitem(last=False)
            seq = seen.seq
        frame = {"seq": seq}
        if changed is not None:
            frame["changed"] = changed
        if flat is not None:
            frame["blank"] = flat
        return dict(shot, frame=frame)

    @staticmethod
    def _turned(pic, form, flat, seen):
        """One picture is one colour and the other shows something, at other encodings: is it another picture? Yes when
        the one-colour picture is at least as wide (it would have shown it) or what the other shows is clearly still
        there shrunk and encoded as the one-colour picture was; no when it is lost there (a thin line or a dot), so the
        same page asked at two widths does not count again at every look; None when it cannot tell (see VISIBLE_SPREAD)
        or the other picture was not kept."""
        if flat:
            plain, shows = form, seen.form
            other, _ = _decode(seen.data) if seen.data is not None else (None, None)
        else:
            plain, shows, other = seen.form, form, pic
        if plain[1][0] >= shows[1][0]:
            return True
        if other is None:
            return None
        left = _shows_as(other, plain)
        if left > VISIBLE_SPREAD:
            return True
        return False if left <= BLANK_SPREAD else None

    def aimed(self, desk, seq, width=None, height=None):
        """The (width, height) of picture ``seq`` of a desk, for input aimed at it.

        Stale when the desk has shown another picture since, or none with that number in this run, or the size given
        was handed out under that number before a picture that could not be compared; ValueError when the size given is
        not one the picture was answered at, or it was answered at several and none is given."""
        with self.mu:
            seen = self.last.get(desk)
            # No picture of this run yet: a run starts above the numbers before it, so none of them is current.
            current = seen.seq if seen is not None and seen.digest is not None else 0
            sizes = list(seen.sizes) if seen is not None else []
            doubt = None if seen is None or seen.doubt is None else set(seen.doubt)
        if current == 0 or seq > current:
            raise Stale("this desk has shown no picture %d: take a picture (screen) and aim at it" % seq)
        if seq != current:
            raise Stale("picture %d is out of date: the desk shows picture %d now; take a new one" % (seq, current))
        if doubt is None:
            raise Stale("picture %d may be out of date at every size: take a new one" % seq)
        if width is not None or height is not None:
            if (width, height) in doubt:
                raise Stale("picture %d at %s×%s may be out of date: take a new one" % (seq, width, height))
            if (width, height) not in sizes:
                raise ValueError("picture %d was not %s×%s: give its own width and height, or none" % (seq, width, height))
            return width, height
        if len(sizes) != 1 or doubt:
            raise ValueError("picture %d was answered at several sizes: give the width and height of yours" % seq)
        return sizes[0]

    def forget(self, desk):
        """A desk that stops (or starts again) starts a new count, above the old one's; a picture of its old run is not
        counted."""
        with self.mu:
            self.last.pop(desk, None)

    def forget_all(self):
        with self.mu:
            self.last.clear()
