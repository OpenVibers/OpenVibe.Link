"""The computer plugin's browser: one Chromium the agent drives, in a profile of its own (plan T14, the browser kind).

Chromium is started on the first command with ``--remote-debugging-pipe``: it reads Chrome DevTools Protocol commands
from file descriptor 3 and writes answers and events to 4, each message JSON ended by a NUL byte. No port is opened,
so nothing else on the machine can drive it. The profile is a folder of its own (``browser_profile``, by default
``browser`` in the platform's data folder, node_data_place): the agent never sees the owner's own browser sessions unless the owner points
that setting at one.

    Browser(binary, profile, headless).open(url) / read() / click(selector|text) / fill(selector, text) / press(key)
        / back() / screenshot(max_width) / close()

On a browser desk (Desks plan D2: a browser alone, no display) the page is also the desk's screen: ``mouse``,
``wheel``, ``insert`` and ``keys`` are its mouse and keyboard, and ``frame`` writes one picture of it for the live view.

Every page answer is ``{url, title, text, links, watching}``: the page's visible text (cut at ``MAX_TEXT``), its
first links, and ``watching`` naming the page for the Now card (``watching.py``).
"""

import base64
import contextlib
import itertools
import json
import os
import re
import secrets
import subprocess
import sys
import threading
import time

from openvibe_computer.fence import cap_text, fence as fence_text, parse_fenced
from openvibe_computer.guide import (CHECKING as GUIDE_CHECKING, DECODE_S as GUIDE_DECODE_S, GUIDE_CHECK_JS, GUIDE_END_JS,
                                    GUIDE_FIELD_JS, GUIDE_FIND_JS, GUIDE_SAY_JS, GUIDE_SHOW_JS, STYLE as GUIDE_STYLE,
                                    holds_sign_in, verdict as guide_verdict)
from openvibe_computer.origins import origin_of, split_origin
from openvibe_computer.watching import page as _watching_page

# A tab handle names one tab of one browser process in this plugin process: an epoch drawn when the plugin starts and a
# count shared by every browser it runs (the main one and each desk's). So a handle never names a tab of another desk,
# of a browser that was closed or restarted, or of a plugin that ran before this one.
_TAB_EPOCH = secrets.token_hex(4)
_TAB_COUNT = itertools.count(1)
TAB_HANDLE = re.compile(r"tab-[0-9a-f]{8}-[0-9]{1,9}")


class _Bound(str):
    """A page session bound to the browser process (generation) it was checked in. A call addressed to it is refused
    with not_ready once that process has ended, instead of reaching a page of the next one."""

    def __new__(cls, session, generation):
        bound = str.__new__(cls, session)
        bound.gen = generation
        return bound

MAX_TEXT = 20000
MAX_PAGE_BYTES = 48 * 1024
FIRST_OPEN_RETRY_S = 1.0   # the pause before a browser's first page is tried once more
STARTUP_S = 90.0   # a first start in a cold sandbox (CI runners took over 45 s on 2026-11-02)
MAX_LINKS = 60
MAX_ELEMENTS = 120
MAX_APPEARED = 8


def cap_json_text(value, max_bytes):
    """Bound both source UTF-8 and the JSON bytes sent through the pipe (non-ASCII escapes can be 6x)."""
    text, cut = cap_text(value, max_bytes)
    if len(json.dumps(text).encode("utf-8")) <= max_bytes:
        return text, cut
    mark = "…[truncated]"
    lo, hi = 0, len(text)
    while lo < hi:
        mid = (lo + hi + 1) // 2
        if len(json.dumps(text[:mid] + mark).encode("utf-8")) <= max_bytes:
            lo = mid
        else:
            hi = mid - 1
    return text[:lo] + mark, True
MAX_FOLLOWED = 5
MAX_SESSION_COOKIES = 3000
EXACT_HTTPS_ORIGIN = re.compile(r"^https://[a-z0-9.-]+(:[0-9]{1,5})?$")
_blind_fill_lock = threading.Lock()
_blind_fill_ids = {}
PROFILE_MAX_BYTES = 47000


def profile_bytes(profile):
    """Measure the compact UTF-8 envelope Run accepts, not Python's pretty/ASCII JSON."""
    text = json.dumps(profile, ensure_ascii=False, separators=(",", ":"))
    # JSON.stringify escapes lone surrogates instead of emitting ill-formed UTF-8.
    text = re.sub(r"[\ud800-\udfff]", lambda m: "\\u%04x" % ord(m[0]), text)
    return len(text.encode("utf-8"))


def _valid_storage_entries(entries):
    return isinstance(entries, list) and all(
        isinstance(pair, (list, tuple)) and len(pair) == 2
        and all(isinstance(item, str) for item in pair)
        for pair in entries
    )


def _profile_origin(parts):
    scheme, host, port = parts
    host = "[%s]" % host if ":" in host else host
    default = 443 if scheme == "https" else 80
    return "%s://%s%s" % (scheme, host, "" if port == default else ":%d" % port)


# What Storage.setCookies takes back of what Storage.getCookies gives.
COOKIE_FIELDS = ("name", "value", "domain", "path", "secure", "httpOnly", "sameSite", "priority", "sourceScheme",
                 "sourcePort", "partitionKey")


def _profile_cookies(cookies, *, code, message):
    """Project the complete cookie list, never silently filter or truncate a profile."""
    if not isinstance(cookies, list) or len(cookies) > MAX_SESSION_COOKIES:
        raise BrowserError(code, message)
    out = []
    for cookie in cookies:
        if (not isinstance(cookie, dict)
                or not all(isinstance(cookie.get(key), str) for key in ("name", "value", "domain"))
                or not cookie["domain"].strip() or cookie.get("partitionKeyOpaque", False)
                or ("path" in cookie and not isinstance(cookie["path"], str))
                or any(key in cookie and type(cookie[key]) is not bool for key in ("secure", "httpOnly"))
                or any(key in cookie and cookie[key] not in values for key, values in (
                    ("sameSite", ("Strict", "Lax", "None")), ("priority", ("Low", "Medium", "High")),
                    ("sourceScheme", ("Unset", "NonSecure", "Secure"))))):
            raise BrowserError(code, message)
        if "sourcePort" in cookie:
            port = cookie["sourcePort"]
            if type(port) is not int or (port != -1 and not 1 <= port <= 65535):
                raise BrowserError(code, message)
        if "partitionKey" in cookie:
            partition = cookie["partitionKey"]
            if (not isinstance(partition, dict) or not isinstance(partition.get("topLevelSite"), str)
                    or not partition["topLevelSite"] or type(partition.get("hasCrossSiteAncestor")) is not bool):
                raise BrowserError(code, message)
        out.append({key: cookie[key] for key in COOKIE_FIELDS if key in cookie})
    return out


def _profile_frame_origins(reply):
    """An opaque/blank page is valid; a missing parent or child result is not."""
    def visit(tree):
        frame = tree.get("frame") if isinstance(tree, dict) else None
        origin = frame.get("securityOrigin") if isinstance(frame, dict) else None
        children = tree.get("childFrames", []) if isinstance(tree, dict) else None
        if not isinstance(origin, str) or not isinstance(children, list):
            raise BrowserError("hardware", "Saved browser frame tree is unavailable")
        if origin.startswith(("https://", "http://")):
            if split_origin(origin) is None:
                raise BrowserError("hardware", "Saved browser frame origin is invalid")
            yield origin
        for child in children:
            yield from visit(child)

    return set(visit(reply.get("frameTree") if isinstance(reply, dict) else None))


KEY_CODES = {
    "Enter": (13, "\r"), "Tab": (9, "\t"), "Escape": (27, ""), "Backspace": (8, ""), "Delete": (46, ""),
    "ArrowUp": (38, ""), "ArrowDown": (40, ""), "ArrowLeft": (37, ""), "ArrowRight": (39, ""),
    "PageUp": (33, ""), "PageDown": (34, ""), "Home": (36, ""), "End": (35, ""), "Space": (32, " "),
}
# xdotool's key names (what `input` takes) → the browser's keys: (key, code, Windows key code, text).
PAGE_KEYS = {
    "return": ("Enter", "Enter", 13, "\r"), "enter": ("Enter", "Enter", 13, "\r"), "kp_enter": ("Enter", "NumpadEnter", 13, "\r"),
    "tab": ("Tab", "Tab", 9, ""), "escape": ("Escape", "Escape", 27, ""), "esc": ("Escape", "Escape", 27, ""),
    "backspace": ("Backspace", "Backspace", 8, ""), "delete": ("Delete", "Delete", 46, ""), "space": (" ", "Space", 32, " "),
    "up": ("ArrowUp", "ArrowUp", 38, ""), "down": ("ArrowDown", "ArrowDown", 40, ""), "left": ("ArrowLeft", "ArrowLeft", 37, ""),
    "right": ("ArrowRight", "ArrowRight", 39, ""), "home": ("Home", "Home", 36, ""), "end": ("End", "End", 35, ""),
    "page_up": ("PageUp", "PageUp", 33, ""), "prior": ("PageUp", "PageUp", 33, ""), "page_down": ("PageDown", "PageDown", 34, ""),
    "next": ("PageDown", "PageDown", 34, ""), "insert": ("Insert", "Insert", 45, ""),
}
# Modifiers: the bit CDP's `modifiers` takes, and the key event that holds it down.
PAGE_MODIFIERS = {
    "alt": (1, ("Alt", "AltLeft", 18)), "option": (1, ("Alt", "AltLeft", 18)),
    "ctrl": (2, ("Control", "ControlLeft", 17)), "control": (2, ("Control", "ControlLeft", 17)),
    "super": (4, ("Meta", "MetaLeft", 91)), "meta": (4, ("Meta", "MetaLeft", 91)), "cmd": (4, ("Meta", "MetaLeft", 91)),
    "command": (4, ("Meta", "MetaLeft", 91)), "win": (4, ("Meta", "MetaLeft", 91)),
    "shift": (8, ("Shift", "ShiftLeft", 16)),
}


def mac_edit_command(bits, name, platform=None):
    """The editing command a chord means in a text field on macOS, or None. Chrome on a Mac runs select all, copy,
    paste, cut, undo and redo from the system's key bindings, which synthetic key events never reach: the event has to
    name the command (CDP's `commands`, as Puppeteer does). An agent sends the chord it knows (ctrl+a on Linux and
    Windows, cmd+a on a Mac), so on a Mac both work: a browser desk behaves the same on every OS (2026-10-27, found by
    running the plugin's tests on macOS: ctrl+a then BackSpace deleted one letter)."""
    if (platform or sys.platform) != "darwin" or not bits & 6:   # ctrl or meta held
        return None
    k = name.lower()
    if k == "z":
        return "redo" if bits & 8 else "undo"
    return {"a": "selectAll", "c": "copy", "x": "cut", "v": "paste", "y": "redo"}.get(k)


def page_key(name, shift=False):
    """(key, code, Windows key code, text) for one xdotool key name on a page, or None."""
    low = name.lower()
    if low in PAGE_KEYS:
        return PAGE_KEYS[low]
    if len(name) == 1 and name.isalpha():
        ch = name.upper() if shift else name.lower()
        return (ch, "Key" + name.upper(), ord(name.upper()), ch)
    if len(name) == 1 and name.isdigit():
        return (name, "Digit" + name, ord(name), name)
    if low.startswith("f") and low[1:].isdigit() and 1 <= int(low[1:]) <= 12:
        return ("F" + low[1:], "F" + low[1:], 111 + int(low[1:]), "")
    return None



def page_chord(chord):
    """(modifiers, their bits, the key) a chord presses on a page, or a BrowserError when it names a modifier or a key
    a page has not. The computer plugin checks it before any approval, so the owner is never asked to press a key that
    would then be refused."""
    parts = chord.split("+")
    mods = [PAGE_MODIFIERS.get(p.lower()) for p in parts[:-1]]
    if None in mods:
        raise BrowserError("bad_value", "unknown modifier in %s" % chord)
    if len({m[0] for m in mods}) != len(mods):
        # Each modifier is a bit: named twice (alt+alt, cmd+meta) their sum would hold a different one (alt+alt+w is
        # ctrl+w, cmd+meta+a is shift+a), a key the owner was never asked about.
        raise BrowserError("bad_value", "a modifier is named twice in %s" % chord)
    bits = sum(m[0] for m in mods)
    key = page_key(parts[-1], shift=bool(bits & 8))
    if key is None:
        raise BrowserError("unsupported", "the key %s is not supported on a browser desk" % parts[-1])
    return mods, bits, key

CANDIDATES = ("chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "microsoft-edge", "brave-browser")
MAC_APPS = ("/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
            "/Applications/Chromium.app/Contents/MacOS/Chromium",
            "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
            "/Applications/Brave Browser.app/Contents/MacOS/Brave Browser")

# A sign-in field (plan 315): a password input, any field marked current-password, new-password or one-time-code (an
# input, a textarea or an editable element: the mark is the page saying so), or a field that takes words named like
# one. fill, the typing keys and routines refuse to type into it (SIGNIN_JS), and read never shows what it holds.
SIGNIN_FIELD_JS = """
  const words = /passw(or)?d|passcode|one.?time.?(code|password)|\\botp\\b|verification.?code/i;
  const signin = (e) => (e.localName === 'input' && (e.type === 'password' || (e.getAttribute('type') || '').toLowerCase() === 'password'))
    || /(^|\\s)(current-password|new-password|one-time-code)(\\s|$)/i.test(e.getAttribute('autocomplete') || '')
    || ((e.localName === 'input' || e.localName === 'textarea' || e.isContentEditable)
      && words.test(['name', 'id', 'placeholder', 'aria-label'].map((a) => e.getAttribute(a) || '').join(' ')));
"""

# The answer for one element about to be focused or cleared: 'signin', 'ok', 'none' or 'unknown'. A custom element
# (<sl-input>) hands the focus, and fill's clearing, to a field inside it: a sign-in field in its open inside is the
# answer, and an inside closed to script cannot be checked.
SIGNIN_VERDICT_JS = SIGNIN_FIELD_JS + """
  const inside = (root, depth) => depth < 16 && [...root.querySelectorAll('*')].some((e) => signin(e)
    || (e.shadowRoot && inside(e.shadowRoot, depth + 1)));
  const verdict = (el) => !el ? 'none' : signin(el) ? 'signin'
    : !el.localName.includes('-') || el.isContentEditable ? 'ok'
    : !el.shadowRoot ? 'unknown' : inside(el.shadowRoot, 0) ? 'signin' : 'ok';
"""

SIGNIN_REFUSED = ("that is a sign-in field (a password or a one-time code): the agent does not type there. Sign in "
                  "yourself, or with a blind fill you approve in the Companion")

# The page as text, its links, and its interactive elements as refs (Desks plan D3: act on refs from the page's own
# structure before ever reaching for a screenshot). An element keeps its ref (data-ov-ref) for as long as it stays on
# the page, so a ref from one read still names the same element after the page changed around it. Each element is one
# compact line, `e7 button "Sign in"`, which costs a model a fraction of a screenshot.
SUMMARY_JS = ("""(() => {""" + SIGNIN_FIELD_JS + """
  const text = (document.body ? document.body.innerText : '').replace(/\\n{3,}/g, '\\n\\n');
  const links = [...document.querySelectorAll('a[href]')]
    .filter((a) => /^https?:/.test(a.href))
    .slice(0, %d)
    .map((a) => ({ text: (a.innerText || a.getAttribute('aria-label') || '').trim().slice(0, 100), href: a.href }));
  const SEL = 'a[href], button, input:not([type=hidden]), select, textarea, summary, [contenteditable=""], [contenteditable=true],'
    + ' [role=button], [role=link], [role=checkbox], [role=radio], [role=tab], [role=menuitem], [role=switch], [role=option], [role=combobox]';
  const shown = (el) => { const r = el.getClientRects(); if (!r.length) return false; const cs = getComputedStyle(el); return cs.visibility !== 'hidden' && cs.display !== 'none'; };
  const roleOf = (el) => el.getAttribute('role') || ({ A: 'link', BUTTON: 'button', SELECT: 'select', TEXTAREA: 'textbox', SUMMARY: 'button' })[el.tagName]
    || (el.tagName === 'INPUT' ? ({ checkbox: 'checkbox', radio: 'radio', submit: 'button', button: 'button', reset: 'button', range: 'slider', file: 'file' })[el.type] || 'textbox' : 'textbox');
  const labelOf = (el) => (el.labels && el.labels.length ? el.labels[0].innerText : '');
  const valueName = (el) => (['checkbox', 'radio'].includes(el.type) ? '' : el.value);
  // A sign-in field is never named by what it holds (a password with no label would be named by its value).
  const nameOf = (el, secret) => (el.getAttribute('aria-label') || labelOf(el) || (secret ? '' : el.innerText || valueName(el)) || el.getAttribute('placeholder') || el.getAttribute('title') || el.getAttribute('alt') || el.getAttribute('name') || '').replace(/\\s+/g, ' ').trim().slice(0, 80);
  window.__ovRef = window.__ovRef || 0;
  const elements = [];
  for (const el of document.querySelectorAll(SEL)) {
    if (elements.length >= %d) break;
    if (!shown(el)) continue;
    if (!el.dataset.ovRef) el.dataset.ovRef = 'e' + (++window.__ovRef);
    const role = roleOf(el);
    const secret = signin(el);
    let line = el.dataset.ovRef + ' ' + role + ' ' + JSON.stringify(nameOf(el, secret));
    if (role === 'textbox' && el.tagName === 'INPUT' && el.type && el.type !== 'text') line += ' (' + el.type + ')';
    if (el.checked) line += ' checked';
    if (el.disabled) line += ' disabled';
    if (secret) line += ' (sign-in)';   // what a person typed there stays theirs: never its value
    else if (role === 'textbox' && el.value) line += ' value=' + JSON.stringify(String(el.value).slice(0, 40));
    elements.push(line);
  }
  return { url: location.href, title: document.title, text: text.slice(0, %d), truncated: text.length > %d, links, elements };
})()""") % (MAX_LINKS, MAX_ELEMENTS, MAX_TEXT, MAX_TEXT)

# What the page says before an action, to tell what the action changed (its receipt).
BEFORE_JS = """(() => ({ url: location.href, text: (document.body ? document.body.innerText : '').slice(0, 60000) }))()"""


def receipt(before, after):
    """What an action changed (Desks plan D3), from the page before and after it: whether it went to another address,
    the first lines that appeared (MAX_APPEARED), and how many lines went away. An agent reads at once whether its click
    did anything, without another read or a screenshot."""
    if not isinstance(before, dict):
        return None
    old = [l.strip() for l in str(before.get("text") or "").splitlines() if l.strip()]
    new = [l.strip() for l in str(after.get("text") or "").splitlines() if l.strip()]
    old_set, new_set = set(old), set(new)
    appeared = [l[:160] for l in new if l not in old_set][:MAX_APPEARED]
    gone = len([l for l in old_set if l not in new_set])
    return {"url_changed": before.get("url") != after.get("url"), "appeared": appeared, "gone": gone}

# The element a click acts on (the click and the origins gate below pick it the same way): by selector, or the button
# or link whose words match. Among several matches the first one shown on the page wins, so a hidden twin (a closed
# phone menu's copy of a link) is not clicked in its place; when none is shown, the first match is reported hidden.
PICK_JS = """
  const shown = (e) => { const r = e.getClientRects(); if (!r.length) return false; const cs = getComputedStyle(e); return cs.visibility !== 'hidden' && cs.display !== 'none'; };
  let found = [];
  if (selector) found = [...document.querySelectorAll(selector)];
  else {
    const want = text.trim().toLowerCase();
    const items = [...document.querySelectorAll('a, button, [role=button], input[type=submit], input[type=button], summary, label')];
    const words = (e) => (e.innerText || e.value || e.getAttribute('aria-label') || '').trim().toLowerCase();
    found = items.filter((e) => words(e) === want);
    if (!found.length) found = items.filter((e) => words(e).includes(want));
  }
  const el = found.find(shown) || found[0] || null;
"""

# The checks before an action touches an element (plan item 23: act on the intended control or say why not). A person
# cannot press a disabled control, one that is not shown, or one under something else (an open autocomplete list or a
# dialog over the Save button); el.click() and a focused field would still report done. Each answer names the state.
STATE_JS = """
  const blocked = (e) => (e.matches(':disabled') || e.closest('[inert]') || e.closest('[aria-disabled="true"]')) ? 'disabled'
    : (shown(e) ? '' : 'hidden');
  // On top when a person's pointer reaches it at the middle of any of its boxes: a link that wraps onto a second line
  // has two boxes, and the middle of both together is often the plain words between them.
  const onTop = (e) => {
    const mine = (top) => { const label = top && top.closest ? top.closest('label') : null;
      return top === e || (top && e.contains(top)) || (label && label.control === e); };
    let first;
    for (const r of [...e.getClientRects()].slice(0, 16).concat([e.getBoundingClientRect()])) {
      if (r.right <= 0 || r.bottom <= 0 || r.left >= innerWidth || r.top >= innerHeight) continue;
      const top = document.elementFromPoint((Math.max(0, r.left) + Math.min(innerWidth, r.right)) / 2, (Math.max(0, r.top) + Math.min(innerHeight, r.bottom)) / 2);
      if (mine(top)) return null;
      if (first === undefined) first = top;
    }
    return first ? { tag: first.tagName.toLowerCase(), role: first.getAttribute('role') || '' } : { tag: '', role: '' };   // nothing there: off the page
  };
"""

CLICK_JS = """((selector, text) => {""" + PICK_JS + STATE_JS + """
  if (!el) return { state: 'not_found' };
  const no = blocked(el);
  if (no) return { state: no };
  el.scrollIntoView({ block: 'center' });
  const over = onTop(el);
  if (over) return over.tag ? { state: 'covered', by: over } : { state: 'hidden' };
  el.click();
  return { state: 'done' };
})(%s, %s)"""

# A field takes typed words only when it is shown, enabled, editable, and holds the keyboard focus once focused: typed
# words go wherever the focus is, so a field that did not take it would send them to another field. It is picked the way
# a click picks (the first shown match). A custom element (a design system's <sl-input> or <md-filled-text-field>) hands
# its focus to a field inside it: that inner field is the one checked and cleared, since it takes the words.
FOCUS_JS = """((selector) => { const text = '';""" + PICK_JS + STATE_JS + SIGNIN_VERDICT_JS + """
  if (!el) return { state: 'not_found' };
  const no = blocked(el);
  if (no) return { state: no };
  // Asked again in this same step, before the focus and the clearing (plan 315): the page may have put a sign-in field
  // there since the check fill made first, and a password a person typed there is never cleared.
  if (verdict(el) !== 'ok') return { state: 'signin' };
  const typed = (e) => e.isContentEditable || e.tagName === 'TEXTAREA'
    || (e.tagName === 'INPUT' && !['checkbox', 'radio', 'button', 'submit', 'reset', 'file', 'image', 'range', 'color', 'hidden'].includes(e.type));
  const custom = el.tagName.includes('-');
  if (!custom && !typed(el)) return { state: 'not_text' };
  if (!custom && el.readOnly) return { state: 'read_only' };
  el.scrollIntoView({ block: 'center' });
  el.focus();
  let at = document.activeElement;
  while (at && at.shadowRoot && at.shadowRoot.activeElement) at = at.shadowRoot.activeElement;
  const within = (n) => { for (; n; n = n.parentNode || n.host) if (n === el) return true; return false; };
  if (!within(at)) return { state: 'not_focused' };
  // Inside a custom element: the focused inner field, unless its inside is closed to the page (then the element itself).
  const field = custom && at !== el ? at : el;
  if (field !== el) {
    if (field.matches(':disabled')) return { state: 'disabled' };
    if (!typed(field)) return { state: 'not_text' };
    if (field.readOnly) return { state: 'read_only' };
  }
  if (signin(field)) return { state: 'signin' };   // the field the focus went to, right before it is cleared
  if ('value' in field) { field.value = ''; field.dispatchEvent(new Event('input', { bubbles: true, composed: true })); }
  else if (field.isContentEditable) field.textContent = '';   // never a custom element's own children
  return { state: 'done' };
})(%s)"""

# Sign-ins are the person's or the Companion's (blind_fill), never the agent's typing (plan 315). With a selector: is
# that field a sign-in field ('signin', 'ok', 'none' or 'unknown'), asked before it is focused or cleared. With null: where typed
# words would go now, followed into open shadow roots and same-origin frames; a frame from another site or a closed
# component cannot be read, so it is 'unknown', as is a frame still loading the page it names (its empty first page
# would answer, and the page it loads could be a sign-in). A built-in element that can hold a shadow root (a div, a
# span, the body...) may hold a closed one that script cannot see: that element itself is the answer, and the browser
# is asked whether it holds one (DOM.describeNode). Run in an isolated world, so the page's own script cannot answer.
SIGNIN_JS = """((selector) => {
  const hosts = /^(article|aside|blockquote|body|div|footer|h[1-6]|header|main|nav|p|section|span)$/;""" + SIGNIN_VERDICT_JS + """
  if (selector !== null) {
    if (Array.isArray(selector)) {   // a routine's candidate: the one element its selectors all fit
      let els = [];
      try { els = [...document.querySelectorAll(selector[0])].filter((e) => selector.every((s) => e.matches(s))); } catch (_) {}
      return verdict(els.length === 1 ? els[0] : null);
    }
    // fill's field, picked as fill picks it (PICK_JS: the first shown match), so the field checked is the one cleared.
    try { const text = '';""" + PICK_JS + """    return verdict(el); } catch (_) { return 'none'; }
  }
  let el = document.activeElement;
  for (let depth = 0; depth < 16; depth++) {
    if (!el) return 'ok';
    if (signin(el)) return 'signin';
    if (el.shadowRoot) { if (!el.shadowRoot.activeElement) return 'ok'; el = el.shadowRoot.activeElement; continue; }
    if (el.localName === 'iframe' || el.localName === 'frame') {
      let doc = null; try { doc = el.contentDocument; } catch (_) {}
      if (!doc) return 'unknown';
      if (doc.URL === 'about:blank' && el.src && el.src !== 'about:blank') return 'unknown';   // still loading what it names
      el = doc.activeElement; continue;
    }
    if (el.localName.includes('-') && !el.isContentEditable) return 'unknown';
    return hosts.test(el.localName) ? el : 'ok';
  }
  return 'unknown';
})(%s)"""

# What a click would follow, read before it is clicked (the origins gate): the same pick as CLICK_JS, then the nearest
# link's address, or null when the target is no link. Read-only: nothing is clicked.
TARGET_JS = """((selector, text) => {""" + PICK_JS + """
  if (!el) return null;
  const link = el.closest ? el.closest('a[href]') : null;
  const href = (link && link.href) || null;
  return href && /^https?:/.test(href) ? href : null;
})(%s, %s)"""

# A saved sign-in goes only into fields a person could see and use (blind_fill): enabled, not inert, shown, not faded out
# (the opacity and filter of everything it is drawn in, shadow trees included, multiplied), and, once scrolled to, on the
# screen, at least 8 px each way, and seen at more than half of 15 points spread over it. A point is seen when nothing
# drawn above it paints there: what sits above it in every tree of the page (the document, its open shadow roots and
# the closed ones the browser's own tree hands over, _hand_closed_roots) is a plain element with no background, shadow,
# outline, generated content, border or own words at that point. A cover a click passes through (pointer-events: none)
# hides a field from the eye all the same: for this check a layer of the script's own makes every element take part
# in the hit test (a new sheet changes no attribute, so no rule of the page can tell), and one the page still keeps out
# (an inline or earlier-layered !important) covers wherever its boxes are. A field kept off the screen, a few pixels
# wide, clipped to nothing, faded out or under a cover is not one: a fill finds no field there rather than a place the
# person never sees. The same check picks the code field and the submit button, all before anything is filled, so a
# fill that finds no code field fills nothing. Read in an isolated world.
BLIND_FILL_JS = """(() => {
  const origin = %s, given = [%s, %s];
  if (location.origin !== origin) return {ok:false,reason:'origin_changed'};
  const closed = globalThis.__ovClosedRoots || [];
  const rootOf = (el) => el.shadowRoot || closed.find((r) => r.host === el) || null;
  const roots = [document], all = [];
  for (let i = 0; i < roots.length; i++) for (const el of roots[i].querySelectorAll('*')) { all.push(el); const r = rootOf(el); if (r && !roots.includes(r)) roots.push(r); }
  const sheet = new CSSStyleSheet();
  sheet.replaceSync('@layer ov' + Math.random().toString(36).slice(2) + ' { *, *::before, *::after { pointer-events: auto !important } }');
  for (const r of roots) r.adoptedStyleSheets = [...r.adoptedStyleSheets, sheet];
  let picked;
  try {
    const drawn = (s) => s.content !== 'none' && s.content !== 'normal';
    const stubborn = all.filter((el) => getComputedStyle(el).pointerEvents !== 'auto');
    if (all.some((el) => ['::before', '::after'].some((p) => { const s = getComputedStyle(el, p); return drawn(s) && s.pointerEvents !== 'auto'; }))) return {ok:false,reason:'no_fields'};
    const clear = (c) => c === 'transparent' || /^rgba\\(.*,\\s*0\\)$/.test(c);
    const PLAIN = /^(HTML|BODY|DIV|SPAN|SECTION|ARTICLE|MAIN|HEADER|FOOTER|NAV|ASIDE|SEARCH|FORM|FIELDSET|LABEL|P|A|B|I|U|S|EM|STRONG|SMALL|MARK|SUB|SUP|UL|OL|LI|DL|DT|DD|H[1-6]|TABLE|THEAD|TBODY|TFOOT|TR|TD|TH|SLOT|FIGURE|CENTER)$/;
    const inside = (x, y, q) => x >= q.left && x <= q.right && y >= q.top && y <= q.bottom;
    const words = (t, x, y) => [...t.childNodes].some((n) => { if (n.nodeType !== 3 || !n.data.trim()) return false; const g = document.createRange(); g.selectNodeContents(n); return [...g.getClientRects()].some((q) => inside(x, y, q)); });
    // Paints nothing of its own at (x, y): a field under it shows through.
    const bare = (t, x, y) => {
      if (t.namespaceURI !== 'http://www.w3.org/1999/xhtml' || !(PLAIN.test(t.tagName) || t.tagName.includes('-'))) return false;
      const s = getComputedStyle(t);
      if (!clear(s.backgroundColor) || s.backgroundImage !== 'none' || s.boxShadow !== 'none' || (s.backdropFilter || 'none') !== 'none') return false;
      if (s.outlineStyle !== 'none' && parseFloat(s.outlineWidth) > 0) return false;
      if (drawn(getComputedStyle(t, '::before')) || drawn(getComputedStyle(t, '::after'))) return false;
      const b = t.getBoundingClientRect();
      const band = (side, d) => { const w = parseFloat(s['border' + side + 'Width']); return w > 0 && !['none', 'hidden'].includes(s['border' + side + 'Style']) && !clear(s['border' + side + 'Color']) && d < w; };
      if (band('Top', y - b.top) || band('Bottom', b.bottom - y) || band('Left', x - b.left) || band('Right', b.right - x)) return false;
      return !words(t, x, y);
    };
    // Up the tree the page is drawn by: into the slot an element is shown in, out of a shadow root to its host.
    const up = (a) => { const p = a.parentNode; if (!p) return null; if (p.nodeType === 11) return p.host || null; if (p.nodeType !== 1) return null; const r = rootOf(p); return !r ? p : (a.assignedSlot || [...r.querySelectorAll('slot')].find((s) => s.assignedNodes().includes(a)) || null); };
    const fade = (a) => { const s = getComputedStyle(a); let k = Number(s.opacity); for (const m of s.filter.matchAll(/opacity\\(([^)]*)\\)/g)) { const v = m[1].trim().endsWith('%%') ? parseFloat(m[1]) / 100 : parseFloat(m[1]); k *= Number.isFinite(v) ? v : 0; } return Number.isFinite(k) ? k : 0; };
    const seen = (e) => {
      if (e.matches(':disabled')) return false;
      const chain = []; for (let a = e; a; a = up(a)) chain.push(a);
      if (chain.some((a) => a.inert) || chain.reduce((k, a) => k * fade(a), 1) < 0.1) return false;
      const s = getComputedStyle(e);
      if (s.visibility !== 'visible' || s.display === 'none') return false;
      let r = e.getBoundingClientRect();
      if (r.width < 8 || r.height < 8) return false;
      e.scrollIntoView({block: 'center', inline: 'center', behavior: 'instant'});
      if (e.checkVisibility && !e.checkVisibility({opacityProperty: true, visibilityProperty: true, contentVisibilityAuto: true})) return false;
      r = e.getBoundingClientRect();
      const left = Math.max(0, r.left), right = Math.min(innerWidth, r.right), top = Math.max(0, r.top), bottom = Math.min(innerHeight, r.bottom);
      if (right - left < 8 || bottom - top < 8) return false;
      const mine = new Set(chain);
      const pins = stubborn.filter((p) => !mine.has(p) && !e.contains(p) && getComputedStyle(p).visibility === 'visible');
      // In each tree, everything of that tree above the field paints nothing there (what is inside the field, a button's
      // words, is the field's own). The field is in the document, so it is in every tree's list; what a tree draws
      // above it puts its host above it in the tree around it.
      const clean = (R, x, y, depth) => {
        const list = R.elementsFromPoint(x, y), i = list.indexOf(e);
        if (i < 0 || depth > 32) return false;
        return list.slice(0, i).every((t) => { if (t.getRootNode() !== R || e.contains(t)) return true; const r = rootOf(t);
          return (!r || clean(r, x, y, depth + 1)) && ((mine.has(t) && r) || bare(t, x, y)); });
      };
      const at = (x, y) => !pins.some((p) => ([...p.getClientRects()].some((q) => inside(x, y, q)) || words(p, x, y)) && !bare(p, x, y))
        && clean(document, x, y, 0);
      let shown = 0;
      for (const fy of [0.2, 0.5, 0.8]) for (const fx of [0.1, 0.3, 0.5, 0.7, 0.9]) if (at(left + (right - left) * fx, top + (bottom - top) * fy)) shown++;
      return shown >= 8;
    };
    // The first field of each kind that a person could see; only a field of that kind is checked.
    const inputs = [...document.querySelectorAll('input')], judged = new Map();
    const first = (want) => inputs.find((e) => want(e) && (judged.has(e) ? judged.get(e) : judged.set(e, seen(e)).get(e)));
    const password = first(e => e.type === 'password');
    const username = first(e => e !== password && (e.autocomplete === 'username' || ['email','text'].includes(e.type)) && !/search|hidden/i.test(e.name+' '+e.autocomplete));
    if (!username || !password || username.ownerDocument !== document || password.ownerDocument !== document) return {ok:false,reason:'no_fields'};
    const code = %s;
    const otp = code ? first(e => e !== username && e !== password && (e.autocomplete === 'one-time-code' || /otp|one.?time|verification.?code/i.test(e.name+' '+e.id+' '+e.placeholder))) : null;
    if (code && !otp) return {ok:false,reason:'no_fields'};
    const submit = %s, form = password.form;
    if (submit && !form) return {ok:false,reason:'refused'};
    picked = {username, password, code, otp, submit, form, button: submit ? [...form.querySelectorAll('button[type=submit],input[type=submit]')].find(seen) : null};
  } finally {
    for (const r of roots) r.adoptedStyleSheets = r.adoptedStyleSheets.filter((s) => s !== sheet);
  }
  const set = (e,v) => { const p=Object.getPrototypeOf(e),d=Object.getOwnPropertyDescriptor(p,'value'); if(d&&d.set)d.set.call(e,v); else e.value=v; e.dispatchEvent(new Event('input',{bubbles:true})); e.dispatchEvent(new Event('change',{bubbles:true})); };
  set(picked.username, given[0]); set(picked.password, given[1]);
  if (picked.otp) set(picked.otp, picked.code);
  if (picked.submit) picked.form.requestSubmit(picked.button || undefined);
  return {ok:true};
})()"""

# Each refusal in the person's words; the state leads the message so a caller can tell them apart.
REFUSED = {
    "disabled": "is turned off (disabled) on the page",
    "hidden": "is not shown on the page",
    "covered": "is under another element%s: close that first",
    "not_text": "is not a field that takes typed words",
    "read_only": "is read-only",
    "not_focused": "did not take the keyboard focus",
}


def refused(answer, target, done_word):
    """The BrowserError for a click or fill the page refused, or None when it was done. A covering element is named by
    its tag and role only (page words never go in the message)."""
    state = answer.get("state") if isinstance(answer, dict) else None
    if state == "done":
        return None
    if state not in REFUSED:
        return BrowserError("bad_value", "nothing on the page matches %s" % target)
    words = REFUSED[state]
    if state == "covered":
        by = answer.get("by") if isinstance(answer.get("by"), dict) else {}
        tag, role = str(by.get("tag") or ""), str(by.get("role") or "")
        name = tag if re.fullmatch(r"[a-z][a-z0-9-]{0,31}", tag) else ""
        if name and re.fullmatch(r"[a-z]{1,20}", role):
            name += " (%s)" % role
        words = words % (" (%s)" % name if name else "")
    return BrowserError("bad_value", "%s: %s %s; nothing was %s" % (state, target, words, done_word))


# The page check's measure (plan §AD.25, Design's eyes; the owner, 11-17: "analyze interfaces and designs and improve and
# critique"): run in the page at each width and theme, it answers the faults a phone and a desktop show, from the drawn
# page itself (what a markup audit cannot see): sideways overflow and what sticks out, targets under 44 px (on a
# phone), text under 12 px, native controls showing, pictures without alt. Names and counts only, a few examples each.
PAGE_CHECK_JS = r"""(() => {
  // The width being checked (a phone zooms out to fit a page that sticks out, so its own innerWidth can be wider).
  const W = __WIDTH__, out = { width: W, layout_width: window.innerWidth, scroll_width: document.documentElement.scrollWidth, title: document.title.slice(0, 200) };
  const seen = (el) => { const r = el.getBoundingClientRect(); const cs = getComputedStyle(el); return r.width > 0 && r.height > 0 && cs.visibility !== 'hidden' && cs.display !== 'none' && Number(cs.opacity) > 0.05; };
  const name = (el) => (el.tagName.toLowerCase() + (el.id ? '#' + el.id : '') + (typeof el.className === 'string' && el.className.trim() ? '.' + el.className.trim().split(/\s+/).slice(0, 2).join('.') : '')).slice(0, 80);
  const all = [...document.querySelectorAll('body *')].slice(0, 4000);
  const wide = all.filter((el) => { const r = el.getBoundingClientRect(); return r.right > W + 1 && r.width > 0 && seen(el); });
  out.overflow = { count: wide.length, examples: wide.slice(0, 4).map((el) => name(el) + ' ends at ' + Math.round(el.getBoundingClientRect().right) + 'px') };
  const press = all.filter((el) => el.matches('a[href],button,input:not([type=hidden]),select,textarea,[role=button],[role=tab],[role=switch],summary') && seen(el));
  const small = W < 700 ? press.filter((el) => { const r = el.getBoundingClientRect(); return r.width < 44 || r.height < 44; }) : [];
  out.small_targets = { count: small.length, of: press.length, examples: small.slice(0, 4).map((el) => { const r = el.getBoundingClientRect(); return name(el) + ' ' + Math.round(r.width) + 'x' + Math.round(r.height); }) };
  const texts = all.filter((el) => [...el.childNodes].some((n) => n.nodeType === 3 && n.textContent.trim()) && seen(el));
  const tiny = texts.filter((el) => parseFloat(getComputedStyle(el).fontSize) < 12);
  out.small_text = { count: tiny.length, examples: tiny.slice(0, 4).map((el) => name(el) + ' ' + getComputedStyle(el).fontSize) };
  const natives = all.filter((el) => (el.matches('select') || el.matches('input[type=checkbox],input[type=radio],input[type=file],input[type=range],input[type=color],input[type=date]')) && !el.hasAttribute('data-ov-native') && seen(el));
  out.native_controls = { count: natives.length, examples: natives.slice(0, 4).map(name) };
  const noAlt = all.filter((el) => el.matches('img') && !el.hasAttribute('alt') && seen(el));
  out.images_without_alt = { count: noAlt.length, examples: noAlt.slice(0, 4).map((el) => name(el) + ' ' + String(el.getAttribute('src') || '').slice(0, 60)) };
  return JSON.stringify(out);
})()"""


# A routine step's element (plan item 310): each candidate is CSS selectors that must all match one element. LOCATE
# counts each candidate's matches (-1: a selector the page cannot read); ACT finds the one element and acts on it in the
# same script, so the element it checked is the element it touches, on the origin it checked. It refuses a disabled or
# covered element and a link that leaves the routine's origin rather than following it. Anything that fails after the
# script may have acted (the browser going away, typing, a key) raises: the routine counts that step as uncertain.
ROUTINE_LOCATE_JS = """((cands) => cands.map((c) => {
  try { return [...document.querySelectorAll(c[0])].filter((el) => c.every((s) => el.matches(s))).length; } catch (e) { return -1; }
}))(%s)"""

ROUTINE_ACT_JS = """((c, how, origin) => {""" + SIGNIN_VERDICT_JS + """
  if (location.origin !== origin) return 'left_origin';
  let els;
  try { els = [...document.querySelectorAll(c[0])].filter((el) => c.every((s) => el.matches(s))); } catch (e) { return 'not_found'; }
  if (els.length !== 1) return els.length ? 'ambiguous' : 'not_found';
  const el = els[0];
  if (el.disabled || el.closest('[inert]') || el.getAttribute('aria-disabled') === 'true') return 'disabled';
  el.scrollIntoView({ block: 'center' });
  const r = el.getBoundingClientRect();
  const top = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
  if (!top || !(top === el || el.contains(top) || (top.control && top.control === el))) return 'covered';
  if (how === 'click') {
    const link = el.closest('a[href]');
    if (link) { try { if (new URL(link.href).origin !== origin) return 'outside_origin'; } catch (e) { return 'outside_origin'; } }
    el.click();
    return 'ok';
  }
  // A fill asks again in this same step, before the focus and the clearing (plan 315): the page may have put a sign-in
  // field there since the routine's check, and a password a person typed there is never cleared.
  if (how === 'fill' && verdict(el) !== 'ok') return 'not_allowed';
  el.focus();
  if (how === 'fill') {
    if ('value' in el) { el.value = ''; el.dispatchEvent(new Event('input', { bubbles: true })); } else if (el.isContentEditable) el.textContent = '';
  }
  return 'ok';
})(%s, %s, %s)"""

ROUTINE_SEEN_JS = """((e) => e.url !== undefined ? location.href.startsWith(e.url)
  : (document.body ? document.body.innerText : '').includes(e.text))(%s)"""
ROUTINE_HOLDS = ("not_found", "ambiguous", "disabled", "covered", "outside_origin", "left_origin")


class RoutineDriver:
    """routine.replay's hands on one Browser: one tab only, never a new address.

    The routine is bound to one tab of one browser process, as every browser command is (plan item 22, Browser._on): the
    tab its command named, else the tab in front at its first look. Every read, check and effect is addressed to that
    tab's session. context() says what is in front now; when that is another tab (a popup its click opened, a person's
    tab, a restarted browser) the routine holds ("context") and nothing is sent to either page.

    left() is how many seconds are left before the routine must answer (the command's deadline less a margin), or None.
    Every wait here ends by then, the browser's own included: a page that loads slowly after a click, or a page script
    that blocks (a confirm() dialog), would otherwise keep the answer past the deadline, where the core has stopped
    waiting and the receipt and its resume token reach nobody. With nothing left it raises expired: before an effect
    nothing was sent; after one the routine counts the step as uncertain."""

    def __init__(self, browser, sleep=time.sleep, left=None):
        self.b, self.sleep, self.left = browser, sleep, left
        self.page = None   # the tab's session the routine is bound to (Browser._on), set by its first look

    def _t(self, most):
        if self.left is None:
            return most
        left = self.left()
        if left <= 0:
            raise BrowserError("expired", "no time is left before the command's deadline")
        return min(most, left)

    def _bound(self):
        if self.page is None:
            self.context()
        return self.page

    def origin(self):
        return self.b._top_origin(self._bound(), self._t(self.b.timeout_s)).get("origin")

    def context(self):
        """(browser process, page session) of the page in front now. The first look binds the routine to that tab (the
        tab its command named: a command for a tab not in front is refused there, not_ready, before anything is read);
        a later look that differs is another page in front, and the routine holds."""
        b = self.b
        if self.page is None:
            b._need()
            self.page = b._on()
            return (self.page.gen, str(self.page))
        if b.retired or not b.alive():
            raise BrowserError("not_ready", "the browser is not running")
        b._follow()
        with b.follow_mu:
            generation, session = b.generation, b.session
        if not session:
            raise BrowserError("not_ready", "no page is open")
        return (generation, str(session))

    def locate(self, match):
        counts = self.b._eval(ROUTINE_LOCATE_JS % json.dumps(match), session=self._bound(), timeout_s=self._t(self.b.timeout_s))
        ok = isinstance(counts, list) and len(counts) == len(match) and all(isinstance(n, int) for n in counts)
        return counts if ok else [-1] * len(match)

    def act(self, step, pick, origin, value):
        page = self._bound()
        try:
            acting = self.b._mark(timeout_s=self._t(self.b.timeout_s))
        except BrowserError as e:
            if e.code == "expired":
                raise
            return "context"   # _on refused: another tab is in front (or none); nothing was sent
        if str(acting) != str(page) or getattr(acting, "gen", None) != page.gen:
            return "context"   # the page in front is not the routine's tab: nothing is sent to either
        keyed = KEY_CODES[step["key"]][1] if step["do"] == "press" else ""
        typing = step["do"] == "fill" or (keyed != "" and keyed.isprintable())   # Space types words; Enter and Tab do not
        if step["do"] == "fill" and pick is not None and not self._may_type(step["match"][pick], acting):
            return "not_allowed"   # a sign-in field: checked before it is focused and cleared, so nothing was sent
        if pick is not None:
            got = self.b._eval(ROUTINE_ACT_JS % (json.dumps(step["match"][pick]), json.dumps(step["do"]), json.dumps(origin)),
                               gesture=step["do"] == "click", session=acting, timeout_s=self._t(self.b.timeout_s))
            if got != "ok":
                return got if got in ROUTINE_HOLDS + ("not_allowed",) else "not_found"
        if typing and not self._may_type(None, acting):
            return "not_allowed"   # the focus is in a sign-in field (or where the check cannot see): nothing is typed
        if step["do"] == "fill":
            self.b.call("Input.insertText", {"text": value}, target_session=acting, timeout_s=self._t(self.b.timeout_s))
        elif step["do"] == "press":
            self.b._key(step["key"], acting, timeout_s=self._t(self.b.timeout_s))
        # Browser._settle on the acted tab's own events, with every wait ending in time.
        if self.b._wait_for(("Page.frameStartedLoading", "Page.frameNavigated"), self._t(2.0), acting):
            self.b._wait_for(("Page.loadEventFired",), self._t(self.b.timeout_s), acting)
        self.sleep(self._t(0.3))
        return "ok"

    def _may_type(self, candidate, acting):
        """Browser._signin_guard for a routine (plan 315): the agent's browser never types into a sign-in field, an
        approved routine's fill or typing key included. candidate: the element about to be focused, else the focus."""
        try:
            self.b._signin_guard(candidate, session=acting, timeout_s=self._t(self.b.timeout_s))
        except BrowserError as e:
            if e.code == "not_allowed":
                return False
            raise
        return True

    def seen(self, expect, tries=5):
        for n in range(tries):   # a page may answer a moment after the action: about two seconds at most
            if self.b._eval(ROUTINE_SEEN_JS % json.dumps(expect), session=self._bound(),
                            timeout_s=self._t(self.b.timeout_s)) is True:
                return True
            if n < tries - 1:
                self.sleep(self._t(0.4))
        return False

    def pause(self):   # between looks for an element, before any effect: the guard then says when time is up
        left = None if self.left is None else self.left()
        self.sleep(0.5 if left is None else max(0.0, min(0.5, left)))


class BrowserError(Exception):
    def __init__(self, code, message):
        super().__init__(message)
        self.code = code
        self.message = message


# chrome-headless-shell (Chrome for Testing's headless build, Link v0.69): a browser desk and the agent's headless
# browser run it where it is installed. Measured 11-14 on one machine against full Chrome with --headless=new: started
# in 92 ms against 290, a page in 15 ms against 105, a screenshot in 49 ms against 69, and 177 MB against 300 MB (PSS)
# in 5 processes against 10. A desk host's installer puts it here and keeps it current (a daily timer).
HEADLESS_SHELL_PATHS = ("/opt/openvibe-link/chrome-headless-shell/chrome-headless-shell",)


def find_headless_shell(which, configured=None):
    """chrome-headless-shell's path: the configured one, else where the installer puts it, else on PATH; or None."""
    if configured:
        return configured if os.path.isfile(configured) and os.access(configured, os.X_OK) else None
    for path in HEADLESS_SHELL_PATHS:
        if os.path.isfile(path) and os.access(path, os.X_OK):
            return path
    return which("chrome-headless-shell")


def is_headless_shell(binary):
    """Whether binary is chrome-headless-shell: always headless, and it takes no --headless flag."""
    return bool(binary) and os.path.basename(os.path.realpath(binary)) == "chrome-headless-shell"


def find_binary(which, platform, configured=None):
    """The Chromium-family browser to drive: the configured path, else the first one on PATH (or a macOS app)."""
    if configured:
        return configured if os.path.isfile(configured) and os.access(configured, os.X_OK) else None
    for name in CANDIDATES:
        path = which(name)
        if path:
            return path
    if platform == "darwin":
        for path in MAC_APPS:
            if os.path.isfile(path):
                return path
    return None


class _StepSent:
    """How many messages one of the agent's steps sent to the browser (Browser.step)."""

    def __init__(self):
        self.messages = 0


class Browser:
    def __init__(self, binary, profile, headless=True, timeout_s=15.0, popen=subprocess.Popen, extra_args=(), env=None,
                 sandbox=None, relay=None):
        self.binary = binary
        # Link v0.77: ov-desk's browser relay (`ov-desk browser -- <browser argv>`), when the plugin found one that
        # answers --check. Every message passes through it unchanged; a browser desk's frames (OV.frame) are taken and
        # written there, in Rust, so the pictures never pass through this process. None: the browser's pipe is ours.
        self.relay = relay
        self.env = env   # the private desk's display and bus, or None for this process's own
        # On a desk host serving other people (desk_isolation sandbox): the `openvibe-link desk-sandbox … --` command the
        # browser runs under, its profile inside the sandbox (profile is then a path in there, never made here).
        self.sandbox = list(sandbox) if sandbox else None
        self.extra_args = list(extra_args)
        self.stderr_tail = []
        self.profile = profile
        self.headless = headless
        self.timeout_s = timeout_s
        self.popen = popen
        self.proc = None
        self.out = None
        self.inp = None
        self.next_id = 0
        self.waiting = {}          # message id -> [event, result]
        self.events = []           # (method, sessionId) seen since the last mark
        self.mu = threading.Lock()
        self.session = None
        self.used_at = 0.0
        self.download_dir = None   # a desk's own downloads folder (set before the first action), else the browser's default
        self.allow_downloads = False   # below level full the browser is told to deny every download (F4)
        self._downloads_state = None   # what was last told to the browser: "deny", "allow" or None
        self.window = (1280, 900)  # the window's size
        self.page_size = None      # on a browser desk, the page's exact size (the desk's: its page is its screen)
        self.write_mu = threading.Lock()   # one message at a time on the pipe: actions and the live view share it
        self.start_mu = threading.Lock()
        self.spawn_mu = threading.Lock()  # Stop fences process creation without waiting for CDP to become ready
        self.exit_mu = threading.Lock()   # one owner confirms exit before any caller can finish teardown
        self.retired = False
        self.target = None         # the page in front: the agent reads and acts on it, a browser desk shows it
        self.behind = []           # (target, session) of the pages it was opened from, newest last
        self.tab_events = []       # Target.targetCreated / targetDestroyed seen since the last _follow
        self.tab_change = None     # "opened" or "closed" since the last _mark: said in the action's receipt
        # The tabs this browser's agent owns: target id -> {"id": handle, "kind": "main" or "popup", "from": handle,
        # "gen": the browser process it belongs to}. A tab is reserved here before it is attached, and only a tab reserved
        # in the running process is ever attached: a tab the person opened in this browser is never driven. Handles are
        # never reused (_TAB_COUNT), so a handle from before a restart, or from another desk, names nothing.
        self.tabs = {}
        self.generation = 0        # one more at each start and close: what was reserved or pinned in another is void
        self._cmd = threading.local()   # the command in flight on this thread: its pinned tab and the tab it acted on
        self.last_navigation = None   # the URL of the last main-frame navigation (a desk stream's allow-list reads it)
        self.follow_mu = threading.Lock()
        self.storage_origins = set()
        self._owner_profile_origins = set()
        self._owner_profile_pending = {}
        self._owner_profile_omitted = set()
        self.after_start = None    # called once the browser runs (a kept profile's session cookies go back in)
        self.start_s = None        # how long its last start took, in s (the desk's log says it)
        self.opened = False        # a page was opened in this process: only the first open is tried twice
        self.allowed_origins = None  # fixed for this browser process; a new task gets a new proxy and process
        # A warm browser for a cloud desk (link_egress.py): its desk-sandbox reads the desk's name on stdin when a lease
        # takes it and answers on stdout; every other browser's sandbox has neither.
        self.egress_late = False
        self.task_egress = None
        self._step = threading.local()   # the check of the agent's step on this thread (step), or none

    @contextlib.contextmanager
    def step(self, check):
        """Run one of the agent's steps on this thread with check() called before every message it sends to the
        browser: a check that raises (the person took over the browser) stops the step at its next message, so work
        already running cannot act again. The live view and closing the browser are not steps. It yields the step's
        count of messages sent (messages): a step stopped after its first may already have acted."""
        sent = _StepSent()
        self._step.check, self._step.sent = check, sent
        try:
            yield sent
        finally:
            self._step.check = self._step.sent = None

    @contextlib.contextmanager
    def _undoing(self):
        """Undo what the agent's own step set on its tab (a phone emulation, a storage initializer) even when the person
        took the browser over mid-step: the step's check is off for these messages only, so the person gets the tab back
        as it was before the step. Nothing new is done on the page."""
        check = getattr(self._step, "check", None)
        self._step.check = None
        try:
            yield
        finally:
            self._step.check = check

    def agent_tabs(self):
        """How many tabs the agent works in: the page in front and the pages it was opened from (0: not running)."""
        return 1 + len(self.behind) if self.target and self.alive() else 0

    def agent_pages(self):
        """The addresses of the agent's tabs, oldest first (the pages the one in front was opened from, then it): what a
        window shows the person who takes a headless browser over (reopen). Only web pages; nothing of the page itself."""
        infos = self.call("Target.getTargets", {}, session=False).get("targetInfos") or []
        url = {i.get("targetId"): i.get("url") for i in infos if isinstance(i, dict)}
        order = [t for t, _ in self.behind] + [self.target]
        return [url[t] for t in order if t and isinstance(url.get(t), str) and url[t].startswith(("https://", "http://"))]

    def all_cookies(self):
        """The browser's cookies, its session ones too, for the same profile's next process (reopen)."""
        return self.call("Storage.getCookies", {}, session=False).get("cookies") or []

    def reopen(self, pages, cookies):
        """In this browser just started: the cookies back in (a session cookie is not on disk), then each page, oldest
        first, as the agent's tabs: the first in its first tab, each next one in a tab of its own kept as the tab it was
        opened from keeps a popup (_follow), the last in front."""
        cookies = [{k: c[k] for k in COOKIE_FIELDS if k in c} for c in cookies if isinstance(c, dict)]
        if cookies:
            self.call("Storage.setCookies", {"cookies": cookies}, session=False)
        for i, url in enumerate(pages[-(MAX_FOLLOWED + 1):]):
            if i == 0:
                self.call("Page.navigate", {"url": url})
                continue
            was = (self.target, self.session)
            target = self.call("Target.createTarget", {"url": url}, session=False)["targetId"]
            self._reserve(target, "popup", was[0])
            self.target = target
            self._attach(target)
            self.behind.append(was)

    # ---- the process and the pipe ------------------------------------------------------------------------------------
    def alive(self):
        proc = self.proc
        return proc is not None and proc.poll() is None

    def start(self):
        # One start at a time: an action and a browser desk's live view may both find the browser closed at once.
        with self.start_mu:
            if self.retired:
                raise BrowserError("not_ready", "this browser was stopped")
            if not self.alive():
                self._start()

    def _start(self):
        with self.exit_mu, self.spawn_mu:
            if self.retired:
                raise BrowserError("not_ready", "this browser was stopped")
            self.generation += 1   # the last process's tabs, and any command pinned to one of them, are void
            # Nothing of the last process is in front while the new one starts: a read in between finds no page.
            self.tabs, self.tab_events, self.target, self.session, self.behind = {}, [], None, None, []
            t0 = time.monotonic()
            self.opened = False
            self._spawn_and_attach_pipes()
            generation = self.generation
        # Do not hold the spawn lock while waiting for Chrome's first reply. A local stop can close the pipes.
        # One cold-start budget covers the first page as well: Page.enable waits for its renderer, which on a cold
        # runner starts well after createTarget answered (CI, 12-26: Page.enable unanswered after 15 s).
        deadline = time.monotonic() + max(self.timeout_s, STARTUP_S)
        target = self.call("Target.createTarget", {"url": "about:blank"}, session=False, timeout_s=self._left(deadline))["targetId"]
        self.target, self.behind = target, []
        self._reserve(target, "main", generation=generation)
        self._attach(target, deadline)
        # Pages this page opens (a sign-in popup, a link to a new tab) are followed: see _follow.
        self.call("Target.setDiscoverTargets", {"discover": True}, session=False)
        self._apply_download_policy()
        self.start_s = time.monotonic() - t0
        if self.after_start:
            hook, self.after_start = self.after_start, None
            hook()

    def _spawn_and_attach_pipes(self):
        if not self.sandbox:
            os.makedirs(self.profile, mode=0o700, exist_ok=True)
        to_chrome_r, to_chrome_w = os.pipe()
        from_chrome_r, from_chrome_w = os.pipe()
        argv = [self.binary, "--remote-debugging-pipe", "--user-data-dir=%s" % self.profile, "--no-first-run",
                "--no-default-browser-check", "--disable-background-networking", "--disable-sync",
                "--disable-component-update", "--password-store=basic", "--window-size=%d,%d" % self.window, "about:blank"]
        if self.headless and not is_headless_shell(self.binary):
            argv.insert(1, "--headless=new")
        argv[1:1] = self.extra_args
        if self.relay:
            argv[:0] = [self.relay, "browser", "--"]   # ov-desk takes our 3 and 4 and gives the browser its own pair
        if self.sandbox:
            argv[:0] = self.sandbox   # fds 3 and 4 pass through the sandbox to the browser

        def fds():
            # In the child: Chromium reads commands on 3 and writes on 4. Both ends move above 10 first, so placing one
            # never closes the other; 3 and 4 are in pass_fds, so the close that follows this function keeps them.
            import fcntl
            r = fcntl.fcntl(to_chrome_r, fcntl.F_DUPFD, 10)
            w = fcntl.fcntl(from_chrome_w, fcntl.F_DUPFD, 10)
            os.dup2(r, 3)
            os.dup2(w, 4)

        late = subprocess.PIPE if self.egress_late else subprocess.DEVNULL
        self.proc = self.popen(argv, stdin=late, stdout=late, stderr=subprocess.PIPE,
                               pass_fds=(3, 4), preexec_fn=fds, start_new_session=True, **({"env": self.env} if self.env else {}))
        threading.Thread(target=self._stderr, args=(self.proc.stderr,), name="computer-browser-err", daemon=True).start()
        os.close(to_chrome_r)
        os.close(from_chrome_w)
        self.out = os.fdopen(to_chrome_w, "wb", buffering=0)
        self.inp = os.fdopen(from_chrome_r, "rb", buffering=0)
        threading.Thread(target=self._reader, args=(self.inp,), name="computer-browser", daemon=True).start()

    def _apply_download_policy(self):
        """Below level full nothing is downloaded (not into a desk folder, not the browser's own); at full a desk's own
        folder is allowed. The plugin decides before the browser starts."""
        if not self.allow_downloads:
            self.call("Browser.setDownloadBehavior", {"behavior": "deny"}, session=False)
            self._downloads_state = "deny"
        elif self.download_dir:
            self.call("Browser.setDownloadBehavior", {"behavior": "allow", "downloadPath": self.download_dir}, session=False)
            self._downloads_state = "allow"
        elif self._downloads_state == "deny":
            # Back to the browser's own download folder after a level was raised (full, on the owner's screen).
            self.call("Browser.setDownloadBehavior", {"behavior": "default"}, session=False)
            self._downloads_state = None

    def _reserve(self, target, kind, opener=None, generation=None):
        """Own a tab before attaching to it, in the browser process `generation` (the running one by default): a new
        handle, its kind, and for a popup the tab it came from. Nothing is reserved for a process that already ended."""
        generation = self.generation if generation is None else generation
        if generation != self.generation:
            raise BrowserError("not_ready", "the browser restarted")
        tab = {"id": "tab-%s-%d" % (_TAB_EPOCH, next(_TAB_COUNT)), "kind": kind, "gen": generation}
        if opener in self.tabs:
            tab["from"] = self.tabs[opener]["id"]
        self.tabs[target] = tab
        return tab

    def _left(self, deadline):
        """What is left of a start's deadline for one call, never less than the usual answer time and never more than
        the start's budget (a coarse clock, as on Windows, that has not moved since the deadline was set leaves only
        float rounding, which can come out above it); None without one."""
        if deadline is None:
            return None
        return max(self.timeout_s, min(max(self.timeout_s, STARTUP_S), deadline - time.monotonic()))

    def _attach(self, target, deadline=None):
        """Drive that page: a session of its own, its events on, and a browser desk's exact size. Only a tab reserved
        for this agent (_reserve) in the running browser process is attached. deadline: the first start's (_start),
        whose first page may still be starting; a popup's attach has the usual answer time."""
        tab = self.tabs.get(target)
        if tab is None or tab.get("gen") != self.generation:
            raise BrowserError("not_allowed", "that tab is not this agent's")
        session = self.call("Target.attachToTarget", {"targetId": target, "flatten": True}, session=False,
                            timeout_s=self._left(deadline))["sessionId"]
        if tab.get("gen") != self.generation:
            raise BrowserError("not_ready", "the browser restarted")   # a closed process's tab is never the page in front
        self.session = session
        self.call("Page.enable", timeout_s=self._left(deadline))
        self.call("Runtime.enable", timeout_s=self._left(deadline))
        if self.page_size:
            self.call("Emulation.setDeviceMetricsOverride", {"width": self.page_size[0], "height": self.page_size[1],
                                                              "deviceScaleFactor": 1, "mobile": False},
                      timeout_s=self._left(deadline))

    def _follow(self):
        """Keep the page in front in front: a page this page opened (a sign-in popup, a link that opens a new tab)
        becomes the page the agent reads and acts on, and a browser desk shows; when it closes (a popup closes itself
        after a sign-in), the page it came from is in front again. Only pages opened from the followed pages, at most
        MAX_FOLLOWED deep; anything else in the browser is left alone."""
        with self.follow_mu:
            with self.mu:
                events, self.tab_events = self.tab_events, []
            generation = self.generation
            for method, params in events:
                if self.generation != generation:
                    return   # the browser closed or restarted meanwhile: these events were its last process's
                info = params.get("targetInfo") or {}
                ours = [self.target] + [t for t, _ in self.behind]
                if method == "Target.targetCreated" and info.get("type") == "page" and info.get("openerId") in ours:
                    if len(self.behind) >= MAX_FOLLOWED:
                        continue
                    was = (self.target, self.session)
                    try:
                        self._reserve(info["targetId"], "popup", info.get("openerId"), generation=generation)
                        self.target = info["targetId"]
                        self._attach(self.target)
                    except BrowserError:
                        self.tabs.pop(info["targetId"], None)
                        if self.generation != generation:
                            return   # closed or restarted meanwhile: the old page is not put back in front
                        self.target, self.session = was
                        continue
                    self.behind.append(was)
                    self.tab_change = "opened"
                    self._ready(_Bound(self.session, generation))
                elif method == "Target.targetDestroyed":
                    gone = params.get("targetId")
                    self.tabs.pop(gone, None)
                    if gone == self.target and self.behind:
                        self.target, self.session = self.behind.pop()
                        self.tab_change = "closed"
                    else:
                        self.behind = [(t, sess) for t, sess in self.behind if t != gone]

    def _front_changed(self, session, timeout_s=1.0):
        """Whether the page in front changed from that session's (its page closed), waiting up to timeout_s for the
        browser to say so."""
        end = time.monotonic() + timeout_s
        while True:
            self._follow()
            if self.session != session:
                return True
            if time.monotonic() >= end:
                return False
            time.sleep(0.05)

    def _ready(self, session=None, timeout_s=10.0):
        """Wait (a little) for a page just followed (that session's) to finish loading."""
        end = time.monotonic() + timeout_s
        while time.monotonic() < end:
            try:
                if self._eval("document.readyState", session=session) == "complete":
                    return
            except BrowserError:
                pass
            time.sleep(0.1)

    def _stderr(self, stream):
        """Keep the browser's last lines of stderr: why it closed, when it does."""
        for line in iter(stream.readline, b""):
            self.stderr_tail = (self.stderr_tail + [line.decode("utf-8", "replace").strip()])[-5:]

    def _reader(self, stream=None):
        stream = self.inp if stream is None else stream
        buf = b""
        while True:
            try:
                chunk = stream.read(65536)
            except (OSError, ValueError):
                chunk = b""
            if not chunk:
                break
            buf += chunk
            while b"\0" in buf:
                raw, buf = buf.split(b"\0", 1)
                try:
                    msg = json.loads(raw.decode("utf-8"))
                except ValueError:
                    continue
                if "id" in msg:
                    with self.mu:
                        slot = self.waiting.get(msg["id"])
                    if slot is not None:
                        slot[1] = msg
                        slot[0].set()
                elif "method" in msg:
                    with self.mu:
                        if msg["method"] == "Target.detachedFromTarget":
                            # Its page closed (a popup that closes itself): a call still waiting on it is never answered
                            # (Chrome on macOS stays silent), so it fails at once and _eval reads the page in front again.
                            gone = (msg.get("params") or {}).get("sessionId")
                            for waiting in self.waiting.values():
                                if gone and waiting[2] == gone and waiting[1] is None:
                                    waiting[1] = {"error": {"message": "Session closed: its page closed"}}
                                    waiting[0].set()
                        self.events.append((msg["method"], msg.get("sessionId")))
                        if msg["method"] == "Page.frameNavigated":
                            frame = (msg.get("params") or {}).get("frame") or {}
                            if not frame.get("parentId") and frame.get("url"):
                                self.last_navigation = frame["url"]
                        if msg["method"] in ("Target.targetCreated", "Target.targetDestroyed"):
                            self.tab_events = (self.tab_events + [(msg["method"], msg.get("params") or {})])[-50:]
                        if len(self.events) > 500:
                            del self.events[:250]
        with self.mu:
            for slot in self.waiting.values():
                slot[0].set()

    def _address(self, session, target_session):
        """The page session a call goes to: target_session (the page it is for, bound by _on to its browser process), else
        the page in front; None for the browser itself. A call for a page of a browser process that ended is refused
        (not_ready) before anything is sent, so it never reaches a page of the next one."""
        if not session:
            return None
        if target_session is None:
            return self.session
        if not target_session:
            raise BrowserError("not_ready", "no page is open: open a URL first")
        gen = getattr(target_session, "gen", None)
        if gen is not None and gen != self.generation:
            raise BrowserError("not_ready", "the browser restarted: that tab is gone and nothing was sent to it")
        return target_session

    def call(self, method, params=None, session=True, timeout_s=None, *, target_session=None):
        check = getattr(self._step, "check", None)
        if check is not None and method != "Browser.close":
            check()
        sid = self._address(session, target_session)
        stale = getattr(target_session, "gen", None) if session else None
        with self.mu:
            self.next_id += 1
            mid = self.next_id
            slot = [threading.Event(), None, sid]   # the page's session it went to: answered at once if that page closes
            self.waiting[mid] = slot
        msg = {"id": mid, "method": method, "params": params or {}}
        if sid:
            msg["sessionId"] = sid
        sent = getattr(self._step, "sent", None) if check is not None else None
        try:
            try:
                with self.write_mu:
                    if self.retired and method != "Browser.close":
                        raise BrowserError("not_ready", "this browser was stopped")
                    if sent is not None:
                        sent.messages += 1   # counted before the write: a write that fails part way may have arrived
                    self.out.write(json.dumps(msg).encode("utf-8") + b"\0")
            except (OSError, ValueError, AttributeError):
                raise BrowserError("hardware", "the browser is not running")
            ok = slot[0].wait(timeout_s or self.timeout_s)
        finally:
            with self.mu:
                self.waiting.pop(mid, None)
        if self.retired and method != "Browser.close":
            raise BrowserError("not_ready", "this browser was stopped")
        if stale is not None and stale != self.generation:
            raise BrowserError("not_ready", "the browser restarted while %s waited: that tab is gone" % method)
        if not ok:
            raise BrowserError("expired", "the browser did not answer %s in time" % method)
        if slot[1] is None:
            why = " | ".join(x for x in self.stderr_tail if x)[-400:]
            raise BrowserError("hardware", "the browser closed" + (": %s" % why if why else ""))
        if "error" in slot[1]:
            raise BrowserError("bad_value", "%s: %s" % (method, slot[1]["error"].get("message", "refused")))
        return slot[1].get("result", {})

    def _mark(self, timeout_s=None):
        """Just before an action: check the tab its command named, record the tab it acts on (and whether that tab's
        window had the focus), and start counting what follows. The session it returns is the one to act on. timeout_s
        bounds the focus reading (a routine's every wait ends before its deadline)."""
        session = self._act(focus=True, fresh=True, timeout_s=timeout_s)
        with self.mu:
            self.events = []
        self.tab_change = None
        return session

    # ---- which tab a command acts on (plan item 22) -------------------------------------------------------------------
    def _command(self):
        cmd = self.__dict__.get("_cmd")
        if cmd is None:
            cmd = self._cmd = threading.local()
        return cmd

    def begin_command(self, tab=None):
        """Start one command on this thread. tab: the handle it is meant for. Until it acts, every read and check of the
        command and the action itself run on one tab of this browser process, on the session it was checked on (_on): the
        tab named, else the tab its first read found in front. A popup that came to the front, a restarted browser or
        another desk's handle is refused with not_ready, before the page is touched."""
        cmd = self._command()
        cmd.on, cmd.named, cmd.pin, cmd.acted, cmd.read = True, tab, None, None, None
        if tab is None:
            return
        if self.retired or not self.alive() or not self.session:
            raise BrowserError("not_ready", "%s is not open: this browser has no page" % tab)
        self._follow()
        with self.follow_mu:
            generation, target, session = self.generation, self.target, self.session
        front = self.tabs.get(target)
        if not session or front is None or front["id"] != tab or front.get("gen") != generation:
            raise BrowserError("not_ready", "%s is not the tab in front%s" % (tab, " (%s is)" % front["id"] if front else ""))
        cmd.pin = (generation, target, session, tab)

    def end_command(self):
        """The command on this thread is over (answered or failed): nothing of it binds what this thread does next."""
        cmd = self._command()
        cmd.on, cmd.named, cmd.pin, cmd.acted, cmd.read = False, None, None, None, None

    def _on(self):
        """The page a read, a check or an action of this thread's command uses now, as a session bound to its browser
        process (every call to it is refused once that process ended). Until the command has acted, that is the tab it is
        bound to (begin_command): the tab it named, else the tab its first read found in front, and a step finding another
        tab in front, that tab gone, or the browser restarted, is refused with not_ready. After it acted, what is in front
        is its result (a popup its click opened): the tab in front then, which the answer names as `front`. Each call
        records the tab it returns (tab_receipt)."""
        cmd = self._command()
        with self.follow_mu:   # never half a switch: a popup followed has its target and its session set together
            generation, target, session = self.generation, self.target, self.session
        if not session:
            raise BrowserError("not_ready", "no page is open: open a URL first")
        tab = self.tabs.get(target)
        tab = tab if tab and tab.get("gen") == generation else None
        if getattr(cmd, "on", False) and getattr(cmd, "acted", None) is None:
            pin = getattr(cmd, "pin", None)
            if pin is None:
                if tab is None:
                    raise BrowserError("not_ready", "the page in front is not this agent's tab: nothing was done")
                cmd.pin = pin = (generation, target, session, tab["id"])
            mine = self.tabs.get(pin[1])
            if (generation, target, session) != pin[:3] or mine is None or mine.get("gen") != pin[0]:
                raise BrowserError("not_ready", "%s is no longer the tab in front: nothing was done" % pin[3])
        cmd.read = {"gen": generation, "target": target, "tab": dict(tab) if tab else None}
        return _Bound(session, generation)

    def _act(self, focus=False, fresh=False, timeout_s=None):
        """The command acts now, on its tab (_on): record the tab it acts on and, with focus, whether that tab's window had
        the focus (fresh: each action does; else the tab an earlier step of the same command acted on stays, as
        page_check's measures the tab it opened). Returns that tab's session, bound to its browser process, which the
        action addresses explicitly (a page followed meanwhile by another caller never gets it)."""
        cmd = self._command()
        if fresh or getattr(cmd, "acted", None) is None:
            session = self._on()
            read = cmd.read
            cmd.acted = {"gen": read["gen"], "target": read["target"], "session": session, "tab": read["tab"],
                         "focus": focus, "before": self._has_focus(session, timeout_s) if focus else None}
            cmd.read = None   # what the answer shows from here on is read after the action
        return cmd.acted["session"]

    def _gone(self, generation, target):
        """Whether that tab closed (or its browser process ended), counting a close the browser said but no follow has
        handled yet."""
        if generation != self.generation or target not in self.tabs:
            return True
        with self.mu:
            return any(m == "Target.targetDestroyed" and p.get("targetId") == target for m, p in self.tab_events)

    def _has_focus(self, session, timeout_s=None):
        """Whether that page has the document focus (its window is the active one), or None when it cannot say. Asked of
        that session only: never of another page that came to the front. timeout_s: at most this long (none left: it
        cannot say)."""
        if not session or (timeout_s is not None and timeout_s <= 0):
            return None
        try:
            r = self.call("Runtime.evaluate", {"expression": "document.hasFocus()", "returnByValue": True},
                          target_session=session, **({} if timeout_s is None else {"timeout_s": timeout_s}))
        except BrowserError:
            return None
        if not isinstance(r, dict) or r.get("exceptionDetails"):
            return None
        focus = (r.get("result") or {}).get("value")
        return focus if isinstance(focus, bool) else None

    @staticmethod
    def _public(tab):
        return {k: v for k, v in tab.items() if k != "gen"} if tab else None

    def tab_receipt(self, timeout_s=None):
        """The tabs of the command that just ran, and the end of it: {"tab": the tab it acted on (or, for a read, the tab
        it read), "front": the tab whose page the answer shows (read after the action), else the tab in front when it
        answered}. They differ when its action opened a popup (now in front) or closed its own page. An action's tab
        carries "focus", that tab's window measured before and after on that tab's own session: "kept", "taken" (it took
        the focus: DevTools never raises a window, a page can), "lost", or "unknown" when either reading could not be made
        (that tab closed, the browser restarted, the page would not say). A tab that closed says "closed": true. An action
        on a page that is not one of this agent's tabs has "tab": null, never the front's name."""
        cmd = self._command()
        acted, read = getattr(cmd, "acted", None), getattr(cmd, "read", None)
        cmd.acted = cmd.pin = cmd.read = None
        if acted is not None and read is None:
            try:
                self._follow()   # nothing read since the action: what it made happen (a popup opened, its page closed)
            except BrowserError:
                pass
        front = self.tabs.get(self.target) if self.session else None
        front = self._public(front) if front and front.get("gen") == self.generation else None
        shown = self._public(read["tab"]) if read is not None else front
        if acted is None:
            return {"tab": shown, "front": shown} if shown else None   # a read: the tab it read
        if acted["tab"] is None:
            return {"tab": None, "front": shown}
        tab = self._public(acted["tab"])
        still = not self._gone(acted["gen"], acted["target"])
        if not still:
            tab["closed"] = True
        if acted["focus"]:
            before, after = acted["before"], self._has_focus(acted["session"], timeout_s) if still else None
            tab["focus"] = ("unknown" if before is None or after is None else
                            "kept" if before == after else "taken" if after else "lost")
        return {"tab": tab, "front": shown}

    def _wait_for(self, methods, timeout_s, session=None):
        """Wait for one of those events, from that page (session) only when one is named."""
        end = time.monotonic() + timeout_s
        while time.monotonic() < end:
            with self.mu:
                if any(m in methods and (session is None or s == session) for m, s in self.events):
                    return True
            time.sleep(0.05)
        return False

    def _eval(self, expression, gesture=False, context_id=None, sanitize_errors=False, session=None, timeout_s=None):
        # gesture: as a person's click (user activation), so a page may open its sign-in popup from the agent's click.
        # session: the page an action acts on (_act); it runs there or fails, never on another page.
        params = {"expression": expression, "returnByValue": True, "awaitPromise": True}
        if gesture:
            params["userGesture"] = True
        if context_id is not None:
            params["contextId"] = context_id
        bound = session is not None
        session = session if bound else self.session
        timed = {} if timeout_s is None else {"timeout_s": timeout_s}   # a routine's wait ends before its deadline
        try:
            r = (self.call("Runtime.evaluate", params, target_session=session, **timed) if bound
                 else self.call("Runtime.evaluate", params, **timed))
        except BrowserError as e:
            if sanitize_errors:
                raise BrowserError("bad_value", "the browser refused the page script")
            # The page in front just closed (a popup closes itself after a sign-in) before the browser said so: wait for
            # it to say so (a second at most), then once more on the page in front again. Not for an action's own page,
            # nor before a command bound to its tab has acted (_on refuses): that would be another tab.
            if bound or "session" not in e.message.lower() or not self._front_changed(session):
                raise
            r = self.call("Runtime.evaluate", params, target_session=self._on(), **timed)
        if r.get("exceptionDetails"):
            if sanitize_errors:
                raise BrowserError("bad_value", "the browser refused the page script")
            raise BrowserError("bad_value", "the page refused: %s" % r["exceptionDetails"].get("text", "an exception"))
        return r.get("result", {}).get("value")

    def _settle(self, navigated_timeout=2.0, session=None):
        """After an action: if it started a navigation (of that session's page: the one it acted on), wait for its load;
        then a short pause for scripts. Another tab's load never stands in for it."""
        if self._wait_for(("Page.frameStartedLoading", "Page.frameNavigated"), navigated_timeout, session):
            self._wait_for(("Page.loadEventFired",), self.timeout_s, session)
        time.sleep(0.3)

    # ---- the actions -----------------------------------------------------------------------------------------------
    def summary(self):
        self.used_at = time.monotonic()
        self._follow()
        shown = self._on()   # a read for a bound tab reads that tab or nothing; the answer names the tab it read
        try:
            page = self._eval(SUMMARY_JS, session=shown)
        except BrowserError as e:
            # The page just closed (a popup closes itself after a sign-in) before the browser said so: once it says so
            # (a second at most), read the page in front, and name that tab. Never for a command that named its tab and
            # has not acted: that would be another tab.
            cmd = self._command()
            named = getattr(cmd, "on", False) and getattr(cmd, "acted", None) is None and getattr(cmd, "named", None)
            if named or "session" not in e.message.lower() or not self._front_changed(shown):
                raise
            if getattr(cmd, "on", False) and getattr(cmd, "acted", None) is None:
                cmd.pin = None   # its page is gone: a read-only command reads what replaced it, and says so
            shown = self._on()
            page = self._eval(SUMMARY_JS, session=shown)
        # The page is untrusted. Cap UTF-8 bytes after JS's character cap, then put the nonce markers outside
        # that cap. A multi-byte page can exceed MAX_TEXT bytes even when it has MAX_TEXT characters.
        if isinstance(page, dict) and isinstance(page.get("text"), str):
            capped, cut = cap_json_text(page["text"], MAX_TEXT)
            title, title_cut = cap_json_text(page.get("title", ""), 512)
            url, url_cut = cap_json_text(page.get("url", ""), 2048)
            budget = MAX_PAGE_BYTES - len(json.dumps(capped).encode("utf-8")) - len(json.dumps(title).encode("utf-8")) - len(json.dumps(url).encode("utf-8")) - 2048
            links, elements = [], []
            for link in page.get("links") or []:
                if not isinstance(link, dict):
                    cut = True
                    continue
                label, label_cut = cap_json_text(link.get("text", ""), 160)
                href, href_cut = cap_json_text(link.get("href", ""), 2048)
                size = len(json.dumps({"text": label, "href": href}).encode("utf-8"))
                if size > budget:
                    cut = True
                    break
                links.append({"text": label, "href": href})
                budget -= size
                cut = cut or label_cut or href_cut
            for element in page.get("elements") or []:
                line, line_cut = cap_json_text(element, 256)
                size = len(json.dumps(line).encode("utf-8")) + 8
                if size > budget:
                    cut = True
                    break
                elements.append(line)
                budget -= size
                cut = cut or line_cut
            self._note_origin(page.get("url"))
            parts = origin_of(page.get("url"))
            if parts:
                scheme, host, port = parts
                origin = "%s://%s:%d" % (scheme, "[%s]" % host if ":" in host else host, port)
            else:
                origin = "unknown"
            if not re.fullmatch(r"https?://[A-Za-z0-9.:[\]-]+", origin):
                origin = "unknown"
            fenced, nonce = fence_text(capped, origin=origin)
            page = dict(page, url=url, title=title, text=fenced, links=links, elements=elements,
                        fence=nonce, origin=origin, truncated=bool(page.get("truncated") or cut or title_cut or url_cut))
            named = _watching_page(page)
            if named:
                page["watching"] = named
        return page

    def _note_origin(self, url):
        """Remember visited top-level origins for the owner snapshot, not legacy browser commands."""
        parts = origin_of(url)
        if parts and (self.allowed_origins is None or parts in self.allowed_origins):
            self._owner_profile_origins.add(_profile_origin(parts))

    def _stage_owner_profile_open(self, url, session=None):
        parts = origin_of(url)
        if not parts or (self.allowed_origins is not None and parts not in self.allowed_origins):
            return None
        origin = _profile_origin(parts)
        stores = self._owner_profile_pending.get(origin)
        if not stores:
            return None
        # Use a fresh isolated world on this target and only for this explicit open. Match the actual
        # top-level origin before touching storage (including after redirects); never navigate a site
        # just because it appeared in a backup. Do not expose backup values to the page's JS world.
        world, sid = "ov-owner-profile-" + secrets.token_hex(16), self.session if session is None else session
        source = """(() => {
          if (window.top !== window || location.origin !== %s) return;
          const restored = [];
          for (const [area, entries] of Object.entries(%s)) {
            try {
              const store = window[area];
              for (const [key, value] of entries) {
                // A rapid redirect/reload must not overwrite values the page already wrote.
                if (store.getItem(key) === null) store.setItem(key, value);
              }
              restored.push(area);
            } catch {}
          }
          globalThis.__ovRestoredProfileAreas = restored;
        })()""" % (json.dumps(origin), json.dumps(stores))
        try:
            script = self.call("Page.addScriptToEvaluateOnNewDocument", {"source": source, "worldName": world},
                               target_session=sid).get("identifier")
            if not script:
                raise BrowserError("hardware", "no initializer identifier")
        except BrowserError:
            # Chrome may have installed the initializer before its reply was lost.
            self.close()
            raise BrowserError("hardware", "could not stage saved browser storage") from None
        return origin, sid, world, script

    def _finish_owner_profile_open(self, pending):
        origin, sid, world, _ = pending
        frame = self.call("Page.getFrameTree", target_session=sid).get("frameTree", {}).get("frame", {})
        frame_id = frame.get("id")
        if not frame_id or frame.get("securityOrigin") != origin:
            return
        realm = self.call("Page.createIsolatedWorld", {"frameId": frame_id, "worldName": world},
                          target_session=sid).get("executionContextId")
        if realm is None:
            return
        reply = self.call("Runtime.evaluate", {"contextId": realm, "expression": "globalThis.__ovRestoredProfileAreas",
                                                "returnByValue": True}, target_session=sid)
        done = reply.get("result", {}).get("value")
        if isinstance(done, list):
            remaining = self._owner_profile_pending.get(origin)
            for area in ("localStorage", "sessionStorage"):
                if remaining is not None and area in done:
                    remaining.pop(area, None)
            if remaining == {}:
                self._owner_profile_pending.pop(origin, None)

    def open(self, url):
        self.start()
        acting = self._mark()   # the tab it opens in: saved storage is staged there, and its load is waited for there
        staged = self._stage_owner_profile_open(url, acting)
        try:
            r = self.call("Page.navigate", {"url": url}, target_session=acting)
            first, self.opened = not self.opened, True
            if r.get("errorText") and first:
                # A browser's first page can fail while its sandbox's network comes up (seen once right after a restart
                # of the Link): it is tried once more before the command answers.
                time.sleep(FIRST_OPEN_RETRY_S)
                r = self.call("Page.navigate", {"url": url}, target_session=acting)
            if r.get("errorText"):
                raise BrowserError("hardware", "could not open %s: %s" % (url, r["errorText"]))
            self._wait_for(("Page.loadEventFired",), self.timeout_s, acting)
            time.sleep(0.3)
            if staged:
                self._finish_owner_profile_open(staged)
        finally:
            if staged:
                try:
                    with self._undoing():   # a takeover mid-open still clears it, and never closes the person's browser
                        self.call("Page.removeScriptToEvaluateOnNewDocument", {"identifier": staged[3]}, target_session=staged[1])
                except BrowserError:
                    # An unconfirmed cleanup must not leave a storage initializer armed for later pages.
                    # If this target already closed, closing the dedicated browser is also safe.
                    self.close()
                    raise BrowserError("hardware", "could not clear the saved browser storage initializer")
        self._note_origin(url)
        return self.summary()

    def read(self):
        self._need()
        return self.summary()

    def active_origin(self, timeout_s=None):
        """Return the active target's top-level frame origin, never child-frame URLs."""
        self._need()
        return self._top_origin(self._on(), timeout_s)   # the origin of the tab this command is bound to, named on the answer

    def _top_origin(self, session, timeout_s=None):
        timed = {} if timeout_s is None else {"timeout_s": timeout_s}
        tree = self.call("Page.getFrameTree", target_session=session, **timed).get("frameTree", {}).get("frame", {})
        raw = tree.get("url", "")
        from urllib.parse import urlsplit
        u = urlsplit(raw)
        if u.scheme != "https" or not u.hostname:
            return {"origin": None}
        host = u.hostname.lower()
        if ":" in host:
            host = "[" + host + "]"
        try:
            port = u.port
        except ValueError:
            return {"origin": None}
        origin = "%s://%s%s" % (u.scheme, host, (":" + str(port)) if port and port != 443 else "")
        return {"origin": origin if EXACT_HTTPS_ORIGIN.fullmatch(origin) else None}

    def blind_fill(self, request_id, origin, username, password, code="", submit=False):
        """Fill fields a person could see in the top-level document (BLIND_FILL_JS) and return only an outcome code."""
        self._need()
        if not isinstance(request_id, str) or not re.fullmatch(r"fr_[A-Za-z0-9_-]{16,64}", request_id):
            raise BrowserError("bad_value", "invalid fill request")
        if not isinstance(origin, str) or not EXACT_HTTPS_ORIGIN.fullmatch(origin):
            raise BrowserError("bad_value", "invalid fill origin")
        if not isinstance(username, str) or not username or len(username) > 4096 or not isinstance(password, str) or not password or len(password) > 4096:
            raise BrowserError("bad_value", "invalid fill grant")
        if not isinstance(code, str) or len(code) > 32 or not isinstance(submit, bool):
            raise BrowserError("bad_value", "invalid fill grant")
        now = time.monotonic()
        with _blind_fill_lock:
            for key, expiry in list(_blind_fill_ids.items()):
                if expiry <= now: del _blind_fill_ids[key]
            if request_id in _blind_fill_ids:
                return {"outcome": "failed", "reason": "reused"}
            _blind_fill_ids[request_id] = now + 120
        # One page from here on: the origin is checked, and the fields filled, on the tab this fill acts on.
        acting = self._mark()
        active = self._top_origin(acting).get("origin")
        if active != origin:
            return {"outcome": "failed", "reason": "origin_changed"}
        script = BLIND_FILL_JS % (json.dumps(origin), json.dumps(username), json.dumps(password), json.dumps(code),
                                  "true" if submit else "false")
        try:
            result = self._fill_page(acting, script)
        finally:
            # Python strings cannot be zeroed; release the grant and generated script references promptly.
            del script, username, password, code
        if not isinstance(result, dict) or result.get("ok") is not True:
            return {"outcome": "failed", "reason": result.get("reason", "refused") if isinstance(result, dict) else "refused"}
        return {"outcome": "ok"}

    def _fill_page(self, session, script):
        """Run a blind fill's script (BLIND_FILL_JS) in a new isolated world of that page's top frame, after handing it
        the page's closed shadow roots: its answer."""
        frame = self.call("Page.getFrameTree", target_session=session).get("frameTree", {}).get("frame", {})
        frame_id = frame.get("id")
        if not frame_id:
            return {"ok": False, "reason": "origin_changed"}
        world = self.call("Page.createIsolatedWorld", {"frameId": frame_id, "grantUniveralAccess": False}, target_session=session)
        context_id = world.get("executionContextId")
        if not context_id:
            return {"ok": False, "reason": "refused"}
        self._hand_closed_roots(session, context_id)
        return self._eval(script, context_id=context_id, sanitize_errors=True, session=session)

    def _hand_closed_roots(self, session, context_id):
        """Give the fill's world (context_id) every closed shadow root of the page's top document, as
        globalThis.__ovClosedRoots there. What one draws can cover or fade a field and no script of the page can reach
        it, but the browser's own tree can (the way _guide_sign_in reads one). A tree that cannot be read, or a root that
        cannot be handed over, refuses the fill: a page that could not be checked is not a clean one. A frame's document
        is not entered: a frame is judged as the one box it is drawn in."""
        group = {"objectGroup": "openvibe-fill"}
        refused = BrowserError("bad_value", "the browser refused the page script")
        try:
            doc = self.call("Runtime.evaluate", dict(group, expression="document", contextId=context_id),
                            target_session=session).get("result", {}).get("objectId")
            tree = doc and self.call("DOM.describeNode", {"objectId": doc, "depth": -1, "pierce": True},
                                     target_session=session).get("node")
            if not isinstance(tree, dict):
                raise refused
            found, todo = [], [tree]
            while todo:
                node = todo.pop()
                for root in node.get("shadowRoots") or ():
                    if root.get("shadowRootType") == "closed":
                        found.append(root.get("backendNodeId"))
                    todo.append(root)
                todo.extend(node.get("children") or ())
            for backend in found:
                handle = self.call("DOM.resolveNode", dict(group, backendNodeId=backend, executionContextId=context_id),
                                   target_session=session).get("object", {}).get("objectId")
                done = handle and self.call("Runtime.callFunctionOn", {
                    "objectId": handle, "returnByValue": True,
                    "functionDeclaration": "function () { (globalThis.__ovClosedRoots = globalThis.__ovClosedRoots || []).push(this); return this.nodeType === 11; }",
                }, target_session=session)
                if not done or done.get("exceptionDetails") or done.get("result", {}).get("value") is not True:
                    raise refused
        finally:
            try:
                self.call("Runtime.releaseObjectGroup", group, target_session=session)
            except BrowserError:
                pass   # the page went: its handles went with it, and the fill's own script finds no page

    def routine_driver(self, left=None):
        return RoutineDriver(self, left=left)

    def _before(self):
        shown = self._on()   # the tab the action will act on (_mark refuses if another comes in front meanwhile)
        try:
            return self._eval(BEFORE_JS, session=shown)
        except BrowserError:
            return None

    def _with_receipt(self, before):
        after = self.summary()
        # Compare the page's body, not its new fence markers; otherwise every action appears to add two lines.
        plain = dict(after, text=parse_fenced(after.get("text")) or "")
        r = receipt(before, plain)
        if r is not None:
            if self.tab_change:
                r["page"] = self.tab_change   # a page it opened is now in front ("opened"), or that page closed ("closed")
            r["appeared"] = [fence_text(line, after.get("fence"), after.get("origin", "unknown"))[0] for line in r["appeared"]]
            after["receipt"] = r
        return after

    def click_href(self, selector=None, text=None):
        """The http(s) address a click would follow, or None (no match, a button, a script link). Read-only."""
        self._need()
        shown = self._on()   # the tab the click that follows is bound to: an origin checked here is checked there
        try:
            href = self._eval(TARGET_JS % (json.dumps(selector), json.dumps(text or "")), session=shown)
        except BrowserError:
            return None
        return href if isinstance(href, str) and href else None

    def click(self, selector=None, text=None):
        self._need()
        before = self._before()
        acting = self._mark()
        no = refused(self._eval(CLICK_JS % (json.dumps(selector), json.dumps(text or "")), gesture=True, session=acting),
                     selector or repr(text), "clicked")
        if no:
            raise no
        self._settle(2.0, acting)
        return self._with_receipt(before)

    def _signin_guard(self, selector=None, session=None, timeout_s=None):
        """Refuse (not_allowed) typing into a sign-in field, or where the check cannot see. A failed check, a missing
        world or an odd answer refuses too: never read as 'not a sign-in'. session: the page the words then go to; every
        question goes to that page, so a page that comes to the front meanwhile (a look at a desk follows a popup while
        this runs) is never the one asked instead. selector: a CSS selector, or a routine's candidate (selectors that
        must all fit one element). timeout_s bounds each question (a routine's every wait ends before its deadline)."""
        sid = session or self.session
        timed = {} if timeout_s is None else {"timeout_s": timeout_s}
        try:
            frame_id = self.call("Page.getFrameTree", target_session=sid, **timed).get("frameTree", {}).get("frame", {}).get("id")
            world = self.call("Page.createIsolatedWorld", {"frameId": frame_id, "grantUniveralAccess": False},
                              target_session=sid, **timed) if frame_id else {}
            r = self.call("Runtime.evaluate", {"expression": SIGNIN_JS % json.dumps(selector), "returnByValue": False,
                                               "contextId": world["executionContextId"], "objectGroup": "ov-signin"},
                          target_session=sid, **timed)
            result = r.get("result") or {}
            if r.get("exceptionDetails"):
                answer = None
            elif result.get("type") == "string":
                answer = result.get("value")
            elif result.get("subtype") == "node" and result.get("objectId"):
                # A div, a span or the body has the focus: a closed shadow root in it is where the words would go.
                node = self.call("DOM.describeNode", {"objectId": result["objectId"], "depth": 0, "pierce": True},
                                 target_session=sid, **timed)["node"]
                kinds = [root.get("shadowRootType") for root in node.get("shadowRoots") or []]
                answer = "unknown" if any(kind != "user-agent" for kind in kinds) else "ok"
            else:
                answer = None
        except (BrowserError, KeyError, AttributeError, TypeError):
            answer = None
        try:
            self.call("Runtime.releaseObjectGroup", {"objectGroup": "ov-signin"}, target_session=sid, **timed)
        except BrowserError:
            pass
        if answer in ("ok", "none"):
            return
        if answer == "signin":
            raise BrowserError("not_allowed", SIGNIN_REFUSED)
        raise BrowserError("not_allowed", "nothing was typed: this cannot check the field the words would go to "
                           "(a frame from another site, or a closed part of the page)")

    def signin_anywhere(self):
        """The sign-in check (_signin_guard) for keys that reach this browser's window from the machine's keyboard
        (xdotool or cliclick), not through its pipe: they go to whichever page has the window's focus, which the pipe
        cannot tell, so every page of this browser is asked, a tab opened from the keyboard too. A page this agent
        drives is asked on its own session; any other on a session attached for the question only, and detached after.
        Refuses (not_allowed) when one has the focus in a sign-in field or where the check cannot see; any failure
        refuses too."""
        with self.follow_mu:
            known = dict(self.behind)
            if self.target:
                known[self.target] = self.session
        try:
            pages = [t for t in self.call("Target.getTargets", session=False).get("targetInfos") or []
                     if t.get("type") == "page"]
            for info in pages:
                sid, temporary = known.get(info["targetId"]), None
                if not sid:
                    sid = temporary = self.call("Target.attachToTarget", {"targetId": info["targetId"], "flatten": True},
                                                session=False)["sessionId"]
                try:
                    self._signin_guard(session=sid)
                finally:
                    if temporary:
                        try:
                            self.call("Target.detachFromTarget", {"sessionId": temporary}, session=False)
                        except BrowserError:
                            pass
        except (KeyError, AttributeError, TypeError):
            raise BrowserError("not_allowed", "nothing was typed: this browser's pages could not be checked")

    def _type(self, text, acting):
        """Type text where the focus is, after the sign-in check (the twin of fill's: right before the words go), on the
        tab the command acts on (_mark), the page that was checked. Every typing is checked: no input is proven to be the
        person's own (Bot stamps a person's live-screen keys and an agent's alike)."""
        self._signin_guard(session=acting)
        self.call("Input.insertText", {"text": text}, target_session=acting)

    def fill(self, selector, text):
        self._need()
        acting = self._mark()
        self._signin_guard(selector, session=acting)   # before it is focused and cleared: a person's typed password stays
        got = self._eval(FOCUS_JS % json.dumps(selector), session=acting)
        if isinstance(got, dict) and got.get("state") == "signin":
            raise BrowserError("not_allowed", SIGNIN_REFUSED + "; nothing was cleared or typed")
        no = refused(got, selector, "typed")
        if no:
            raise no
        self._type(text, acting)
        # Report dispatch, not whether the page accepted or saved the value. Do not read back even visible content:
        # script on the page may echo the filled value or update the active field with private information.
        return {"done": True, "selector": selector, "chars": len(text), "receipt": {"outcome": "input_sent"}}

    def press(self, key):
        self._need()
        before = self._before()
        acting = self._mark()   # the keys go to this tab, the page that is checked
        text = KEY_CODES[key][1]
        if text and text.isprintable():
            self._signin_guard(session=acting)   # Space types words; Enter and Tab move or send
        self._key(key, session=acting)
        self._settle(2.0, acting)
        return self._with_receipt(before)

    def _key(self, key, session, timeout_s=None):
        """One key, down and up, addressed to that page's session (the one the action acts on)."""
        code, text = KEY_CODES[key]
        base = {"key": key, "code": key if key != "Space" else "Space", "windowsVirtualKeyCode": code, "nativeVirtualKeyCode": code}
        timed = {} if timeout_s is None else {"timeout_s": timeout_s}
        self.call("Input.dispatchKeyEvent", dict(base, type="keyDown", **({"text": text} if text else {})),
                  target_session=session, **timed)
        self.call("Input.dispatchKeyEvent", dict(base, type="keyUp"), target_session=session, **timed)

    def back(self):
        self._need()
        before = self._before()
        acting = self._mark()
        self._eval("history.back()", session=acting)
        self._settle(2.0, acting)
        return self._with_receipt(before)

    # ---- a person's takeover, guided to one field (plan item 24, guide.py) ------------------------------------------
    GUIDE_REFUSALS = {
        "sign-in field": ("not_allowed", "a sign-in or code field is not guided here: hand the whole sign-in to the person"),
        "other-site frame": ("not_allowed", "that holds a frame from another site, which cannot be checked for a sign-in "
                                            "field: guide the one field itself"),
        "hidden field": ("bad_value", "the person cannot see that field (hidden, see-through or off the page): guide the one they use"),
        "disabled field": ("bad_value", "that field is turned off (disabled) on the page, so the person cannot use it: "
                                        "guide one they can"),
        "covered field": ("bad_value", "something on the page covers that field: have it closed first"),
        "page changed": ("not_ready", "the page changed while that field was checked: guide again"),
    }
    guide_decode_s = GUIDE_DECODE_S
    guide_show_share = 0.8   # a show still runs only within this share of the wait, so it is answered before the wait ends
    _guide = None   # {session, world, expect} of the one guide shown, or None
    GUIDE_BUSY = object()   # the page did not answer in time: it is busy, not gone

    def _guide_eval(self, expression, where):
        """Run in the guide's own isolated world on its own page; None when that page or world is gone, GUIDE_BUSY when
        the page did not answer in time (its scripts hold it: the field and the guide are still there)."""
        try:
            r = self.call("Runtime.evaluate", {"expression": expression, "returnByValue": True, "awaitPromise": True,
                                               "contextId": where["world"]}, target_session=where["session"])
        except BrowserError as e:
            return self.GUIDE_BUSY if e.code == "expired" else None
        if r.get("exceptionDetails"):
            return None
        return r.get("result", {}).get("value")

    def _guide_world(self, session):
        """A fresh isolated world on that page (the tab the command is bound to, _on): the page's scripts can neither read
        nor change the guide."""
        frame_id = self.call("Page.getFrameTree", target_session=session).get("frameTree", {}).get("frame", {}).get("id")
        world = self.call("Page.createIsolatedWorld", {"frameId": frame_id, "worldName": "openvibe-guide",
                                                        "grantUniveralAccess": False}, target_session=session) if frame_id else {}
        if not world.get("executionContextId"):
            raise BrowserError("bad_value", "the browser refused the page script")
        return {"session": session, "world": world["executionContextId"]}

    def _guide_tab(self, g):
        """A later command's check or end of guide g (plan item 22): it runs on the guide's own tab, by the session the
        guide was drawn on (refused once that browser process ended), never on the page in front. A command naming another
        tab is refused with not_ready; the answer names the guide's tab as the tab read."""
        cmd = self._command()
        pin, on = getattr(cmd, "pin", None), g.get("on")
        if pin is not None and (on is None or (pin[0], pin[1]) != (on["gen"], on["target"])):
            raise BrowserError("not_ready", "%s does not show this guide%s: nothing was done"
                               % (pin[3], " (%s does)" % on["tab"]["id"] if on and on.get("tab") else ""))
        if on is not None and getattr(cmd, "on", False):
            cmd.read = dict(on)

    def _guide_sign_in(self, selector, where, expression=None, then=None):
        """holds_sign_in for the one element the selector names (or the expression answers), read from the browser's own
        tree (closed shadow roots and frames included); "" when the expression answers no element, the lookup's reason
        when the selector names none or more, None when the page or world is gone, GUIDE_BUSY when the page did not
        answer in time. then(handle), when given, runs on that very element once its tree is found clean, before the
        handle is let go, and its answer is the answer: what is shown is what was checked, never a later lookup."""
        group = {"objectGroup": "openvibe-guide"}
        try:
            r = self.call("Runtime.evaluate", dict(group, expression=expression or GUIDE_FIND_JS % json.dumps(selector),
                                                   contextId=where["world"]), target_session=where["session"])
            if r.get("exceptionDetails"):
                return None
            result = r.get("result", {})
            handle = result.get("objectId")
            if not handle:
                reason = result.get("value")
                return reason if isinstance(reason, str) else ""
            node = self.call("DOM.describeNode", {"objectId": handle, "depth": -1, "pierce": True},
                             target_session=where["session"]).get("node")
            held = holds_sign_in(node) if isinstance(node, dict) else "sign-in field"   # an unread tree is not a clean one
            out = held if held or then is None else then(handle)
        except BrowserError as e:
            return self.GUIDE_BUSY if e.code == "expired" else None
        if out is not self.GUIDE_BUSY:   # a page that holds the show would hold this too: the next lookup lets it go
            try:
                self.call("Runtime.releaseObjectGroup", group, target_session=where["session"])
            except BrowserError:
                pass   # the page went: the handle went with it, the answer stands
        return out

    def _guide_show(self, selector, why, where, end=None):
        """Check the named element for a sign-in anywhere under it, then show the guide on that same element in where's
        world; the page's reason, "" when shown, None when the page or world is gone, GUIDE_BUSY when the page did not
        answer in time. end: when its command's time is up (time.time(); it may have waited for the browser behind other
        commands): the show draws nothing after that, nor after its share of the browser's wait."""
        def show(handle):
            at = time.time() + self.timeout_s * self.guide_show_share
            deadline = int((at if end is None else min(at, end)) * 1000)
            try:
                r = self.call("Runtime.callFunctionOn", {
                    "functionDeclaration": GUIDE_SHOW_JS, "objectId": handle, "returnByValue": True, "awaitPromise": True,
                    "arguments": [{"objectId": handle}, {"value": selector}, {"value": why}, {"value": GUIDE_STYLE},
                                  {"value": deadline}]}, target_session=where["session"])
            except BrowserError as e:
                return self.GUIDE_BUSY if e.code == "expired" else None
            if r.get("exceptionDetails"):
                return None
            shown = r.get("result", {}).get("value")
            return self.GUIDE_BUSY if shown == "late" else shown
        return self._guide_sign_in(selector, where, then=show)

    def _guide_drop(self, g):
        """Take a guide's outline away (if its page is still there) and forget it."""
        if self._guide is g:
            self._guide = None
        return self._guide_eval(GUIDE_END_JS, g) is True

    def guide(self, selector, why, expect=None, left=None):
        """Outline one field for the person and say why; answers its state at once (guide_check). A refused field leaves
        an earlier guide as it was. left: the seconds its command still has, past which nothing is drawn."""
        end = None if left is None else time.time() + left
        self._need()
        session = self._on()   # the tab this command is bound to: the field is looked up, checked and outlined there
        on = getattr(self._command(), "read", None)
        old = self._guide
        here = reason = None
        if old is not None and old["session"] == session and getattr(old["session"], "gen", None) == getattr(session, "gen", None):
            here = old   # the same page: the new guide replaces the old one in its world, once it is accepted
            reason = self._guide_show(selector, why, here, end)
        if reason is None:   # no guide on this page yet, or its world went with a navigation
            here = self._guide_world(session)
            reason = self._guide_show(selector, why, here, end)
            if reason is None:
                raise BrowserError("bad_value", "the browser refused the page script")
        if reason is self.GUIDE_BUSY:
            raise BrowserError("expired", "the page is busy and did not answer in time: guide again")
        if reason:
            code, message = self.GUIDE_REFUSALS.get(reason, ("bad_value", "%s: %s" % (reason, selector)))
            raise BrowserError(code, message)
        if old is not None and (old["session"], old["world"]) != (here["session"], here["world"]):
            self._guide_drop(old)   # one guide at a time: the one on another page or world goes
        self._guide = {"session": here["session"], "world": here["world"], "expect": expect,
                       "on": dict(on) if isinstance(on, dict) and on.get("tab") else None}
        return dict(self.guide_check(), selector=selector)

    def guide_check(self):
        """How far the person got in the outlined field; the words on the page follow the state. An answer that a newer
        check or a newer file overtook is read again; the page changing ends the guide."""
        g = self._guide
        if g is None:
            return guide_verdict(None, None)
        self._guide_tab(g)
        # The page may have made the outlined field a sign-in since (a reused input, or one added under it in a closed
        # shadow root or a frame): the guide ends before anything of the field is read (the check asks again itself).
        held = self._guide_sign_in(None, g, GUIDE_FIELD_JS)
        if held is self.GUIDE_BUSY:
            return {"state": "checking", "say": GUIDE_CHECKING}
        if held is None:   # the tree could not be read: an unchecked field is never read, the guide ends
            self._guide_drop(g)
            return guide_verdict(None, None)
        if held:
            self._guide_drop(g)
            return guide_verdict({"sign_in": True}, None)
        for _ in range(3):
            seen = self._guide_eval(GUIDE_CHECK_JS % int(self.guide_decode_s * 1000), g)
            if seen is self.GUIDE_BUSY:   # a busy page is not a changed one: the guide stays, ask again
                return {"state": "checking", "say": GUIDE_CHECKING}
            out = guide_verdict(seen, g["expect"])
            if out["state"] == "gone":
                self._guide_drop(g)
                return out
            seq = seen.get("seq")
            painted = self._guide_eval(GUIDE_SAY_JS % (seq if isinstance(seq, int) and not isinstance(seq, bool) else -1,
                                                       json.dumps(out["state"]), json.dumps(out["say"])), g)
            if painted == "ok":
                return out
            if painted is self.GUIDE_BUSY:
                return {"state": "checking", "say": GUIDE_CHECKING}
            if painted != "stale":   # its place changed, the page turned the field off or made it a sign-in, while it was read
                self._guide_drop(g)
                return guide_verdict({"off": True} if painted == "off" else
                                     ({"sign_in": True} if painted == "sign_in" else None), None)
        return {"state": "checking", "say": GUIDE_CHECKING}

    def guide_end(self):
        """Take the outline away (the person handed back, or the agent moves on)."""
        g = self._guide
        if g is not None:
            self._guide_tab(g)   # a command for another tab leaves this guide as it is
        self._guide = None
        return {"done": True, "was_shown": g is not None and self._guide_eval(GUIDE_END_JS, g) is True}

    def page_check(self, url, widths=(390, 1280), themes=("dark", "light"), shots=True):
        """A page as a phone and a desktop draw it, dark and light (plan §AD.25, Design's eyes): for each view its measured
        faults (PAGE_CHECK_JS) and, with shots, a JPEG (a phone at its width, a desktop at most 900 px wide). The page is
        opened once; the emulation is cleared afterwards, whatever happened."""
        self.open(url)
        checked = self._act()   # the tab it opened: measured, and its emulation cleared, there and nowhere else
        views = []
        try:
            for theme in themes:
                self.call("Emulation.setEmulatedMedia", {"features": [{"name": "prefers-color-scheme", "value": theme}]}, target_session=checked)
                for w in widths:
                    phone = w < 700
                    self.call("Emulation.setDeviceMetricsOverride", {"width": int(w), "height": 844 if phone else 900, "deviceScaleFactor": 1, "mobile": phone}, target_session=checked)
                    self.call("Emulation.setTouchEmulationEnabled", {"enabled": phone}, target_session=checked)
                    time.sleep(0.6)   # the layout settles at the new width
                    raw = self._eval(PAGE_CHECK_JS.replace("__WIDTH__", str(int(w))), sanitize_errors=True, session=checked)
                    try:
                        metrics = json.loads(raw) if isinstance(raw, str) else {}
                    except ValueError:
                        metrics = {}
                    view = {"width": int(w), "theme": theme, "metrics": metrics}
                    if shots:
                        view["screenshot"] = self.screenshot(min(int(w), 900), session=checked)
                    views.append(view)
        finally:
            # Set back even when the person took the browser over mid-check (_undoing): their tab is never left drawn as a
            # phone. A restore that failed on a check that otherwise ended is said, never answered as a clean check.
            failed = []
            with self._undoing():
                for method, params in (("Emulation.clearDeviceMetricsOverride", {}), ("Emulation.setEmulatedMedia", {"features": []}),
                                       ("Emulation.setTouchEmulationEnabled", {"enabled": False})):
                    try:
                        self.call(method, params, target_session=checked)
                    except Exception:
                        failed.append(method)
        if failed:
            raise BrowserError("hardware", "the page was checked, but its tab could not be set back to its own size, theme "
                               "and touch: close the browser before using that tab")
        first = views[0]["metrics"] if views else {}
        return {"url": url, "title": str(first.get("title", ""))[:200], "views": views}

    def screenshot(self, max_width=1280, session=None):
        """Return the image alone. A separate title lookup can follow a navigation or a newly opened tab. session: that
        page's picture (page_check's own tab), else the page in front's."""
        if session is None:
            self._need()
            session = self._on()
        shown = session   # one page's picture and size, even if another caller follows a popup meanwhile
        self.used_at = time.monotonic()
        if self.relay:
            # ov-desk asks Chrome for it already scaled and hands back Chrome's own base64: nothing is decoded here.
            r = self.call("OV.screenshot", {"max_width": max_width, "quality": 70}, target_session=shown)
            return {"format": "jpeg", "width": int(r["width"]), "height": int(r["height"]), "content_b64": r["data"]}
        r = self.call("Page.captureScreenshot", {"format": "jpeg", "quality": 70}, target_session=shown)
        data = base64.b64decode(r["data"])
        metrics = self.call("Page.getLayoutMetrics", target_session=shown)
        view = metrics.get("cssVisualViewport") or metrics.get("visualViewport") or {}
        width, height = int(view.get("clientWidth", 1280)), int(view.get("clientHeight", 900))
        if width > max_width:
            try:
                from PIL import Image
                import io
                img = Image.open(io.BytesIO(data))
                ratio = max_width / float(img.width)
                img = img.resize((max_width, max(1, int(img.height * ratio))))
                out = io.BytesIO()
                img.convert("RGB").save(out, "JPEG", quality=70)
                data, width, height = out.getvalue(), img.width, img.height
            except Exception:
                pass
        return {"format": "jpeg", "width": width, "height": height, "content_b64": base64.b64encode(data).decode("ascii")}

    def _need(self):
        if self.retired or not self.alive() or not self.session:
            raise BrowserError("not_ready", "no page is open: open a URL first")
        self._follow()
        if getattr(self._command(), "pin", None) is not None:
            self._on()   # a command for a tab no longer in front stops here, before the page is read or touched

    # ---- a browser desk: the page is the screen ---------------------------------------------------------------------
    def page(self):
        """Make sure the browser runs (a blank page until one is opened): a browser desk always has a screen."""
        self.start()
        self.used_at = time.monotonic()
        self._follow()

    def resize(self, width, height):
        """A browser desk's page at another size: a warm browser (warm.py) taken by a desk asked for another one."""
        self.window = self.page_size = (width, height)
        if self.alive() and self.session:
            self.call("Emulation.setDeviceMetricsOverride", {"width": width, "height": height, "deviceScaleFactor": 1,
                                                              "mobile": False})

    def viewport(self, session=None):
        """The page's size in CSS pixels, which mouse events use: of the tab the command is bound to (a point scaled on
        one tab is never clicked on another)."""
        metrics = self.call("Page.getLayoutMetrics", target_session=self._on() if session is None else session)
        view = metrics.get("cssVisualViewport") or metrics.get("visualViewport") or {}
        return int(view.get("clientWidth") or self.window[0]), int(view.get("clientHeight") or self.window[1])

    def mouse(self, action, x, y):
        """move, click, double_click or right_click at (x, y) on the page, with what it changed (a receipt) for a click."""
        self.page()
        before = self._before() if action != "move" else None
        acting = self._mark()
        self.call("Input.dispatchMouseEvent", {"type": "mouseMoved", "x": x, "y": y}, target_session=acting)
        if action == "move":
            return {"done": True}
        button = "right" if action == "right_click" else "left"
        for n in range(1, (2 if action == "double_click" else 1) + 1):
            self.call("Input.dispatchMouseEvent", {"type": "mousePressed", "x": x, "y": y, "button": button, "clickCount": n}, target_session=acting)
            self.call("Input.dispatchMouseEvent", {"type": "mouseReleased", "x": x, "y": y, "button": button, "clickCount": n}, target_session=acting)
        self._settle(1.0, acting)
        return self._receipt_only(before)

    def wheel(self, x, y, dy):
        """Scroll at (x, y): dy clicks of the wheel (negative is up), about 100 pixels each."""
        self.page()
        acting = self._mark()
        self.call("Input.dispatchMouseEvent", {"type": "mouseWheel", "x": x, "y": y, "deltaX": 0, "deltaY": dy * 100}, target_session=acting)
        time.sleep(0.2)
        return {"done": True}

    def insert(self, text):
        """Type text where the page's focus is, after the sign-in check (_type)."""
        self.page()
        self._type(text, self._mark())
        return {"done": True}

    def keys(self, chord):
        """One key or chord in xdotool's names (Return, ctrl+a, shift+Tab, F5), pressed on the page. A key that types
        or pastes is checked for a sign-in first (plan 315)."""
        parts = chord.split("+")
        mods, bits, key = page_chord(chord)
        self.page()
        name = parts[-1].lower()
        pastes = (name == "v" and bits & 6) or (name == "insert" and bits & 8)   # ctrl/cmd+v, shift+Insert
        before = self._before()
        acting = self._mark()   # the keys go to this tab, the page that is checked
        if (key[3] and key[3].isprintable() and not bits & 7) or pastes:
            # A key that types words, or a paste (words the agent typed and cut elsewhere), checked before any key goes down
            self._signin_guard(session=acting)
        held = 0
        for bit, (k, code, vk) in mods:
            held |= bit
            self.call("Input.dispatchKeyEvent", {"type": "rawKeyDown", "key": k, "code": code, "windowsVirtualKeyCode": vk, "modifiers": held}, target_session=acting)
        k, code, vk, text = key
        typed = text if text and not bits & 7 else ""   # with ctrl, alt or meta held a key types nothing
        down = {"type": "keyDown" if typed else "rawKeyDown", "key": k, "code": code, "windowsVirtualKeyCode": vk, "modifiers": bits}
        if typed:
            down["text"] = down["unmodifiedText"] = typed
        command = mac_edit_command(bits, parts[-1], getattr(self, "platform", None))
        if command:
            down["commands"] = [command]
        self.call("Input.dispatchKeyEvent", down, target_session=acting)
        self.call("Input.dispatchKeyEvent", {"type": "keyUp", "key": k, "code": code, "windowsVirtualKeyCode": vk, "modifiers": bits}, target_session=acting)
        for bit, (mk, mcode, mvk) in reversed(mods):
            held &= ~bit
            self.call("Input.dispatchKeyEvent", {"type": "keyUp", "key": mk, "code": mcode, "windowsVirtualKeyCode": mvk, "modifiers": held}, target_session=acting)
        self._settle(1.0, acting)
        return self._receipt_only(before)

    def _receipt_only(self, before):
        out = {"done": True}
        try:
            self._follow()
            after = self._eval(BEFORE_JS, session=self._on())
            r = receipt(before, after)
        except BrowserError:
            r = None
        if r is not None:
            if self.tab_change:
                r["page"] = self.tab_change
            parts = origin_of(after.get("url"))
            origin = "%s://%s:%d" % (parts[0], "[%s]" % parts[1] if ":" in parts[1] else parts[1], parts[2]) if parts else "unknown"
            if not re.fullmatch(r"https?://[A-Za-z0-9.:[\]-]+", origin):
                origin = "unknown"
            r["appeared"] = [fence_text(line, origin=origin)[0] for line in r["appeared"]]
            out["receipt"] = r
        return out

    def frame(self, path, max_width, quality):
        """One JPEG picture of the page at path (written whole, then moved into place), at most max_width wide."""
        self.page()
        shown = self._on()   # one page's size and picture, even if a popup is followed meanwhile
        if self.relay:
            # ov-desk asks for the picture, decodes it and writes it: only {bytes, width} comes back here.
            self.call("OV.frame", {"path": path, "max_width": max_width, "quality": quality}, target_session=shown)
            return
        width, height = self.viewport(shown)
        params = {"format": "jpeg", "quality": quality}
        if width > max_width:
            params["clip"] = {"x": 0, "y": 0, "width": width, "height": height, "scale": max_width / float(width)}
        data = base64.b64decode(self.call("Page.captureScreenshot", params, target_session=shown)["data"])
        with open(path + ".part", "wb") as f:
            f.write(data)
        os.replace(path + ".part", path)

    # ---- cookies a kept profile carries (Node v0.24.1) ------------------------------------------------------------
    def profile_export(self, *, owner_profile=False):
        """Session storage is local to the trusted owner snapshot primitive; never trust a wire option."""
        self._need()
        got = self.call("Storage.getCookies", {}, session=False)
        cookies = _profile_cookies(got.get("cookies") if isinstance(got, dict) else None,
                                   code="hardware", message="Saved browser cookies are unavailable")
        self.storage_origins.update(_profile_frame_origins(self.call("Page.getFrameTree")))
        origins = self.storage_origins
        if owner_profile:
            origins = origins | self._owner_profile_origins | self._owner_profile_pending.keys()
        stores, session_stores = [], []
        # Reading the destination after a partial restore cannot recover omitted source values.
        omitted = set(self._owner_profile_omitted) if owner_profile else set()
        for origin in sorted(origins):
            if owner_profile and self.allowed_origins is not None and split_origin(origin) not in self.allowed_origins:
                continue
            pending = self._owner_profile_pending.get(origin, {}) if owner_profile else {}
            for local, area, target in ((True, "localStorage", stores), (False, "sessionStorage", session_stores)):
                if not local and not owner_profile:
                    continue
                try:
                    if area in pending:
                        entries = pending[area]
                    else:
                        got = self.call("DOMStorage.getDOMStorageItems",
                            {"storageId": {"securityOrigin": origin, "isLocalStorage": local}})
                        entries = got.get("entries") if isinstance(got, dict) else None
                    if not _valid_storage_entries(entries):
                        raise BrowserError("hardware", "Saved browser storage is unavailable")
                except BrowserError:
                    # Legacy Run persists ACKs as complete; omitting an inaccessible store
                    # would replace its last good copy with a partial/empty snapshot.
                    if not owner_profile:
                        raise
                    omitted.add(origin)
                    continue
                target.append({"origin": origin, "entries": entries})
        out = {"cookies": cookies, "origins": stores}
        if owner_profile:
            out["session_origins"] = session_stores  # An explicit empty store set is not a missing one.
        if omitted:
            out["omitted_origins"] = sorted(omitted)
        if profile_bytes(out) > PROFILE_MAX_BYTES and owner_profile and session_stores:
            # Keep the usable core only if the complete omission report also fits.
            # Dropping even empty rows loses evidence that those stores were inspected.
            omitted.update(store["origin"] for store in session_stores)
            out["session_origins"] = []
            out["omitted_origins"] = sorted(omitted)
        if profile_bytes(out) > PROFILE_MAX_BYTES:
            raise BrowserError("profile_too_large", "Saved sign-ins exceed this computer's limit")
        return out

    def profile_import(self, profile, *, owner_profile=False):
        self._need()
        if not isinstance(profile, dict) or profile_bytes(profile) > PROFILE_MAX_BYTES:
            raise BrowserError("bad_value", "Invalid saved sign-ins")
        optional = ("session_origins", "omitted_origins", "pending_origins")
        if any(not isinstance(profile.get(field, []), list) for field in optional):
            raise BrowserError("bad_value", "Invalid saved browser storage")
        if not owner_profile and any(profile.get(field) for field in optional):
            # Do not apply an explicitly partial or private-only profile and then ACK it.
            raise BrowserError("bad_value", "Saved browser storage is incomplete or requires the private transport")
        omitted = set()
        if owner_profile:
            if "session_origins" not in profile:
                raise BrowserError("bad_value", "Saved browser session storage is unavailable")
            # Pending without a confirmed restore is just as incomplete as an explicit omission.
            for name in ("omitted_origins", "pending_origins"):
                for value in profile.get(name, []):
                    parts = split_origin(value)
                    if not parts:
                        raise BrowserError("bad_value", "Invalid saved site")
                    omitted.add(_profile_origin(parts))
        cookies = _profile_cookies(profile.get("cookies"), code="bad_value", message="Invalid saved browser cookies")
        stores = {}
        for name, area in (("origins", "localStorage"), ("session_origins", "sessionStorage")):
            if name == "session_origins" and not owner_profile:
                continue
            rows = profile.get(name) if name == "origins" else profile.get(name, [])
            if not isinstance(rows, list):
                raise BrowserError("bad_value", "Invalid saved browser storage")
            for row in rows:
                parts = split_origin(row.get("origin")) if isinstance(row, dict) else None
                if not parts:
                    raise BrowserError("bad_value", "Invalid saved site")
                entries = row.get("entries")
                if not _valid_storage_entries(entries):
                    raise BrowserError("bad_value", "Invalid saved browser storage")
                if not owner_profile and self.allowed_origins is not None and parts not in self.allowed_origins:
                    raise BrowserError("bad_value", "Saved site is not allowed in this browser")
                origin = _profile_origin(parts)
                areas = stores.setdefault(origin, {})
                if area in areas:
                    raise BrowserError("bad_value", "Duplicate saved site in the same browser storage")
                areas[area] = entries
        if owner_profile:
            omitted.update(origin for origin, areas in stores.items() if len(areas) != 2)
        # Validate the whole snapshot before the first write, including cookies.
        if cookies:
            self.call("Storage.setCookies", {"cookies": cookies}, session=False)
        active = None
        if owner_profile:
            self._owner_profile_pending = {}
            try:
                active = self.call("Page.getFrameTree").get("frameTree", {}).get("frame", {}).get("securityOrigin")
            except BrowserError:
                pass
        for origin, areas in stores.items():
            if self.allowed_origins is not None and split_origin(origin) not in self.allowed_origins:
                omitted.add(origin)
                continue
            if owner_profile:
                self._owner_profile_origins.add(origin)
            else:
                self.storage_origins.add(origin)
            for area, entries in areas.items():
                if not entries:
                    continue
                sid = {"securityOrigin": origin, "isLocalStorage": area == "localStorage"}
                try:
                    if owner_profile and origin != active:
                        self._owner_profile_pending.setdefault(origin, {})[area] = entries
                        continue
                    for key, value in entries:
                        self.call("DOMStorage.setDOMStorageItem", {"storageId": sid, "key": key, "value": value})
                except BrowserError:
                    # A failed write (even after an earlier successful one) must fail placement.
                    if not owner_profile:
                        raise
                    omitted.add(origin)
        if owner_profile:
            self._owner_profile_omitted = omitted
        pending = sorted(self._owner_profile_pending) if owner_profile else []
        out = {"done": not (omitted or pending)}
        if omitted:
            out["omitted_origins"] = sorted(omitted)
        if pending:
            out["pending_origins"] = pending
        return out

    def profile_sign_out(self, site, *, owner_profile=False):
        from urllib.parse import urlparse
        self._need()
        cookies = self.call("Storage.getCookies", {}, session=False).get("cookies") or []

        def under(host):
            # The site and every subdomain of it: signing out of google.com also signs out of accounts.google.com.
            h = (host or "").lstrip(".").lower()
            return h == site or h.endswith("." + site)

        for cookie in cookies:
            if under(cookie.get("domain", "")):
                self.call("Network.deleteCookies", {k: cookie[k] for k in ("name", "domain", "path", "partitionKey") if k in cookie})
        origins = self.storage_origins
        if owner_profile:
            origins = origins | self._owner_profile_origins | self._owner_profile_pending.keys()
        for origin in list(origins):
            if under(urlparse(origin).hostname):
                self.call("Storage.clearDataForOrigin", {"origin": origin, "storageTypes": "local_storage,indexeddb,cache_storage,service_workers"})
                if not owner_profile:
                    self.storage_origins.discard(origin)
                    continue
                # Chromium omits session storage from clearDataForOrigin. Clear and verify entries
                # in the live tab; this does not promise clearing state in other tabs.
                sid = {"securityOrigin": origin, "isLocalStorage": False}
                try:
                    items = self.call("DOMStorage.getDOMStorageItems", {"storageId": sid}).get("entries", [])
                except BrowserError:
                    items = None
                if items is not None:
                    for key, _value in items:
                        self.call("DOMStorage.removeDOMStorageItem", {"storageId": sid, "key": key})
                    try:
                        remaining = self.call("DOMStorage.getDOMStorageItems", {"storageId": sid}).get("entries", [])
                    except BrowserError:
                        remaining = None
                    if remaining:
                        raise BrowserError("hardware", "session storage for %s could not be cleared" % origin)
                    if remaining is not None:
                        self._owner_profile_omitted.discard(origin)
                self.storage_origins.discard(origin)
                self._owner_profile_origins.discard(origin)
                self._owner_profile_pending.pop(origin, None)
        return {"done": True}

    def session_cookies(self):
        """The cookies that end with the browser (no expiry): Chrome drops them when it quits, and a sign-in is often
        one. A kept profile keeps them alongside, for the next desk (restore_cookies)."""
        if not self.alive():
            return []
        got = self.call("Storage.getCookies", {}, session=False).get("cookies") or []
        return [{k: c[k] for k in COOKIE_FIELDS if k in c} for c in got if c.get("session")][:MAX_SESSION_COOKIES]

    def restore_cookies(self, cookies):
        """Put session cookies back (from session_cookies, on another run of the browser)."""
        ok = [c for c in cookies if isinstance(c, dict) and isinstance(c.get("name"), str) and isinstance(c.get("value"), str)
              and isinstance(c.get("domain"), str)][:MAX_SESSION_COOKIES]
        if ok:
            self.call("Storage.setCookies", {"cookies": [{k: c[k] for k in COOKIE_FIELDS if k in c} for c in ok]}, session=False)
        return len(ok)

    def retire(self, graceful=False):
        """Close a discarded browser permanently; in-flight callers cannot reopen it."""
        with self.spawn_mu:
            self.retired = True
        return self.close(graceful=graceful)

    def close(self, graceful=False):
        """End the browser. graceful: ask it to quit first (a few seconds), so it writes its cookies and storage to the
        profile (a desk's profile is kept, Node v0.24.0); else, and when it does not quit, it is killed."""
        proc = self.proc
        if graceful and proc is not None and proc.poll() is None:
            # A local stop may force the process down during a graceful flush. Do not make it
            # wait on the DevTools pipe or hold the final-exit lock while waiting for Chrome.
            try:
                self.call("Browser.close", session=False, timeout_s=5.0)
            except BrowserError:
                pass
            try:
                proc.wait(timeout=5)
            except (OSError, subprocess.TimeoutExpired):
                pass
        with self.exit_mu:
            with self.spawn_mu:
                proc = self.proc
                self.session, self.target, self.behind, self.tabs, self.tab_events = None, None, [], {}, []
                self.generation += 1   # what was reserved, or pinned by a command, in that process names nothing now
                self._guide = None   # its outline went with the page
                files = (self.out, self.inp)
                self.out = self.inp = None
            for f in files:
                try:
                    if f:
                        f.close()
                except OSError:
                    pass
            if proc is not None and self.sandbox and proc.poll() is None:
                # Give the sandbox launcher time to clean its cgroup, network and root on SIGTERM.
                try:
                    proc.terminate()
                    proc.wait(timeout=5)
                except (OSError, subprocess.TimeoutExpired):
                    pass
            if proc is not None and proc.poll() is None:
                try:
                    if hasattr(os, "killpg"):
                        os.killpg(proc.pid, 9)
                    else:
                        proc.kill()
                except OSError:
                    pass
                try:
                    proc.wait(timeout=5)
                except (OSError, subprocess.TimeoutExpired):
                    pass
                if proc.poll() is None:
                    # Keep the process handle for the next stop. Never give its profile to another desk.
                    raise BrowserError("hardware", "browser exit could not be confirmed")
            with self.spawn_mu:
                self.proc = None
                self._owner_profile_origins.clear()
                self._owner_profile_pending.clear()
                self._owner_profile_omitted.clear()
                egress, self.task_egress = self.task_egress, None
            if proc is not None and proc.stderr:
                try:
                    proc.stderr.close()
                except OSError:
                    pass
            if egress is not None:
                egress.stop()
            return {"done": True, "closed": proc is not None}
