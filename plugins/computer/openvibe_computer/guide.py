"""Guide a person's takeover to one field (plan item 24): the browser's ``guide``, ``guide_check`` and ``guide_end``.

When an agent hands its person one step on its browser (an image to upload, a field to fill), ``guide`` outlines the
exact field on the page and says why, in the agent's own words. The outline is a ring drawn just outside the field and
the words sit above or below it, kept on the screen, so nothing inside the field is covered; neither takes a click
(``pointer-events: none``). A file field that the page hides behind its own button is outlined at that button (its
label, or the one visible element that holds that file field and no other field), the place the person actually clicks;
every frame and every check asks again that the place still leads to that field (a label the page points elsewhere does
not), finds it again or ends the guide. A place found again is held to the start's click check: one that another
control covers (or that is off the screen) is not taken, and the guide ends.
A field the person cannot see (hidden, see-through, off the page or covered) is refused, not outlined somewhere else.

Everything runs in the guide's own isolated world: the page's scripts share the page but not the guide's state, so they
can neither read the agent's words nor change what the check reports. The words sit in a closed shadow root.

``guide_check`` answers how far the person got, and the words on the page change with it:

* ``waiting``    the field is there and still empty;
* ``checking``   a picture is still being read, the person is still changing it, or the page is busy: ask again;
* ``ready``      an image is in the outlined slot and fits the asked crop (or, when no picture is asked for, a
  non-image field has something in it, a box to tick is ticked); a field that shows no picture is never ready for a
  picture asked;
* ``wrong_crop`` an image is in the slot but its shape or size is not the one asked for;
* ``not_image``  the slot holds a file that is not an image;
* ``unreadable`` the slot holds an image file that cannot be opened here, so its size cannot be checked;
* ``other_slot`` another file field on the page took (or swapped) a file since the guide began while the outlined
  slot is empty or still holds the file it held then;
* ``gone``       the field (or the guide) is no longer on the page: the page changed; the outline is taken away. So
  too when the page turns the outlined field into a password or one-time-code field (or puts one under it) after the
  guide began: the outline is taken away before anything about the field is read. And so when the page turns the field
  (or the label or button the person would press) off after the guide began, as a field turned off at the start is
  refused: no ring is left on a field the person cannot use.

An answer is only shown for the file it was read from: a check that a newer check or a newer file overtook is read again.
It stays only while the slot holds what it is about: another file, the field cleared, a box unticked or another
file slot changed puts the agent's own words back until the next check.

``guide_end`` takes the outline away. The check reads facts, never content: whether a file is there, whether it is an
image and its pixel size; never its name, its bytes or a typed value. Password and one-time-code fields are refused,
also by their label or by what holds them, in a shadow root (closed ones too) or a frame included; so is anything that
holds a frame from another site, which cannot be looked into: sign-ins and challenges are not guided here. That holds
for the whole guide, not only its start: a field the page turns into one later (or puts one under) ends the guide
before any check reads it. A guide the page held past the wait is answered busy and never drawn later.
"""

import re
from fractions import Fraction

MAX_WHY = 160
ASPECT_TOLERANCE = Fraction(2, 100)   # 2 %, the boundary included: a crop tool's rounding, not a different shape
DECODE_S = 3.0      # reading one picture's size; the check reads at most three files in a row (the browser waits 15 s)
STATES = ("waiting", "checking", "ready", "wrong_crop", "not_image", "unreadable", "other_slot", "gone")

# The words' colours (background, text) by state; each pair is at least 4.5:1 (WCAG AA for 15 px text). The ring has a
# dark edge so it shows on a light page as well as a dark one.
COLOURS = {"waiting": ("#ff8a00", "#1a1a1a"), "ready": ("#157f3f", "#ffffff"), "wrong": ("#c5221f", "#ffffff")}
EDGE = "#1a1a1a"

_ASPECT = re.compile(r"^([1-9][0-9]{0,2}):([1-9][0-9]{0,2})$")
_CONTROL = re.compile(r"[\x00-\x1f\x7f]")


class GuideError(ValueError):
    """A guide request that cannot be shown; the message says why, in words the agent is given."""


def clean_why(why):
    """The one sentence shown next to the field: required, plain, at most MAX_WHY characters."""
    if not isinstance(why, str):
        raise GuideError("why is the one sentence the person sees next to the field")
    text = " ".join(_CONTROL.sub(" ", why).split())
    if not text or len(text) > MAX_WHY:
        raise GuideError("why is one sentence of at most %d characters" % MAX_WHY)
    return text


def clean_expect(expect):
    """What the slot should end up holding: None, or {image: true, aspect?: "W:H", min_width?, min_height?}."""
    if expect is None:
        return None
    if not isinstance(expect, dict) or set(expect) - {"image", "aspect", "min_width", "min_height"}:
        raise GuideError("expect has image, aspect, min_width and min_height only")
    out = {"image": expect.get("image", True) is True}
    if "image" in expect and not isinstance(expect["image"], bool):
        raise GuideError("expect.image is true or false")
    if "aspect" in expect:
        m = _ASPECT.match(expect["aspect"]) if isinstance(expect["aspect"], str) else None
        if not m:
            raise GuideError('expect.aspect is a shape such as "1:1" or "16:9"')
        out["aspect"] = (int(m.group(1)), int(m.group(2)))
    for key in ("min_width", "min_height"):
        if key in expect:
            v = expect[key]
            if not isinstance(v, int) or isinstance(v, bool) or not 1 <= v <= 20000:
                raise GuideError("expect.%s is a whole number of pixels from 1 to 20000" % key)
            out[key] = v
    if not out["image"] and len(out) > 1:
        raise GuideError("a shape or a size is for an image slot: leave expect.image true")
    return out


def _shape(aspect):
    w, h = aspect
    if w == h:
        return "square (%d:%d)" % (w, h)
    return "%d:%d, %s" % (w, h, "wide" if w > h else "tall")


_SIGN_IN_AUTOCOMPLETE = re.compile(r"current-password|new-password|one-time-code")
FRAMES = frozenset({"IFRAME", "FRAME", "FENCEDFRAME"})


def holds_sign_in(node):
    """What the named element holds, from its DevTools tree (DOM.describeNode, depth -1, pierce): "sign-in field" when it
    or anything under it is a password or one-time-code field, in a shadow root (closed ones too) or a frame included;
    "other-site frame" when it holds a frame this browser cannot look into (it may hold one); else "". The page's own
    scripts see neither a closed shadow root nor another site's frame, so this is read from the browser's tree."""
    stack = [node] if isinstance(node, dict) else []
    while stack:
        n = stack.pop()
        if not isinstance(n, dict):
            continue
        if n.get("nodeType") == 1:
            attrs = n.get("attributes") or []
            pairs = {str(k).lower(): str(v).lower() for k, v in zip(attrs[0::2], attrs[1::2])}
            if pairs.get("type") == "password" or _SIGN_IN_AUTOCOMPLETE.search(pairs.get("autocomplete", "")):
                return "sign-in field"
            if str(n.get("nodeName", "")).upper() in FRAMES or n.get("frameId"):
                inner = n.get("contentDocument")
                src = pairs.get("src", "").strip()
                if not isinstance(inner, dict) or (src and src != "about:blank"
                                                   and inner.get("documentURL", "about:blank") in ("", "about:blank")):
                    return "other-site frame"   # another site's, or one still on its first blank page: not known yet
        for key in ("children", "shadowRoots"):
            stack.extend(n.get(key) or [])
        if isinstance(n.get("contentDocument"), dict):
            stack.append(n["contentDocument"])
    return ""


def fits_aspect(width, height, aspect):
    """Is width × height the asked shape, within ASPECT_TOLERANCE? Exact fractions: the boundary itself fits."""
    aw, ah = aspect
    return abs(Fraction(width * ah, height * aw) - 1) <= ASPECT_TOLERANCE


def _pixels(v):
    return v if isinstance(v, int) and not isinstance(v, bool) and v > 0 else 0


GONE = "The page changed: the field is not there any more."
SIGN_IN = "The page made this a sign-in or code field: that is not guided here, so the outline is gone."
CHECKING = "Still reading this picture. A moment."
OFF = "The page turned this field off: it cannot be used now, so the outline is gone."


def verdict(seen, expect):
    """The state and the words for the person, from what the page reported (the guide's check) and what was asked."""
    if isinstance(seen, dict) and seen.get("sign_in"):
        return {"state": "gone", "say": SIGN_IN}
    if isinstance(seen, dict) and seen.get("off"):
        return {"state": "gone", "say": OFF}
    if not isinstance(seen, dict) or not seen.get("found"):
        return {"state": "gone", "say": GONE}
    if seen.get("changing") or seen.get("slow"):
        return {"state": "checking", "say": CHECKING}
    if seen.get("kind") == "file" and seen.get("others_changed") and not (seen.get("has_file") and seen.get("own_changed")):
        # Another slot took a new file while this one is empty or still holds what it held when the guide began: the
        # person's file went to the wrong slot, whatever this one already held.
        return {"state": "other_slot", "say": "That file went into a different slot. Use the outlined one."}
    if seen.get("kind") == "file" or seen.get("kind") == "img":
        if not seen.get("has_file"):
            return {"state": "waiting", "say": None}
        if expect is not None and not expect["image"]:
            return {"state": "ready", "say": "This looks right. Hand it back when you are done."}
        if not seen.get("is_image"):
            return {"state": "not_image", "say": "That file is not a picture. Choose an image."}
        w, h = _pixels(seen.get("width")), _pixels(seen.get("height"))
        if not w or not h:
            # An image file the browser cannot open: neither its size nor that the site can use it is known.
            return {"state": "unreadable", "say": "This picture cannot be opened here. Save it as JPEG or PNG and choose it again."}
        want = expect or {}
        if want.get("aspect") and not fits_aspect(w, h, want["aspect"]):
            return {"state": "wrong_crop", "width": w, "height": h,
                    "say": "This picture is %d × %d. This slot wants %s: crop it to that." % (w, h, _shape(want["aspect"]))}
        if (want.get("min_width") and w < want["min_width"]) or (want.get("min_height") and h < want["min_height"]):
            return {"state": "wrong_crop", "width": w, "height": h,
                    "say": "This picture is %d × %d, smaller than %d × %d. Choose a larger one."
                           % (w, h, want.get("min_width") or w, want.get("min_height") or h)}
        return {"state": "ready", "width": w, "height": h, "say": "This picture fits. Hand it back when you are done."}
    if expect is not None and expect["image"]:
        # A picture was asked for and this slot shows none (a text field, a box to tick, a slot whose picture the page
        # took away): what is typed or ticked there is not the upload, so it is never handed back as done.
        return {"state": "waiting", "say": None}
    if seen.get("has_value"):
        return {"state": "ready", "say": "This looks filled in. Hand it back when you are done."}
    return {"state": "waiting", "say": None}


def contrast(a, b):
    """WCAG contrast ratio of two #rrggbb colours."""
    def lum(c):
        def ch(x):
            x /= 255
            return x / 12.92 if x <= 0.04045 else ((x + 0.055) / 1.055) ** 2.4
        r, g, b_ = (int(c[i:i + 2], 16) for i in (1, 3, 5))
        return 0.2126 * ch(r) + 0.7152 * ch(g) + 0.0722 * ch(b_)
    hi, lo = sorted((lum(a), lum(b)), reverse=True)
    return (hi + 0.05) / (lo + 0.05)


STYLE = (
    ".ring{position:fixed;box-sizing:border-box;border:3px solid %(wait_bg)s;border-radius:6px;box-shadow:0 0 0 2px %(edge)s;"
    "pointer-events:none}"
    ".say{position:fixed;box-sizing:border-box;max-width:min(360px,calc(100vw - 16px));padding:8px 12px;border-radius:8px;"
    "background:%(wait_bg)s;color:%(wait_fg)s;font:600 15px/1.35 system-ui,sans-serif;overflow-wrap:anywhere;"
    "box-shadow:0 0 0 2px %(edge)s,0 2px 8px rgba(0,0,0,.35);pointer-events:none}"
    ".ready .ring{border-color:%(ready_bg)s}.ready .say{background:%(ready_bg)s;color:%(ready_fg)s}"
    ".wrong .ring{border-color:%(wrong_bg)s}.wrong .say{background:%(wrong_bg)s;color:%(wrong_fg)s}"
) % {"edge": EDGE, "wait_bg": COLOURS["waiting"][0], "wait_fg": COLOURS["waiting"][1], "ready_bg": COLOURS["ready"][0],
     "ready_fg": COLOURS["ready"][1], "wrong_bg": COLOURS["wrong"][0], "wrong_fg": COLOURS["wrong"][1]}


# Show, in the guide's own isolated world, on the very element whose browser tree was checked for a sign-in
# (GUIDE_FIND_JS's handle, called with Runtime.callFunctionOn): a page that rerendered since, so that the selector names
# another element now (or that one left the page), is refused, never outlined in its place. Refuse sign-in fields and
# fields the person cannot see, outline the place the person uses and keep it in place. Only once the new field is accepted does it replace an
# earlier guide (a refused one leaves the earlier guide as it was). The baseline of the page's file fields (the very
# files they hold) lets a check say a file went into, or replaced one in, the wrong slot. Answers a reason or "".
GUIDE_SHOW_JS = r"""function (field, selector, why, style, deadline) {
  // Run only while the one who asked still waits: a show the page held past it was answered "busy", so it draws nothing.
  if (Date.now() > deadline) return 'late';
  const doc = document, html = doc.documentElement;
  const view = () => ({ w: html.clientWidth || innerWidth, h: html.clientHeight || innerHeight });
  const shown = (el) => {
    if (!el || !el.isConnected) return false;
    const r = el.getBoundingClientRect();
    if (!(r.width > 0 && r.height > 0)) return false;
    return !el.checkVisibility || el.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true });
  };
  const fieldsIn = (p) => Array.from(p.querySelectorAll('input,select,textarea,[contenteditable]')).filter((c) =>
    (c.getAttribute('type') || '').toLowerCase() !== 'hidden' && (c.getAttribute('contenteditable') || '').toLowerCase() !== 'false');
  // Does this place take the person to this field: the field itself, a label that controls it, or the one shown element
  // that holds it and no other field (placeOf's button)? A press inside a label goes to that label's own control, so a
  // place inside a label for another field (or for none), or one that holds such a label, does not lead here: a label
  // that wraps this field but whose for names another one (for="cover") opens that other picker. Asked of every place
  // placeOf offers, at the start and when it is found again, and again at every frame and every check.
  const leadsTo = (t) => {
    if (!t || !t.isConnected) return false;
    if (t === field) return true;
    const around = t.closest('label');
    if (around && around.control !== field) return false;
    if (around === t) return true;
    if (!t.contains(field)) return false;
    const inside = fieldsIn(t);
    return inside.length === 1 && inside[0] === field && Array.from(t.querySelectorAll('label')).every((l) =>
      l.control === field || (l.control === null && !l.contains(field)));
  };
  const placeOf = (field) => {
    if (shown(field)) return field;
    const isFile = field.tagName.toLowerCase() === 'input' && (field.getAttribute('type') || '').toLowerCase() === 'file';
    if (!isFile) return null;   // a hidden text field is not outlined at whatever holds it
    const label = field.labels && Array.from(field.labels).find((l) => shown(l) && leadsTo(l));
    if (label) return label;
    for (let p = field.parentElement; p && p !== doc.body && p !== html; p = p.parentElement) {
      const inside = fieldsIn(p);
      if (inside.length !== 1 || inside[0] !== field) return null;   // holds another field too: not this slot's own button
      if (shown(p)) return leadsTo(p) ? p : null;   // what holds it holds that label too: no place further out leads here
    }
    return null;
  };
  // A person reaches it when the pointer reaches the middle of any of its boxes (the browser's click check, PICK_JS and
  // STATE_JS, decides the same way): a label that wraps onto a second line has two boxes, and the middle of both
  // together is often the plain words between them.
  const reachable = (el, field) => {
    const v = view();
    for (const r of Array.from(el.getClientRects()).slice(0, 16).concat([el.getBoundingClientRect()])) {
      if (!(r.right > 0 && r.bottom > 0 && r.left < v.w && r.top < v.h)) continue;
      const hit = doc.elementFromPoint((Math.max(0, r.left) + Math.min(v.w, r.right)) / 2, (Math.max(0, r.top) + Math.min(v.h, r.bottom)) / 2);
      if (!hit) continue;
      if (hit === field || el.contains(hit)) return true;
      const label = hit.closest('label');
      if (label && label.control === field) return true;
    }
    return false;
  };
  // Turned off, as the browser's click and fill refuse it: disabled (a disabled fieldset too), inert or aria-disabled.
  const off = (el) => !!el && (el.matches(':disabled') || !!el.closest('[inert]') || !!el.closest('[aria-disabled="true"]'));
  const old = window.__ovGuide;
  const refuse = (reason) => { if (old && old.target.isConnected) old.target.scrollIntoView({ block: 'center', inline: 'nearest', behavior: 'instant' }); return reason; };
  let all; try { all = doc.querySelectorAll(selector); } catch (e) { return 'bad selector'; }
  // Only the element that was checked: another one in its place since is not known to be clean.
  if (!field || !field.isConnected || all.length !== 1 || all[0] !== field) return refuse('page changed');
  const type = (field.getAttribute('type') || '').toLowerCase();
  const signIn = (el) => !!el && el.nodeType === 1 && ((el.getAttribute('type') || '').toLowerCase() === 'password'
    || /current-password|new-password|one-time-code/.test((el.getAttribute('autocomplete') || '').toLowerCase()));
  // A sign-in field is refused however it is named: itself, its label, or anything that holds one (its form). The page
  // can make it one later (a reused input): every frame and every check asks again, and the guide ends at once.
  const holdsSignIn = () => signIn(field) || (field.tagName.toLowerCase() === 'label' && signIn(field.control))
      || Array.from(field.querySelectorAll('[type],[autocomplete]')).some(signIn);
  if (holdsSignIn()) return 'sign-in field';
  if (type === 'hidden') return 'hidden field';
  if (off(field)) return 'disabled field';
  let target = placeOf(field);
  if (!target) return 'hidden field';
  if (off(target)) return 'disabled field';   // the label or button the person would use for a file slot
  target.scrollIntoView({ block: 'center', inline: 'nearest', behavior: 'instant' });
  if (!reachable(target, field)) {
    const r = target.getBoundingClientRect(), v = view();
    return refuse(r.right > 0 && r.bottom > 0 && r.left < v.w && r.top < v.h ? 'covered field' : 'hidden field');
  }
  if (old) old.stop();
  delete window.__ovGuideSignIn;
  delete window.__ovGuideOff;
  const files = Array.from(doc.querySelectorAll('input[type=file]'));
  const base = new Map(files.map((f) => [f, Array.from(f.files || [])]));
  const host = doc.createElement('div');
  host.setAttribute('data-ov-guide', '');
  host.style.cssText = 'all:initial !important;display:block !important;position:fixed !important;inset:0 !important;'
    + 'pointer-events:none !important;z-index:2147483647 !important;visibility:visible !important;opacity:1 !important';
  const root = host.attachShadow({ mode: 'closed' });
  const css = doc.createElement('style'); css.textContent = style;
  const box = doc.createElement('div'); box.className = 'box';
  const ring = doc.createElement('div'); ring.className = 'ring';
  const say = doc.createElement('div'); say.className = 'say'; say.setAttribute('role', 'status'); say.setAttribute('aria-live', 'polite');
  say.textContent = why;
  box.append(ring, say); root.append(css, box);
  (doc.body || html).appendChild(host);
  let live = true, turnedOff = false;
  const g = { field, target, base, why, seq: 0, checked: null, stamp: null, said: null, box, ring, words: say };
  g.stop = () => { live = false; host.remove(); if (window.__ovGuide === g) delete window.__ovGuide; };
  // Became a sign-in field: the outline goes, and the next check says so without reading anything of the field.
  const signedIn = () => { if (!holdsSignIn()) return false; if (window.__ovGuide === g) window.__ovGuideSignIn = true; g.stop(); return true; };
  // The page turned the field, or the place the person would press, off since the guide began: the guide ends, as such
  // a field is refused at the start, and the next check says so.
  const turnOff = () => { turnedOff = true; if (window.__ovGuide === g) window.__ovGuideOff = true; g.stop(); return false; };
  // The place found again when it no longer leads to the field (leadsTo); false, and the guide ended, when there is none,
  // when a press there would not reach the field (another control over it, or it is off the screen: the start's own
  // reachable check, never skipped for a place found later), or the field (or that place) is turned off. Every frame
  // asks, and so does every check: a tab that draws no frames still never keeps a ring on another slot or on a field the
  // person cannot use.
  const replaced = () => {
    if (off(field)) return turnOff();
    if (leadsTo(g.target)) return off(g.target) ? turnOff() : true;
    const t = placeOf(field);
    if (!t) { g.stop(); return false; }
    if (off(t)) return turnOff();
    if (!reachable(t, field)) { g.stop(); return false; }   // a press there opens what covers it, not this slot
    g.target = t;
    return true;
  };
  const lost = () => (turnedOff ? { found: false, off: true } : { found: false });
  const place = () => {
    if (!live) return;
    if (!field.isConnected) { g.stop(); return; }                     // the page took the field away: so goes the guide
    if (signedIn()) return;
    // The place must still lead to this field: a label the page pointed at another field since (for="avatar" made
    // for="cover"), or a button that now holds another field too, would send the person to the wrong slot. The place is
    // found again; with none the guide ends, as when its label leaves the page, and the next check says the page changed.
    if (!replaced()) return;
    // The person changed the slot (or another file slot) since the words were shown: they are about what is no longer
    // there, so the agent's own words come back, before the next paint, until a check answers for what it holds now.
    if (g.said && !same(stamp(), g.said)) { g.said = null; box.className = 'box'; say.textContent = why; }
    if (!host.isConnected) (doc.body || html).appendChild(host);
    if (!shown(g.target)) { box.style.display = 'none'; requestAnimationFrame(place); return; }   // never a ring on nothing
    box.style.display = '';
    const r = g.target.getBoundingClientRect(), gap = 3, v = view();
    ring.style.left = (r.left - gap - 3) + 'px'; ring.style.top = (r.top - gap - 3) + 'px';
    ring.style.width = (r.width + 2 * (gap + 3)) + 'px'; ring.style.height = (r.height + 2 * (gap + 3)) + 'px';
    const h = say.offsetHeight, w = say.offsetWidth;
    const above = r.top - 12 - h, below = r.bottom + 12;
    const top = above >= 4 ? above : (below + h <= v.h - 4 ? below : (r.top > v.h - r.bottom ? above : below));
    say.style.top = Math.max(4, Math.min(top, v.h - h - 4)) + 'px';     // on the screen, even beside a tall field
    say.style.left = Math.max(8, Math.min(r.left, v.w - w - 8)) + 'px';
    requestAnimationFrame(place);
  };
  const isFile = field.tagName.toLowerCase() === 'input' && type === 'file';
  const slotImg = () => (field.tagName.toLowerCase() === 'img' ? field : field.querySelector('img'));
  const current = () => {   // what the slot holds now, by identity: a check's answer is shown only for it
    if (isFile) return (field.files && field.files[0]) || null;
    const img = slotImg();
    return img ? (img.currentSrc || img.src || null) : null;
  };
  const fresh = (o) => Array.from(o.files || []).some((x) => !(base.get(o) || []).includes(x));
  const othersFresh = () => Array.from(doc.querySelectorAll('input[type=file]')).filter((o) => o !== field && fresh(o)).length;
  const size = (file, ms) => new Promise((done) => {
    const timer = setTimeout(() => done({ slow: true }), ms);
    createImageBitmap(file).then((b) => { const s = { width: b.width, height: b.height }; b.close(); clearTimeout(timer); done(s); },
                                 () => { clearTimeout(timer); done({ width: 0, height: 0 }); });
  });
  // Whether a field that holds no file or picture has the person's step in it (a box ticked, something typed).
  const filled = () => {
    if (field.tagName.toLowerCase() === 'input' && (type === 'checkbox' || type === 'radio')) return field.checked;
    if (field.tagName.toLowerCase() === 'input' && /^(submit|button|reset|image)$/.test(type)) return false;
    const value = 'value' in field ? String(field.value || '') : (field.isContentEditable ? field.textContent || '' : '');
    return value.trim().length > 0;
  };
  // What an answer is about: the slot's own file and the other slots' new ones, the picture it shows, or whether it is
  // filled in. Facts only, compared by identity, never read out.
  const stamp = () => {
    if (isFile) return [current(), othersFresh()];
    const img = slotImg();
    return img ? [current(), img.complete, img.naturalWidth, img.naturalHeight] : [filled()];
  };
  const same = (a, b) => a.length === b.length && a.every((x, i) => x === b[i]);
  // Facts about the outlined field, never its content. An image's size comes from the file itself (a file field) or
  // from the picture the page shows in the slot (an <img>, or the slot's own <img> after the page's crop tool).
  const read = async (ms) => {
    const seq = ++g.seq;
    if (!live || !field.isConnected) { g.stop(); return { found: false }; }
    if (signedIn()) return { found: false, sign_in: true };
    if (!replaced()) return lost();
    if (isFile) {
      for (let round = 0; round < 3; round++) {
        const file = current();
        g.checked = file;
        // Read with the slot's own file, as it is when the answer is given (after a picture's decode, which the person
        // may spend putting a file in another slot): whether another slot took a new one and whether this one did,
        // since the guide began. The words are painted only while the other slots still read so (g.say).
        const slot = () => { g.others = othersFresh(); return { seq, found: true, kind: 'file', others_changed: g.others, own_changed: fresh(field) }; };
        if (!file) return Object.assign(slot(), { has_file: false });
        if (!/^image\//.test(file.type || '')) return Object.assign(slot(), { has_file: true, is_image: false });
        const s = await size(file, ms);
        if (!live || window.__ovGuide !== g || !field.isConnected) return lost();
        if (signedIn()) return { found: false, sign_in: true };
        if (!replaced()) return lost();   // turned off, or its place changed, while the picture was read
        if (current() !== file) continue;   // the person chose another file while this one was read: read that one
        return Object.assign(slot(), { has_file: true, is_image: true }, s);
      }
      g.checked = undefined;
      return { seq, found: true, kind: 'file', changing: true };
    }
    const img = slotImg();
    g.checked = current();
    if (img) {
      const has = !!(img.currentSrc || img.src) && img.complete && img.naturalWidth > 0;
      return { seq, found: true, kind: 'img', has_file: has, is_image: has, width: has ? img.naturalWidth : 0, height: has ? img.naturalHeight : 0 };
    }
    // A box's value is there whether ticked or not, and a button's value is its label, not the person's step (filled).
    return { seq, found: true, kind: 'text', has_value: filled() };
  };
  g.check = async (ms) => { const out = await read(ms); g.stamp = stamp(); return out; };
  // The words and the colour of a check's state, only while that check is the newest, its file still in the slot, the
  // other file slots as it read them and the field as filled in as it was read; place() takes them away once it is not.
  g.say = (seq, state, text) => {
    if (live && window.__ovGuide === g && signedIn()) return 'sign_in';   // made a sign-in while it was read
    if (!live || window.__ovGuide !== g || !replaced()) return turnedOff ? 'off' : 'gone';   // its place may have changed, or been turned off, while it was read
    if (seq !== g.seq || current() !== g.checked || (isFile && othersFresh() !== g.others)
        || !g.stamp || !same(stamp(), g.stamp)) return 'stale';
    g.said = g.stamp;
    box.className = 'box' + (state === 'ready' ? ' ready' : (state === 'waiting' || state === 'checking' ? '' : ' wrong'));
    say.textContent = text || why;
    return 'ok';
  };
  window.__ovGuide = g;
  place();
  return '';
}"""

# The one element a selector names, as a handle for its DevTools tree (holds_sign_in) and then for the show itself;
# the reason as text when it names none or more.
GUIDE_FIND_JS = r"""(() => { let all; try { all = document.querySelectorAll(%s); } catch (e) { return 'bad selector'; }
  return all.length === 1 ? all[0] : (all.length ? 'more than one element matches: name exactly one'
                                                  : 'nothing on the page matches'); })()"""

GUIDE_CHECK_JS = r"""(() => { const g = window.__ovGuide; if (g) return g.check(%d);
  const signIn = !!window.__ovGuideSignIn, off = !!window.__ovGuideOff; delete window.__ovGuideSignIn; delete window.__ovGuideOff;
  return { found: false, sign_in: signIn, off }; })()"""

# The shown guide's own field, as a handle for its DevTools tree: checked again for a sign-in at every check (a closed
# shadow root or a frame the page added under it since); null when there is no guide.
GUIDE_FIELD_JS = r"""(() => { const g = window.__ovGuide; return g ? g.field : null; })()"""

# With no guide left (a frame ended it between the check and the words), the reason that frame left is told, as the next
# check would tell it: the page made it a sign-in, or turned it off; else the page changed.
GUIDE_SAY_JS = r"""(() => { const g = window.__ovGuide; if (g) return g.say(%d, %s, %s);
  const signIn = !!window.__ovGuideSignIn, off = !!window.__ovGuideOff; delete window.__ovGuideSignIn; delete window.__ovGuideOff;
  return signIn ? 'sign_in' : (off ? 'off' : 'gone'); })()"""

GUIDE_END_JS = r"""(() => { const g = window.__ovGuide; if (!g) return false; g.stop(); return true; })()"""
