"""What a desk's picture shows (plan item 170): a change counter, and whether it is one flat colour.

The live view of a desk is a still asked for about once a second (Run's session still, Computer's screen). A picture
with a width and a height is not yet a picture of anything: in the 12-13 checks the view loaded and stayed white. So
every picture of a desk says, beside its pixels:

* ``seq``: how many different pictures this desk has shown so far. It moves only when the picture changes, so a viewer
  can tell a fresh frame from the same one sent again.
* ``changed``: whether this picture differs from the desk's last one (the first one always has).
* ``blank``: every pixel is the same colour (a white page, a black display), within JPEG noise. Only with Pillow; an
  answer without Pillow leaves it out rather than guessing.

It is bounded: one digest per desk, at most ``MAX_DESKS`` desks, the oldest forgotten first.
"""
from __future__ import annotations

import base64
import binascii
import hashlib
import io
import threading
from collections import OrderedDict

MAX_DESKS = 32
# The largest spread of a colour channel that still counts as one colour: a flat picture's JPEG noise stays far below
# it, and one word of dark text on a white page is far above it.
BLANK_SPREAD = 16
# JPEG decodes at 1/2 to 1/8 of its size, no smaller than this: cheap at once a second, and a word still shows.
DRAFT = 160


def blank(data):
    """True when the picture is one flat colour, False when it shows something, None when it cannot tell."""
    try:
        from PIL import Image
    except ImportError:
        return None
    try:
        with Image.open(io.BytesIO(data)) as im:
            im.draft("RGB", (DRAFT, DRAFT))
            bands = im.convert("RGB").getextrema()
    except Exception:
        return None
    return all(hi - lo <= BLANK_SPREAD for lo, hi in bands)


class Frames:
    """Each desk's last picture digest and change counter."""

    def __init__(self, max_desks=MAX_DESKS):
        self.mu = threading.Lock()
        self.max_desks = max_desks
        self.last = OrderedDict()   # desk -> (digest, seq)

    def note(self, desk, shot):
        """Add ``frame`` to a picture answer ({content_b64, ...}) of a desk and return it."""
        if not isinstance(shot, dict) or not isinstance(shot.get("content_b64"), str):
            return shot
        try:
            data = base64.b64decode(shot["content_b64"], validate=True)
        except (binascii.Error, ValueError):
            return shot
        digest = hashlib.sha256(data).digest()
        with self.mu:
            prev, seq = self.last.pop(desk, (None, 0))
            changed = digest != prev
            if changed:
                seq += 1
            self.last[desk] = (digest, seq)
            while len(self.last) > self.max_desks:
                self.last.popitem(last=False)
        frame = {"seq": seq, "changed": changed}
        flat = blank(data)
        if flat is not None:
            frame["blank"] = flat
        return dict(shot, frame=frame)

    def forget(self, desk):
        """A stopped desk starts its count again."""
        with self.mu:
            self.last.pop(desk, None)
