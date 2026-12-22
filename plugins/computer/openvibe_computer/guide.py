"""Guide a person's takeover to one field (plan item 24): the browser's ``guide``, ``guide_check`` and ``guide_end``.

When an agent hands its person one step on its browser (an image to upload, a field to fill), ``guide`` outlines the
exact field on the page and says why, in the agent's own words. The outline is a ring drawn just outside the field and
the words sit above or below it, so nothing inside the field is covered; neither takes a click (``pointer-events:
none``), and both live in a closed shadow root so the page's styles do not change them. A file field that the page
hides behind its own button is outlined at that button (its label), the place the person actually clicks.

``guide_check`` answers how far the person got, and the words on the page change with it:

* ``waiting``    the field is there and still empty;
* ``ready``      an image is in the outlined slot and fits the asked crop (or a non-image field has something in it);
* ``wrong_crop`` an image is in the slot but its shape or size is not the one asked for;
* ``not_image``  the slot holds a file that is not an image;
* ``other_slot`` the outlined slot is empty but another file field on the page took a file since the guide began;
* ``gone``       the field (or the guide) is no longer on the page: the page changed.

``guide_end`` takes the outline away. The check reads facts, never content: whether a file is there, whether it is an
image and its pixel size; never its name, its bytes or a typed value. Password and one-time-code fields are refused:
sign-ins and challenges are not guided here.
"""

import re

MAX_WHY = 160
ASPECT_TOLERANCE = 0.02      # 2 %: a crop tool's rounding, not a different shape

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


def verdict(seen, expect):
    """The state and the words for the person, from what the page reported (GUIDE_CHECK_JS) and what was asked."""
    if not isinstance(seen, dict) or not seen.get("found"):
        return {"state": "gone", "say": "The page changed: the field is not there any more."}
    if seen.get("kind") == "file" or seen.get("kind") == "img":
        if not seen.get("has_file"):
            if seen.get("kind") == "file" and seen.get("others_changed"):
                return {"state": "other_slot", "say": "That file went into a different slot. Use the outlined one."}
            return {"state": "waiting", "say": None}
        if not seen.get("is_image"):
            if expect is not None and not expect["image"]:
                return {"state": "ready", "say": "This looks right. Hand it back when you are done."}
            return {"state": "not_image", "say": "That file is not a picture. Choose an image."}
        w, h = seen.get("width") or 0, seen.get("height") or 0
        want = expect or {}
        if w <= 0 or h <= 0:
            if want.get("aspect") or want.get("min_width") or want.get("min_height"):
                return {"state": "wrong_crop", "say": "This picture's size cannot be read here. Try another one."}
        else:
            if want.get("aspect"):
                aw, ah = want["aspect"]
                if abs((w / h) / (aw / ah) - 1) > ASPECT_TOLERANCE:
                    return {"state": "wrong_crop", "width": w, "height": h,
                            "say": "This picture is %d × %d. This slot wants %s: crop it to that." % (w, h, _shape(want["aspect"]))}
            small = (want.get("min_width") and w < want["min_width"]) or (want.get("min_height") and h < want["min_height"])
            if small:
                return {"state": "wrong_crop", "width": w, "height": h,
                        "say": "This picture is %d × %d, smaller than %d × %d. Choose a larger one."
                               % (w, h, want.get("min_width") or w, want.get("min_height") or h)}
        out = {"state": "ready", "say": "This picture fits. Hand it back when you are done."}
        if w > 0 and h > 0:
            out.update(width=w, height=h)
        return out
    if seen.get("has_value"):
        return {"state": "ready", "say": "This looks filled in. Hand it back when you are done."}
    return {"state": "waiting", "say": None}


# Show: find exactly one field, refuse sign-in fields, outline the place the person uses, and keep it in place. The
# baseline of the page's other file fields lets a check say a file went into the wrong slot. Answers a reason or "".
GUIDE_SHOW_JS = r"""((selector, why) => {
  const old = window.__ovGuide; if (old) { old.stop(); }
  let all; try { all = document.querySelectorAll(selector); } catch (e) { return 'bad selector'; }
  if (all.length === 0) return 'nothing on the page matches';
  if (all.length > 1) return 'more than one element matches: name exactly one';
  const field = all[0];
  const type = (field.getAttribute('type') || '').toLowerCase();
  const ac = (field.getAttribute('autocomplete') || '').toLowerCase();
  if (type === 'password' || /current-password|new-password|one-time-code/.test(ac)) return 'sign-in field';
  const seen = (el) => { const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0; };
  let target = field;
  if (!seen(field)) {
    target = (field.labels && Array.from(field.labels).find(seen)) || null;
    for (let p = field.parentElement; !target && p && p !== document.body; p = p.parentElement) if (seen(p)) target = p;
  }
  if (!target) return 'the field is not shown on the page';
  const files = Array.from(document.querySelectorAll('input[type=file]'));
  const base = new Map(files.map((f) => [f, f.files ? f.files.length : 0]));
  const host = document.createElement('div');
  host.setAttribute('data-ov-guide', '');
  host.style.cssText = 'all:initial;position:fixed;inset:0;pointer-events:none;z-index:2147483647';
  const root = host.attachShadow({ mode: 'closed' });
  root.innerHTML = '<style>'
    + '.ring{position:fixed;box-sizing:border-box;border:3px solid #ff8a00;border-radius:6px;box-shadow:0 0 0 2px #1a1a1a;pointer-events:none}'
    + '.say{position:fixed;box-sizing:border-box;max-width:min(360px,calc(100vw - 16px));padding:8px 12px;border-radius:8px;'
    + 'background:#ff8a00;color:#1a1a1a;font:600 15px/1.35 system-ui,sans-serif;box-shadow:0 2px 8px rgba(0,0,0,.35);pointer-events:none}'
    + '.ready .ring{border-color:#1f9d55}.ready .say{background:#1f9d55;color:#fff}'
    + '.wrong .ring{border-color:#d93025}.wrong .say{background:#d93025;color:#fff}'
    + '</style><div class="box"><div class="ring"></div><div class="say" role="status" aria-live="polite"></div></div>';
  const box = root.querySelector('.box'), ring = root.querySelector('.ring'), say = root.querySelector('.say');
  say.textContent = why;
  (document.body || document.documentElement).appendChild(host);
  target.scrollIntoView({ block: 'center', inline: 'nearest' });
  let live = true;
  const place = () => {
    if (!live) return;
    if (!host.isConnected) (document.body || document.documentElement).appendChild(host);
    const r = target.getBoundingClientRect();
    const gap = 3;
    ring.style.left = (r.left - gap - 3) + 'px'; ring.style.top = (r.top - gap - 3) + 'px';
    ring.style.width = (r.width + 2 * (gap + 3)) + 'px'; ring.style.height = (r.height + 2 * (gap + 3)) + 'px';
    const h = say.offsetHeight, w = say.offsetWidth, vh = innerHeight, vw = innerWidth;
    const above = r.top - 12 - h, below = r.bottom + 12;
    let top = above >= 4 ? above : (below + h <= vh - 4 ? below : (r.top > vh - r.bottom ? Math.max(4, above) : below));
    say.style.top = top + 'px';
    say.style.left = Math.max(8, Math.min(r.left, vw - w - 8)) + 'px';
    requestAnimationFrame(place);
  };
  place();
  window.__ovGuide = {
    field, target, base, host, box, say, why,
    stop() { live = false; host.remove(); if (window.__ovGuide === this) delete window.__ovGuide; },
  };
  return '';
})(%s, %s)"""

# Check: facts about the outlined field, never its content. An image's size comes from the file itself (a file field)
# or from the picture the page shows in the slot (an <img>, or the slot's own <img> after the page's crop tool).
GUIDE_CHECK_JS = r"""(async () => {
  const g = window.__ovGuide;
  if (!g || !g.field.isConnected) return { found: false };
  const f = g.field, tag = f.tagName.toLowerCase(), type = (f.getAttribute('type') || '').toLowerCase();
  const others = Array.from(document.querySelectorAll('input[type=file]'))
    .filter((o) => o !== f && o.files && o.files.length > (g.base.get(o) || 0)).length;
  const size = async (file) => {
    try { const b = await createImageBitmap(file); const s = { width: b.width, height: b.height }; b.close(); return s; }
    catch (e) { return { width: 0, height: 0 }; }
  };
  if (tag === 'input' && type === 'file') {
    const file = f.files && f.files[0];
    if (!file) return { found: true, kind: 'file', has_file: false, others_changed: others };
    const image = /^image\//.test(file.type || '');
    return Object.assign({ found: true, kind: 'file', has_file: true, is_image: image, others_changed: others },
                         image ? await size(file) : {});
  }
  const img = tag === 'img' ? f : f.querySelector('img');
  if (img) {
    const has = !!(img.currentSrc || img.src) && img.complete && img.naturalWidth > 0;
    return { found: true, kind: 'img', has_file: has, is_image: has, width: has ? img.naturalWidth : 0, height: has ? img.naturalHeight : 0 };
  }
  const value = 'value' in f ? String(f.value || '') : (f.isContentEditable ? f.textContent || '' : '');
  return { found: true, kind: 'text', has_value: value.trim().length > 0 };
})()"""

# Say: the words and the colour of the state on the page. Answers false when there is no guide any more.
GUIDE_SAY_JS = r"""((state, text) => {
  const g = window.__ovGuide;
  if (!g) return false;
  g.box.className = 'box' + (state === 'ready' ? ' ready' : (state === 'waiting' ? '' : ' wrong'));
  g.say.textContent = text || g.why;
  return true;
})(%s, %s)"""

GUIDE_END_JS = r"""(() => { const g = window.__ovGuide; if (!g) return false; g.stop(); return true; })()"""
