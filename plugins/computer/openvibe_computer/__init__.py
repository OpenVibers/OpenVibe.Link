"""OpenVibe Link computer plugin: the machine's terminal, files, screen and input for its owner's agents (plan T14/T17).

Off unless its owner lists it in the Node's config. The owner sets the **control level** on the machine itself; a cloud
command can never raise it:

* ``observe`` (the default): capture the screen; list, stat and read files inside the roots.
* ``ask``: also run programs, write files inside the roots and use the mouse and keyboard, each only after the owner
  approves it on the machine
  (the tray, a notification's buttons, or ``openvibe-link approvals``, ``approve <id>``, ``deny <id>``); unanswered
  requests expire.
* ``trusted``: run programs, write files inside the roots and use the mouse and keyboard without asking.
* ``full``: as trusted, anywhere the account running the Node can reach.

The local kill switch (``openvibe-link stop``) and a remote stop drop the plugin to observe, kill what is running
and deny what waits; the core refuses acting commands while either is latched too. The plugin runs as the Node's own
account and never as root, except on a shared desk host for other people, where it runs as root and every desk sits in
its own sandbox.

Command kinds and their answers (the ack's ``data``):

* ``exec`` ``{"argv": [...], "cwd"?, "timeout_s"?, "stdin"?, "desk"?, "detach"?}`` → ``{exit_code, stdout, stderr,
  truncated, timed_out, duration_ms}``. A program and its arguments, never a shell line; output is cut at
  ``max_output_bytes``. Each field is checked as OpenVibe.Bot's ``bot.command@1`` checks it, before any approval,
  plus what no program can take (EXEC_FIELDS); any other field (``timeout`` too) is refused, never ignored. ``desk`` (Node v0.26) runs it in that desk's session
  (its display, bus and temp folder), so a program with windows opens on the desk. ``detach`` (a whole desk only) starts a program that keeps running (an office
  suite, a terminal) and answers at once ``{started, pid, desk}``; it is ended when its desk stops (at most
  MAX_DESK_PROGRAMS per desk).
* ``fs`` ``{"op": "list"|"stat"|"read"|"write"|"mkdir", "path", …}``: ``read`` takes ``offset``/``length`` and answers
  ``content_b64``; ``write`` takes ``content_b64`` and ``mode`` (``create``, ``overwrite`` or ``append``). The read
  answers carry ``watching`` (``watching.py``): the file or folder, named for the Now card.
* ``screen`` ``{"max_width"?}`` → ``{format, width, height, content_b64}`` (JPEG through Pillow when it is installed),
  without a window title: a display capture does not identify a window.
* ``screen`` ``{"app", "max_width"?}`` (plan 129): a picture of one app the person has open and named in ``attach_apps``
  (none by default), taken only while it is the front window with nothing over it, with ``app`` and ``watching``;
  ``{"apps": true}`` lists those apps, each ``open`` and ``front`` or not, and no other app. ``browser`` with ``app``
  is refused as an unknown field (KNOWN_FIELDS), ``screen_stream`` with ``app`` as unsupported (``attach.py``).
* ``input`` ``{"app", "action", …}`` (plan 129): the mouse and keyboard inside that same app's window and nowhere
  else, an acting command like any input (observe refuses it, ``ask`` waits for the person's approval). A point is
  measured in the picture of the window (``screen`` with ``app``) and must fall inside it; a step with no point needs
  the pointer inside the window. The answer carries ``app``, ``window`` (the box it stayed inside) and ``watching``.
* ``screen_stream`` ``{"action": "start", "seconds"?, "fps"?}`` → ``{streaming, seconds, fps, tool}``, or ``{"action":
  "stop"}``: the screen shown live to the machine's owner. The plugin captures a JPEG frame ``fps`` times a second (at
  most 5) with the same tools as ``screen`` and hands each to the core as video (``stream: "screen"``), which publishes
  it to the owner's private stream; the core alone holds the WHIP URL and key. It runs at every level, like a
  screenshot, says so on the desktop when it starts (config ``notify``), and ends when its time is up (30 s to 30 min),
  on stop, and at once on the local kill switch or an stop. Config ``allow_screen_stream: false`` turns it off.
  ``{"action": "take"|"give", "desk"}``: the person takes over the desk their live screen shows, or gives it back. While
  they have it, the agent's ``browser`` steps and ``desk stop`` on that desk are refused (``not_ready``), and a step sent
  before the takeover never acts, even after the hand back; a routine running there holds (``taken_over``) before its
  next effect. It lasts until they give it back or that live screen ends, and a start or stop the core marks as another
  machine's grant (``"by": "machine"``) is refused (``not_allowed``) while a desk is held from it.
* ``input`` ``{"action", "x"?, "y"?, "width"?, "height"?, "dy"?, "text"?, "keys"?}`` → ``{done, action, x?, y?}``: move,
  click, double_click or right_click at a point, scroll by ``dy`` clicks, type ``text`` into whatever has focus, or press
  one key or chord (``keys``, for example ``ctrl+s``). ``x``/``y`` are in the space of a screen picture ``width`` ×
  ``height`` (the ``screen`` answer) and are scaled to the real screen. On a desk, ``seq`` names the picture they were
  aimed at (its ``frame.seq``): its own size is used, and the input is refused (``expired``) once the desk shows
  another picture. An acting command: refused at observe, approved
  one by one at ask. xdotool on X11, cliclick on macOS (no scroll there); none on Wayland yet. Config
  ``allow_input: false`` turns it off.
* **Copilot** (``copilot.py``): with config ``copilot: true``, or ``"copilot": true`` on one ``input`` or browser step
  (``open``, ``page_check``, ``click``, ``fill``, ``press``, ``back``), the step is a proposal: its place outlined on
  the screen, its words shown, and it waits for the person at every level that acts (observe still refuses it). Accept
  answers the step's normal answer, Skip ``{done: false, skipped: true, reason}`` (an ack), an edit of a typing step
  the edited step's answer with ``edited: true``; unanswered it expires as approvals do, and a stop denies it.
* ``browser`` ``{"action", "url"?, "selector"?, "text"?, "key"?, "max_width"?}`` (every connection it makes, a page's own
  scripts included, goes through the egress guard, ``egress.py``: never the machine's own network below level full): a
  Chromium the agent drives, in a profile
  of its own (``browser_profile``), over a pipe (no port is opened). ``open`` a ``http(s)`` URL, ``click`` a CSS
  ``selector`` or the button or link whose ``text`` it shows, ``fill`` a field (``selector`` and ``text``), ``press`` a
  ``key`` (Enter, Tab, Escape, arrows …), ``back`` → ``{url, title, text, truncated, links}``; ``read`` the page the same
  way; ``screenshot`` → ``{format, width, height, content_b64}``; ``close``. ``guide`` (``selector``, ``why``,
  ``expect``?) outlines one field for the person who takes over and says why, ``guide_check`` answers how far they got
  (waiting, checking, ready, wrong_crop, not_image, unreadable, other_slot, gone) and ``guide_end`` takes the outline
  away (``guide.py``); neither starts a browser. Reading, screenshots, closing and guiding run at every level; the rest
  are acting commands. Below level full, ``open`` refuses an address on the machine's own network and
  every download is denied; at full a desk's downloads folder is used only when it resolves inside the roots.
  Config ``allow_browser: false`` turns it off; ``browser_path``, ``browser_headless`` (default true);
  ``browser_headless_shell`` (``auto``, the default: chrome-headless-shell for a headless browser where it is installed
  and no ``browser_path`` is set; ``off``; or its path).
* ``desk`` ``{"action": "start"|"stop"|"status"|"list", "desk"?, "width"?, "height"?}``: a private desk (``desk.py``): an Xvfb display with a
  window manager and a D-Bus session of its own, where the agent works without touching the owner's screen. ``screen``,
  ``screen_stream``, ``input`` and ``browser`` take ``"desk": "private"`` to act there (the browser shown on the desk, in a
  profile of its own, ``browser_profile`` + ``-desk``); ``main`` (the default) is the owner's screen. Several desks run at
  once (Node v0.19, Desks plan D1): ``"desk": "desk-<name>"`` names one (start it with ``desk`` and that name), each with
  its own display, bus, browser profile (``browser_profile`` + ``-<name>``), temp folder and downloads folder, so two
  agents working at once never see or drive each other's screen. ``max_desks`` (default: one per 2 GiB of memory, 1 to
  8) caps how many run at once; ``list`` reports the running ones. A desk no command used for ``desk_idle_s`` (15
  minutes by default) is stopped, so a desk an agent left behind (it crashed or restarted mid-task) ends by itself.
  ``"profile": "<name>"`` on start (Node v0.24, Desks plan D7 on one machine) keeps the desk's browser profile by
  name: the desk's browser starts from that profile (its cookies and site storage: sign in once, on any desk) and the
  desk saves it back when it stops (one writable desk per kept profile), then removes its own copy. Caches are never kept, a
  profile larger than ``desk_profile_max_mb`` is not saved, and the kill switch saves nothing.
  ``"kind": "browser"`` on start (Node v0.23, Desks plan D2) makes a **browser desk**: a headless browser alone, with no
  display, about half the cost of a whole desk (``kind: desktop``, the default), on Linux or macOS. Its page is its
  screen: ``screen``, ``input`` (mouse, wheel, keys and text, sent to the page) and ``screen_stream`` (frames of the page)
  on it go through the browser's pipe, and ``browser`` drives that same page. A browser desk counts as half a desk
  against ``max_desks``. ``describe`` lists the kinds this machine runs (``desk.kinds``). Starting and stopping act
  (refused at observe, approved at ask), ``status`` runs at every level, and the kill switch stops the desk. Whole desks
  need Linux with Xvfb, browser desks a Chromium-family browser; config ``allow_desk: false`` turns both off.
  Config ``desk_accessibility: true`` (off by default; owner's desks only) gives each whole desk AT-SPI on a bus of
  its own, so its apps' roles and boxes can be read there (``status.accessibility`` says whether it came up).
* ``desk.stream`` ``{"action": "start"|"stop"|"status"|"curtain", "desk"?, "allow_sites"?, "up"?, "reason"?}``
  (Agent Streams S1, ``stream.py`` and ``curtain.py``): the agent's own stream on OpenVibe.Live. ``start`` answers
  ``{streaming, sid, capture, curtain, detectors}`` with the capture source the core's ffmpeg should use (x11grab,
  PipeWire, ddagrab, AVFoundation, or a browser desk's page through a FIFO); the core mints the stream and the ``wpt_``
  ticket on Live, so neither reaches this plugin. The privacy curtain's detectors (password field, secret-named
  window/file, an environment print, the hotkey, the browser's allow-list) run here and report ``curtain`` events;
  a detector that fails or is unsure puts the curtain up and never down. Config ``allow_desk_stream: false`` turns it
  off. The core publishes over WHIP and snapshots while nobody watches.
* **A desk host for other people** (``desk_isolation: "sandbox"``, Node v0.32, Desks plan D5): every desk is a browser
  desk whose browser runs under ``openvibe-link desk-sandbox`` (the jobs' sandbox: its own namespaces and cgroup as
  ``worker.run_as``, ``desk_memory_mb``, ``desk_cpu_millis``, ``desk_disk_mb`` and ``desk_pids`` each, only the public
  internet with ``desk_egress: public``), its profile and downloads inside the sandbox and gone with the desk. Nothing
  of the machine itself is offered: ``exec``, ``fs``, ``probe``, the main screen and browser, whole desks and kept
  profiles are refused, and so is ``screen_stream`` (the machine's one stream is its operator's; ``screen`` shows a desk). It runs on Linux with the Node as root (the one case the plugin runs as root) and the worker
  on, at level ``trusted`` (or ``observe``): nobody is at the machine to approve.
  With ``desk_shared_kinds: ["browser", "desktop"]`` (Node v0.65, ``sandbox_desk.py``) it lends whole desktops too: a
  display, a window manager, a browser and a terminal, all inside the desk's own sandbox, driven by ``screen`` and
  ``input`` through a helper there (``desk_desktop_*`` limits); never the machine's own display.
  ``desk_warm`` (Link v0.95, ``warm.py``; 0 to 2, 1 by default with browser desks lent and ``max_desks`` 2 or more)
  browsers are kept started ahead, each in its own sandbox: a new browser desk takes one, for itself alone.
* ``probe`` ``{"target", "timeout_s"?}`` → for ``http(s)://…`` one GET, no redirect followed: ``{status, content_type,
  etag, last_modified, body, truncated, ms}``; for ``tcp://host:port``: ``{open, ms, error?}``. Read-only, so it runs at
  every level, and only towards the machine's own network: every address the name resolves to must be private,
  loopback or link-local, and the connection goes to the address that was checked. Config ``probe: false`` turns it off.
"""

import base64
import contextlib
import ctypes
import getpass
import hashlib
import hmac
import json
import http.client
import ipaddress
import os
import re
import secrets
import socket
import ssl
import shlex
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import unicodedata
import threading
import weakref
import time
import urllib.parse

from openvibe_plugin import Deferred, Fault, Plugin

from . import support, watching
from . import attach as _attach
from .guide import GuideError, clean_expect, clean_why, verdict as guide_verdict
from .browser import (EXACT_HTTPS_ORIGIN, PROFILE_MAX_BYTES, KEY_CODES, TAB_HANDLE, Browser, BrowserError, find_binary,
                      find_headless_shell, page_chord, profile_bytes)
from .origins import OriginError, allowed as origins_allow, parse_origins
from .curtain import (Curtain, DeskFocusProbe, EnvPrintDetector, Hotkey, PasswordFieldDetector, SecretFileDetector,
                      SiteDetector, _active_window, install_sigusr1)
from .desk import DESK_NAME, MAX_DESKS_CAP, BrowserDesk, Desks, PrivateDesk, default_max_desks
from . import desk_look
from .sandbox_desk import SandboxDesktop, _under_usr
from .method import method_for
from .warm import SPARE_MB, WarmBrowsers, mem_available_mb
from .egress import EgressProxy, not_public
from .stream import PageScreencast, capture_kinds, desktop_capture
from .files import Files, Handles
from .frames import Frames
from . import frames as _frames
from . import copilot as _copilot
from . import routine as _routine
from . import ocr as _ocr

# The desk stream's curtain heartbeat: the core declares the curtain lost if it hears nothing for two seconds, so this
# must stay well under that (and the test patches it to run fast).
DESK_STREAM_HEARTBEAT_S = 1.0
LEVELS = ("observe", "ask", "trusted", "full")
RANK = {name: i for i, name in enumerate(LEVELS)}
READ_OPS = frozenset({"list", "stat", "read"})
WRITE_OPS = frozenset({"write", "mkdir"})
# fs send (Link plan 129, bot.command@1 1.3.0) reaches this plugin only from the core (internal/agent/filesend.go), with
# "to" the receiving machine as the core found it on the owner's own list. It acts: refused at observe, approved one by
# one at ask, because the file leaves this machine; the plugin reads the whole file and hands its bytes to the core.
SEND_OP = "send"
MAX_ARGS = 64
MAX_ARG_LEN = 4096
MAX_STDIN = 64 * 1024
MAX_LIST = 1000
MAX_RUNNING = 2
# An approved request that only changes who has the agent's browser (Actor's Take over / Give it back): it runs nothing,
# so it takes none of the MAX_RUNNING slots, and an agent busy with its own steps cannot hold off the person's yes.
STATE_CHANGE = "state"
MAX_WAITING = 8
# Plan item 310: a routine that held is resumed only by the token the Link answered it with (its checkpoint is the
# Link's, never the caller's), for an hour, and only a few at a time. The revisions the person at the machine approved
# are kept for this run of the Link: after a restart a routine asks again.
ROUTINE_HOLD_S = 3600
MAX_ROUTINE_HELD = 32
MAX_ROUTINE_REVISIONS = 256
ROUTINE_RESUME = re.compile(r"[A-Za-z0-9_-]{22,64}")
# A routine's effect is not started with less than this left of the command's deadline: the effect, its settle and the
# look for its expect take a few seconds on an ordinary page, and the core stops waiting at the deadline (it answers
# plugin_timeout and stops the plugin). A hold answered after that reaches nobody: its receipt and resume token are lost.
ROUTINE_STEP_S = 5.0
# And every wait of a routine (the browser's own: a slow page's load, a page script a confirm() dialog blocks) ends this
# long before the deadline, so its answer, a hold with its receipt and resume token, still reaches the core.
ROUTINE_ANSWER_S = 1.0
# An approval from the desktop (the notification's button or the macOS dialog) is not taken while the agent drives the
# mouse or keyboard, nor this many seconds after: an approved click must not land on another request's Approve button.
INPUT_GUARD_S = 2.0
# The person's last input counts as our own only when it was at most this long after our last input on their screen
# ended (the display may register our final key a moment after the input tool exits). Anything later is theirs.
OWN_INPUT_SLACK_MS = 50
# A desktop surface that cannot show the whole request offers no Approve button on cut text (notify-send's body, a
# macOS dialog); the owner answers it in full with `openvibe-link approvals`.
NOTIFY_SUMMARY_MAX = 300
DIALOG_SUMMARY_MAX = 400
FULL_VIEW_HINT = "openvibe-link approvals"
# Control, ANSI and bidi characters are escaped before any surface shows them: a summary can be a terminal, a
# notification or a dialog, and none of them may interpret what the agent wrote as layout or markup.
BIDI_CHARS = frozenset("\u061c\u200e\u200f\u202a\u202b\u202c\u202d\u202e\u2066\u2067\u2068\u2069")
# Linux: PR_SET_NO_NEW_PRIVS (children cannot gain privileges) and PR_SET_CHILD_SUBREAPER (orphaned descendants of an
# exec'd program come back to the plugin, so a stop can find and end them).
PR_SET_NO_NEW_PRIVS = 38
PR_SET_CHILD_SUBREAPER = 36
CAPTURE_JOIN_S = 5.0
CONTROL_FILES = ("config.json", "credential.json", "latch.json", "node.sock")
CONTROL_STATE_PARTS = ("plugins", "venv", "frames")   # the state directory's own folders
try:
    _PRCTL = ctypes.CDLL(None, use_errno=True).prctl if sys.platform.startswith("linux") else None
except (OSError, AttributeError):
    _PRCTL = None

# The core caps an ack's data at 512 KB of JSON; base64 grows by a third.
MAX_OUTPUT_CAP = 192 * 1024
MAX_READ_CAP = 256 * 1024
SCREEN_MAX_BYTES = 300 * 1024
# An ov-desk picture (`shot`, or the kept `shots` helper with OPENVIBE_SCREEN_SHOTS_KEEP=1): one deadline for all of it
# (starting the helper, its hello, the request, one restart and the `shot` fallback), never past the command's own; the
# kept helper is retired after this long without a picture; a reply line longer than this is not a picture of ours.
SHOT_DEADLINE_S = 15.0
SHOTS_IDLE_S = 60
SHOTS_LINE_MAX = 4 << 20
# The live screen: frame width (Pillow resizes larger screens) and JPEG quality; the stream ends after this many
# capture failures in a row.
STREAM_WIDTH = 1600
STREAM_QUALITY = 70
STREAM_MAX_FAILURES = 5
# Input receipts (automations step 1): the picture's width, the wait for the screen to settle, and the level difference
# that counts as a change (JPEG noise stays under it).
RECEIPT_WIDTH = 960
RECEIPT_SETTLE_S = 0.35
RECEIPT_THRESHOLD = 24
# exec's fields: exactly those of bot.command@1 (OpenVibe.Contracts), the contract OpenVibe.Bot checks every exec
# against, so what Bot refuses is refused here too (an access relay reaches this plugin without Bot's check). The only
# extra refusals are what no program can take, each named in docs/computer.md: a NUL byte or a lone surrogate (JSON's
# "\ud800" is no UTF-8 text) in argv or cwd, a cwd that is not absolute as written ("~" too), and stdin over
# MAX_STDIN bytes once encoded as UTF-8 (the contract counts characters; the pipe takes bytes). A field it does not
# know is refused before any approval prompt, never ignored: a "timeout": 5 that is dropped would run the program
# for the owner's whole timeout_s.
EXEC_FIELDS = ("argv", "cwd", "timeout_s", "stdin", "desk", "detach")
EXEC_TIMEOUT_MAX = 600   # bot.command@1's timeout_s maximum; the owner's timeout_s caps it further
INPUT_ACTIONS = frozenset({"move", "click", "double_click", "right_click", "scroll", "type", "key"})
NO_PAGE_OPEN = "the agent has no page open in its browser for this task: open a URL first, then guide"
BROWSER_READS = frozenset({"read", "screenshot", "close", "active_origin", "guide", "guide_check", "guide_end"})
# page_check (plan §AD.25): opens a page like open does (so it is an act at level ask) and answers it as a phone and a
# desktop draw it, dark and light, with measured faults and pictures.
BROWSER_ACTS = frozenset({"open", "page_check", "click", "fill", "press", "back", "routine", "blind_fill", "profile_export", "profile_import", "profile_sign_out"})
# The browser's steps a copilot proposal covers (blind_fill has its own grant; profiles are a desk's sign-ins, not steps).
COPILOT_BROWSER = frozenset({"open", "page_check", "click", "fill", "press", "back"})
# Actor's Take over and Give it back (plan item 22): the same takeover as Link's window, done only when the person says
# yes on this machine.
BROWSER_HANDOFF = frozenset({"take", "give"})
MAX_URL = 2048
MAX_DESK_PROGRAMS = 16
PROFILE_NAME = re.compile(r"^[a-z0-9][a-z0-9-]{0,23}$")
SESSION_COOKIES = "ov-session-cookies.json"   # in a kept profile: the cookies that end with the browser
# What a kept profile leaves out: caches, crash reports, locks and the last session's tabs (a desk opens on a blank page).
PROFILE_SKIP = shutil.ignore_patterns("Cache", "Code Cache", "GPUCache", "GrShaderCache", "GraphiteDawnCache", "ShaderCache",
                                      "DawnCache", "DawnGraphiteCache", "DawnWebGPUCache", "CacheStorage", "ScriptCache",
                                      "component_crx_cache", "Crashpad", "BrowserMetrics*", "Safe Browsing",
                                      "optimization_guide_*", "Singleton*", "Sessions", "blob_storage", "*.tmp")
MAX_SELECTOR = 500
POINT_ACTIONS = frozenset({"move", "click", "double_click", "right_click"})
MAX_TYPE = 2000
KEYS_OK = frozenset("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_+-")
MODIFIERS = {"ctrl": "ctrl", "control": "ctrl", "alt": "alt", "option": "alt", "shift": "shift", "cmd": "cmd",
             "command": "cmd", "super": "super", "meta": "super", "win": "super"}
# xdotool key names → cliclick's kp: names (macOS); a single character is typed with t:.
CLICLICK_KEYS = {"return": "return", "enter": "enter", "escape": "esc", "esc": "esc", "tab": "tab", "backspace": "delete",
                 "delete": "fwd-delete", "space": "space", "up": "arrow-up", "down": "arrow-down", "left": "arrow-left",
                 "right": "arrow-right", "home": "home", "end": "end", "page_up": "page-up", "prior": "page-up",
                 "page_down": "page-down", "next": "page-down"}
# The key names an X11 chord may use (lower case → the X keysym name xdotool is given). xdotool presses any keysym name
# it knows, silently skips a name it does not ("Hello", "enter") and takes a number of two digits or more as a raw
# keycode, so a word meant as text could press nothing or some other key after the owner approved it. Only these
# names, single letters and digits, F1 to F24 and the modifiers pass, checked before any approval (as on macOS);
# anything else is text, for action type.
X11_KEYS = {"return": "Return", "enter": "Return", "kp_enter": "KP_Enter", "tab": "Tab", "backspace": "BackSpace",
            "escape": "Escape", "esc": "Escape", "delete": "Delete", "insert": "Insert", "home": "Home", "end": "End",
            "left": "Left", "up": "Up", "right": "Right", "down": "Down", "page_up": "Page_Up", "prior": "Prior",
            "page_down": "Page_Down", "next": "Next", "space": "space", "menu": "Menu", "print": "Print",
            "pause": "Pause", "caps_lock": "Caps_Lock", "num_lock": "Num_Lock", "scroll_lock": "Scroll_Lock",
            "minus": "minus", "-": "minus", "underscore": "underscore", "_": "underscore", "equal": "equal",
            "plus": "plus", "comma": "comma", "period": "period", "slash": "slash", "backslash": "backslash",
            "semicolon": "semicolon", "apostrophe": "apostrophe", "grave": "grave", "bracketleft": "bracketleft",
            "bracketright": "bracketright", "xf86audiomute": "XF86AudioMute", "xf86audioraisevolume": "XF86AudioRaiseVolume",
            "xf86audiolowervolume": "XF86AudioLowerVolume", "xf86audioplay": "XF86AudioPlay",
            "xf86audionext": "XF86AudioNext", "xf86audioprev": "XF86AudioPrev"}
X11_KEYS.update({"f%d" % i: "F%d" % i for i in range(1, 25)})
# MODIFIERS' names → xdotool's own (it knows ctrl, alt, shift, super and meta; cmd, option and win it would skip).
X11_MODIFIERS = {"ctrl": "ctrl", "alt": "alt", "shift": "shift", "cmd": "super", "super": "super"}
# A desk host serving other people (desk_isolation sandbox, Desks plan D5): each desk's browser runs under
# `openvibe-link desk-sandbox`, which replaces Chrome's own sandbox (it cannot nest inside ours) and has no /dev/shm;
# its profile and downloads live in the sandbox's /tmp, gone with the desk; its environment is only this.
SANDBOX_CHROME_ARGS = ("--no-sandbox", "--no-zygote", "--disable-dev-shm-usage", "--disable-gpu")
SANDBOX_HOME = "/tmp/desk"
SANDBOX_PROFILE = SANDBOX_HOME + "/profile"
SANDBOX_DOWNLOADS = "/tmp/desk/downloads"


def is_cloud_desk(name):
    """A cloud desk assigned by Run (internal/egress IsCloudDesk): its egress goes through the Network's plan."""
    return isinstance(name, str) and name.startswith("desk-s") and len(name) == 22


SANDBOX_ENV = ("HOME=/tmp/desk", "TMPDIR=/tmp/desk", "PATH=/usr/bin:/bin", "LANG=C.UTF-8", "DBUS_SESSION_BUS_ADDRESS=disabled:")
# What a shared desk host's own commands may be: its browser desks and what acts on them, never the machine itself.
# No screen_stream: the live view goes to the machine owner's one stream, which is the host's operator's, not the
# person's whose desk it is (a desk is seen there through screen, a picture answered to the command).
SHARED_DESK_KINDS = frozenset({"screen", "input", "browser"})
# The fields each of these kinds reads (plan item 13). Any other field is refused with bad_value before the command is
# checked further, asked about or run, never ignored: a misspelled "max_widht", an "offest" or a "copilot" on a kind
# that has none would otherwise run with the default the caller meant to change. OpenVibe.Bot's bot.command@1 takes a
# subset of each (browser's routine, inputs, resume and confirm too, plan item 310); the rest (find, target, receipt,
# copilot, input's seq, page_check's, the profile and blind-fill fields, browser's tab, a guide's why and expect, screen's
# app and apps, input's app, and browser's receipt, which asks for the method-labelled receipt item 17 adds) are this
# plugin's own, sent by the core or a local caller. A routine's "from" is not one: it is refused here like any other
# unknown field. Only screen and input read app (plan 129): browser with an app is refused here, so a page read aimed
# inside one app never falls back to the whole screen.
KNOWN_FIELDS = {
    "probe": frozenset({"target", "timeout_s"}),
    "fs": frozenset({"op", "path", "offset", "length", "content_b64", "mode", "to"}),
    "screen": frozenset({"max_width", "find", "desk", "app", "apps"}),
    "input": frozenset({"action", "x", "y", "width", "height", "dy", "text", "keys", "target", "receipt", "copilot", "desk",
                        "seq", "app"}),
    "browser": frozenset({"action", "url", "origins", "selector", "text", "key", "max_width", "widths", "themes", "shots",
                          "profile", "site", "request_id", "origin", "username", "password", "code", "submit",
                          "copilot", "desk", "tab", "routine", "inputs", "resume", "confirm", "why", "expect",
                          "receipt"}),
    # A "widht" would start a 1280 px desk and a "secconds" stream for the default ten minutes. desk is bot.command@1's
    # list; screen_stream and desk.stream come from the core, which checks the caller's fields first (internal/agent
    # fields.go), passes a screen_stream start's desk on (and to a stop the sid of the capture it ends: a start whose
    # answer came after a newer start or stop) and "by": "machine" to a start or stop another machine's grant sent,
    # adds the sid of the stream it registered to every desk.stream start, stop and curtain, and the visibility and
    # title it created on Live to a start (the plugin does not use those two). screen_stream's app is read only to
    # refuse it as unsupported (plan 129): never the whole screen in place of one app.
    "screen_stream": frozenset({"action", "seconds", "fps", "desk", "sid", "by", "app"}),
    "desk": frozenset({"action", "desk", "kind", "width", "height", "profile"}),
    "desk.stream": frozenset({"action", "desk", "allow_sites", "visibility", "title", "sid", "up", "reason"}),
}



def _x11_chord(keys):
    """The chord xdotool is given for keys ("enter" → "Return", "cmd+s" → "super+s"), or a bad_value Fault when any
    part names no key here: a word is text to type, never a key name xdotool would skip or read as a keycode."""
    parts = keys.split("+")
    if not 1 <= len(parts) <= 5 or "" in parts:
        raise Fault("bad_value", "keys is one key or chord of up to five parts, for example Return or ctrl+s (plus is \"plus\")")
    mods = [X11_MODIFIERS.get(MODIFIERS.get(p.lower(), "")) for p in parts[:-1]]
    if None in mods:
        raise Fault("bad_value", "unknown modifier in %s" % keys)
    key = parts[-1]
    if len(key) == 1 and key.isalnum():
        named = key
    else:
        low = key.lower()
        named = X11_KEYS.get(low) or X11_MODIFIERS.get(MODIFIERS.get(low, ""))
        if named is None:
            raise Fault("bad_value", "no key is named %s; to write text, use action type" % key)
    return "+".join(mods + [named])


# Keys that never type words (plan 315): they move, send, delete or name a modifier. Every other key a chord ends with
# types (a letter, a digit, space, minus...), unless ctrl, cmd or super is held; alt is not enough (option+a types å).
QUIET_KEYS = frozenset({"return", "enter", "kp_enter", "tab", "backspace", "escape", "esc", "delete", "insert", "home",
                        "end", "left", "up", "right", "down", "page_up", "prior", "page_down", "next", "menu", "print",
                        "pause", "caps_lock", "num_lock", "scroll_lock", "xf86audiomute", "xf86audioraisevolume",
                        "xf86audiolowervolume", "xf86audioplay", "xf86audionext", "xf86audioprev"}
                       | {"f%d" % i for i in range(1, 25)} | set(MODIFIERS))


def _key_types(keys):
    """Whether a key or chord for xdotool or cliclick puts words where the focus is: a key that types, or a paste
    (ctrl+v, cmd+v, shift+Insert: words the agent typed and cut elsewhere)."""
    parts = keys.split("+")
    mods = {MODIFIERS.get(p.lower()) for p in parts[:-1]}
    key = parts[-1].lower()
    if (key == "v" and mods & {"ctrl", "cmd", "super"}) or (key == "insert" and "shift" in mods):
        return True
    return not mods & {"ctrl", "cmd", "super"} and key not in QUIET_KEYS


def _parse_notify_send(out):
    """notify-send --wait prints the name of the button pressed; nothing when the notification just closed."""
    lines = (out or "").strip().splitlines()
    last = lines[-1].strip() if lines else ""
    return True if last == "approve" else False if last == "deny" else None


def _parse_dialog(out):
    """osascript's display dialog: "button returned:Approve, gave up:false"; giving up answers nothing. A copilot
    proposal's dialog says Accept and Skip instead."""
    out = out or ""
    if "gave up:true" in out:
        return None
    if "button returned:Approve" in out or "button returned:Accept" in out:
        return True
    return False if "button returned:Deny" in out or "button returned:Skip" in out else None


def _plain(value):
    """A string safe to show on one line: control, ANSI (ESC is a control character) and bidi characters are escaped.
    Backslashes are kept, so escaping an already escaped value changes nothing that matters."""
    out = []
    for ch in str(value):
        code = ord(ch)
        if ch == "\n":
            out.append("\\n")
        elif ch == "\r":
            out.append("\\r")
        elif ch == "\t":
            out.append("\\t")
        elif code < 0x20 or code == 0x7f or 0x80 <= code <= 0x9f or ch in BIDI_CHARS or ch in "\u2028\u2029":
            out.append("\\x%02x" % code if code <= 0xff else "\\u%04x" % code)
        else:
            out.append(ch)
    return "".join(out)


def _markup(value):
    """_plain for notify-send's markup: its body may be either text or the Pango-like markup, so escape both."""
    return _plain(value).replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;")


def _digest(data):
    """A short content digest for an approval: enough to tell two requests apart, not a secret."""
    return hashlib.sha256(data).hexdigest()[:16]


class _ShellSummary(str):
    """An exec approval summary that shows a shell line (a decoded PowerShell command, `cmd /c`, `sh -c`).

    `private`: its detail stays in the private approval view (the tray menu, `openvibe-link approvals`), never in a
    desktop notice or the general activity. `refuse`: why it cannot be shown in full; checked only when an approval is
    asked, so a level that never asks (trusted, full) is not refused for a display limit it never meets."""
    private = True

    def __new__(cls, text, refuse=None):
        obj = super().__new__(cls, text)
        obj.refuse = refuse
        return obj


# A shell line is shown whole for approval or not at all: longer than this (or a stdin script longer than
# SHELL_STDIN_SHOWN_MAX) and the ask is refused rather than approved from a cut view.
SHELL_SHOWN_MAX = 400
SHELL_STDIN_SHOWN_MAX = 200
SHELL_TOO_LONG = "the shell line is too long to show in full for approval, so it will not run unshown"
SHELL_STDIN_TOO_LONG = "the shell's stdin is too long to show in full for approval, so it will not run unshown"
SHELL_ENCODED_ARGS = "PowerShell's encoded argument list cannot be shown for approval, so it will not run unshown"
SHELL_POWERSHELL_UNSURE = ("PowerShell's hosts read this argument list differently, so what it decodes cannot be "
                           "shown for approval and it will not run unshown")
SHELL_POWERSHELL_UNKNOWN = ("an unknown PowerShell switch comes before an encoded command, so whether PowerShell decodes "
                            "it cannot be shown for approval and it will not run unshown")
# PowerShell's host switches as (name, shortest prefix it accepts, kind), in the order its command-line parser
# (pwsh 7's CommandLineParameterParser) tries them. "value" takes the next argument; "stop" ends the host's switches
# (-Command takes the rest as its script, -Version runs nothing); "file" takes a script path, the rest being that
# script's own arguments; "encoded" and "encodedargs" take one base64 argument and parsing goes on.
PWSH_SWITCHES = (
    ("version", "v", "stop"), ("help", "h", "flag"), ("?", "?", "flag"), ("login", "l", "flag"),
    ("noexit", "noe", "flag"), ("noprofile", "nop", "flag"), ("nologo", "nol", "flag"),
    ("noninteractive", "noni", "flag"), ("socketservermode", "so", "flag"), ("v2socketservermode", "v2so", "flag"),
    ("servermode", "s", "flag"), ("namedpipeservermode", "nam", "flag"), ("sshservermode", "sshs", "flag"),
    ("noprofileloadtime", "noprofileloadtime", "flag"), ("interactive", "i", "flag"),
    ("configurationfile", "configurationfile", "value"), ("configurationname", "config", "value"),
    ("custompipename", "cus", "value"), ("commandwithargs", "commandwithargs", "stop"), ("cwa", "cwa", "stop"),
    ("command", "c", "stop"), ("windowstyle", "w", "value"), ("file", "f", "file"),
    ("outputformat", "o", "value"), ("of", "o", "value"), ("inputformat", "inp", "value"), ("if", "if", "value"),
    ("executionpolicy", "ex", "value"), ("ep", "ep", "value"), ("encodedcommand", "e", "encoded"),
    ("ec", "e", "encoded"), ("encodedarguments", "encodeda", "encodedargs"), ("ea", "ea", "encodedargs"),
    ("settingsfile", "settings", "value"), ("sta", "sta", "flag"), ("mta", "mta", "flag"),
    ("workingdirectory", "wo", "value"), ("wd", "wd", "value"),
    ("removeworkingdirectorytrailingcharacter", "removeworkingdirectorytrailingcharacter", "flag"),
    ("token", "to", "value"), ("utctimestamp", "utc", "value"),
)
# The older host's (Windows PowerShell's line, as first published in PowerShell 6.0): -i is -InputFormat and takes a
# value, -st is -Sta, any dash after the first is dropped, and an unknown switch starts the command, not a file.
LEGACY_POWERSHELL_SWITCHES = (
    ("help", "h", "flag"), ("?", "?", "flag"), ("noexit", "noe", "flag"), ("importsystemmodules", "imp", "flag"),
    ("noprofile", "nop", "flag"), ("nologo", "nol", "flag"), ("noninteractive", "noni", "flag"),
    ("socketservermode", "so", "flag"), ("servermode", "s", "flag"), ("namedpipeservermode", "nam", "flag"),
    ("sshservermode", "sshs", "flag"), ("configurationname", "config", "value"), ("command", "c", "stop"),
    ("windowstyle", "w", "value"), ("file", "f", "file"), ("outputformat", "o", "value"), ("of", "o", "value"),
    ("inputformat", "i", "value"), ("if", "i", "value"), ("executionpolicy", "ex", "value"), ("ep", "ep", "value"),
    ("encodedcommand", "e", "encoded"), ("ec", "e", "encoded"), ("encodedarguments", "encodeda", "encodedargs"),
    ("ea", "ea", "encodedargs"), ("sta", "s", "flag"), ("mta", "mta", "flag"),
)
# PowerShell reads a switch after a hyphen, an en dash, an em dash or a horizontal bar, and after a slash.
POWERSHELL_DASHES = "-\u2013\u2014\u2015"


def _dotnet_trim(value):
    """value without the leading and trailing characters .NET's String.Trim drops (Char.IsWhiteSpace)."""
    space = lambda ch: ch in "\t\n\x0b\x0c\r\x85" or unicodedata.category(ch) in ("Zs", "Zl", "Zp")
    start, end = 0, len(value)
    while start < end and space(value[start]):
        start += 1
    while end > start and space(value[end - 1]):
        end -= 1
    return value[start:end]


def _looks_encoded(arg):
    """Whether an argument could be read as -EncodedCommand or -EncodedArguments by any PowerShell spelling (loosely:
    any case folding, any dashes): used only to refuse, never to decode."""
    key = arg.strip()
    for _ in range(2):
        if key[:1] and key[0] in POWERSHELL_DASHES + "/":
            key = key[1:]
    key = key.casefold().replace("\u0131", "i")
    return bool(key) and ("encodedcommand".startswith(key) or "encodedarguments".startswith(key) or key in ("ec", "ea"))


def _powershell_host_args(args, switches, legacy):
    """(index in args of the -EncodedCommand switch PowerShell decodes or None, refusal or None), reading args as
    PowerShell's host does: switch by switch up to the script. Its first argument that is not a switch is the script
    path (or command) and it and everything after it belong to the script, shown as written: `pwsh ./report.ps1 -e x`
    passes `-e x` to report.ps1 and decodes nothing. After an encoded command the host goes on reading switches, so a
    later -EncodedArguments is still found. A switch neither host knows ends the switches too; one that a later
    encoded command could follow is refused, since a host that knew it might still decode that command."""
    at = None
    i = 0
    while i < len(args):
        arg = args[i]
        key = _dotnet_trim(arg)
        if not key:
            i += 1  # an empty argument is skipped
            continue
        first = key[0]
        if first not in POWERSHELL_DASHES and first != "/":
            return at, None  # the script path or the command: the rest is the script's
        key = key[1:]
        if key and key[0] in POWERSHELL_DASHES and (legacy or key[0] == first):
            key = key[1:]
        kind = None
        if key.isascii():
            low = key.lower()
            kind = next((k for name, least, k in switches if len(low) >= len(least) and name.startswith(low)), None)
        if kind is None:
            if not legacy and arg == "-":
                i += 1  # pwsh reads its commands from stdin and goes on reading switches
                continue
            if any(_looks_encoded(a) for a in args[i + 1:]):
                return None, SHELL_POWERSHELL_UNKNOWN
            return at, None
        if kind == "flag":
            i += 1
        elif kind == "value":
            i += 2
        elif kind == "file":
            if i + 1 < len(args) and args[i + 1] == "-":
                i += 2  # -File - reads stdin, and the host goes on reading switches
                continue
            return at, None
        elif kind == "stop" or (kind == "encoded" and at is not None):
            return at, None  # -Command's script, or a second command PowerShell refuses to start
        elif kind == "encoded":
            if i + 1 >= len(args):
                return None, None  # no value: PowerShell starts nothing
            at = i
            i += 2
        else:
            return at, SHELL_ENCODED_ARGS  # before or after an encoded command alike
    return at, None


# Programs whose argv is a shell line (or a script on stdin) whatever its switches: `bash -lc`, `sh -e -c`, `sh -s`.
POSIX_SHELLS = ("sh", "bash", "zsh", "dash", "ksh", "mksh", "ash", "fish")
# Stands in the shown argv for an -EncodedCommand payload; the decoded command follows it. shlex.quote never leaves
# `<` bare, so no argument can read as this mark.
DECODED_MARK = "<decoded-command>"
PRIVATE_NOTICE = ("Your agent asks to run a shell line. Its detail stays in the approval view: read it in full "
                  "in the tray's menu or with `%s`, and answer it there." % FULL_VIEW_HINT)


def _exact(value):
    """A value as printable ASCII that reads one way: each backslash doubled, a newline, return or tab as `\\n`, `\\r`,
    `\\t`, and every other character outside printable ASCII as its code (`\\xHH`, `\\uHHHH`, `\\UHHHHHHHH`). So a
    newline never looks like a backslash and an n, and a no-break space, a Cyrillic а or a combining mark never looks
    like a space, a Latin a or nothing: two different values never show the same."""
    out = []
    for ch in str(value):
        code = ord(ch)
        if ch == "\\":
            out.append("\\\\")
        elif 0x20 <= code <= 0x7e:
            out.append(ch)
        elif ch in "\n\r\t":
            out.append({"\n": "\\n", "\r": "\\r", "\t": "\\t"}[ch])
        elif code <= 0xff:
            out.append("\\x%02x" % code)
        elif code <= 0xffff:
            out.append("\\u%04x" % code)
        else:
            out.append("\\U%08x" % code)
    return "".join(out)


def _exact_quote(value):
    """One value as a single shell-quoted token of _exact text: where it starts and ends is never in doubt."""
    return shlex.quote(_exact(value))


def _argv_text(argv):
    """A full argv, one shell-quoted argument at a time, control characters escaped."""
    return " ".join(shlex.quote(_plain(a)) for a in argv)


def _account_name():
    try:
        return _plain(getpass.getuser())
    except Exception:  # noqa: BLE001 - no passwd entry, a container without one
        return str(os.geteuid()) if hasattr(os, "geteuid") else "this account"


def _exec_text(value):
    """An exec argument or folder: a string of 1 to MAX_ARG_LEN characters (bot.command@1 counts characters) that a
    program can be given, so no NUL byte and no lone surrogate (JSON lets "\\ud800" through; no UTF-8 encodes it)."""
    if not isinstance(value, str) or not 0 < len(value) <= MAX_ARG_LEN or "\x00" in value:
        return False
    try:
        value.encode("utf-8")
    except UnicodeEncodeError:
        return False
    return True


def _no_new_privs_available():
    """Whether exec'd programs can be given PR_SET_NO_NEW_PRIVS here (it is a no-op requirement outside Linux)."""
    if not sys.platform.startswith("linux"):
        return True
    return _PRCTL is not None


def _set_no_new_privs():
    """In the child, before exec: no program it starts may gain a privilege over the plugin's account. Never returns
    when it cannot be set: an exec without it is refused by exiting before the program runs."""
    try:
        if _PRCTL is None or _PRCTL(PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != 0:
            raise OSError(ctypes.get_errno() if _PRCTL is not None else 0, "no_new_privs unavailable")
    except BaseException:  # noqa: BLE001 - the child must not run the program
        os._exit(126)


def _become_subreaper():
    """Linux: orphaned descendants of exec'd programs are reparented to the plugin, so a stop can end them."""
    if not sys.platform.startswith("linux") or _PRCTL is None:
        return False
    try:
        return _PRCTL(PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) == 0
    except Exception:  # noqa: BLE001
        return False


def _tree_size(path, ignore):
    """The bytes a copy of path with that ignore would hold."""
    total = 0
    for root, dirs, files in os.walk(path):
        skip = ignore(root, dirs + files)
        dirs[:] = [d for d in dirs if d not in skip]
        for f in files:
            if f not in skip:
                try:
                    total += os.lstat(os.path.join(root, f)).st_size
                except OSError:
                    pass
    return total


def _int(v, name, lo, hi, default):
    if v is None:
        return default
    if isinstance(v, bool) or not isinstance(v, (int, float)) or v != v:
        raise Fault("bad_value", "%s must be a number" % name)
    return int(max(lo, min(hi, v)))


def _holds_plugin_data(folder):
    """Whether a data folder holds this plugin's own things: the browser profile and its siblings (browser-desk,
    browser-kept-<name>, …) or the desks' folders. An empty or missing folder holds nothing to keep."""
    try:
        names = os.listdir(folder)
    except OSError:
        return False
    return any(n == "desks" or n.startswith("browser") for n in names)


def node_control_dirs(env):
    """The Node's own config and state directories, as it passes them to the plugin in its environment, resolved."""
    dirs = []
    for key in ("OPENVIBE_LINK_CONFIG", "OPENVIBE_LINK_STATE"):
        value = env.get(key)
        if isinstance(value, str) and value.strip():
            real = os.path.realpath(os.path.expanduser(value.strip()))
            if real not in dirs:
                dirs.append(real)
    return dirs


def _in_control_dir(folder, control_dirs):
    """Whether a folder is one of the Node's control directories or inside one, by the rule _is_control applies: the
    file API refuses everything there, so a desk's downloads or the profile kept there could not be used."""
    norm = os.path.normcase(os.path.realpath(folder))
    for d in control_dirs:
        control = os.path.normcase(d)
        if norm == control or norm.startswith(control.rstrip(os.sep) + os.sep):
            return True
    return False


def node_data_place(platform=None, env=None, home=None):
    """Where the plugin keeps what it keeps (the agent's browser profile, the desks' folders), and whether that is the
    platform's own data folder ("platform") or the one older plugins used everywhere, ~/.local/share/openvibe-link
    ("old"). The platform's: $XDG_DATA_HOME/openvibe-link on Linux (~/.local/share when it is unset or not absolute),
    ~/Library/Application Support/openvibe-link on macOS (since computer 0.16.0) and %LOCALAPPDATA%\\openvibe-link on
    Windows (since 0.31). A machine whose old folder holds a profile or desks, while the platform's holds none, keeps
    the old one, so a kept sign-in is not lost; describe says which is in use, so the old path is retired only once no
    Link reports it. The platform's folder is never used when it is the Node's own config or state directory (on macOS
    a Link run in the person's session keeps those in ~/Library/Application Support/openvibe-link too): the file API
    refuses everything there, so the old folder is kept instead."""
    platform = platform or sys.platform
    env = os.environ if env is None else env
    home = home or os.path.expanduser("~")
    old = os.path.normpath(os.path.join(home, ".local", "share", "openvibe-link"))
    if platform == "win32":
        base = env.get("LOCALAPPDATA") or os.path.join(home, "AppData", "Local")
    elif platform == "darwin":
        base = os.path.join(home, "Library", "Application Support")
    else:
        xdg = env.get("XDG_DATA_HOME") or ""
        base = xdg if os.path.isabs(xdg) else os.path.join(home, ".local", "share")
    new = os.path.normpath(os.path.join(base, "openvibe-link"))
    control = node_control_dirs(env)
    if new != old and not _in_control_dir(old, control) and (
            _in_control_dir(new, control) or (_holds_plugin_data(old) and not _holds_plugin_data(new))):
        return old, "old"
    return new, "platform"


# Stops that end the controller's hold, not the machine's: Bot's halt (the controlling turn ended: a release, a handoff,
# a timeout, an unbind) and the link to Bot dropping or closing to restart. Work authorized before one belongs to a
# controller that is gone: it is refused as expired, never run, and never reported as a stop on the machine.
CONTROLLER_STOPS = ("halt", "link_lost", "link_restart")


class Computer(Plugin):
    driver = "computer"
    version = "0.16.0"
    motion_kinds = frozenset()
    telemetry_interval_s = 2.0

    def __init__(self, which=shutil.which, popen=subprocess.Popen, clock=time.monotonic, env=None, platform=None, screen_size=None,
                 browser_factory=None, resolve=None, desk=None, desk_factory=None, sandbox_desktop_factory=None,
                 outline_factory=None):
        self.which = which
        self.popen = popen
        self.screen_size = screen_size or self._screen_size
        self.clock = clock
        self.env = os.environ if env is None else env
        self.platform = platform or sys.platform
        self.level = "observe"
        self.roots = []
        self.root_forms = {}      # every root, and the names it answers to (the configured one and its own)
        self._handles = Handles()   # the folders, opened once and kept open
        self.timeout_s = 30
        self.max_output = 64 * 1024
        self.max_read = 256 * 1024
        self.allow_exec = True
        self.allow_probe = True
        self.allow_input = True
        self.notify = True
        self.notify_actions = None  # whether notify-send shows buttons (libnotify 0.7.10+); found out on first use
        self.prompts = {}  # command id -> the notification or dialog process asking about it
        self.tray_until = 0.0  # the Node's tray shows the approvals until then (op "tray")
        self.input_busy = 0
        self.input_ended = None
        # When our last input on the person's own screen ended (not a desk's or a lent desktop's display: input there
        # does not touch the person's idle time, so it must never excuse it).
        self.screen_input_ended = None
        self.approval_timeout_s = 120
        self.pending = {}  # command id -> ((run, threaded), expires_at, summary)
        self.routine_revisions = {}   # (name, version) -> digest of the revision the person at the machine approved
        self.routine_held = {}        # resume token -> where a held routine stands (digest, inputs, checkpoint, desk)
        self._routine_key = secrets.token_bytes(32)   # keys the held runs' input fingerprints; never leaves this process
        # Copilot (Link automations step 2): every input and browser step is a proposal the person accepts, edits or
        # skips (config copilot: true), or the steps a command asks for (its copilot: true). Never above the level.
        self.copilot = False
        self.proposals = {}  # command id -> copilot.Proposal, from preparing until it is answered (it is in pending then)
        self.outline_factory = outline_factory or _copilot.Outline
        self.procs = set()          # programs still running (their parent is this process)
        self.groups = set()         # process groups/sessions of exec'd programs, kept after the parent exits
        self.inputs = set()         # input tool processes (xdotool/cliclick), killed by stop and counted by the guard
        self.captures = set()       # screen capture processes, killed by stop
        self.children = set()       # pids of programs this plugin started (never reaped from under Popen)
        self._shots = None          # the kept `ov-desk shots` helper (OPENVIBE_SCREEN_SHOTS_KEEP=1), or None
        self._shots_mu = threading.Lock()
        self.generation = 0         # rises on every stop: work authorized before one never starts after it
        self.machine_generation = 0  # the generation the newest stop on the machine (not the controller's) raised
        self.controller_stop = None  # the newest controller stop's cause (CONTROLLER_STOPS)
        self._gate = threading.local()   # the generation of the closure this thread is running
        # Every exec'd program carries this in its environment, so a stop can find its descendants even after they
        # leave the process group (and never touches a process this plugin did not start).
        self.exec_env_name = "OPENVIBE_LINK_EXEC_TREE"
        self.exec_env_value = "%d-%s" % (os.getpid(), os.urandom(8).hex())
        self.running = 0
        self.mu = threading.Lock()
        self._euid = os.geteuid() if hasattr(os, "geteuid") else None
        self.subreaper = False
        self._control_dirs = self._node_control_dirs()
        self.control_files = self._node_control_files()
        self.allow_browser = True
        self.browser_path = None
        self.browser_profile = None
        self.data_folder = "platform"   # where browser_profile is: platform, old or configured (node_data_place)
        self.browser_headless = True
        self.headless_shell = "auto"
        self.browser_idle_s = 600
        self.browser = None
        self.allow_screen_stream = True
        self.stream = None  # the live screen: {"sid", "until", "fps", "tool", "dir", "stop": Event}
        self.stream_mu = threading.Lock()
        # The agent's desk stream (Agent Streams S1): capture, the curtain's detectors and the hotkey.
        self.allow_desk_stream = True
        self.desk_stream = None
        self.desk_stream_mu = threading.Lock()
        self.desk_stream_allow_sites = []
        self.desk_stream_hotkey = "ctrl+alt+p"
        self.desk_stream_detectors = None
        self._sigusr1_old = None
        self.browser_mu = threading.Lock()
        self.browser_op_mu = threading.Lock()
        # The person took over the agent's browser in Link's window (on_takeover): its tabs are theirs until they give
        # it back. Each takeover raises browser_epoch, so a step sent before it never acts, even after the hand back.
        self.browser_held = False
        self.browser_epoch = 0
        self.takeover_asks = set()   # ids of take/give requests from the network that may still wait for the person
        self.show_thread = None      # the takeover's window opening for a browser that had none (_show_taken_browser)
        self.browser_factory = browser_factory or self._new_browser
        # Every agent browser's connections go through the egress guard (Node v0.25.0): a page's own scripts never reach
        # the machine's own network below level full (config browser_egress: "open" turns it off).
        self.browser_egress = "public"
        self.desk_isolation = "none"   # or "sandbox": a desk host for other people (SANDBOX_*)
        self.desk_limits = {"memory_mb": 1024, "cpu_millis": 1000, "disk_mb": 512, "pids": 512}
        self.desk_egress = "public"
        # What a desk host for other people lends (Node v0.65): browser desks, and whole desktops too when its owner
        # says so (desk_shared_kinds), each desktop in its own sandbox with these limits (SandboxDesktop).
        self.desk_shared_kinds = ("browser",)
        self.desktop_limits = {"memory_mb": 2048, "cpu_millis": 2000, "disk_mb": 1024, "pids": 1024}
        self.sandbox_desktop_factory = sandbox_desktop_factory or self._new_sandbox_desktop
        self.egress = EgressProxy(blocked=self._egress_blocked, log=lambda *a: self.log(*a))
        self.desk_accessibility = False   # AT-SPI on a whole desk's own bus (desk.py), read at each desk start
        self.desk_factory = desk_factory or (lambda: PrivateDesk(which=which, popen=popen,
                                                                 accessibility=lambda: self.desk_accessibility))
        self.desk = desk or self.desk_factory()   # the desk named private (the first one, as before v0.9.0)
        self.desks = Desks(self.desk_factory, private=self.desk, max_desks=default_max_desks(),
                           browser_factory=lambda: BrowserDesk(clock=time.time, base_env=self.env))
        # Browsers started ahead on a desk host for other people (desk_warm, Link v0.95): a new browser desk takes one.
        self.warm = WarmBrowsers(start=self._start_warm, stamp=self._warm_stamp, room=self._warm_room,
                                 log=lambda *a: self.log(*a), fits=self._warm_wanted)
        self.desks.spare = self.warm
        self.allow_desk = True
        self.desk_browsers = {}    # desk name -> the agent's browser on that desk (its own profile, shown there)
        self.desk_used = {}        # desk name -> when a command last used it (clock), for desk_idle_s
        self.desk_frames = Frames()  # desk name -> its last picture's digest and change counter (plan item 170)
        self.desk_profiles = {}    # desk name -> the kept profile it started with (Node v0.24.0)
        self.desk_restored = set() # desks whose browser started from their kept profile (so it is saved back on stop)
        self.profile_locks = {}    # profile name -> one copy in or out at a time
        self.profile_writers = {}  # profile -> (desk, generation); held from accepted start through save/discard
        self.desk_lifecycle_locks = weakref.WeakValueDictionary()  # only live operations hold locks
        self.desk_profile_max_mb = 256
        self.desk_programs = {}    # desk name -> programs started there with detach, ended with the desk
        self.desk_idle_s = 900
        # A desk the person took over from its live screen (screen_stream take): desk name -> the sid of that live
        # screen, kept only while it runs. Each takeover raises the desk's epoch, so a step sent before it never acts.
        self.desks_held = {}
        self.desk_epochs = {}
        self.person_quiet_ms = 1500   # input on the person's own screen waits for this much stillness (0: off)
        self.person_wait_s = 8        # and gives up after this long
        # Apps the person has said an agent may attach to (plan 129): none by default, so nothing can be attached.
        self.attach_apps = ()
        self.attach_run = subprocess.run
        self.browser_locks = {}    # "main" or a desk name -> one action at a time in that browser
        self.resolve = resolve or (lambda host: [ai[4][0] for ai in socket.getaddrinfo(host, None)])

    # ---- configuration -------------------------------------------------------------------------------------------
    def _configure(self, config):
        level = str(config.get("level") or "observe").strip().lower()
        if level not in RANK:
            raise Fault("bad_value", "level is one of %s" % ", ".join(LEVELS))
        roots = config.get("roots")
        if roots is None:
            roots = [os.path.expanduser("~")]
        if not isinstance(roots, list) or not all(isinstance(r, str) and r.strip() for r in roots):
            raise Fault("bad_value", "roots is a list of folders")
        self.level = level
        # A root is kept under the name it was given and under its own: a folder that is reached through a link
        # is the same folder, and the plugin must recognize both names for it.
        forms = {}
        self.roots = []
        for r in roots:
            given = os.path.normpath(os.path.expanduser(r.strip()))
            real = os.path.realpath(given)
            self.roots.append(real)
            names = forms.setdefault(real, [])
            for name in (given, real):
                if name not in names:
                    names.append(name)
        self.root_forms = forms
        self._control_dirs = self._node_control_dirs()
        self.control_files = self._node_control_files()
        self.timeout_s = _int(config.get("timeout_s"), "timeout_s", 1, 600, 30)
        self.max_output = _int(config.get("max_output_bytes"), "max_output_bytes", 1024, MAX_OUTPUT_CAP, 64 * 1024)
        self.max_read = _int(config.get("max_read_bytes"), "max_read_bytes", 1024, MAX_READ_CAP, 256 * 1024)
        self.approval_timeout_s = _int(config.get("approval_timeout_s"), "approval_timeout_s", 10, 600, 120)
        self.allow_exec = config.get("allow_exec", True) is not False
        self.allow_probe = config.get("probe", True) is not False
        self.allow_input = config.get("allow_input", True) is not False
        self.notify = config.get("notify", True) is not False
        self.allow_browser = config.get("allow_browser", True) is not False
        self.allow_screen_stream = config.get("allow_screen_stream", True) is not False
        self.allow_desk_stream = config.get("allow_desk_stream", True) is not False
        self.desk_stream_hotkey = str(config.get("desk_stream_hotkey") or "ctrl+alt+p")
        sites = config.get("desk_stream_allow_sites") or []
        if not isinstance(sites, list) or not all(isinstance(u, str) and u for u in sites) or len(sites) > 50:
            raise Fault("bad_value", "desk_stream_allow_sites is a list of up to 50 URLs")
        self.desk_stream_allow_sites = list(sites)
        dets = config.get("desk_stream_detectors")
        if dets is not None:
            known = ("password_field", "secret_file", "env_print", "manual", "site")
            if not isinstance(dets, list) or not all(d in known for d in dets):
                raise Fault("bad_value", "desk_stream_detectors is a list of %s" % ", ".join(known))
            self.desk_stream_detectors = list(dets)
        self.allow_desk = config.get("allow_desk", True) is not False
        self.desks.max_desks = _int(config.get("max_desks"), "max_desks", 1, MAX_DESKS_CAP, default_max_desks())
        self.desk_idle_s = _int(config.get("desk_idle_s"), "desk_idle_s", 60, 86400, 900)
        self.person_quiet_ms = _int(config.get("person_quiet_ms"), "person_quiet_ms", 0, 60000, 1500)
        self.person_wait_s = _int(config.get("person_wait_s"), "person_wait_s", 1, 120, 8)
        try:
            attach_apps = _attach.parse_apps(config.get("attach_apps"))
        except ValueError as e:
            raise Fault("bad_value", str(e))
        copilot = config.get("copilot", False)
        if copilot is not None and not isinstance(copilot, bool):
            raise Fault("bad_value", "copilot is true or false")
        self.copilot = copilot is True
        self.desk_profile_max_mb = _int(config.get("desk_profile_max_mb"), "desk_profile_max_mb", 16, 4096, 256)
        data, self.data_folder = node_data_place(self.platform, self.env)
        self.desks.base_dir = os.path.normpath(os.path.expanduser(config.get("desk_dir") or os.path.join(data, "desks")))
        self.browser_path = config.get("browser_path") or None
        self.browser_profile = os.path.normpath(os.path.expanduser(config.get("browser_profile") or os.path.join(data, "browser")))
        if config.get("browser_profile"):
            self.data_folder = "configured"
        self.browser_headless = config.get("browser_headless", True) is not False
        shell = config.get("browser_headless_shell", "auto")
        if shell is False:
            shell = "off"
        if not isinstance(shell, str) or not shell.strip() or (shell not in ("auto", "off") and not shell.startswith("/")):
            raise Fault("bad_value", "browser_headless_shell is auto, off or an absolute path")
        self.headless_shell = shell.strip()
        self.browser_idle_s = _int(config.get("browser_idle_s"), "browser_idle_s", 60, 86400, 600)
        egress = str(config.get("browser_egress") or "public").strip().lower()
        if egress not in ("public", "open"):
            raise Fault("bad_value", "browser_egress is public (the default: never the machine's own network below level full) or open")
        self.browser_egress = egress
        isolation = str(config.get("desk_isolation") or "none").strip().lower()
        if isolation not in ("none", "sandbox"):
            raise Fault("bad_value", "desk_isolation is none (the default: desks for the machine's owner) or sandbox (a desk host for other people)")
        if isolation == "sandbox":
            if not self.platform.startswith("linux"):
                raise Fault("unsupported", "desk_isolation sandbox needs Linux (namespaces and cgroup v2)")
            if level not in ("observe", "trusted"):
                raise Fault("bad_value", "a desk host for other people runs at level trusted (or observe): nobody is at the machine to approve")
            if self.copilot:
                raise Fault("bad_value", "copilot needs a person at the machine to accept each step: a desk host for other people has none")
        if isolation == "sandbox" and attach_apps:
            raise Fault("bad_value", "a desk host for other people never lends the apps open on the machine itself (attach_apps)")
        self.attach_apps = attach_apps
        self.desk_isolation = isolation
        a11y = config.get("desk_accessibility", False)
        if a11y is not None and not isinstance(a11y, bool):
            raise Fault("bad_value", "desk_accessibility is true or false")
        if a11y is True and isolation == "sandbox":
            raise Fault("bad_value", "desk_accessibility is for the owner's desks: a desk lent to other people runs no AT-SPI")
        self.desk_accessibility = a11y is True
        self.desk_limits = {"memory_mb": _int(config.get("desk_memory_mb"), "desk_memory_mb", 256, 16384, 1024),
                            "cpu_millis": _int(config.get("desk_cpu_millis"), "desk_cpu_millis", 100, 16000, 1000),
                            "disk_mb": _int(config.get("desk_disk_mb"), "desk_disk_mb", 64, 16384, 512),
                            "pids": _int(config.get("desk_pids"), "desk_pids", 64, 8192, 512)}
        desk_egress = str(config.get("desk_egress") or "public").strip().lower()
        if desk_egress not in ("public", "none"):
            raise Fault("bad_value", "desk_egress is public (the default: the public internet only) or none")
        self.desk_egress = desk_egress
        lent = config.get("desk_shared_kinds")
        if lent is None:
            lent = ["browser"]
        if not isinstance(lent, list) or not lent or not all(k in ("browser", "desktop") for k in lent):
            raise Fault("bad_value", "desk_shared_kinds is a list of browser and desktop: what a desk host for other people lends")
        self.desk_shared_kinds = tuple(dict.fromkeys(lent))
        self.desktop_limits = {"memory_mb": _int(config.get("desk_desktop_memory_mb"), "desk_desktop_memory_mb", 512, 32768, 2048),
                               "cpu_millis": _int(config.get("desk_desktop_cpu_millis"), "desk_desktop_cpu_millis", 100, 16000, 2000),
                               "disk_mb": _int(config.get("desk_desktop_disk_mb"), "desk_desktop_disk_mb", 128, 32768, 1024),
                               "pids": _int(config.get("desk_desktop_pids"), "desk_desktop_pids", 128, 8192, 1024)}
        # A desk host that lends desktops builds each one in a sandbox of its own: never the machine's own display.
        self.desks.factory = self.sandbox_desktop_factory if self._lends("desktop") else self.desk_factory
        # Browser desks started ahead: 1 by default on a desk host that lends them and has room for two desks, never
        # anywhere else. A lower number ends the extra ones at the next poll.
        warm = _int(config.get("desk_warm"), "desk_warm", 0, 2, 1 if self.desks.max_desks >= 2 else 0)
        self.warm.want = warm if self._warm_possible() and self._lends("browser") and self.allow_desk and self.allow_browser else 0

    def _shared(self):
        return self.desk_isolation == "sandbox"

    def _lends(self, kind):
        """Whether this desk host for other people lends that kind of desk (its owner's desk_shared_kinds)."""
        return self._shared() and kind in self.desk_shared_kinds

    def describe(self, config):
        try:
            self._configure(config)
        except Fault:
            return {}
        if support.is_mobile(self.platform):
            # A phone is presence only: no files, terminal, probe, screen, input, browser or desk, whatever is installed
            # or switched on. The platform block says so, and handle refuses every command.
            return {"platform": support.describe(self.platform, self.env, None, None, ())}
        if self._shared():
            # A desk host for other people offers its desks, each sandboxed, and nothing of the machine itself: browser
            # desks, and whole desktops where its owner lends them and the machine has what one needs.
            kinds = self._desk_kinds()
            if not kinds:
                return {}
            # Mouse and keyboard on a lent desk follow the owner's allow_input, as handle does (_lent_desktop_cmd).
            desk = {"level": self.level, "window_manager": None, "input": self.allow_input, "screen": True, "named": True,
                    "max_desks": self.desks.max_desks, "kinds": kinds, "profiles": False, "agent_seat": False,
                    "isolation": "sandbox", "limits": dict(self.desk_limits), "egress": self.desk_egress}
            methods = self._usable_desk_methods(kinds, shared=True)
            desk["methods"] = methods
            if methods:
                desk["method"] = methods.get("desktop") or methods["browser"]
            if "desktop" in kinds:
                desk["window_manager"] = self.sandbox_desktop_factory().window_manager()
                desk["desktop_limits"] = dict(self.desktop_limits)
                if self.desk_egress == "public":
                    # A cloud desktop starts with its plan's bridge alone (_desktop_sandbox_argv): every program in its
                    # sandbox reaches that bridge and nothing else. Bot lends a desktop on a machine kept for its owner
                    # only with this (Bot #973); under desk_egress none a desktop reaches nothing, and says nothing here.
                    desk["desktop_egress"] = "plan"
            # What this OS allows, for the lent desks only: each is isolated, and nothing of the machine is offered.
            return {"desk": desk, "platform": support.describe_lent(self.platform, kinds, self.allow_input)}
        caps = {"files": {"level": self.level, "roots": self.roots, "max_read_bytes": self.max_read}}
        if self.allow_exec:
            caps["terminal"] = {"level": self.level, "timeout_s": self.timeout_s, "max_output_bytes": self.max_output,
                                "desks": bool(self._desk_kinds())}   # exec takes desk and detach (Node v0.26.0)
        tool = self._screen_tool()
        if tool:
            caps["screen"] = {"level": self.level, "tool": tool[0],
                              "stream": bool(self.allow_screen_stream and self._stream_capable(tool))}
        if self.attach_apps and self._attach_tool():
            # input: the mouse and keyboard may act inside an attached app's window (plan 129), which needs the owner's
            # allow_input and xdotool, as any input here; it never widens what the level allows.
            caps["attach"] = {"apps": list(self.attach_apps), "screen": True,
                              "input": bool(self.allow_input and self._input_tool() == "xdotool"), "stream": False,
                              "front_only": True}
        if self.allow_probe:
            caps["probe"] = {"lan_only": True, "schemes": ["http", "https", "tcp"]}
        itool = self._input_tool() if self.allow_input else None
        if itool:
            caps["input"] = {"level": self.level, "tool": itool, "scroll": itool == "xdotool", "agent_seat": False,
                             "method": method_for(itool)}
        binary = self._browser_binary()
        if binary:
            shell = self._headless_binary(binary, True)
            caps["browser"] = {"level": self.level, "browser": os.path.basename(binary), "headless": self.browser_headless,
                               "egress": self.browser_egress, "headless_shell": shell != binary,
                               "profile_folder": self.data_folder,
                               "method": method_for("page", browser_headless=self.browser_headless)}
        kinds = self._desk_kinds()
        if self.allow_desk_stream and (kinds or tool):
            caps["desk.stream"] = {"capture": capture_kinds(self.platform), "browser": "browser" in kinds,
                                   "curtain": ["password_field", "secret_file", "env_print", "manual", "site", "detector"],
                                   "hotkey": self.desk_stream_hotkey, "allow_sites": True}
        if kinds:
            # A browser desk's screen and input are its page's own (the browser's pipe); a whole desk's need X tools.
            # Input on any desk follows the owner's allow_input, as handle does: off means no input on a desk either.
            whole, page = "desktop" in kinds, "browser" in kinds
            caps["desk"] = {"level": self.level, "window_manager": self.desks.window_manager() if whole else None,
                            "input": self.allow_input and (page or (whole and bool(self.which("xdotool")))),
                            "screen": page or (whole and bool(self._x11_tool())),
                            "named": True, "max_desks": self.desks.max_desks, "kinds": kinds, "agent_seat": False,
                            "profiles": self._kept_profiles_supported()}
            if self.desk_accessibility and whole:
                # What this machine has for it; each desk's status says whether its own came up.
                caps["desk"]["accessibility"] = "at-spi" if self.desks.registryd() else "unavailable"
            methods = self._usable_desk_methods(kinds)
            caps["desk"]["methods"] = methods
            if methods:
                caps["desk"]["method"] = methods.get("desktop") or methods["browser"]
        caps["platform"] = self._platform_support(tool, kinds, caps.get("desk"))
        return caps

    def _platform_support(self, tool, kinds, desk):
        """What this OS allows, surface by surface (support.py), from what describe offers: the desks it offers (not
        every helper installed here) and the owner's switches, which say why an installed tool is not offered."""
        missing = []
        if desk and "desktop" in kinds:
            if self.allow_input and not self.which("xdotool"):
                missing.append(("xdotool", "clicked"))
            if not self._x11_tool():
                missing.append(("import or scrot", "seen"))
        switches = {"allow_input": self.allow_input, "allow_desk": self.allow_desk, "allow_browser": self.allow_browser,
                    "allow_exec": self.allow_exec}
        return support.describe(self.platform, self.env, tool[0] if tool else None, self._input_tool(), kinds,
                                switches, missing)

    def _kept_profiles_supported(self):
        return self.platform.startswith("linux") or self.platform == "darwin"

    def _usable_desk_methods(self, kinds, shared=False):
        """The ladder rung each advertised desk kind can actually act through right now, the same rung its receipts
        carry; kinds that cannot act are absent, never advertised. A browser desk acts through its page pipe (rung 3:
        the browser command, which needs no native input, and input on its page). A private desktop acts through
        native input on its own display (rung 1) when input is allowed and xdotool is here, else through the browser
        command on its own browser (rung 3). A lent desktop takes native input only, never the browser command
        (_lent_desktop_cmd): rung 1 when input is allowed (it brings its own xdotool inside the sandbox, so this
        machine's PATH is not checked), else nothing."""
        browser = bool(self._browser_binary())
        methods = {}
        for kind in kinds:
            if kind == "desktop" and self.allow_input and (shared or self.which("xdotool")):
                methods[kind] = method_for(own_display=True)
            elif browser and (kind == "browser" or (kind == "desktop" and not shared)):
                methods[kind] = method_for("page", own_display=True)
        return methods

    def _desk_kinds(self):
        """The kinds of desk this machine runs: desktop (Linux with Xvfb) and browser (a Chromium-family browser). None
        on a phone: it is presence only (support.py), whatever is installed."""
        if not self.allow_desk or support.is_mobile(self.platform):
            return []
        if self._shared():
            # Lent desks only, each in its own sandbox: a browser, and a desktop when the owner lends them and this
            # machine has what one needs (SandboxDesktop.missing).
            lent = []
            if self._lends("browser") and self._browser_binary():
                lent.append("browser")
            if self._lends("desktop") and self.sandbox_desktop_factory().available():
                lent.append("desktop")
            return lent
        kinds = []
        if self.platform.startswith("linux") and self.desks.available():
            kinds.append("desktop")
        if self._browser_binary():
            kinds.append("browser")
        return kinds

    def setup(self, config):
        self._configure(config)
        self._euid = os.geteuid() if hasattr(os, "geteuid") else None
        self.subreaper = _become_subreaper()
        # As root only on a desk host for other people, where nothing it starts runs unconfined: every browser goes
        # through desk-sandbox (as worker.run_as) and no command reaches the machine itself (_shared_check).
        if hasattr(os, "geteuid") and os.geteuid() == 0 and not self._shared():
            raise Fault("not_allowed", "the computer plugin never runs as root: run the Node as your own account")
        if sys.platform.startswith("linux") and not _no_new_privs_available():
            self.log("no_new_privs is unavailable: running programs is refused")

    # ---- safety ----------------------------------------------------------------------------------------------------
    def effective_level(self):
        """The level now: observe while a local stop or an stop is latched."""
        if self.runtime is not None and self.runtime.estopped:
            return "observe"
        return self.level

    def on_stop(self, info):
        """Every stop kills what runs and denies what waits (stop). One that only ends the controller's hold (halt,
        link_lost, link_restart, never an emergency) is remembered as such, so what it fenced is answered expired."""
        controller = info.cause if info.cause in CONTROLLER_STOPS and not info.emergency else None
        self.stop(controller=controller)

    def stop(self, controller=None):
        """halt, stop, the local kill switch and an stop: kill what runs, deny what waits. controller is the cause when
        the stop only ends the controller's hold (CONTROLLER_STOPS); None is a stop on the machine."""
        with self.mu:
            # The generation rises before anything is killed: a closure authorized before this stop fails its check.
            self.generation += 1
            if controller in CONTROLLER_STOPS:
                self.controller_stop = controller
            else:
                self.machine_generation = self.generation
            fenced = self._fenced(self.generation - 1, "it ran")
            procs = list(self.procs)
            groups = list(self.groups)
            inputs = list(self.inputs)
            waiting = list(self.pending.keys())
            self.pending.clear()
            proposals = list(self.proposals.items())
            self.proposals.clear()
        for _, prop in proposals:   # the outlines go first: nothing on the screen points at a step that will not run
            prop.take_down()
        for p in inputs:
            self._kill(p)
        for p in procs:
            self._kill(p)
        for pid in groups:
            self._kill_group(pid)
        errors = []
        try:
            self._close_browser()
        except Fault as error:
            errors.append(error.message)
        self._end_stream("stopped on the machine")
        self._stop_desk_stream("stopped on the machine")
        errors.extend(self._close_desk_browsers())
        self.warm.stop_all()
        self._end_desk_programs()
        self.desks.stop_all()
        self.desk_frames.forget_all()   # every desk's next run is a new count, above every number handed out
        self._drop_desk_profiles()
        self._kill_exec_descendants()
        self._retire_kept_shots()   # its display connection goes with this stop, and so does a plugin exit (stop first)
        self._reap_orphans()
        with self.mu:   # nothing this stop killed is tracked any more: a pid reused later is never killed by it
            self.procs.clear()
            self.groups.clear()
            self.inputs.clear()
            self.captures.clear()
        for cid in waiting:
            self._close_prompt(cid)
            self.emit_event("approval_done", id=cid, approved=False, reason="stopped")
            self.fail(cid, fenced.code, fenced.message)
        for cid, _ in proposals:
            if cid not in waiting:   # still being prepared: it was never shown, so only its command is answered
                self.fail(cid, fenced.code, fenced.message)
        if errors:
            raise Fault("hardware", "; ".join(errors))

    def _kill(self, proc):
        """End a program and its process group/session. Falls back to the handle when the group is gone (Windows)."""
        try:
            if hasattr(os, "killpg") and getattr(proc, "pid", None):
                os.killpg(proc.pid, signal.SIGKILL)
            else:
                proc.kill()
        except (OSError, ProcessLookupError, AttributeError):
            try:
                proc.kill()
            except (OSError, AttributeError):
                pass

    @staticmethod
    def _kill_group(pid):
        """Unix: end a whole exec session by its group (Windows has no groups to kill; the Popen handle does it)."""
        if not hasattr(os, "killpg"):
            return
        try:
            os.killpg(pid, signal.SIGKILL)
        except (OSError, ProcessLookupError):
            pass

    @staticmethod
    def _group_alive(pid):
        if not hasattr(os, "killpg"):
            return False
        try:
            os.killpg(pid, 0)
            return True
        except ProcessLookupError:
            return False
        except PermissionError:
            return True
        except OSError:
            return False

    def _reap_orphans(self):
        """Linux: children of an exec'd program that outlived it were reparented here (subreaper); once killed, reap
        the zombies so the pid really goes, and never reap a pid Popen is still waiting for."""
        if not sys.platform.startswith("linux") or not os.path.isdir("/proc"):
            return
        with self.mu:
            known = set(self.children)
        me = os.getpid()
        try:
            names = os.listdir("/proc")
        except OSError:
            return
        for name in names:
            if not name.isdigit() or int(name) in known:
                continue
            try:
                with open("/proc/%s/stat" % name) as f:
                    data = f.read()
                fields = data[data.rfind(")") + 2:].split()
                if fields[0] != "Z" or int(fields[1]) != me:
                    continue
                os.waitpid(int(name), os.WNOHANG)
            except (OSError, ValueError, IndexError):
                continue

    def _kill_exec_descendants(self):
        """Linux: end every program an exec started that is still around (found by the environment marker every exec'd
        program and its descendants inherit), including one that left the process group or outlived its parent."""
        if not sys.platform.startswith("linux") or not os.path.isdir("/proc"):
            return
        marker = ("%s=%s" % (self.exec_env_name, self.exec_env_value)).encode("utf-8")
        with self.mu:
            known = set(self.children)
        try:
            names = os.listdir("/proc")
        except OSError:
            return
        killed = []
        for name in names:
            if not name.isdigit() or int(name) in known:
                continue
            try:
                with open("/proc/%s/environ" % name, "rb") as f:
                    environ = f.read()
                if marker in environ.split(b"\x00"):
                    os.kill(int(name), signal.SIGKILL)
                    killed.append(int(name))
            except (OSError, ValueError):
                continue
        # They may reparent here (subreaper) and turn into zombies: wait a moment so no pid is left behind.
        end = time.monotonic() + 2.0
        while killed and time.monotonic() < end:
            still = []
            for pid in killed:
                try:
                    if os.waitpid(pid, os.WNOHANG)[0]:
                        continue
                except ChildProcessError:
                    pass
                except OSError:
                    continue
                if os.path.exists("/proc/%d" % pid):
                    still.append(pid)
            killed = still
            if killed:
                time.sleep(0.02)

    def _child_env(self, env):
        """The environment for an exec'd program: its own (a desk's, or this process's) plus the tree marker."""
        child = dict(os.environ if env is None else env)
        child[self.exec_env_name] = self.exec_env_value
        return child

    def _check_identity(self):
        """The account is the one setup accepted, and not root (the shared desk host is the one documented exception):
        checked again at every execution gate, not only at setup."""
        if not hasattr(os, "geteuid"):
            return
        euid = os.geteuid()
        if euid == 0:
            if self._shared():
                return   # the one documented exception: a desk host for other people, root with every desk sandboxed
            raise Fault("not_allowed", "the computer plugin never runs as root: run the Node as your own account")
        if self._euid is not None and euid != self._euid:
            raise Fault("not_allowed", "the computer plugin's account changed: run the Node as your own account")

    def _gate_generation(self):
        return getattr(self._gate, "generation", None)

    def _generation_changed(self):
        gen = self._gate_generation()
        return gen is not None and gen != self.generation

    def _fenced(self, gen=None, before="it started"):
        """The refusal for work authorized under generation gen (None: this thread's gate) that a stop has since
        fenced: local_stop when a stop on the machine came after gen; expired when every stop since was the
        controller's (its turn ended, its link dropped), since that work belongs to a controller that is gone."""
        if gen is None:
            gen = self._gate_generation()
        if gen is None or self.machine_generation > gen:
            return Fault("local_stop", "stopped on the machine before " + before)
        return Fault("expired", "its controller changed before %s (%s): it never ran" % (before, self.controller_stop))

    def _deadline_clock(self):
        """The clock a command's deadline is counted on: the runtime's (a deadline is an instant on it, taken from the
        moment its line arrived). The plugin's own clock may be another one (a test's, a host's), and a deadline read
        on the wrong clock means nothing: on a machine whose uptime is short (a fresh CI runner) it looks passed long
        before it was, and the work it belongs to never runs."""
        rt = getattr(self, "runtime", None)
        return getattr(rt, "clock", None) or self.clock

    def _authorized(self, run, expires=None, generation=None, clock=None, deadline=None):
        """Wrap work that was authorized now or by an approval: at the moment it starts it checks, under the lock that
        a stop takes to raise the generation, that no stop happened and its deadline has not passed. The deadline is
        read on the clock it was counted on (clock): a command's deadline on the runtime's, an approval's on the
        plugin's own. deadline: the command's own deadline (on the runtime's clock) when expires is an approval's,
        which only says by when the work may start; a picture taken inside waits until the command's deadline."""
        gen = self.generation if generation is None else generation
        now = clock or self.clock
        # What a picture taken inside may still wait for: its command's deadline, never an approval's window.
        until, until_clock = (expires, now) if deadline is None else (deadline, self._deadline_clock())

        def go():
            self._gate.generation = gen
            self._gate.expires, self._gate.clock = until, until_clock
            try:
                with self.mu:
                    if gen != self.generation:
                        raise self._fenced(gen)
                    if expires is not None and now() >= expires:
                        raise Fault("expired", "its deadline passed before it started")
                self._check_identity()
                return run()
            finally:
                for name in ("generation", "expires", "clock"):
                    try:
                        delattr(self._gate, name)
                    except AttributeError:
                        pass
        return go

    def _spawn(self, argv, kind=None, generation=None, **kwargs):
        """Start a program, registered in the same critical section as the stop generation check: a stop either sees
        it (and kills it) or the spawn sees the newer generation (and does not start). generation: the one the caller
        was started in, when its thread carries none."""
        with self.mu:
            if self._generation_changed():
                raise self._fenced()
            if generation is not None and generation != self.generation:
                raise self._fenced(generation)
            proc = self.popen(argv, **kwargs)
            self.procs.add(proc)
            pid = getattr(proc, "pid", None)
            if pid is not None:
                self.groups.add(pid)
                self.children.add(pid)
            if kind == "input":
                self.inputs.add(proc)
            elif kind == "capture":
                self.captures.add(proc)
        return proc

    def _forget(self, proc, kind=None):
        with self.mu:
            self.procs.discard(proc)
            pid = getattr(proc, "pid", None)
            if pid is not None:
                self.children.discard(pid)
                if not self._group_alive(pid):
                    self.groups.discard(pid)
            if kind == "input":
                self.inputs.discard(proc)
            elif kind == "capture":
                self.captures.discard(proc)

    def _input_guard_locked(self):
        """Whether the agent may be driving the mouse or keyboard right now: while an input process runs (until it has
        ended, not until the core answered) and for INPUT_GUARD_S after. Call with self.mu held."""
        if self.input_busy > 0 or self.inputs:
            return True
        try:
            return self.input_ended is not None and self.clock() - self.input_ended < INPUT_GUARD_S
        except TypeError:
            return True

    def poll(self):
        now = self.clock()
        b = self.browser
        # While the person has the agent's browser (on_takeover) its tabs are theirs: it is never idle-closed under them.
        if b is not None and not self.browser_held and b.alive() and b.used_at and time.monotonic() - b.used_at > self.browser_idle_s:
            self._close_browser()
        self._retire_kept_shots(idle=True)   # its idle time is up here too, not only by its own clock
        if self.warm.want or self.warm.cost():
            self.warm.tick()
        # A desk no command used for desk_idle_s is stopped: an agent that crashed or restarted mid-task never ran its
        # own stop, and a desk left running would hold its share of the machine and its browser's sessions.
        for name in self.desks.running_names():
            if self._desk_held(name):   # the person has it: it is never idle-stopped under them
                self.desk_used[name] = now
            elif now - self.desk_used.get(name, now) > self.desk_idle_s:
                with self._desk_lifecycle_lock(name):
                    if now - self.desk_used.get(name, now) <= self.desk_idle_s:
                        continue
                    try:
                        self._stop_named_desk(name)
                    except Fault as error:
                        # A browser which has not yet exited must retain its writer. Retry this desk on the
                        # next sweep, but do not keep another idle desk alive or skip the rest of poll().
                        self.log("idle desk %s could not stop: %s", name, error.message)
                        continue
                    self.desk_used.pop(name, None)
                self.emit_event("desk_idle_stopped", desk=name, idle_s=self.desk_idle_s)
                self.log("desk %s stopped after %d s without a command", name, self.desk_idle_s)
            elif name not in self.desk_used:
                self.desk_used[name] = now
        expired, outlines = [], []
        with self.mu:
            for cid, (_, at, _) in list(self.pending.items()):
                if now >= at:
                    expired.append(cid)
                    del self.pending[cid]
                    prop = self.proposals.pop(cid, None)
                    if prop is not None:
                        outlines.append(prop)
            waiting, running = len(self.pending), self.running
            for pid in list(self.groups):
                if not self._group_alive(pid):
                    self.groups.discard(pid)
        self._reap_orphans()
        for prop in outlines:
            prop.take_down()
        for cid in expired:
            self._close_prompt(cid)
            self.emit_event("approval_done", id=cid, approved=False, reason="expired")
            self.fail(cid, "not_allowed", "nobody answered on the machine in time")
        # Sensors are what the core forwards to Bot: the machines page shows the level and what waits on the machine.
        streaming = self.stream is not None
        b = self.browser
        tabs = b.agent_tabs() if b is not None and hasattr(b, "agent_tabs") else 0
        return {"sensors": {"computer_level": self.effective_level(), "computer_waiting": waiting, "computer_running": running,
                            "computer_screen_stream": "live" if streaming else "off",
                            "computer_desks": len(self.desks.running_names()),
                            # Link's window shows who has the agent's browser and how many tabs (counts only).
                            "computer_browser_tabs": tabs, "computer_browser_held": self.browser_held}}

    # ---- paths -----------------------------------------------------------------------------------------------------
    def _node_control_dirs(self):
        """The Node's own config and state directories, as it passes them to the plugin in its environment."""
        return node_control_dirs(self.env)

    def _node_control_files(self):
        """The control files inside those directories, for the hard-link aliases a path check cannot see."""
        files = []
        for d in self._control_dirs:
            for name in CONTROL_FILES:
                files.append(os.path.join(d, name))
        return files

    def _root_inside(self, directory):
        return any(r == directory or r.startswith(directory.rstrip(os.sep) + os.sep) for r in self.roots)

    @staticmethod
    def _control_name(name):
        """A control file, or one of its own temporaries (`latch.json.tmp`)."""
        return any(name == f or name.startswith(f + ".") for f in CONTROL_FILES)

    def _is_control(self, real):
        """Whether a resolved path is one of the Node's control files or lives in its control directories. This holds
        at every level, full included. When a configured root is inside a control directory (the per-user --home
        layout, roots like <home>/work), the directory itself stays usable and only its control entries are off: the
        control files, their temporaries, and the state's plugins/venv/frames folders."""
        norm = os.path.normcase(real)
        for d in self._control_dirs:
            control = os.path.normcase(d)
            if norm == control:
                return True
            if not norm.startswith(control + os.sep):
                continue
            if not self._root_inside(d):
                return True
            parts = norm[len(control) + 1:].split(os.sep)
            if parts[0] in CONTROL_STATE_PARTS:
                return True
            if len(parts) == 1 and self._control_name(parts[0]):
                return True
        try:
            got = os.stat(real)
        except OSError:
            return False
        for path in self.control_files:
            try:
                control = os.stat(path)
            except OSError:
                continue
            if (got.st_dev, got.st_ino) == (control.st_dev, control.st_ino):
                return True
        return False

    def _inside(self, path):
        return any(path == r or path.startswith(r.rstrip(os.sep) + os.sep) for r in self.roots)

    def _files(self, level):
        """The folders this machine allows, and the handles they are reached through."""
        return Files(self.roots, self.root_forms, level, self._handles)

    def _control_guard(self, st, path):
        """The object the plugin is about to use is one of the Node's own control files or folders.

        The name may be a link or another name for the same bytes, so the object itself is compared, not the name.
        """
        for control in self.control_files:
            try:
                other = os.stat(control)
            except OSError:
                continue
            if (st.st_dev, st.st_ino) == (other.st_dev, other.st_ino):
                raise Fault("not_allowed", "%s is one of the Node's own control files" % path)
        for control in self._control_dirs:
            try:
                other = os.stat(control)
            except OSError:
                continue
            if (st.st_dev, st.st_ino) == (other.st_dev, other.st_ino):
                raise Fault("not_allowed", "%s is one of the Node's own control folders" % path)

    def _path(self, raw, level, create="no"):
        """The path a command names: inside the roots unless the level is full, never the Node's control files.

        On Linux the name is resolved through the folders' handles (openat2, or one component at a time where
        the kernel has no openat2), so what the plugin later uses is the object the handle points at and not
        the name that was checked. macOS and Windows keep the name checks they always had.
        """
        if not isinstance(raw, str) or not raw or len(raw) > MAX_ARG_LEN or "\x00" in raw:
            raise Fault("bad_value", "path is a non-empty string")
        path = os.path.expanduser(raw)
        if not os.path.isabs(path):
            raise Fault("bad_value", "path must be absolute")
        target = self._files(level).target(os.path.normpath(path), level, create=create, guard=self._control_guard)
        # The Node's own files are refused by the name the agent asked for and by the name it resolves to: on macOS
        # the folder the Node runs in is reached through a link, so only the resolved name says where it is.
        if self._is_control(target.requested) or self._is_control(target.path):
            raise Fault("not_allowed", "%s is one of the Node's own control files or folders" % target.path)
        target.check_now(create)
        return target

    # ---- commands --------------------------------------------------------------------------------------------------
    def handle(self, cmd):
        # Every command is an execution gate: the account must still be the one setup accepted.
        self._check_identity()
        if support.is_mobile(self.platform):
            raise Fault("unsupported", "a phone shows presence only: no command runs on it")
        v = cmd.value
        if not isinstance(v, dict):
            raise Fault("bad_value", "value must be an object")
        self._known_fields(cmd.kind, v)   # before the desk is looked up, the owner is asked or anything runs
        level = self.effective_level()
        if self._shared():
            self._shared_check(cmd.kind, v)
            if v.get("copilot") is True:
                raise Fault("not_allowed", "copilot needs a person at the machine to accept each step: a desk host for other people has none")
        if cmd.kind == "desk":
            return self._desk_op(cmd, v, level)
        if cmd.kind == "screen" and ("app" in v or "apps" in v):
            return self._attach_op(cmd, v)
        if cmd.kind == "input" and "app" in v:
            return self._attach_input(cmd, v, level)
        if cmd.kind == "screen_stream" and "app" in v:
            # Never the whole screen in place of one app (browser with app is an unknown field, refused above).
            raise Fault("unsupported", "%s for one app you have open is not here yet: its picture (screen with app) and its mouse and keyboard (input with app)" % cmd.kind)
        if cmd.kind == "browser" and v.get("action") in BROWSER_HANDOFF:
            return self._handoff_request(cmd, v, level)
        lent = self._lent_desktop(v) if cmd.kind in ("screen", "input", "browser") else None
        if lent is not None:
            return self._lent_desktop_cmd(cmd, v, level, lent)
        if cmd.kind == "screen_stream" and v.get("action") in ("take", "give"):
            return self._desk_takeover(v)
        desk_env = self._desk_env(v) if cmd.kind in ("screen", "screen_stream", "input", "browser") else None
        desk_name = v.get("desk") if desk_env else None
        if desk_name:
            self.desk_used[desk_name] = self.clock()
        page = bool(desk_name) and self.desks.kind(desk_name) == "browser"   # a browser desk: its page is its screen
        if cmd.kind == "screen" and page:
            width = _int(v.get("max_width"), "max_width", 320, 3840, 1280)
            return self._start_desk_still(cmd, desk_name, lambda: self._page_shot(desk_name, width, env=desk_env))
        if cmd.kind == "screen":
            tool = self._x11_tool() if desk_env else self._screen_tool()
            if not tool:
                raise Fault("unsupported", "no screen capture tool on this machine")
            if v.get("find") is not None:
                # Where a text is on the screen (automations step 1): its boxes in a screenshot's pixels, with that
                # screenshot's width and height, ready for input's x, y, width and height.
                query = self._find_query(v.get("find"))
                width = _int(v.get("max_width"), "max_width", 640, 3840, 2560)
                return self._start(cmd, lambda: self._find_on_screen(tool, width, query, env=desk_env))
            width = _int(v.get("max_width"), "max_width", 320, 3840, 1280)
            if desk_name:
                # A desk's picture says whether it is new and whether it shows anything (plan item 170).
                return self._start_desk_still(cmd, desk_name, lambda: self._screen(tool, width, env=desk_env))
            return self._start(cmd, lambda: self._screen(tool, width, env=desk_env))
        if cmd.kind == "screen_stream":
            return self._screen_stream(v, env=desk_env, desk=desk_name, page=page)
        if cmd.kind == "desk.stream":
            return self._desk_stream_op(cmd, v, level)
        if cmd.kind == "fs":
            op = v.get("op")
            if op == SEND_OP:
                run, summary = self._fs_send_op(v, level)
                return self._act(cmd, level, run, summary, threaded=False)
            if "to" in v:
                raise Fault("bad_value", "to is for op send only")
            if op in READ_OPS:
                return self._fs_read_op(op, v, level)
            if op not in WRITE_OPS:
                raise Fault("bad_value", "op is list, stat, read, write, mkdir or send")
            run, summary = self._fs_write_op(op, v, level)
            return self._act(cmd, level, run, summary, threaded=False)
        if cmd.kind == "probe":
            if not self.allow_probe:
                raise Fault("unsupported", "this machine does not allow probes")
            target, timeout = self._probe_target(v)
            return self._start(cmd, lambda: self._probe(target, timeout))
        if cmd.kind == "input":
            if not self.allow_input:
                raise Fault("unsupported", "this machine does not allow mouse and keyboard input")
            if page:
                tool = "page"
            else:
                tool = ("xdotool" if self.which("xdotool") else None) if desk_env else self._input_tool()
            if not tool:
                raise Fault("unsupported", "no input tool on this machine (xdotool on X11, cliclick on macOS)")
            copilot = self._copilot_wanted(v)
            # Every typing here is checked for a sign-in (plan 315), on a desk the person took over too: Bot stamps the
            # person's live-screen keys and an agent's commands alike (operator role owner), so no input is proven theirs.
            run, summary = self._input_op(tool, v, env=desk_env, desk=desk_name)   # every check, before any proposal
            if desk_name and (cmd.operator or {}).get("role") == "machine":
                # Bot holds an agent's input off a desk the person took over; another machine's grant comes through the
                # access relay, not Bot, so it is held here: refused now, and checked again once its approval came.
                epoch = self._desk_epoch(desk_name)
                self._desk_fence(desk_name, epoch)
                unfenced = run

                def run():
                    self._desk_fence(desk_name, epoch)
                    return unfenced()
            if copilot:
                return self._propose(cmd, level, self._input_plan(tool, v, desk_env, desk_name))
            return self._act(cmd, level, self._driving(run), summary, threaded=True)
        if cmd.kind == "browser":
            copilot = self._copilot_wanted(v)
            epoch = self.browser_epoch   # when the step was sent: a takeover after this refuses it (_browser_fence)
            run, summary, acting = self._browser_op(v, level, env=desk_env, desk=desk_name, epoch=epoch,
                                                    deadline=(cmd.deadline, self._deadline_clock()))
            action = v.get("action")
            if acting and action not in COPILOT_BROWSER and v.get("copilot") is True:
                raise Fault("bad_value", "copilot proposes the browser's %s steps; %s keeps its own approval"
                            % (", ".join(sorted(COPILOT_BROWSER)), action))
            if action == "blind_fill":
                if RANK[level] < RANK["ask"]:
                    raise Fault("not_allowed", "this machine allows observing only")
                # The Node has opened and checked the single-use encrypted Companion grant. At level ask this is the
                # owner's approval; observe-only and the Node's stop still refuse it.
                return self._act(cmd, "trusted", run, summary, threaded=True)
            if acting and copilot and action in COPILOT_BROWSER:
                return self._propose(cmd, level, self._browser_plan(v, run, desk_env, desk_name, epoch))
            if action == "routine" and getattr(run, "person_first", False) and RANK[level] >= RANK["ask"]:
                # A revision new on this machine, and a step that asks to be confirmed, are the person's at the machine,
                # at every level (ask, trusted and full).
                return self._act(cmd, "ask", run, summary, threaded=True)
            if acting:
                return self._act(cmd, level, run, summary, threaded=True)
            return self._start(cmd, run)
        if cmd.kind == "exec":
            if not self.allow_exec:
                raise Fault("unsupported", "this machine does not allow running programs")
            run, summary = self._exec_op(cmd, v, level)
            return self._act(cmd, level, run, summary, threaded=True)
        raise Fault("unsupported", "kind %s not supported" % cmd.kind)

    @staticmethod
    def _known_fields(kind, v):
        """Refuse a probe, fs, input, screen, browser, screen_stream, desk or desk.stream command that carries a field
        its kind does not read, naming the field (escaped, at most three). The field's name is checked only, never its
        value, so a refused secret (a blind fill's password sent to the wrong kind) is not repeated in the answer."""
        known = KNOWN_FIELDS.get(kind)
        if known is None:
            return
        unknown = sorted(str(k) for k in v if k not in known)
        if unknown:
            named = ", ".join(_plain(k)[:40] for k in unknown[:3]) + (" …" if len(unknown) > 3 else "")
            raise Fault("bad_value", "%s does not take %s: it takes %s" % (kind, named, ", ".join(sorted(known))))

    def _shared_check(self, kind, v):
        """On a desk host for other people: browser desks (started without a kept profile) and the commands that act on
        one; never the machine's own screen, browser, files, programs or network."""
        if kind == "desk":
            if v.get("action") == "start":
                want = v.get("kind", "desktop")
                if want == "desktop" and self._lends("desktop"):
                    if v.get("desk", "private") == "private":
                        raise Fault("bad_value", "a lent desktop is named desk-<name>")
                    missing = self.sandbox_desktop_factory().missing()
                    if missing:
                        raise Fault("unsupported", "this desk host lends desktops, but it lacks %s" % ", ".join(missing))
                elif want == "desktop" or (want == "browser" and not self._lends("browser")):
                    raise Fault("unsupported", "this desk host runs %s desks only (kind %s)" % ((self.desk_shared_kinds[0],) * 2))
            if v.get("action") == "start" and v.get("profile") is not None:
                raise Fault("unsupported", "this desk host keeps no browser profiles: a desk's sign-ins end with it")
            return
        if kind in SHARED_DESK_KINDS and v.get("desk", "main") != "main":
            return
        if kind in ("screen_stream", "desk.stream"):
            raise Fault("not_allowed", "this desk host shows a desk as pictures (screen), not live: its one stream is its operator's")
        raise Fault("not_allowed", "this machine is a desk host for other people: only its browser desks take commands")

    # ---- a desktop lent to other people (Node v0.65) -----------------------------------------------------------
    def _new_sandbox_desktop(self):
        # Desks names the desktop (its desk) before it starts: a cloud desk's goes out through its plan's bridge.
        d = SandboxDesktop(sandbox_argv=lambda: self._desktop_sandbox_argv(d.desk), apps=self._desktop_apps, which=self.which,
                           popen=self.popen, native=self._native_display())
        return d

    def _native_display(self):
        """The native desktop helper, where the sandbox sees it (under /usr, /bin or /opt): ov-desk, the Rust helper
        (Link v0.74; the race in docs/computer.md), else the Link's own binary (`openvibe-link desk-display`, v0.67).
        Both take `desk-display WIDTH HEIGHT APPS` and speak the same pipe. None: the Python helper runs."""
        for exe in (self.env.get("OPENVIBE_DESK_EXE") or self.which("ov-desk"),
                    self.env.get("OPENVIBE_LINK_EXE") or self.which("openvibe-link")):
            if not exe:
                continue
            real = os.path.realpath(exe)
            if real.startswith(("/usr/", "/bin/", "/opt/")):
                return real
        return None

    def _browser_relay(self):
        """ov-desk's browser relay (Link v0.77), where the sandbox sees it (under /usr, /bin or /opt) and it answers
        `browser --check` (an older ov-desk has no browser): the browser's pipe goes through it and a desk's frames are
        taken there, in Rust. OPENVIBE_BROWSER_RELAY=0 turns it off. None: the plugin keeps the pipe itself."""
        if self.env.get("OPENVIBE_BROWSER_RELAY") == "0":
            return None
        if getattr(self, "_relay_checked", False):
            return self._relay
        self._relay_checked, self._relay = True, None
        exe = self.env.get("OPENVIBE_DESK_EXE") or self.which("ov-desk")
        if exe:
            real = os.path.realpath(exe)
            if real.startswith(("/usr/", "/bin/", "/opt/")) and os.path.basename(real).startswith("ov-desk"):
                try:
                    out = subprocess.run([real, "browser", "--check"], capture_output=True, text=True, timeout=5)
                    if out.returncode == 0 and out.stdout.strip() == "ok":
                        self._relay = real
                except (OSError, subprocess.SubprocessError):
                    pass
        return self._relay

    def _lent_desktop(self, v):
        """The lent desktop a command names on a desk host for other people, else None."""
        if not self._shared():
            return None
        name = v.get("desk", "main")
        if name == "main":
            return None
        d = self.desks.get(Desks.check(name))
        return d if getattr(d, "sandboxed", False) else None

    def _lent_desktop_cmd(self, cmd, v, level, lent):
        """screen and input on a lent desktop, through its helper inside the sandbox; nothing else reaches it."""
        name = v["desk"]
        self.desk_used[name] = self.clock()
        if cmd.kind == "screen":
            width = _int(v.get("max_width"), "max_width", 320, 3840, 1280)
            return self._start_desk_still(cmd, name, lambda: self._lent_shot(lent, width))
        if cmd.kind == "input":
            if not self.allow_input:
                raise Fault("unsupported", "this machine does not allow mouse and keyboard input")
            run, summary = self._input_op("xdotool", v, desk=name, lent=lent)
            return self._act(cmd, level, self._driving(run), summary, threaded=True)
        raise Fault("unsupported", "a lent desktop is used with its screen, mouse and keyboard: its browser is a window on it")

    def _lent_shot(self, lent, max_width):
        self._check_identity()
        got = lent.shot(max_width, SCREEN_MAX_BYTES)
        if got[0] == "jpeg":   # made at size in the desk by the Go helper: nothing to re-encode here
            _, pic, w, h = got
            return {"format": "jpeg", "width": w, "height": h, "content_b64": base64.b64encode(pic).decode("ascii")}
        data = got[1]
        fd, out = tempfile.mkstemp(prefix="openvibe-screen-", suffix=".png")
        try:
            with os.fdopen(fd, "wb") as f:
                f.write(data)
            return self._encode(out, max_width)
        finally:
            if os.path.exists(out):
                os.unlink(out)

    def _desktop_sandbox_argv(self, desk=None):
        """The `openvibe-link desk-sandbox … --` a lent desktop runs under: the desktop's own limits, the browser's install
        directory and the fonts' configuration read-only, the public internet only (desk_egress). A cloud desk (Run's
        desk-s…) gets no --egress public: its plan's bridge (--link-egress-desk) is all its programs reach, and its
        browser app is told of it (--link-egress-app browser), as a cloud browser desk's browser is."""
        node = self.env.get("OPENVIBE_LINK_EXE") or self.which("openvibe-link")
        if not node:
            raise Fault("unsupported", "openvibe-link was not found to sandbox the desktop (the Node sets OPENVIBE_LINK_EXE)")
        binds = []
        browser = self._desktop_browser()
        if browser and browser.startswith(("/opt/", "/usr/local/")):
            binds.append(os.path.dirname(browser))
        native = self._native_display()
        if native and native.startswith("/opt/") and os.path.dirname(native) not in binds:
            binds.append(os.path.dirname(native))   # the Go helper, read-only
        if os.path.isdir("/etc/fonts"):
            binds.append("/etc/fonts")
        lim = self.desktop_limits
        argv = [node, "desk-sandbox", "--memory-mb", str(lim["memory_mb"]), "--cpu-millis", str(lim["cpu_millis"]),
                "--disk-mb", str(lim["disk_mb"]), "--pids", str(lim["pids"]), "--ptys"]   # its terminal needs ptys of its own
        if self.desk_egress == "public" and self._shared() and is_cloud_desk(desk):
            argv += ["--link-egress-desk", desk, "--link-egress-app", "browser"]
        elif self.desk_egress == "public":
            argv += ["--egress", "public"]
        for b in binds:
            argv += ["--bind", b]
        for kv in SANDBOX_ENV:
            argv += ["--setenv", kv]
        return argv + ["--"]

    def _desktop_browser(self):
        """The browser a lent desktop opens, by its real path, or None (none, a snap, or outside /usr and /opt)."""
        binary = self._browser_binary()
        if not binary or binary.startswith("/snap/"):
            return None
        real = os.path.realpath(binary)
        if os.path.basename(real) == "snap" or not real.startswith(("/usr/", "/opt/")):
            return None
        return real

    def _desktop_apps(self, width, height):
        """What a lent desktop opens on its display, in order: its window manager, its ground, a browser and a terminal,
        in OpenVibe's look (desk_look)."""
        probe = self.sandbox_desktop_factory()
        apps = []
        wm = probe.window_manager()
        if wm:
            apps.append(["wm", desk_look.wm_argv(os.path.realpath(self.which(wm)))])
        ground = desk_look.ground_app(_under_usr(self.which("display")))
        if ground:
            apps.append(ground)
        # The browser across the top, the terminal along the bottom: both in view at the start (on ov-node-01 the
        # terminal opened behind the browser, 11-14), meeting without a gap. --test-type drops the bar that warns of
        # --no-sandbox: the desk's own sandbox stands in for Chrome's.
        top = desk_look.terminal_top(height)
        browser = self._desktop_browser()
        if browser:
            apps.append(["browser", desk_look.browser_argv([browser] + self._browser_args() + [
                "--test-type", "--user-data-dir=" + SANDBOX_PROFILE, "--no-first-run", "--no-default-browser-check",
                "--disable-background-networking", "--disable-sync", "--disable-component-update", "--password-store=basic",
                "--window-position=0,0", "--window-size=%d,%d" % (width, top)], SANDBOX_HOME)])
        term = probe.terminal()
        if term:
            # A shell of its own: the sandbox's user logs in to nothing (its passwd shell is nologin, which ends the
            # terminal at once).
            shell = "/bin/bash" if os.path.exists("/bin/bash") else "/bin/sh"
            apps.append(["terminal", desk_look.terminal_argv(term, width, height, top) + ["-e"] + desk_look.shell_argv(shell)])
        return apps

    def _sandbox_argv(self, binary):
        """The `openvibe-link desk-sandbox … --` a desk's browser runs under on a desk host for other people, else None."""
        if not self._shared():
            return None
        node = self.env.get("OPENVIBE_LINK_EXE") or self.which("openvibe-link")
        if not node:
            raise Fault("unsupported", "openvibe-link was not found to sandbox the desk (the Node sets OPENVIBE_LINK_EXE)")
        real = os.path.realpath(binary)
        binds = []
        if binary.startswith("/snap/") or os.path.basename(real) == "snap":
            raise Fault("unsupported", "a sandboxed desk's browser cannot be a snap: install Google Chrome's .deb (or Chromium from a .deb)")
        if real.startswith(("/opt/", "/usr/local/")):
            binds.append(os.path.dirname(real))   # the install directory, read-only; the rest of /usr is the system's
        elif not real.startswith("/usr/"):
            raise Fault("unsupported", "a sandboxed desk's browser is installed under /usr, /opt or /usr/local (%s is not: "
                                       "a snap cannot run there)" % real)
        if os.path.isdir("/etc/fonts"):
            binds.append("/etc/fonts")
        lim = self.desk_limits
        argv = [node, "desk-sandbox", "--memory-mb", str(lim["memory_mb"]), "--cpu-millis", str(lim["cpu_millis"]),
                "--disk-mb", str(lim["disk_mb"]), "--pids", str(lim["pids"])]
        if self.desk_egress == "public":
            argv += ["--egress", "public"]
        for b in binds:
            argv += ["--bind", b]
        for kv in SANDBOX_ENV:
            argv += ["--setenv", kv]
        return argv + ["--"]

    def _headless_binary(self, binary, headless):
        """The browser a headless start runs: chrome-headless-shell where it is installed (lighter and quicker, Link
        v0.69), unless browser_path names the browser or browser_headless_shell is off; else binary."""
        if not headless or self.browser_path or self.headless_shell == "off":
            return binary
        shell = find_headless_shell(self.which, None if self.headless_shell == "auto" else self.headless_shell)
        return shell or binary

    def _new_browser(self, binary, profile, headless, env=None):
        binary = self._headless_binary(binary, headless)
        sandbox = self._sandbox_argv(binary)
        if sandbox:
            binary = os.path.realpath(binary)   # the sandbox shows the install directory, not the links that lead to it
        return Browser(binary, profile, headless, env=env, extra_args=self._browser_args(), sandbox=sandbox,
                       relay=self._browser_relay())

    # ---- the private desk --------------------------------------------------------------------------------------------
    def _desk_env(self, v):
        """None for the owner's own screen (desk main, the default); a desk's environment for private or desk-<name>."""
        where = v.get("desk", "main")
        if where == "main":
            return None
        Desks.check(where)
        if not self.allow_desk:
            raise Fault("unsupported", "this machine does not allow a private desk (allow_desk is off)")
        return self.desks.env(where)

    def _desk_op(self, cmd, v, level):
        action = v.get("action")
        name = v.get("desk", "private")
        if action == "list":
            return self.desks.list()
        Desks.check(name)
        if action == "status":
            st = self.desks.status(name)
            return dict(st, held=True) if self._desk_held(name) else st
        if action not in ("start", "stop"):
            raise Fault("bad_value", "action is start, stop, status or list")
        self.desk_used[name] = self.clock()
        if not self.allow_desk:
            raise Fault("unsupported", "this machine does not offer desks (allow_desk is off)")
        what = "a private desk" if name == "private" else "desk %s" % name
        if action == "start":
            kind = v.get("kind", "desktop")
            if kind not in ("desktop", "browser"):
                raise Fault("bad_value", "kind is desktop or browser")
            kinds = self._desk_kinds()
            if kind not in kinds:
                if kind == "browser":
                    raise Fault("unsupported", "a browser desk needs Chromium, Chrome, Edge or Brave on this machine")
                raise Fault("unsupported", "a whole desk needs Linux with Xvfb%s" % (": this machine runs browser desks (kind browser)" if kinds else ""))
            width = _int(v.get("width"), "width", 640, 3840, 1280)
            height = _int(v.get("height"), "height", 480, 2160, 800)
            profile = v.get("profile")
            if profile is not None and (not isinstance(profile, str) or not PROFILE_NAME.match(profile)):
                raise Fault("bad_value", "profile is a name: lower-case letters, digits and dashes, at most 24 characters")
            if profile is not None and name == "private":
                raise Fault("bad_value", "the private desk keeps its own profile: name a desk desk-<name> to start one from a kept profile")
            if profile is not None and not self._kept_profiles_supported():
                raise Fault("unsupported", "kept profiles require a direct browser pipe (Linux or macOS)")
            if kind == "browser":
                what = "a browser desk" if name == "private" else "browser desk %s" % name

            def start():
                self._check_identity()
                with self._desk_lifecycle_lock(name):
                    # A running desk must never be rebound to a different kept profile.
                    now = self.desks.status(name)
                    active = now.get("running")
                    # A running desk is handed back only at the size asked for: a different screen would put every
                    # click in the wrong place. Asking for no size takes the desk as it runs.
                    if active and any(v.get(k) is not None and now.get(k) != size for k, size in (("width", width), ("height", height))):
                        raise Fault("not_ready", "%s already runs at %sx%s: stop it first to start it at another size"
                                    % (what, now.get("width"), now.get("height")))
                    old = self.desk_profiles.get(name)
                    if getattr(self.desk_browsers.get(name), "retired", False):
                        raise Fault("not_ready", "stop this desk again before restarting its browser")
                    if (active or old) and profile is not None and profile != old:
                        raise Fault("not_ready", "stop this desk before changing its kept profile")
                    with self.mu:
                        if self._generation_changed():
                            raise self._fenced(before="the desk started")
                        claim = (name, self.generation)
                        if profile and self.profile_writers.get(profile, claim) != claim:
                            raise Fault("not_ready", "the kept profile already has a writer; stop that desk first")
                        new_claim = bool(profile and profile not in self.profile_writers)
                        if new_claim:
                            self.profile_writers[profile] = claim
                    # A browser desk on a desk host takes a warm browser when one is ready: it is this desk's alone.
                    # Never one whose start differs from what this desk's own would be (_warm_fits: a cloud desk takes
                    # only one started for a cloud desk, its bridge bound at its first command), nor for a kept profile.
                    warm = (self._take_warm(name) if not active and kind == "browser" and self._shared() and not profile
                            else None)
                    try:
                        st = self.desks.start(name, width, height, kind)
                        if not active:
                            # A new run of the desk (also after one that ended on its own): a new count, above the old numbers.
                            self.desk_frames.forget(name)
                        with self.mu:
                            if self._generation_changed():
                                self.desks.stop(name)
                                raise self._fenced(before="the desk started")
                            if new_claim:
                                self.desk_profiles[name] = profile
                                self.desk_restored.discard(name)
                        if warm is not None:
                            warm, taken = None, warm
                            self._adopt_warm(name, taken, width, height, claim[1])
                        return dict(st, profile=profile) if profile else st
                    except BaseException:
                        if warm is not None:
                            self.warm._end([warm[0]])   # never kept for another desk; one that will not end is logged
                        if new_claim:
                            self._release_writer(profile, name)
                        raise
            return self._act(cmd, level, start,
                             "start %s (%d×%d) where your agent works without touching your screen%s"
                             % (what, width, height, ", in your kept browser profile %s" % profile if profile else ""),
                             threaded=True)

        # Never close a desk the person is using, nor one they took over after this stop was sent (it may wait for an
        # approval meanwhile); the kill switch still does.
        epoch = self._desk_epoch(name)
        self._desk_fence(name, epoch)

        def stop():
            self._check_identity()
            self._desk_fence(name, epoch)
            with self._desk_lifecycle_lock(name):
                return self._stop_named_desk(name)
        return self._act(cmd, level, stop, "stop %s (and close what runs on it)" % what, threaded=False)

    def _desk_takeover(self, v):
        """screen_stream take/give: the person takes over the desk their live screen shows now, or gives it back. Only
        the owner's live screen sends screen_stream (Bot: not a command kind an operator, agent or service may send)."""
        action, name = v.get("action"), v.get("desk", "main")
        if name == "main":
            raise Fault("bad_value", "take and give name the desk the live screen shows (private or desk-<name>)")
        Desks.check(name)
        if action == "give":
            with self.mu:
                was = self.desks_held.pop(name, None) is not None
            if was:
                self.log("the person gave desk %s back", name)
            return {"held": False, "desk": name, "given": was}
        with self.mu:   # the live screen is looked at under the lock a grant's start or stop ends it under
            stream = self.stream
            if stream is None or stream.get("desk") != name or stream["stop"].is_set():
                raise Fault("not_ready", "show this desk's live screen first: a desk is taken over from its live screen")
            if self.desks_held.get(name) != stream["sid"]:
                self.desk_epochs[name] = self.desk_epochs.get(name, 0) + 1
            self.desks_held[name] = stream["sid"]
        self.desk_used[name] = self.clock()
        self.log("the person took over desk %s from its live screen", name)
        return {"held": True, "desk": name}

    def _desk_held(self, name):
        """True while the person has this desk: they took it over and that live screen still runs."""
        with self.mu:
            sid = self.desks_held.get(name)
            if sid is None:
                return False
            stream = self.stream
            if stream is not None and stream.get("sid") == sid and not stream["stop"].is_set():
                return True
            self.desks_held.pop(name, None)   # its live screen ended: the desk is the agent's again
            return False

    def _desk_epoch(self, name):
        with self.mu:
            return self.desk_epochs.get(name, 0)

    def _desk_fence(self, name, epoch):
        """Refuse an agent's step on a desk the person has, or one sent (epoch) before they took it over."""
        if self._desk_held(name):
            raise Fault("not_ready", "the person took over this desk from its live screen: wait until they give it back")
        if epoch is not None and epoch != self._desk_epoch(name):
            raise Fault("not_ready", "the person took over this desk after this step was sent: send it again")

    def _desk_lifecycle_lock(self, desk):
        with self.mu:
            return self.desk_lifecycle_locks.setdefault(desk, threading.RLock())

    def _release_writer(self, profile, desk):
        with self.mu:
            claim = self.profile_writers.get(profile)
            if claim and claim[0] == desk:
                del self.profile_writers[profile]

    def _stop_named_desk(self, name):
        # Same-desk start/stop is serialized. Keep the writer claimed through promotion and teardown.
        profile = self.desk_profiles.get(name)
        self._stop_desk_stream("desk stopped", desk=name)
        # Its page capture may be waiting on this very desk lock. Signal it, never join it here.
        self._end_stream("desk stopped", desk=name, join=False)
        saved = self._end_desk_browser(name)
        self._end_desk_programs(name)
        out = self.desks.stop(name)
        self.desk_frames.forget(name)
        self.desk_profiles.pop(name, None)
        self._release_writer(profile, name)
        return dict(out, profile_saved=saved) if saved is not None else out

    def _check_desk_instance(self, desk, previous_env):
        # Desks gives each live instance its own private TMPDIR and drops it when that instance is stopped.
        # A command already prepared for a reused desk name cannot attach to its replacement.
        if previous_env and previous_env.get("TMPDIR") is not None:
            current = self.desks.env(desk)
            if any(current.get(key) != previous_env.get(key) for key in ("TMPDIR", "XDG_RUNTIME_DIR")):
                raise Fault("not_ready", "this desk was stopped or replaced")

    def _desk_browser(self, desk, binary=None, env=None, origins=None, fence=None, start=True):
        """The agent's browser on a desk, started on first use: shown on a whole desk's display, headless on a browser
        desk (its window the desk's size: its page is the desk's screen). Its own profile, downloads and temp folder.
        fence: an agent's step checks again here, after waiting for the desk, before it starts or replaces a browser
        the person may have taken over meanwhile. start=False (a guide): only the browser already open for this task;
        none, a dead one or one for other origins is refused (not_ready), never started or replaced."""
        with self._desk_lifecycle_lock(desk), self.browser_mu:
            if fence is not None:
                fence()
            with self.mu:
                generation = self.generation
                if self.runtime is not None and self.runtime.estopped:
                    raise Fault("local_stop", "stopped on the machine before the browser started")
                if self._generation_changed():
                    raise self._fenced(before="the browser started")
            if not self.desks.status(desk).get("running"):
                raise Fault("not_ready", "start the desk first")
            self._check_desk_instance(desk, env)
            b = self.desk_browsers.get(desk)
            if getattr(b, "retired", False):
                raise Fault("not_ready", "stop this desk again before restarting its browser")
            if b is not None and b.alive() and (origins is None or b.allowed_origins == tuple(origins)):
                self._set_downloads(b, desk)
                return b
            if not start:
                raise Fault("not_ready", NO_PAGE_OPEN)
            # A dead or differently scoped browser may still be held by an earlier action or capture.
            if b is not None:
                self._close_desk_browser(desk)
            binary = binary or self._browser_binary()
            if not binary:
                raise Fault("unsupported", "no browser on this machine (Chromium, Chrome, Edge or Brave), or this machine does not allow it")
            env = env or self.desks.env(desk)
            page = self.desks.kind(desk) == "browser"
            if self._shared():   # its profile and downloads inside its sandbox, gone with the desk
                b = self.browser_factory(binary, SANDBOX_PROFILE, page, env=env)
                b.download_dir = SANDBOX_DOWNLOADS
                b.allow_downloads = False   # a desk host runs trusted or observe, never full
            else:
                profile = self._desk_profile_dir(desk)
                self._restore_profile(desk)
                b = self.browser_factory(binary, profile, page, env=env)
                # The optional relay can exit as its pipe closes before it has joined Chrome.
                # A kept writer must own an actual Chromium process handle, not the relay's.
                if desk in self.desk_profiles and isinstance(b, Browser):
                    b.relay = None
                kept = self._take_session_cookies(desk)
                if kept:
                    b.after_start = lambda: self._put_cookies(desk, b, kept)
                b.download_dir = self._desk_downloads(desk)
                b.allow_downloads = self.effective_level() == "full" and b.download_dir is not None
            self._set_task_origins(b, origins)
            with self.mu:
                stopped = None
                if generation != self.generation:
                    stopped = self._fenced(generation)
                elif self._generation_changed():
                    stopped = self._fenced()
                if stopped is None:
                    self.desk_browsers[desk] = b
            if stopped is not None:
                self._retire_browser(b)
                raise stopped
            if page:
                st = self.desks.status(desk)
                b.window = b.page_size = (st.get("width") or 1280, st.get("height") or 800)
                hook = getattr(b, "after_start", None)

                def started(b=b, hook=hook):
                    self.log("desk %s: its browser started in %.1f s (cold)", desk, getattr(b, "start_s", None) or 0.0)
                    if hook:
                        hook()
                b.after_start = started
            return b

    # ---- warm browsers on a desk host (warm.py) ----------------------------------------------------------------------
    def _take_warm(self, desk):
        """A ready warm browser that fits desk `desk` (_warm_fits), as warm.take answers, or None."""
        return self.warm.take(lambda b: self._warm_fits(desk, b))

    def _warm_fits(self, desk, browser):
        """Whether warm `browser` was started as desk `desk`'s own would be; a subclass that starts some desks' browsers
        differently (link_egress.LinkComputer: cloud desks) says no to one started otherwise."""
        return True

    def _warm_wanted(self, browser):
        """Whether a ready warm browser is still started as the next one would be (else it ends, warm.py's tick)."""
        return True

    def _warm_egress(self, browser):
        """A warm browser's egress, set before it is spawned: the default one here (link_egress.LinkComputer: a cloud
        desk's bridge, bound later)."""

    def _start_warm(self, made=None):
        """One browser desk's browser, started ahead: its own sandbox, a fresh profile in it, the default size and egress.
        made(browser), before it waits for the start: a give-way or stop meanwhile ends it at once (warm.py)."""
        binary = self._browser_binary()
        if not binary:
            raise Fault("unsupported", "no browser on this machine")
        b = self.browser_factory(binary, SANDBOX_PROFILE, True, env=dict(self.env))
        b.download_dir, b.allow_downloads = SANDBOX_DOWNLOADS, False
        b.window = b.page_size = (1280, 800)
        self._warm_egress(b)
        if made is not None:
            made(b)
        try:
            b.page()
        except BaseException:
            self._retire_browser(b)   # half started: its sandbox ends with it
            raise
        return b

    def _warm_stamp(self):
        """The browser as installed now: a warm one started from another (an update) is renewed."""
        binary = self._browser_binary()
        if not binary:
            return None
        real = os.path.realpath(self._headless_binary(binary, True))
        try:
            return real, os.stat(real).st_mtime_ns
        except OSError:
            return real, None

    def _warm_possible(self):
        """A warm browser is for a desk host with desk_isolation sandbox, and that is Linux only (namespaces, cgroup v2):
        on Windows and macOS nothing warm ever starts, whatever else is set."""
        return self.platform.startswith("linux") and self._shared()

    def _warm_room(self, meminfo="/proc/meminfo"):
        """Whether one more warm browser may start now: a Linux desk host, no stop latched, memory for a desk and the
        machine's spare, and room under max_desks with every running desk and warm browser (this one too) counted."""
        if not self._warm_possible():
            return False
        if self.runtime is not None and self.runtime.estopped:
            return False
        free = mem_available_mb(meminfo)
        if free is not None and free < self.desk_limits["memory_mb"] + SPARE_MB:
            return False
        return self.desks.used() + self.warm.cost() <= 2 * self.desks.max_desks

    def _adopt_warm(self, name, warm, width, height, generation):
        """Make a taken warm browser desk `name`'s, at the size asked for; a stop since, or one that fails to resize,
        ends it, and the desk's first command starts its own. One that is not handed to the desk is ended through the
        pool (warm.py), never raising: one whose end cannot be confirmed stays there, counted, for the next stop."""
        b, took = warm
        t0 = time.monotonic()
        try:
            resize = getattr(b, "resize", None)
            if resize is not None:
                resize(width, height)
            else:
                b.window = b.page_size = (width, height)
        except BrowserError as e:
            self.log("desk %s: the warm browser could not be resized (%s): it starts its own", name, e.message)
            self.warm._end([b])
            return
        except BaseException:
            self.warm._end([b])
            raise
        with self.mu:
            fresh = generation == self.generation and name not in self.desk_browsers
            if fresh:
                self.desk_browsers[name] = b
        if not fresh:
            self.warm._end([b])
            return
        self.log("desk %s: its browser was ready in %.1f s (warm; its own start took %.1f s)", name,
                 time.monotonic() - t0, took)

    def _set_downloads(self, browser, desk=None):
        """Keep a running browser's download policy with the level: deny as soon as it is not full, and deny a desk
        whose downloads folder did not resolve inside the roots."""
        want = self.effective_level() == "full" and (desk is None or getattr(browser, "download_dir", None) is not None)
        if getattr(browser, "allow_downloads", None) != want:
            browser.allow_downloads = want
            if browser.alive() and hasattr(browser, "_apply_download_policy"):
                browser._apply_download_policy()

    def _desk_downloads(self, desk):
        """A desk's downloads folder, resolved: only when it is inside the roots (a symlink out of them is not used).
        None: the browser keeps its downloads denied."""
        path = self.desks.dir(desk, "downloads")
        if not path:
            return None
        real = os.path.realpath(path)
        return real if self._inside(real) else None

    def _desk_lock(self, desk):
        with self.browser_mu:
            return self.browser_locks.setdefault(desk, threading.Lock())

    def _on_page(self, desk, act, env=None):
        """act(browser) on a browser desk's page, one action at a time on that desk; a browser error is a fault."""
        b = self._desk_browser(desk, env=env)
        try:
            with self._desk_lock(desk), self._browser_command(b):
                b.page()
                return self._tab_receipt(b, self._browser_result(b, act(b)))
        except BrowserError as e:
            raise Fault(e.code, e.message)

    def _page_shot(self, desk, width, env=None):
        """A picture of a browser desk's page (not under its action lock: a look never waits for a click)."""
        b = self._desk_browser(desk, env=env)
        try:
            b.page()
            return self._browser_result(b, b.screenshot(width))
        except BrowserError as e:
            raise Fault(e.code, e.message)

    def _desk_profile_dir(self, desk):
        return self.browser_profile + ("-desk" if desk == "private" else "-" + desk)

    def _kept_profile_dir(self, profile):
        return self.browser_profile + "-kept-" + profile

    def _profile_lock(self, profile):
        with self.mu:
            return self.profile_locks.setdefault(profile, threading.Lock())

    def _restore_profile(self, desk):
        """Before a desk's browser first starts in this run of the desk: its profile is a fresh copy of the kept one."""
        profile = self.desk_profiles.get(desk)
        if not profile or desk in self.desk_restored:
            return
        self.desk_restored.add(desk)
        own, kept = self._desk_profile_dir(desk), self._kept_profile_dir(profile)
        shutil.rmtree(own, ignore_errors=True)
        with self._profile_lock(profile):
            if os.path.isdir(kept):
                shutil.copytree(kept, own, symlinks=True, ignore=PROFILE_SKIP)
                os.chmod(own, 0o700)

    def _take_session_cookies(self, desk):
        """The session cookies a desk's kept profile brought (read once, then the file goes: it is written again on save)."""
        if desk not in self.desk_profiles:
            return None
        path = os.path.join(self._desk_profile_dir(desk), SESSION_COOKIES)
        try:
            with open(path) as f:
                cookies = json.load(f)
        except (OSError, ValueError):
            return None
        finally:
            try:
                os.unlink(path)
            except OSError:
                pass
        return cookies if isinstance(cookies, list) else None

    def _put_cookies(self, desk, b, cookies):
        try:
            b.restore_cookies(cookies)
        except BrowserError as e:
            self.log("desk %s: its kept session cookies did not go back in: %s", desk, e.message)

    def _end_desk_browser(self, desk):
        """Close a desk's browser so it writes everything down, save its profile back when it started from a kept one
        (one writable desk per kept profile), and remove the desk's own copy. → True when saved, False when not (too large or
        a failed copy), None for a desk without a kept profile."""
        # Keep it discoverable for the emergency stop during a graceful cookie flush.
        b = self.desk_browsers.get(desk)
        profile = self.desk_profiles.get(desk)
        if b is not None and profile and b.alive():
            # Chrome drops cookies that end with the browser when it quits, and a sign-in is often one: keep them.
            try:
                cookies = b.session_cookies()
                path = os.path.join(self._desk_profile_dir(desk), SESSION_COOKIES)
                fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
                with os.fdopen(fd, "w") as f:
                    json.dump(cookies, f)
            except (BrowserError, OSError) as e:
                self.log("desk %s: its session cookies were not kept: %s", desk, getattr(e, "message", e))
        if b is not None:
            self._close_desk_browser(desk, graceful=True)
        used = desk in self.desk_restored
        self.desk_restored.discard(desk)
        if not profile:
            return None
        own, kept = self._desk_profile_dir(desk), self._kept_profile_dir(profile)
        try:
            if not used or not os.path.isdir(own):
                return False
            size = _tree_size(own, PROFILE_SKIP)
            if size > self.desk_profile_max_mb * 1024 * 1024:
                self.emit_event("desk_profile_too_big", desk=desk, profile=profile, mb=size // (1024 * 1024))
                return False
            with self._profile_lock(profile):
                new, old = kept + ".new", kept + ".old"
                shutil.rmtree(new, ignore_errors=True)
                shutil.rmtree(old, ignore_errors=True)
                shutil.copytree(own, new, symlinks=True, ignore=PROFILE_SKIP)
                os.chmod(new, 0o700)
                with self.mu:
                    current = self.profile_writers.get(profile) == (desk, self.generation)
                    if current:
                        if os.path.isdir(kept):
                            os.rename(kept, old)
                        os.rename(new, kept)
                if not current:
                    shutil.rmtree(new, ignore_errors=True)
                    return False
                shutil.rmtree(old, ignore_errors=True)
            return True
        except OSError as e:
            self.log("desk %s: its profile %s was not saved: %s", desk, profile, e)
            return False
        finally:
            shutil.rmtree(own, ignore_errors=True)   # a copy for one run of the desk
            self._drop_empty_desk_dir(desk)

    def _drop_empty_desk_dir(self, desk):
        """A desk for one task leaves no empty folders behind (its downloads folder, then its own); a download stays."""
        if not self.desks.base_dir:
            return
        base = os.path.join(self.desks.base_dir, desk)
        for path in (os.path.join(base, "downloads"), base):
            try:
                os.rmdir(path)   # only when empty
            except OSError:
                return

    def _drop_desk_profiles(self):
        """The kill switch: nothing is saved, and the desks' own copies go."""
        with self.mu:
            claims = list(self.profile_writers.items())
        for profile, (desk, gen) in claims:
            with self._desk_lifecycle_lock(desk):
                with self.mu:
                    if (self.profile_writers.get(profile) != (desk, gen) or gen == self.generation
                            or desk in self.desk_browsers):
                        continue  # shutdown without confirmed browser exit keeps this profile quarantined
                    self.profile_writers.pop(profile, None)
                self.desk_profiles.pop(desk, None)
                self.desk_restored.discard(desk)
                shutil.rmtree(self._desk_profile_dir(desk), ignore_errors=True)

    @staticmethod
    @contextlib.contextmanager
    def _browser_command(b, tab=None):
        """One command on that browser: bound to the tab it names (Browser.begin_command), and let go when it ends, answered
        or failed. A browser that cannot name its tabs refuses a command that names one."""
        begin, end = getattr(b, "begin_command", None), getattr(b, "end_command", None)
        if begin is None:
            if tab is not None:
                raise Fault("unsupported", "this browser cannot name its tabs")
            yield
            return
        try:
            begin(tab)
            yield
        finally:
            end()

    @staticmethod
    def _tab_receipt(b, out, action=None, timeout_s=None):
        """Name on a browser answer the tab it acted on or read (`tab`, with what happened to that window's focus) and the
        tab whose page the answer shows (`front`): see Browser.tab_receipt. Not on saved sign-ins, which belong to the
        profile. timeout_s bounds the focus reading (a routine answers before its deadline)."""
        receipt = getattr(b, "tab_receipt", None)
        if isinstance(out, dict) and receipt is not None and not (action or "").startswith("profile_"):
            tabs = receipt() if timeout_s is None else receipt(timeout_s=timeout_s)
            if tabs:
                out["tab"], out["front"] = tabs.get("tab"), tabs.get("front")
        return out

    @staticmethod
    def _browser_result(b, value):
        # A receipt or picture already fetched by Chrome can still be in local post-processing.
        if getattr(b, "retired", False):
            raise Fault("not_ready", "this browser was stopped")
        return value

    @staticmethod
    def _retire_browser(b, graceful=False):
        retire = getattr(b, "retire", None)
        try:
            if retire is not None:
                return retire(graceful=graceful)
            # Injected test browsers may only implement the original close interface.
            return b.close(graceful=True) if graceful else b.close()
        except BrowserError as error:
            raise Fault(error.code, error.message) from error

    def _close_desk_browser(self, name, graceful=False):
        b = self.desk_browsers.get(name)
        if b is not None:
            # Both browser.close and origin replacement go through here. Stop only the cast bound to
            # this browser; a desktop display capture or another desk is not being retired.
            self._stop_desk_stream("browser closed", desk=name, browser=b)
            self._retire_browser(b, graceful=graceful)
            with self.mu:
                if self.desk_browsers.get(name) is b:
                    self.desk_browsers.pop(name, None)

    def _close_desk_browsers(self):
        errors = []
        for name in list(self.desk_browsers):
            try:
                self._close_desk_browser(name)
            except Fault as error:
                errors.append("%s: %s" % (name, error.message))
        return errors

    def _x11_tool(self):
        """An X11 capture tool for the private desk (it is always X11, whatever the owner's session is)."""
        if self.which("import"):
            return ("import", lambda out: ["import", "-window", "root", out])
        if self.which("scrot"):
            return ("scrot", lambda out: ["scrot", "-o", out])
        return None

    def _refuse_below_ask(self, level):
        """An acting command at observe (the owner's level, or a stop): refused, whatever the command asks for."""
        if RANK[level] < RANK["ask"]:
            stopped = self.runtime is not None and self.runtime.estopped
            raise Fault("local_stop" if stopped else "not_allowed",
                        "stopped on the machine: observe only" if stopped else
                        "this machine allows observing only (its owner sets the level on the machine)")

    def _act(self, cmd, level, run, summary, threaded):
        self._check_identity()
        # This is the authorization instant: a stop after it (before the worker runs) must fail the check below.
        generation = self.generation
        self._refuse_below_ask(level)
        if level == "ask":
            # An approval never outlives the command it answers: whichever of the approval timeout and the request's
            # own deadline comes first. The request's deadline is counted on the runtime's clock and the approval's
            # expiry on the plugin's, so the time left on that deadline is what caps the approval.
            left = cmd.deadline - self._deadline_clock()()
            expires = self.clock() + min(self.approval_timeout_s, left)
            refuse = getattr(summary, "refuse", None)
            if refuse:
                # Never asked from a cut view: a summary that cannot be shown in full is refused here, at the ask.
                raise Fault("bad_value", refuse)
            with self.mu:
                if cmd.id in self.pending or cmd.id in self.proposals:
                    raise Fault("not_ready", "an approval with id %s already waits on the machine" % _plain(cmd.id))
                if len(set(self.pending) | set(self.proposals)) >= MAX_WAITING:
                    raise Fault("not_ready", "%d requests already wait for approval on the machine" % MAX_WAITING)
                self.pending[cmd.id] = ((run, threaded, cmd.deadline), expires, summary)
            extra = {"private": True} if getattr(summary, "private", False) else {}
            self.emit_event("approval", id=cmd.id, kind=cmd.kind, summary=str(summary),
                            expires_s=max(1, min(self.approval_timeout_s, int(round(expires - self.clock())))), **extra)
            self._notify(cmd.id, summary)
            # The summary can carry a shell line or a stdin-fed script: full detail lives in the private
            # approval view only, never in the (shared) plugin log — here and at the denied/approved lines.
            self.log("waiting for approval %s (%s)", cmd.id, cmd.kind)
            raise Deferred()
        self.log("%s %s", cmd.kind, cmd.id)
        if threaded is True:
            return self._start(cmd, run, generation=generation)
        with (contextlib.nullcontext() if threaded == STATE_CHANGE else self._slot()):
            return self._authorized(run, cmd.deadline, generation, clock=self._deadline_clock())()

    def _notify(self, cid, summary):
        """Tell the desktop that a request waits (config `notify`, on by default) when the Node runs in a graphical
        session and the Node's tray does not show it already (`openvibe-link tray`). On Linux the notification has
        Approve and Deny buttons when notify-send can show them (libnotify 0.7.10+); on macOS a dialog asks, with Deny
        as its default button. A copilot proposal says Accept and Skip. Best effort: it never blocks or fails a command."""
        if not self.notify or self.clock() < self.tray_until:
            return
        with self.mu:
            prop = self.proposals.get(cid)
        # A copilot proposal says Accept and Skip (and how to change its text); the answers are the same approve and deny.
        copilot = prop is not None
        editable = copilot and prop.plan is not None and prop.plan.edit is not None
        yes, no = ("Accept", "Skip") if copilot else ("Approve", "Deny")
        title = "OpenVibe: your agent proposes a step" if copilot else "OpenVibe: your agent asks"
        if getattr(summary, "private", False):
            # A shell line's detail (a decoded command, a stdin script) is never put in a desktop notice: the notice
            # says only that one waits, offers no button, and points at the private approval view.
            if self.platform.startswith("linux") and (self.env.get("DISPLAY") or self.env.get("WAYLAND_DISPLAY")) and self.which("notify-send"):
                argv = ["notify-send", "--app-name=OpenVibe Link", "--urgency=critical",
                        "--expire-time=%d" % (self.approval_timeout_s * 1000), "--", title, _markup(PRIVATE_NOTICE)]
            elif self.platform == "darwin" and self.which("osascript"):
                argv = ["osascript", "-e", 'display notification "%s" with title "%s"' % (
                    PRIVATE_NOTICE.replace("\\", "\\\\").replace('"', '\\"'), title)]
            else:
                return
            try:
                self.popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
            except OSError:
                pass
            return
        summary = _plain(summary)
        q = shlex.quote(_plain(cid))
        hint = ("accept: openvibe-link approve %s, skip: openvibe-link deny %s" % (q, q) if copilot else
                "openvibe-link approve %s  (or deny %s)" % (q, q))
        edit_hint = "\nOther text: openvibe-link edit %s '<your text>'" % q if editable else ""
        parse = None
        if self.platform.startswith("linux") and (self.env.get("DISPLAY") or self.env.get("WAYLAND_DISPLAY")) and self.which("notify-send"):
            # A notification cannot show an arbitrarily long request; when it is longer than this surface can show in
            # full, it offers no button at all and points at the full view instead of approving a cut summary.
            if self._notify_can_act() and len(summary) <= NOTIFY_SUMMARY_MAX:
                argv = ["notify-send", "--app-name=OpenVibe Link", "--urgency=critical", "--wait",
                        "--expire-time=%d" % (self.approval_timeout_s * 1000), "--action=approve=%s" % yes,
                        "--action=deny=%s" % no, "--", title, _markup(summary + edit_hint)]
                parse = _parse_notify_send
            elif len(summary) > NOTIFY_SUMMARY_MAX:
                argv = ["notify-send", "--app-name=OpenVibe Link", "--urgency=critical",
                        "--expire-time=%d" % (self.approval_timeout_s * 1000), "--", title,
                        _markup("This request is too long to show whole here. Run `%s` to read it and answer it.\n%s"
                                % (FULL_VIEW_HINT, hint))]
            else:
                argv = ["notify-send", "--app-name=OpenVibe Link", title, _markup("%s\n%s%s" % (summary, hint, edit_hint))]
        elif self.platform == "darwin" and self.which("osascript"):
            quote = lambda s: '"%s"' % s.replace("\\", "\\\\").replace('"', '\\"')
            if len(summary) <= DIALOG_SUMMARY_MAX:
                argv = ["osascript", "-e", 'display dialog %s with title %s buttons {"%s", "%s"} default button "%s" '
                        "giving up after %d with icon caution" % (quote(summary + edit_hint.replace("\n", " ")), quote(title),
                                                                 no, yes, no, self.approval_timeout_s)]
                parse = _parse_dialog
            else:
                argv = ["osascript", "-e", "display notification %s with title %s" % (
                    quote("This request is too long to show whole here. Run `%s` to read it and answer it." % FULL_VIEW_HINT),
                    quote(title))]
        else:
            return
        try:
            if parse is None:
                self.popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
                return
            proc = self.popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                              start_new_session=True, text=True)
        except OSError:
            return
        with self.mu:
            old = self.prompts.pop(cid, None)
            self.prompts[cid] = proc
        if old is not None:
            self._end_prompt(old)
        threading.Thread(target=self._await_prompt, args=(cid, proc, parse), name="computer-ask-%s" % cid, daemon=True).start()

    def _notify_can_act(self):
        """Whether this notify-send has --action and --wait (libnotify 0.7.10+), asked once."""
        if self.notify_actions is None:
            try:
                p = self.popen(["notify-send", "--help"], stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                               stderr=subprocess.STDOUT, text=True)
                out = p.communicate(timeout=3)[0] or ""
                self.notify_actions = "--action" in out and "--wait" in out
            except (OSError, subprocess.SubprocessError, AttributeError):
                self.notify_actions = False
        return self.notify_actions

    def _await_prompt(self, cid, proc, parse):
        try:
            out = proc.communicate()[0] or ""
        except (OSError, ValueError, AttributeError):
            out = ""
        with self.mu:
            # Only the prompt instance that is the one shown now may answer: a replaced notification's late answer is
            # not the owner's answer to anything.
            current = self.prompts.get(cid) is proc
            if current:
                del self.prompts[cid]
        if not current:
            return
        answer = parse(out)
        if answer is not None:
            self._desktop_answer(cid, answer)

    def _desktop_answer(self, cid, approved):
        """The owner pressed Approve or Deny on the desktop. An approval that arrives while the agent drives the mouse or
        keyboard (or just after) may be the agent's own click: it is not taken, and the request is shown again."""
        with self.mu:
            item = self.pending.get(cid)
            driving = self._input_guard_locked()
        if item is None:
            return
        if approved and driving:
            self.log("an approval of %s came from the desktop while the agent drove the mouse or keyboard: asking again", cid)
            self._notify(cid, item[2])
            return
        with (self.runtime.lock if self.runtime is not None else contextlib.nullcontext()):
            self.on_approval(cid, approved)

    def _close_prompt(self, cid):
        """Take down the notification or dialog of a request answered elsewhere, expired or stopped."""
        with self.mu:
            proc = self.prompts.pop(cid, None)
        if proc is not None:
            self._end_prompt(proc)

    def _end_prompt(self, proc):
        try:
            if proc.poll() is None:
                proc.send_signal(signal.SIGINT)  # notify-send --wait closes its notification on SIGINT
        except (OSError, AttributeError):
            pass

    # ---- the person always wins (Link automations step 2, 2026-12-05) ---------------------------------------------------
    def _person_idle_ms(self):
        """How long the person's keyboard and mouse have been still, in ms, or None when this machine cannot tell
        (X11: the XScreenSaver extension; macOS: the HID system's idle time)."""
        if self.platform == "darwin":
            try:
                out = subprocess.run(["ioreg", "-c", "IOHIDSystem"], capture_output=True, text=True, timeout=3).stdout
                m = re.search(r'"HIDIdleTime" = (\d+)', out)
                return int(m.group(1)) // 1_000_000 if m else None
            except (OSError, subprocess.SubprocessError):
                return None
        if not self.env.get("DISPLAY"):
            return None
        try:
            x11 = ctypes.cdll.LoadLibrary("libX11.so.6")
            xss = ctypes.cdll.LoadLibrary("libXss.so.1")
        except OSError:
            return None

        class Info(ctypes.Structure):
            _fields_ = [("window", ctypes.c_ulong), ("state", ctypes.c_int), ("kind", ctypes.c_int),
                        ("til_or_since", ctypes.c_ulong), ("idle", ctypes.c_ulong), ("eventMask", ctypes.c_ulong)]
        x11.XOpenDisplay.restype = ctypes.c_void_p
        xss.XScreenSaverAllocInfo.restype = ctypes.POINTER(Info)
        d = x11.XOpenDisplay(self.env.get("DISPLAY").encode())
        if not d:
            return None
        try:
            info = xss.XScreenSaverAllocInfo()
            xss.XScreenSaverQueryInfo(ctypes.c_void_p(d), ctypes.c_ulong(x11.XDefaultRootWindow(ctypes.c_void_p(d))), info)
            idle = int(info.contents.idle)
            x11.XFree(info)
            return idle
        finally:
            x11.XCloseDisplay(ctypes.c_void_p(d))

    def _person_first(self):
        """Input on the person's own screen waits until they have been still for person_quiet_ms, and gives up with
        busy after person_wait_s rather than fight them for the mouse. Our own last input does not count as theirs."""
        if not self.person_quiet_ms:
            return
        deadline = self.clock() + self.person_wait_s
        while True:
            idle = self._person_idle_ms()
            if idle is None:
                return   # this machine cannot tell: the approval and the tray stay the guard
            if not self._person_moved(idle):
                return
            if self.clock() >= deadline:
                raise Fault("not_ready", "the person is using the computer right now; try again when they stop")
            time.sleep(0.25)

    def _person_moved(self, idle):
        """The stillness test _person_first and _person_active_now share: the last input was under person_quiet_ms
        ago and was not our own. Ours is only our input on the person's screen (screen_input_ended), and only when the
        last input came no later than OWN_INPUT_SLACK_MS after it ended: a key the person pressed after our input is
        theirs however recent ours was. The clock is read after idle, so the read's own time counts against ours."""
        if idle >= self.person_quiet_ms:
            return False
        ended = self.screen_input_ended
        if ended is None:
            return True
        since_ours = (self.clock() - ended) * 1000
        return since_ours > idle + OWN_INPUT_SLACK_MS

    def _person_active_now(self):
        """Whether the person is using their keyboard or mouse right now, by the same stillness test as
        _person_first. A machine that cannot tell (or person_quiet_ms off) answers False: the observation's own
        budget stays the guard there."""
        if not self.person_quiet_ms:
            return False
        idle = self._person_idle_ms()
        if idle is None:
            return False
        return self._person_moved(idle)

    def _driving(self, run):
        """An input command, counted while it runs so desktop approvals wait it out (INPUT_GUARD_S)."""
        def go():
            with self.mu:
                self.input_busy += 1
            try:
                return run()
            finally:
                with self.mu:
                    self.input_busy -= 1
                    self.input_ended = self.clock()
        return go

    # ---- copilot: the agent proposes, the person accepts, edits or skips (Link automations step 2, 2026-12-10) ----
    def _copilot_wanted(self, v):
        """Whether this step is a proposal: the owner's config copilot makes every input and browser step one, and a
        command may ask for one (copilot: true). A command cannot turn the owner's copilot off, and a proposal never
        acts above the level: it is one more person's yes in front of the step, never one less."""
        asked = v.get("copilot")
        if asked is not None and not isinstance(asked, bool):
            raise Fault("bad_value", "copilot is true or false")
        return self.copilot or asked is True

    def _propose(self, cmd, level, prepare):
        """Hold an acting step as a proposal. The level is checked as for any acting command (observe refuses it); at
        ask the person's Accept is the approval, at trusted and full the step waits for it too. Finding the place,
        drawing the outline and the words happen on a thread of its own (reading the screen takes a moment); then the
        proposal waits in pending like an approval: the same surfaces answer it, it expires the same way, a stop
        denies it."""
        self._check_identity()
        self._refuse_below_ask(level)
        left = cmd.deadline - self._deadline_clock()()
        expires = self.clock() + min(self.approval_timeout_s, left)
        generation = self.generation
        prop = _copilot.Proposal(cmd.id)
        with self.mu:
            if cmd.id in self.pending or cmd.id in self.proposals:
                raise Fault("not_ready", "an approval with id %s already waits on the machine" % _plain(cmd.id))
            if len(set(self.pending) | set(self.proposals)) >= MAX_WAITING:
                raise Fault("not_ready", "%d requests already wait for approval on the machine" % MAX_WAITING)
            self.proposals[cmd.id] = prop
        threading.Thread(target=self._prepare_proposal, args=(cmd.id, cmd.kind, prop, prepare, expires, generation, cmd.deadline),
                         name="computer-propose-%s" % cmd.id, daemon=True).start()
        raise Deferred()

    def _prepare_proposal(self, cid, kind, prop, prepare, expires, generation, deadline=None):
        self._gate.generation = generation   # a stop meanwhile stops anything the preparing would start
        try:
            plan = prepare()
        except Fault as f:
            if self._drop_proposal(prop):
                self.fail(cid, f.code, f.message)
            return
        except Exception as e:  # noqa: BLE001
            if self._drop_proposal(prop):
                self.fail(cid, "hardware", str(e))
            return
        finally:
            try:
                del self._gate.generation
            except AttributeError:
                pass
        outline, note = self._draw_outline(plan)
        say = plan.say + (" (outlined on the screen)" if outline is not None else "")
        with self.mu:
            ours = self.proposals.get(cid) is prop and generation == self.generation
            if ours:
                prop.plan = plan
                prop.set_outline(outline, note)
                self.pending[cid] = ((plan.run, True, deadline), expires, say)
        if not ours:   # stopped while it was prepared: the stop answered it
            if outline is not None:
                outline.remove()
            return
        event = {"id": cid, "kind": kind, "summary": say, "copilot": True, "editable": plan.edit is not None,
                 "expires_s": max(1, min(self.approval_timeout_s, int(round(expires - self.clock()))))}
        if note:
            event["outline"] = "not drawn: " + note
        self.emit_event("approval", **event)
        self._notify(cid, say)
        self.log("proposing %s: %s", cid, say)

    def _drop_proposal(self, prop):
        """Forget a proposal that ended before it was shown; True when answering its command is still this caller's."""
        with self.mu:
            ours = self.proposals.get(prop.cid) is prop
            if ours:
                del self.proposals[prop.cid]
        prop.take_down()
        return ours

    def _draw_outline(self, plan):
        """(outline, note): the outline around the step's place, or why there is none. A step with no place on the
        screen (typing, a key, a scroll without a point, open and back in the browser) has neither."""
        if plan.box is None:
            return None, plan.unplaced
        reason = _copilot.unavailable(plan.display, self.platform)
        if reason:
            return None, reason
        try:
            return self.outline_factory(plan.display, plan.box).show(), None
        except _copilot.OutlineUnavailable as e:
            return None, str(e)
        except Exception as e:  # noqa: BLE001 - a proposal never fails because its outline could not be drawn
            return None, "the outline could not be drawn (%s)" % e

    def _real_point(self, tool, point, env, desk):
        """A point in a picture of the screen (or a desk), on the real screen: the same scaling input uses."""
        return self._desk_scale(point, desk) if env else self._scale(tool, point)

    def _input_plan(self, tool, v, env, desk):
        """How an input proposal is prepared. Its place is found and scaled to the real screen now, so the outline is
        where the step will act, and the step then acts there: what the person accepted, not what the screen says
        later."""
        action = v["action"]
        step = {k: val for k, val in v.items() if k != "copilot"}
        where = (" on the private desk" if desk == "private" else " on desk %s" % desk) if env else ""
        page = tool == "page"
        display = env.get("DISPLAY") if env else (self.env.get("DISPLAY") if tool == "xdotool" else None)

        def prepare():
            found = target = at = box = None
            if v.get("target") is not None:
                query = self._find_query(v["target"])
                shot_tool = self._x11_tool() if env else self._screen_tool()
                if not shot_tool:
                    raise Fault("unsupported", "no screen capture tool on this machine")
                seen = self._find_on_screen(shot_tool, 2560, query, env=env)
                if not seen["matches"]:
                    raise Fault("bad_value", 'no "%s" on the screen' % query[:60])
                best = seen["matches"][0]
                pw, ph = seen["width"], seen["height"]
                found = best["text"]
                target = {"text": best["text"], "box": [best["x"], best["y"], best["w"], best["h"]], "width": pw, "height": ph}
                at = self._real_point(tool, (best["cx"], best["cy"], pw, ph), env, desk)
                x0, y0 = self._real_point(tool, (best["x"], best["y"], pw, ph), env, desk)
                x1, y1 = self._real_point(tool, (best["x"] + best["w"], best["y"] + best["h"], pw, ph), env, desk)
                box = (x0, y0, max(1, x1 - x0), max(1, y1 - y0))
            elif v.get("x") is not None:
                point = (_int(v.get("x"), "x", 0, 16384, None), _int(v.get("y"), "y", 0, 16384, None),
                         _int(v.get("width"), "width", 1, 16384, None), _int(v.get("height"), "height", 1, 16384, None))
                if v.get("seq") is not None:   # the size of the picture it was aimed at (checked by _input_op)
                    point = point[:2] + self._aimed(desk, v["seq"], point[2], point[3])
                    step["width"], step["height"] = point[2:]
                if page:   # a browser desk's page scales the point itself when the step runs
                    at = point[:2]
                else:
                    at = self._real_point(tool, point, env, desk)
                    box = _copilot.point_box(*at)
            if box is not None:
                # The person accepts the outlined place on the real screen: the step acts there, as accepted.
                for k in ("target", "width", "height", "seq"):
                    step.pop(k, None)
                step["x"], step["y"] = at
            run, _ = self._input_op(tool, step, env=env, desk=desk)
            edit = None
            if action == "type":
                def edit(text):
                    again, _ = self._input_op(tool, dict(step, text=text), env=env, desk=desk)
                    return self._driving(again)
            say = _copilot.say_input(action, v, at=at, found=found, where=where, hide_text=bool(desk),
                                     digest=_digest, plain=_plain)
            unplaced = "a browser desk's page is not on a display" if page and at is not None else None
            finish = (lambda out: dict(out, target=target)) if target is not None else None
            return _copilot.Plan(self._driving(run), say, edit=edit, box=box, display=display if box else None,
                                 unplaced=unplaced, finish=finish)
        return prepare

    def _browser_plan(self, v, run, env, desk, epoch):
        """How a browser proposal is prepared: in words (the page itself is not outlined), its text editable for fill.
        An edit is the same step sent at the same time (epoch): a takeover since refuses it as it refuses Accept."""
        action = v["action"]
        where = "" if not env else (" on the private desk" if desk == "private" else " on desk %s" % desk)

        def prepare():
            edit = None
            if action == "fill":
                def edit(text):
                    again, _, _ = self._browser_op(dict(v, text=text), self.effective_level(), env=env, desk=desk, epoch=epoch)
                    return again
            say = _copilot.say_browser(action, v, where=where, digest=_digest, plain=_plain)
            unplaced = "a browser step is proposed in words: its page is not outlined" if action in ("click", "fill") else None
            return _copilot.Plan(run, say, edit=edit, unplaced=unplaced)
        return prepare

    def _answer_proposal(self, cid, item, prop, generation, approved, text=None):
        """Accept (the step as proposed, its normal answer), Skip (not an error: the agent may go on) or Edit (the
        person's text instead, its answer marked edited). The outline goes before anything runs."""
        prop.take_down()
        (_, _, deadline), expires, say = item
        edited = text is not None
        note = prop.note

        def noted(out):
            return dict(out, outline="not drawn: " + note) if note and isinstance(out, dict) else out
        if not approved and not edited:
            self.emit_event("approval_done", id=cid, approved=False, reason="skipped")
            self.log("skipped %s: %s", cid, say)
            self.complete(cid, noted(dict(_copilot.SKIPPED)))
            return
        self.emit_event("approval_done", id=cid, approved=True, **({"edited": True} if edited else {}))
        try:
            self._check_identity()
        except Fault as f:
            self.fail(cid, f.code, f.message)
            return
        if self.effective_level() == "observe":
            self.fail(cid, "local_stop", "stopped on the machine before it ran")
            return
        with self.mu:
            expired = self.clock() >= expires
            driving = self._input_guard_locked()
        if expired:
            self.fail(cid, "expired", "its deadline passed before it was accepted")
            return
        if driving:
            self.fail(cid, "not_ready", "the agent is driving the mouse or keyboard right now")
            return
        plan = prop.plan
        try:
            run = plan.edit(text) if edited else plan.run
        except Fault as f:
            self.fail(cid, f.code, "the edited text: %s" % f.message)
            return

        def step():
            out = run()
            if plan.finish is not None:
                out = plan.finish(out)
            if edited:
                out = dict(out, edited=True)
            return noted(out)
        self.log("%s %s: %s", "edited and accepted" if edited else "accepted", cid, say)
        try:
            self._thread(cid, self._authorized(step, expires, generation, deadline=deadline))
        except Fault as f:
            self.fail(cid, f.code, f.message)

    def on_approval_edited(self, cid, edit):
        """The person changed a proposal's text and accepted it (`openvibe-link edit <id> <text>`). Only a proposal
        that offered an edit (editable: typing) takes one; any other edit is a refusal, never an approval."""
        text = edit.get("text") if isinstance(edit, dict) else None
        with self.mu:
            prop = self.proposals.get(cid)
            editable = (cid in self.pending and prop is not None and prop.plan is not None and prop.plan.edit is not None
                        and isinstance(text, str))
            item = self.pending.pop(cid) if editable else None
            if editable:
                del self.proposals[cid]
            generation = self.generation
        if not editable:
            self.log("an edit for %s, which takes none: refused", cid)
            self.on_approval(cid, False)
            return
        self._close_prompt(cid)
        self._answer_proposal(cid, item, prop, generation, True, text)

    def on_takeover(self, taken):
        """The person took over the agent's browser in Link's window (taken), or gave it back. While it is theirs every
        browser step on this machine's own browser is refused, and a step already queued or running stops at its next
        message to the browser. Desks are not affected: a person takes one over through its live screen."""
        with self.mu:
            # Both changes raise the epoch: a step sent while the person had the browser was meant for a page they may
            # have changed, so it never runs after the hand back either.
            changed = bool(taken) != self.browser_held
            if changed:
                self.browser_epoch += 1
            self.browser_held = bool(taken)
            epoch = self.browser_epoch
        b = self.browser
        if not taken and b is not None and getattr(b, "used_at", None):
            b.used_at = time.monotonic()   # the idle close counts from the hand back, not from the agent's last step
        self.log("the person %s the agent's browser", "took over" if taken else "gave back")
        if taken and changed and b is not None and getattr(b, "headless", False):
            # Not on this thread (the Node's messages, heartbeats too, are read here): a browser takes seconds to start.
            self.show_thread = threading.Thread(target=self._show_taken_browser, args=(epoch,), daemon=True,
                                                name="takeover-window")
            self.show_thread.start()

    def _show_taken_browser(self, epoch):
        """The person took over a browser without a window (browser_headless, the default): its pages open again in a
        window on this screen, the same profile with its cookies (session ones too) and the task's origins, so Take over
        gives them the agent's tabs to use. It waits for a step still running to reach its fence first, and leaves the
        browser alone when the person gave it back meanwhile or a stop came. A window that cannot open (no display)
        brings the same pages back without one: the agent's tabs are never lost to it."""
        binary = self._browser_binary()
        with self.browser_mu:
            action = self.browser_locks.setdefault("main", threading.Lock())
        with action, self.browser_mu:
            old = self.browser
            with self.mu:
                gen = self.generation
                if not self.browser_held or self.browser_epoch != epoch:
                    return
            if (not binary or old is None or not getattr(old, "headless", False) or getattr(old, "retired", False)
                    or not old.alive()):
                return
            try:
                pages, cookies = old.agent_pages(), old.all_cookies()
            except BrowserError as e:
                self.log("could not read the agent's tabs to show them: %s", e.message)
                return
            origins = getattr(old, "allowed_origins", None)
            try:
                # The same profile: one browser process at a time. Asked to quit, so the sites' storage is on disk.
                self._retire_browser(old, graceful=True)
            except Fault as e:
                self.log("could not close the agent's browser to show its tabs: %s", e.message)
                return
            with self.mu:
                if self.browser is old:
                    self.browser = None
            for headless in (False, True):
                b = self.browser_factory(binary, self.browser_profile, headless)
                try:
                    self._set_task_origins(b, None if origins is None else list(origins))
                    b.allow_downloads = self.effective_level() == "full"
                    b.after_start = lambda b=b: b.reopen(pages, cookies)
                    b.start()
                except (BrowserError, Fault) as e:
                    self.log("could not open the agent's tabs %s: %s", "in a window" if not headless else "again",
                             getattr(e, "message", e))
                    self._drop_browser(b)
                    continue
                with self.mu:
                    stopped = self.generation != gen
                    if not stopped:
                        self.browser = b
                if stopped:   # a stop came while it started: it closes what it finds, so this one closes too
                    self._drop_browser(b)
                    return
                b.used_at = time.monotonic()
                return

    def _drop_browser(self, b):
        try:
            self._retire_browser(b)
        except Fault as e:
            self.log("a browser that never became the agent's did not close: %s", e.message)

    def _handoff_state(self):
        b = self.browser
        tabs = b.agent_tabs() if b is not None and hasattr(b, "agent_tabs") else 0
        with self.mu:
            return {"held": self.browser_held, "tabs": tabs}

    def _handoff_request(self, cmd, v, level):
        """Take over / Give it back sent from the network (Actor's buttons, through Bot): the same takeover as Link's
        window (on_takeover), but never done on the network's word. It always waits for the person's yes on this
        machine, whatever the level, and is checked again at that yes: a request that changes nothing changes nothing."""
        taken = v["action"] == "take"
        if v.get("desk", "main") != "main":
            raise Fault("bad_value", "take and give are for this computer's own browser: take over a desk from its live screen")
        if (cmd.operator or {}).get("role") == "machine":
            raise Fault("not_allowed", "another machine cannot take over or give back this computer's browser")
        if v.get("copilot") is not None:
            raise Fault("bad_value", "take and give always ask the person on this machine: copilot does not apply")
        self._refuse_below_ask(level)
        state = self._handoff_state()
        if state["held"] == taken:
            return dict(state, changed=False)
        if taken and not state["tabs"]:
            raise Fault("not_ready", "the agent has no browser open on this computer")
        with self.mu:
            self.takeover_asks = {c for c in self.takeover_asks if c in self.pending}
            if self.takeover_asks:
                raise Fault("not_ready", "a take over or give back already waits for the person on this computer")

        def run():
            # The person said yes just now; what they said yes to is checked again, as it stands at this moment.
            now = self._handoff_state()
            if now["held"] == taken:
                return dict(now, changed=False)
            if taken and not now["tabs"]:
                raise Fault("not_ready", "the agent's browser closed while this waited")
            self.on_takeover(taken)
            # The tabs as they were at the yes: a browser without a window is reopening them in one now.
            return dict(now, held=taken, changed=True)
        tabs = "1 tab" if state["tabs"] == 1 else "%d tabs" % state["tabs"]
        summary = ("Take over the agent's browser on this computer (%s): the agent stops using it until you give it back" % tabs
                   if taken else "Give the browser back to the agent: it can use its %s again" % tabs)
        with self.mu:
            self.takeover_asks.add(cmd.id)
        try:
            # "ask": the person's yes, at every level. STATE_CHANGE: the yes needs no running slot, like Link's window.
            return self._act(cmd, "ask", run, summary, threaded=STATE_CHANGE)
        except Fault:
            with self.mu:
                self.takeover_asks.discard(cmd.id)
            raise

    def _browser_fence(self, epoch):
        """Refuse a step on this machine's own browser while the person has it, or one sent before their takeover."""
        with self.mu:
            held, now = self.browser_held, self.browser_epoch
        if held:
            raise BrowserError("not_ready", "the person took over this browser: wait until they give it back in Link")
        if epoch != now:
            raise BrowserError("not_ready", "the person took over this browser after this step was sent, or while it was sent: send it again")

    def on_tray(self, attached, ttl_s):
        try:
            ttl = max(1.0, min(float(ttl_s or 15), 60.0))
        except (TypeError, ValueError):
            ttl = 15.0
        self.tray_until = self.clock() + ttl if attached else 0.0

    def on_approval(self, cid, approved):
        with self.mu:
            item = self.pending.pop(cid, None)
            prop = self.proposals.pop(cid, None) if item is not None else None
            generation = self.generation   # the approval is the authorization; a later stop invalidates it
        if item is None:
            return
        self._close_prompt(cid)
        if prop is not None:
            self._answer_proposal(cid, item, prop, generation, approved)
            return
        (work, expires, summary) = item
        run, threaded, deadline = work
        self.emit_event("approval_done", id=cid, approved=bool(approved))
        if not approved:
            self.log("denied %s", cid)
            self.fail(cid, "not_allowed", "the owner denied it on the machine")
            return
        try:
            self._check_identity()
        except Fault as f:
            self.fail(cid, f.code, f.message)
            return
        if self.effective_level() == "observe":
            self.fail(cid, "local_stop", "stopped on the machine before it ran")
            return
        with self.mu:
            expired = self.clock() >= expires
            driving = self._input_guard_locked()
        if expired:
            self.fail(cid, "expired", "its deadline passed before it was approved")
            return
        if driving:
            # The answer may be the agent's own keystroke: an input process is still driving (or had just ended), so
            # no approved effect runs until the guard is clear.
            self.fail(cid, "not_ready", "the agent is driving the mouse or keyboard right now")
            return
        self.log("approved %s", cid)
        gated = self._authorized(run, expires, generation, deadline=deadline)
        if threaded is True:
            try:
                self._thread(cid, gated)
            except Fault as f:
                self.fail(cid, f.code, f.message)
            return
        try:
            with (contextlib.nullcontext() if threaded == STATE_CHANGE else self._slot()):
                self.complete(cid, gated())
        except Fault as f:
            self.fail(cid, f.code, f.message)
        except Exception as e:
            self.fail(cid, "hardware", str(e))

    def _reserve(self):
        with self.mu:
            if self.running >= MAX_RUNNING:
                raise Fault("not_ready", "%d commands are already running on this machine" % MAX_RUNNING)
            self.running += 1

    def _release(self):
        with self.mu:
            self.running = max(0, self.running - 1)

    @contextlib.contextmanager
    def _slot(self):
        """One of the MAX_RUNNING slots, taken atomically: _start and an approved request take the same one."""
        self._reserve()
        try:
            yield
        finally:
            self._release()

    def _start(self, cmd, run, generation=None):
        self._thread(cmd.id, self._authorized(run, cmd.deadline, generation, clock=self._deadline_clock()))
        raise Deferred()

    def _start_desk_still(self, cmd, desk, take):
        # The request itself is demand. No timer, waiter or retained picture is needed. Its ticket is
        # issued only once its worker is running: a look refused before that never was the newest, not
        # even for a moment, so the look before it (perhaps being taken right then) is never expired by it.
        ticket = None

        def admit():
            nonlocal ticket
            ticket = self.desk_frames.life(desk)

        def read():
            if not self.desk_frames.wanted(desk, ticket):
                raise Fault("expired", "this desk picture is no longer requested")
            return self.desk_frames.note(desk, take(), ticket)

        try:
            self._thread(cmd.id, self._authorized(read, cmd.deadline, clock=self._deadline_clock()), admit)
        except Fault:
            raise
        except Exception as e:
            # Nothing ran and no ticket was issued: refuse like a busy slot, not as a handler
            # error, whose stop would fence the earlier look too.
            raise Fault("not_ready", "could not start a worker for this desk picture: %s" % e)
        raise Deferred()

    def _thread(self, cid, run, on_admit=None):
        """Run ``run`` on a worker in one of the MAX_RUNNING slots. ``on_admit`` runs only after the worker has
        started, and the worker waits for it: what it records is never seen for a worker that did not start."""
        self._reserve()   # raises not_ready to the caller before anything is started
        go = threading.Event() if on_admit is not None else None
        dropped = []

        def work():
            try:
                if go is not None:
                    go.wait()
                    if dropped:
                        return   # its admission failed: the caller answers it
                self.complete(cid, run())
            except Fault as f:
                self.fail(cid, f.code, f.message)
            except Exception as e:
                self.fail(cid, "hardware", str(e))
            finally:
                self._release()

        try:
            threading.Thread(target=work, name="computer-%s" % cid, daemon=True).start()
        except Exception:
            self._release()
            raise
        if go is not None:
            try:
                on_admit()
            except Exception:
                dropped.append(True)   # the worker gives its slot back
                raise
            finally:
                go.set()

    # ---- exec ------------------------------------------------------------------------------------------------------
    @staticmethod
    def _shell_line(argv, stdin):
        """(shell name, index of an encoded payload or None, decoded command or None, stdin shown or None, refusal)
        when argv runs a shell, else None.

        `powershell -Command <script>`, `-EncodedCommand <base64>`, `cmd /c <line>` and `sh -c <script>` pass the
        argv shape check but are shell lines. Every argument of one is material (`sh -c 'rm "$1"' _ <target>`, a
        PowerShell switch, a cmd switch), so the summary shows the whole argv exactly, an encoded command decoded and
        a stdin script in full. An encoded command that cannot be read is refused rather than run unshown. `refusal`
        names a line too long to show in full; it refuses only an ask (see _ShellSummary), never a level that runs
        without one."""
        prog = argv[0].replace("\\", "/").rsplit("/", 1)[-1].lower()
        if prog.endswith(".exe"):
            prog = prog[:-4]
        args = argv[1:]
        refuse = None
        payload = decoded = None
        if prog in ("powershell", "pwsh"):
            name_of = "PowerShell"
            # Read as PowerShell's host reads it (see _powershell_host_args): pwsh is the current host; `powershell` may
            # be either, so it is read both ways, and where they differ about what is decoded the view cannot say what
            # runs: an ask is refused (a level that does not ask runs it as main did).
            at, refuse = _powershell_host_args(args, PWSH_SWITCHES, legacy=False)
            if prog == "powershell":
                legacy = _powershell_host_args(args, LEGACY_POWERSHELL_SWITCHES, legacy=True)
                if at != legacy[0] or bool(refuse) != bool(legacy[1]):
                    at, refuse = None, refuse or legacy[1] or SHELL_POWERSHELL_UNSURE
            if at is not None:
                payload = at + 2
                try:
                    # Convert.FromBase64String skips a space, tab, return or newline; anything else unreadable is refused.
                    decoded = base64.b64decode(re.sub(r"[ \t\r\n]", "", args[at + 1]), validate=True).decode("utf-16le")
                except Exception:
                    raise Fault("bad_value", "the encoded PowerShell command could not be read to show it for approval")
        elif prog == "cmd":
            name_of = "cmd"
        elif prog in POSIX_SHELLS:
            name_of = prog
        else:
            return None
        shown_stdin = None
        if stdin:
            if len(stdin) > SHELL_STDIN_SHOWN_MAX:
                refuse = refuse or SHELL_STDIN_TOO_LONG
            else:
                shown_stdin = stdin
        return (name_of, payload, decoded, shown_stdin, refuse)

    def _exec_summary(self, argv, cwd, stdin, desk, detached=False):
        """What the owner is asked to run: the full argv, the program it resolves to, the cwd, stdin and the fact that
        it runs with everything the account can reach, not only the folders."""
        program = argv[0]
        if os.sep in program or (os.altsep and os.altsep in program):
            # A path with a separator is resolved by the child against its cwd, so show the file it would actually run.
            resolved = os.path.realpath(program if os.path.isabs(program) else os.path.join(cwd or os.getcwd(), program))
        else:
            found = self.which(program)
            resolved = os.path.realpath(found) if found else "%s (not found on PATH)" % _plain(program)
        account = "%s with everything that account can reach, not only the folders %s" % (
            _account_name(), ", ".join(_plain(r) for r in self.roots) or "allowed")
        shell = self._shell_line(argv, None if detached else stdin)
        if shell:
            # A shell line is shown exactly, every value one quoted token with every character told apart (a newline
            # from a backslash and an n), so two different requests never read the same. Never approve from a cut
            # view: one too long to show whole is refused at the ask (normal and detached alike, both built here); a
            # level that runs it without asking never meets this limit.
            name, payload, decoded, shown_stdin, refuse = shell
            line = " ".join(DECODED_MARK if i == payload else _exact_quote(a) for i, a in enumerate(argv))
            if decoded is not None:
                line += "; %s = %s" % (DECODED_MARK, _exact_quote(decoded))
            if not refuse and len(line) > SHELL_SHOWN_MAX:
                refuse = SHELL_TOO_LONG
            if shown_stdin is not None:
                line += "; stdin text %s" % _exact_quote(shown_stdin)
            lead = "shell line (%s): %s" % (name, line)
            show = _exact_quote
            wrap = lambda text: _ShellSummary(text, refuse)
        else:
            lead, show, wrap = _argv_text(argv), _plain, str
        if detached:
            where = "the private desk" if desk == "private" else "desk %s" % desk
            return wrap("start %s on %s (it keeps running until the desk stops); executable %s; cwd %s; stdin none; "
                        "runs as %s" % (lead, where, show(resolved), show(cwd or "none"), account))
        where = "" if desk == "main" else (" on the private desk" if desk == "private" else " on desk %s" % desk)
        if stdin is None:
            cinfo = "none"
        else:
            data = stdin.encode("utf-8")
            cinfo = "%d bytes, sha256 %s" % (len(data), _digest(data))
        return wrap("run %s; executable %s; cwd %s%s; stdin %s; runs as %s"
                    % (lead, show(resolved), show(cwd or "none"), where, cinfo, account))

    @staticmethod
    def _child_preexec(cwd_fd=None):
        """In the child: its own process group/session, the folder it runs in, and no privilege gain on Linux."""
        def preexec():
            os.setsid()
            if sys.platform.startswith("linux"):
                _set_no_new_privs()
            if cwd_fd is not None:
                os.fchdir(cwd_fd)   # the folder the parent checked, not a name that may have changed
        return preexec

    @staticmethod
    def _session_options(cwd_fd=None):
        """A new session/group for an exec'd program (Windows: its own process group, no preexec_fn there)."""
        if os.name == "nt":
            return {"creationflags": getattr(subprocess, "CREATE_NEW_PROCESS_GROUP", 0)}
        return {"preexec_fn": Computer._child_preexec(cwd_fd)}

    def _cwd_options(self, cwd):
        """How a program is started in a folder: the handle of the folder, checked again at this moment.

        A folder that was swapped since it was checked is refused; the program never runs in a name.
        """
        if cwd is None:
            return {}
        if cwd.by_name:
            return {"cwd": cwd.path}
        fd = cwd.open_dir()
        return {"cwd": None, "pass_fds": (fd,), "_cwd_fd": fd}

    def _exec_op(self, cmd, v, level):
        self._exec_fields(v)   # every field, each on its own, before any is used
        argv = v["argv"]
        if not _no_new_privs_available():
            raise Fault("unsupported", "no_new_privs is unavailable on this machine: running a program could gain a privilege")
        cwd = self._path(v["cwd"], level) if "cwd" in v else self._default_cwd(level)
        if cwd is not None:
            cwd.remember()   # what it is now: a folder that is swapped later is refused
        stdin = v.get("stdin")
        timeout = min(int(v["timeout_s"]), self.timeout_s) if "timeout_s" in v else self.timeout_s
        deadline = cmd.deadline
        desk = v.get("desk", "main")
        detach = v.get("detach", False)
        env = None
        if desk != "main":
            env = self._desk_env(v)   # checks the name and that the desk runs
            self.desk_used[desk] = self.clock()
        if detach:
            if desk == "main":
                raise Fault("not_allowed", "detach is for a desk only: a program left running on your own session is never started")
            if self.desks.kind(desk) == "browser":
                raise Fault("unsupported", "a browser desk has no screen for a program's windows: start a whole desk (kind desktop)")
            if stdin is not None:
                raise Fault("bad_value", "a detached program takes no stdin")
            return (lambda: self._start_on_desk(argv, cwd, env, desk),
                    self._exec_summary(argv, cwd.path if cwd is not None else None, None, desk, detached=True))

        def run():
            # The time left on the command's deadline, counted on the clock that deadline is on.
            left = deadline - self._deadline_clock()() - 1.0
            if left < 1:
                raise Fault("expired", "no time was left to run it")
            out = self._exec(argv, cwd, stdin, min(timeout, left), env=env)
            # The desk stream's environment-print detector sees the output before it leaves the machine.
            self._desk_stream_saw_output(argv, out)
            return out

        return run, self._exec_summary(argv, cwd.path if cwd is not None else None, stdin, desk)

    @staticmethod
    def _exec_fields(v):
        """Check exec's value field by field, as bot.command@1 does, or raise a bad_value naming the first that is wrong.

        Nothing is converted, clamped or compared before this: a supplied field is the right type and in range, or the
        command is refused before an approval is asked. A field given as null counts as given (Bot refuses it too)."""
        unknown = sorted(k for k in v if k not in EXEC_FIELDS)
        if unknown:
            named = ", ".join(_plain(str(k))[:40] for k in unknown[:3]) + (" …" if len(unknown) > 3 else "")
            raise Fault("bad_value", "exec does not take %s: it takes %s" % (named, ", ".join(EXEC_FIELDS)))
        argv = v.get("argv")
        if not isinstance(argv, list) or not argv or len(argv) > MAX_ARGS or \
                not all(_exec_text(a) for a in argv):
            raise Fault("bad_value", "argv is a list of 1 to %d non-empty strings of UTF-8 text: a program and its arguments"
                        % MAX_ARGS)
        if "cwd" in v:
            cwd = v["cwd"]
            # Absolute as written, on this machine's own rules (C:\\ on Windows): no "~" or relative name is resolved
            # into one, so the folder the owner approves is the one the request named.
            if not _exec_text(cwd) or not os.path.isabs(cwd):
                raise Fault("bad_value", "cwd is an absolute folder: a non-empty string of UTF-8 text")
        if "timeout_s" in v:
            t = v["timeout_s"]
            whole = isinstance(t, int) or (isinstance(t, float) and t.is_integer())
            if isinstance(t, bool) or not whole or not 1 <= t <= EXEC_TIMEOUT_MAX:
                raise Fault("bad_value", "timeout_s is a whole number of seconds from 1 to %d" % EXEC_TIMEOUT_MAX)
        if "stdin" in v:
            stdin = v["stdin"]
            try:
                fits = isinstance(stdin, str) and len(stdin.encode("utf-8")) <= MAX_STDIN
            except UnicodeEncodeError:   # a lone surrogate from JSON's \ud800: not text it could write
                fits = False
            if not fits:
                raise Fault("bad_value", "stdin is text of at most 64 KB (%d bytes) as UTF-8" % MAX_STDIN)
        if "desk" in v:
            desk = v["desk"]
            if not isinstance(desk, str) or not (desk == "main" or DESK_NAME.fullmatch(desk)):
                raise Fault("bad_value", "desk is main, private or desk-<name> (lower-case letters, digits and dashes, at most 29 characters)")
        if "detach" in v and not isinstance(v["detach"], bool):
            raise Fault("bad_value", "detach is true or false")

    def _default_cwd(self, level):
        """The folder a program runs in when the request names none: the first root, as a handle."""
        if not self.roots:
            return None
        return self._files(level).target(self.roots[0], level)

    def _start_on_desk(self, argv, cwd, env, desk):
        """A program that keeps running on a desk (its windows there), ended when the desk stops."""
        self._check_identity()
        running = [p for p in self.desk_programs.get(desk, []) if p.poll() is None]
        if len(running) >= MAX_DESK_PROGRAMS:
            raise Fault("not_ready", "%d programs already run on this desk: stop the desk, or close one there" % len(running))
        options = self._cwd_options(cwd)
        fd = options.pop("_cwd_fd", None)
        try:
            try:
                proc = self._spawn(argv, env=self._child_env(env), stdin=subprocess.DEVNULL,
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                   **options, **self._session_options(fd))
            except FileNotFoundError:
                raise Fault("bad_value", "no program %s on this machine" % argv[0])
            except PermissionError:
                raise Fault("not_allowed", "%s may not be run by the Node's account" % argv[0])
        finally:
            if fd is not None:
                os.close(fd)
        self.desk_programs[desk] = running + [proc]
        return {"started": True, "pid": proc.pid, "desk": desk}

    def _end_desk_programs(self, desk=None):
        """End what was started on a desk with detach (every desk's, without a name), each by its own handle."""
        names = [desk] if desk else list(self.desk_programs)
        for name in names:
            for proc in self.desk_programs.pop(name, []):
                if proc.poll() is None:
                    self._kill(proc)

    def _exec(self, argv, cwd, stdin, timeout, env=None):
        self._check_identity()
        started = self.clock()
        options = self._cwd_options(cwd)
        fd = options.pop("_cwd_fd", None)
        try:
            try:
                proc = self._spawn(argv, stdin=subprocess.PIPE if stdin is not None else subprocess.DEVNULL,
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=self._child_env(env),
                                   **options, **self._session_options(fd))
            except FileNotFoundError:
                raise Fault("bad_value", "no program %s on this machine" % argv[0])
            except PermissionError:
                raise Fault("not_allowed", "%s may not be run by the Node's account" % argv[0])
        finally:
            if fd is not None:
                os.close(fd)
        cap = self.max_output
        got = {"out": [b"", 0], "err": [b"", 0]}

        def drain(stream, key):
            buf = got[key]
            while True:
                chunk = stream.read(65536)
                if not chunk:
                    return
                buf[1] += len(chunk)
                if len(buf[0]) < cap:
                    buf[0] += chunk[:cap - len(buf[0])]

        readers = [threading.Thread(target=drain, args=(proc.stdout, "out"), daemon=True),
                   threading.Thread(target=drain, args=(proc.stderr, "err"), daemon=True)]
        for t in readers:
            t.start()
        if stdin is not None:
            try:
                proc.stdin.write(stdin.encode("utf-8"))
                proc.stdin.close()
            except (BrokenPipeError, OSError):
                pass
        timed_out = False
        try:
            code = proc.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            timed_out = True
            self._kill(proc)
            code = proc.wait()
        finally:
            # The process group stays in self.groups when a descendant outlived the parent: stop kills it.
            self._forget(proc)
        for t in readers:
            t.join(2)
        if not any(t.is_alive() for t in readers):
            for stream in (proc.stdout, proc.stderr, proc.stdin):
                if stream is not None:
                    try:
                        stream.close()
                    except OSError:
                        pass
        else:
            # A descendant still holds the pipe open: closing the file object here would wait on the reader's lock
            # forever. The reader ends (and the object is collected) when the last writer closes it.
            self._reap_orphans()
        text = lambda b: b.decode("utf-8", "replace")
        return {"exit_code": code, "stdout": text(got["out"][0]), "stderr": text(got["err"][0]),
                "truncated": got["out"][1] > cap or got["err"][1] > cap, "timed_out": timed_out,
                "duration_ms": int((self.clock() - started) * 1000)}

    # ---- probe (the node carrier of OpenVibe.Watch) -----------------------------------------------------------------
    @staticmethod
    def _lan(addr):
        ip = ipaddress.ip_address(addr)
        if isinstance(ip, ipaddress.IPv6Address) and ip.ipv4_mapped:
            ip = ip.ipv4_mapped
        return ip.is_private or ip.is_loopback or ip.is_link_local

    def _probe_target(self, v):
        raw = v.get("target")
        if not isinstance(raw, str) or len(raw) > 2048:
            raise Fault("bad_value", "target is http(s)://host/path or tcp://host:port")
        u = urllib.parse.urlsplit(raw)
        if u.scheme not in ("http", "https", "tcp") or not u.hostname or u.username or u.password:
            raise Fault("bad_value", "target is http(s)://host/path or tcp://host:port, with no credentials")
        try:
            port = u.port or {"http": 80, "https": 443}.get(u.scheme)
        except ValueError:
            raise Fault("bad_value", "the port is not a number")
        if not port:
            raise Fault("bad_value", "a tcp target names its port")
        timeout = _int(v.get("timeout_s"), "timeout_s", 1, 30, 10)
        return {"scheme": u.scheme, "host": u.hostname, "port": port, "path": (u.path or "/") + ("?" + u.query if u.query else ""), "raw": raw}, timeout

    def _resolve_lan(self, host, port):
        """The first address of host, when every address it resolves to is on this machine's own network."""
        try:
            infos = socket.getaddrinfo(host, port, type=socket.SOCK_STREAM)
        except socket.gaierror as e:
            raise Fault("bad_value", "%s does not resolve: %s" % (host, e))
        addrs = [i[4][0] for i in infos]
        if not addrs or not all(self._lan(a) for a in addrs):
            raise Fault("not_allowed", "a probe reaches this machine's own network only (private, loopback or link-local addresses); %s is not" % host)
        return infos[0][0], addrs[0]

    def _probe(self, t, timeout):
        family, addr = self._resolve_lan(t["host"], t["port"])
        started = self.clock()
        ms = lambda: int((self.clock() - started) * 1000)
        if t["scheme"] == "tcp":
            try:
                with socket.socket(family, socket.SOCK_STREAM) as s:
                    s.settimeout(timeout)
                    s.connect((addr, t["port"]))
                return {"open": True, "ms": ms()}
            except OSError as e:
                return {"open": False, "ms": ms(), "error": str(e)[:200]}
        raw = socket.create_connection((addr, t["port"]), timeout=timeout)
        try:
            if t["scheme"] == "https":
                raw = ssl.create_default_context().wrap_socket(raw, server_hostname=t["host"])
            conn = http.client.HTTPConnection(t["host"], t["port"], timeout=timeout)
            conn.sock = raw
            conn.request("GET", t["path"], headers={"User-Agent": "OpenVibe-Link-probe/1", "Accept": "*/*", "Connection": "close"})
            res = conn.getresponse()
            cap = min(self.max_output, 64 * 1024)
            body = res.read(cap + 1)
            return {"status": res.status, "content_type": res.getheader("Content-Type"), "etag": res.getheader("ETag"),
                    "last_modified": res.getheader("Last-Modified"), "location": res.getheader("Location"),
                    "body": body[:cap].decode("utf-8", "replace"), "truncated": len(body) > cap, "ms": ms()}
        except ssl.SSLError as e:
            raise Fault("hardware", "TLS failed: %s" % str(e)[:200])
        except (OSError, http.client.HTTPException) as e:
            raise Fault("hardware", "the probe failed: %s" % str(e)[:200])
        finally:
            try:
                raw.close()
            except OSError:
                pass

    # ---- files -----------------------------------------------------------------------------------------------------
    @staticmethod
    def _kind(mode):
        if stat.S_ISDIR(mode):
            return "dir"
        if stat.S_ISREG(mode):
            return "file"
        if stat.S_ISLNK(mode):
            return "link"
        return "other"

    def _fs_read_op(self, op, v, level):
        target = self._path(v.get("path"), level)
        st = target.stat()
        if op == "stat":
            return {"path": target.path, "type": self._kind(st.st_mode), "size": st.st_size, "mtime": int(st.st_mtime),
                    "mode": oct(stat.S_IMODE(st.st_mode)),
                    "watching": watching.folder(target.path) if stat.S_ISDIR(st.st_mode) else watching.file(target.path)}
        if op == "list":
            if not stat.S_ISDIR(st.st_mode):
                raise Fault("bad_value", "%s is not a folder" % target.path)
            entries, total = target.list(MAX_LIST)
            return {"path": target.path, "entries": entries, "total": total, "truncated": total > len(entries),
                    "watching": watching.folder(target.path)}
        if not stat.S_ISREG(st.st_mode):
            raise Fault("bad_value", "%s is not a file" % target.path)
        offset = _int(v.get("offset"), "offset", 0, 2 ** 53, 0)
        length = _int(v.get("length"), "length", 0, self.max_read, self.max_read)
        data, size = target.read(offset, length)
        self._desk_stream_saw_path(target.path)
        return {"path": target.path, "size": size, "offset": offset, "length": len(data),
                "truncated": offset + len(data) < size, "content_b64": base64.b64encode(data).decode("ascii"),
                "watching": watching.file(target.path)}

    def _fs_send_op(self, v, level):
        """fs send's part on this machine: the whole file, read once before the owner is asked, so the bytes the
        approval names (size and sha256) are the bytes the core seals and sends. A file larger than max_read_bytes is
        refused before anyone is asked: part of a file is never sent."""
        for k in ("offset", "length", "content_b64", "mode"):
            if k in v:
                raise Fault("bad_value", "send takes a path and the machine to send it to, and nothing else")
        to = v.get("to")
        if not isinstance(to, str) or not to.strip() or len(to) > 256:
            raise Fault("bad_value", "send needs the machine to send the file to")
        self._refuse_below_ask(level)
        target = self._path(v.get("path"), level)
        st = target.stat()
        if not stat.S_ISREG(st.st_mode):
            raise Fault("bad_value", "%s is not a file" % target.path)
        data, size = target.read(0, self.max_read + 1)
        if len(data) != size or size > self.max_read:
            raise Fault("bad_value", "%s is larger than one read on this computer allows (max_read_bytes %d); nothing was sent"
                        % (target.path, self.max_read))

        def run():
            self._check_identity()
            self._desk_stream_saw_path(target.path)
            return {"path": target.path, "size": size, "offset": 0, "length": len(data), "truncated": False,
                    "content_b64": base64.b64encode(data).decode("ascii")}

        return run, "send %s (%d bytes, sha256 %s) to your machine %s" % (
            _plain(target.path), len(data), _digest(data), _plain(to.strip()))

    def _fs_write_op(self, op, v, level):
        target = self._path(v.get("path"), level, create="any" if op == "mkdir" else "parent")
        if op == "mkdir":
            def run():
                self._check_identity()
                created = target.mkdir()
                return {"path": target.path, "created": created}
            return run, "make the folder %s" % _plain(target.path)
        mode = v.get("mode") or "create"
        if mode not in ("create", "overwrite", "append"):
            raise Fault("bad_value", "mode is create, overwrite or append")
        raw = v.get("content_b64")
        if not isinstance(raw, str):
            raise Fault("bad_value", "content_b64 is base64 text")
        try:
            data = base64.b64decode(raw, validate=True)
        except (ValueError, TypeError):
            raise Fault("bad_value", "content_b64 is not base64")
        if len(data) > self.max_read:
            raise Fault("bad_value", "at most %d bytes per write" % self.max_read)

        def run():
            self._check_identity()
            target.write(data, mode)
            return {"path": target.path, "written": len(data), "mode": mode}

        verb = {"create": "create", "overwrite": "overwrite", "append": "append to"}[mode]
        return run, "%s %s (mode %s, %d bytes, sha256 %s)" % (
            verb, _plain(target.path), mode, len(data), _digest(data))

    # ---- input -----------------------------------------------------------------------------------------------------
    # ---- browser ---------------------------------------------------------------------------------------------------
    def _browser_binary(self):
        if not self.allow_browser or self.platform.startswith("win") or support.is_mobile(self.platform):
            return None   # no browser on Windows yet, and a phone is presence only (support.py)
        return find_binary(self.which, self.platform, self.browser_path)

    def _egress_blocked(self, ip, port):
        """Whether the egress guard refuses a connection: an address that is not on the public internet (the machine's
        own network, loopback, link-local, ...), below level full; nothing when browser_egress is open."""
        if self.browser_egress == "open" or self.effective_level() == "full":
            return False
        return not_public(ip)

    def _browser_args(self):
        if self._shared():   # the sandbox's own network rules, not a proxy on 127.0.0.1 (another namespace there)
            return list(SANDBOX_CHROME_ARGS)
        return [] if self.browser_egress == "open" else self.egress.args()

    def _set_task_origins(self, browser, origins):
        """Give a restricted browser its own proxy before Chrome starts. A shared-host sandbox has separate
        network plumbing and refuses bounded tasks until it can enforce the same list inside its namespace."""
        if origins is None:
            return
        if self._shared():
            raise Fault("unsupported", "this shared desk cannot enforce a task origin list")
        allowed = frozenset(origins)
        proxy = EgressProxy(blocked=self._egress_blocked,
                            allow_origin=lambda scheme, host, port: (scheme, host.lower(), port) in allowed,
                            log=lambda *a: self.log(*a))
        browser.extra_args = [arg for arg in browser.extra_args if not arg.startswith((
            "--proxy-server=", "--proxy-bypass-list=", "--force-webrtc-ip-handling-policy="))] + proxy.args()
        browser.task_egress = proxy
        browser.allowed_origins = tuple(origins)

    def _close_browser(self):
        # Never waits for an action in flight: closing kills the process, and the action fails at once.
        b = self.browser
        if b is not None:
            self._retire_browser(b)
            with self.mu:
                if self.browser is b:
                    self.browser = None

    def _local_host(self, host):
        """Does `host` name (or resolve to) an address on the machine's own network?"""
        try:
            addrs = [host] if self._is_ip(host) else self.resolve(host)
        except (OSError, UnicodeError):
            raise Fault("bad_value", "%s does not resolve" % host)
        return any(self._lan(a) for a in addrs) or not addrs

    @staticmethod
    def _is_ip(host):
        try:
            ipaddress.ip_address(host)
            return True
        except ValueError:
            return False

    @staticmethod
    def _clean_origins(raw):
        """The task's origin allowlist, or None when the task names none (legacy: unrestricted). An explicit
        empty list allows nothing; anything else-shaped is refused, never guessed."""
        try:
            return parse_origins(raw)
        except OriginError as e:
            raise Fault("bad_value", str(e))

    def _browser_url(self, raw, level, origins=None):
        if not isinstance(raw, str) or not raw or len(raw) > MAX_URL or any(c in raw for c in "\x00\r\n"):
            raise Fault("bad_value", "url is an http or https address")
        u = urllib.parse.urlsplit(raw)
        if u.scheme not in ("http", "https") or not u.hostname:
            raise Fault("bad_value", "url is an http or https address")
        if level != "full" and self._local_host(u.hostname.strip("[]")):
            raise Fault("not_allowed", "%s is on this machine's own network: only at level full" % u.hostname)
        if origins is not None and not origins_allow(raw, origins):
            raise Fault("not_allowed", "%s is outside the task's origins" % u.hostname)
        return raw

    def _routine_known(self, plan, revision):
        """Whether the person at the machine approved this exact revision of the routine. A name and version approved
        with other steps is refused: an approved revision never changes, a change is a new version."""
        with self.mu:
            known = self.routine_revisions.get((plan["name"], plan["version"]))
        if known is not None and not hmac.compare_digest(known, revision):
            raise Fault("not_allowed", "routine %r version %d was approved on this machine with other steps: a change "
                        "is a new version" % (_plain(plan["name"])[:80], plan["version"]))
        return known is not None

    def _routine_approved(self, plan, revision):
        """Keep the revision the person just approved (at the moment it runs, after the approval)."""
        key = (plan["name"], plan["version"])
        with self.mu:
            known = self.routine_revisions.get(key)
            if known is not None and not hmac.compare_digest(known, revision):
                raise Fault("not_allowed", "routine %r version %d was approved on this machine with other steps"
                            % (_plain(plan["name"])[:80], plan["version"]))
            self.routine_revisions.pop(key, None)
            self.routine_revisions[key] = revision
            while len(self.routine_revisions) > MAX_ROUTINE_REVISIONS:
                self.routine_revisions.pop(next(iter(self.routine_revisions)))

    def _routine_hold(self, held):
        """A resume token for where a routine held. Only this Link issues one, and each is used once."""
        token = secrets.token_urlsafe(24)
        with self.mu:
            now = self.clock()
            for t in [t for t, h in self.routine_held.items() if h["expires"] <= now]:
                del self.routine_held[t]
            while len(self.routine_held) >= MAX_ROUTINE_HELD:
                del self.routine_held[min(self.routine_held, key=lambda t: self.routine_held[t]["expires"])]
            self.routine_held[token] = dict(held, expires=now + ROUTINE_HOLD_S)
        return token

    def _browser_op(self, v, level, env=None, desk=None, epoch=None, deadline=None):
        """(run, summary, acting) for one browser action; nothing is opened or clicked before run(). epoch is
        browser_epoch when the step was sent (now when None): a takeover after it refuses the step (_browser_fence).
        deadline is the command's (instant, clock): a routine looks at it again before each effect."""
        binary = self._browser_binary()
        if not binary:
            raise Fault("unsupported", "no browser on this machine (Chromium, Chrome, Edge or Brave), or this machine does not allow it")
        action = v.get("action")
        if action not in BROWSER_READS and action not in BROWSER_ACTS:
            raise Fault("bad_value", "action is one of %s" % ", ".join(sorted(BROWSER_READS | BROWSER_ACTS)))
        if action.startswith("profile_"):
            if not desk or desk == "main":
                raise Fault("not_allowed", "Saved sign-ins belong to a private desk")
            if action == "profile_import" and (not isinstance(v.get("profile"), dict) or profile_bytes(v["profile"]) > PROFILE_MAX_BYTES):
                raise Fault("bad_value", "Invalid saved sign-ins")
            if action == "profile_sign_out" and (not isinstance(v.get("site"), str) or not re.fullmatch(r"[a-z0-9.-]{1,253}", v["site"])):
                raise Fault("bad_value", "Invalid site")
        selector, text, key, url, plan = v.get("selector"), v.get("text"), v.get("key"), None, None
        # The task's origins, when it names them: navigation outside is refused (open and link clicks up
        # front; anything else that lands outside is flagged on the result). Absent means legacy unrestricted.
        if "origins" in v and v["origins"] is None:
            raise Fault("bad_value", "origins is a list, not null")
        origins = self._clean_origins(v.get("origins"))
        if action in ("open", "page_check"):
            url = self._browser_url(v.get("url"), level, origins)
        check_widths, check_themes, check_shots = (390, 1280), ("dark", "light"), True
        if action == "page_check":
            ws = v.get("widths", [390, 1280])
            if not isinstance(ws, list) or not 1 <= len(ws) <= 3 or not all(isinstance(x, int) and not isinstance(x, bool) and 320 <= x <= 1920 for x in ws):
                raise Fault("bad_value", "widths is one to three widths from 320 to 1920")
            ts = v.get("themes", ["dark", "light"])
            if not isinstance(ts, list) or not 1 <= len(ts) <= 2 or not all(t in ("dark", "light") for t in ts):
                raise Fault("bad_value", "themes is dark, light or both")
            if "shots" in v and not isinstance(v.get("shots"), bool):
                raise Fault("bad_value", "shots is true or false")
            check_widths, check_themes, check_shots = tuple(ws), tuple(dict.fromkeys(ts)), v.get("shots", True)
        if action in ("click", "fill") and selector is not None and (not isinstance(selector, str) or not selector or len(selector) > MAX_SELECTOR):
            raise Fault("bad_value", "selector is a CSS selector of at most %d characters" % MAX_SELECTOR)
        if action == "click" and selector is None and (not isinstance(text, str) or not text.strip() or len(text) > 200):
            raise Fault("bad_value", "click takes a selector, or the text of a button or link (at most 200 characters)")
        if action == "fill":
            if selector is None:
                raise Fault("bad_value", "fill takes the selector of the field")
            if not isinstance(text, str) or len(text) > MAX_TYPE or "\x00" in text:
                raise Fault("bad_value", "text is at most %d characters" % MAX_TYPE)
        if action == "blind_fill":
            if not isinstance(v.get("request_id"), str) or not v.get("request_id") or len(v["request_id"]) > 100:
                raise Fault("bad_value", "blind fill request is invalid")
            if not isinstance(v.get("origin"), str) or not isinstance(v.get("username"), str) or not isinstance(v.get("password"), str):
                raise Fault("bad_value", "blind fill grant is invalid")
            if len(v["username"]) > 4096 or len(v["password"]) > 4096 or not isinstance(v.get("code", ""), str) or len(v.get("code", "")) > 32 or not isinstance(v.get("submit"), bool):
                raise Fault("bad_value", "blind fill grant is invalid")
        if action == "press" and key not in KEY_CODES:
            raise Fault("bad_value", "key is one of %s" % ", ".join(sorted(KEY_CODES)))
        why = expect = None
        if action == "guide":
            if not isinstance(selector, str) or not selector or len(selector) > MAX_SELECTOR:
                raise Fault("bad_value", "guide takes the selector of the one field the person should use")
            try:
                why, expect = clean_why(v.get("why")), clean_expect(v.get("expect"))
            except GuideError as e:
                raise Fault("bad_value", str(e))
        resume, held, revision, fingerprint, person_first = None, None, None, None, False
        if action == "routine":   # plan item 310: an approved routine, replayed on the page in front without a model
            def origin_ok(o):
                return bool(EXACT_HTTPS_ORIGIN.fullmatch(o)) and origins_allow(o + "/", origins)
            if "from" in v:
                raise Fault("bad_value", "a routine resumes only where it held: send the resume token it answered")
            resume = v.get("resume")
            if resume is not None:
                if not isinstance(resume, str) or not ROUTINE_RESUME.fullmatch(resume):
                    raise Fault("bad_value", "resume is the token a held routine answered")
                with self.mu:
                    held = self.routine_held.get(resume)
                if held is None or held["expires"] <= self.clock():
                    raise Fault("not_allowed", "no routine waits here under that resume token (it resumed already, "
                                "it expired or the Link restarted): start it again")
            try:
                plan = _routine.check(v.get("routine"), v.get("inputs", {}), origin_ok, KEY_CODES, MAX_TYPE,
                                      held["start"] if held else 0, v.get("confirm"))
            except _routine.RoutineError as e:
                raise Fault("bad_value", str(e))
            revision = _routine.digest(plan)
            fingerprint = hmac.new(self._routine_key, _routine.canonical(v.get("inputs", {})), hashlib.sha256).hexdigest()
            if held is not None and not (hmac.compare_digest(held["revision"], revision) and hmac.compare_digest(
                    held["inputs"], fingerprint) and held["desk"] == (desk if env else "main")):
                raise Fault("not_allowed", "the held routine was another revision, other inputs or another desk")
            # The owner's copilot (config copilot: true) puts a person's yes in front of every browser step: a routine
            # (many steps under one command) then asks the person at the machine every time, a known revision too.
            person_first = bool(v.get("confirm")) or not self._routine_known(plan, revision) or self.copilot
        width = _int(v.get("max_width"), "max_width", 320, 2560, 1280)
        # tab: the handle of the tab this command is meant for (an earlier answer's "front" or "tab"); it runs only while
        # that tab, of this browser process, is the one in front, so a popup that came forward, a restarted browser or
        # another desk's tab never takes the step. A command that names none is bound the same way to the tab its first
        # read finds (Browser._on): a click's link is checked against the task's origins on the tab it then clicks.
        want_tab = v.get("tab")
        if want_tab is not None and (action == "close" or action.startswith("profile_")
                                     or not isinstance(want_tab, str) or not TAB_HANDLE.fullmatch(want_tab)):
            raise Fault("bad_value", "tab is a handle from an earlier answer (tab-…), on a page action")

        lock_key = desk if env else "main"
        if epoch is None:
            epoch = self.browser_epoch
        desk_epoch = None
        if env:   # a desk the person took over from its live screen takes no agent step
            desk_epoch = self._desk_epoch(desk)
            self._desk_fence(desk, desk_epoch)

        taken = []   # the fence refused this step: the person took the browser over before or while it ran

        def fence():
            """The person's takeover, checked again wherever the step may have waited: on a desk the one from its live
            screen (Fault), on this machine's own browser the one from Link's window (BrowserError)."""
            if env:   # it may have waited for approval or the browser while the person took the desk over
                self._desk_fence(desk, desk_epoch)
                return
            try:
                self._browser_fence(epoch)
            except BrowserError:
                taken.append(True)
                raise

        def browser(start=True):
            """The agent's browser for this step. start=False (a guide): only one already open for this task, else
            not_ready, checked under the same lock that starts one, so a close meanwhile never leaves a blank one."""
            if env:   # on a desk: its own browser (shown on a whole desk, headless on a browser desk)
                return self._desk_browser(desk, binary, env, origins, fence=fence, start=start)
            with self.browser_mu:
                # It may have waited for this lock while the person took over: never replace or start their browser then.
                try:
                    self._browser_fence(epoch)
                except BrowserError as e:
                    raise Fault(e.code, e.message)
                if getattr(self.browser, "retired", False):
                    raise Fault("not_ready", "close this browser again before reopening it")
                if not start and (self.browser is None or not self.browser.alive() or (
                        origins is not None and self.browser.allowed_origins != tuple(origins))):
                    raise Fault("not_ready", NO_PAGE_OPEN)
                if self.browser is not None and self.browser.alive() and origins is not None and self.browser.allowed_origins != tuple(origins):
                    self._close_browser()
                if self.browser is None or not self.browser.alive():
                    b = self.browser_factory(binary, self.browser_profile, self.browser_headless)
                    self._set_task_origins(b, origins)
                    b.allow_downloads = self.effective_level() == "full"
                    with self.mu:
                        if self._generation_changed():
                            b.close()
                            raise self._fenced()
                        self.browser = b
                self._set_downloads(self.browser)
                return self.browser

        def lock():
            with self.browser_mu:
                return self.browser_locks.setdefault(lock_key, threading.Lock())

        @contextlib.contextmanager
        def fenced_lock():
            with lock():
                fence()
                yield

        def labelled(out, b):
            """Browser actions carry their receipt with them (browser.py); label it (and a requested fallback, without
            taking any extra capture) rung 3. Every answer run() gives goes through here: the browser command kind on a
            browser desk, a whole desk and the machine browser, a routine (many clicks and fills under one command), a
            close and a guide with no browser left to check. A failed command raises and carries no receipt."""
            if isinstance(out, dict) and (v.get("receipt") is True or "receipt" in out):
                method = method_for("page", own_display=bool(env),
                                    browser_headless=getattr(b, "headless", self.browser_headless))
                if isinstance(out.get("receipt"), dict):
                    out["receipt"] = {**out["receipt"], "method": method}
                elif "receipt" not in out:
                    out["receipt"] = {"available": False, "method": method}
                out["method"] = method
            return out

        def run():
            self._check_identity()
            try:
                fence()
            except BrowserError as e:
                raise Fault(e.code, e.message)
            if action == "close":
                closed = None
                if env:
                    with self._desk_lifecycle_lock(desk):
                        fence()   # it may have waited for the desk while the person took it over
                        self._check_desk_instance(desk, env)
                        self._close_desk_browser(desk)
                else:
                    closed = self.browser   # the one it closes: whether it was headed decides what the label says
                    self._close_browser()
                return labelled({"done": True}, closed)
            if action in ("guide_check", "guide_end"):
                # These never start a browser: after a close (or before any guide) there is no outline to check or end.
                with self.mu:
                    b = self.desk_browsers.get(desk) if env else self.browser
                # A browser scoped to other origins is another task's, as browser() and _desk_browser() hold: its guide
                # (the field's state, an image's size) is not this task's to read or end.
                if (b is None or not b.alive() or getattr(b, "retired", False)
                        or (origins is not None and getattr(b, "allowed_origins", None) != tuple(origins))):
                    return labelled(guide_verdict(None, None) if action == "guide_check" else {"done": True, "was_shown": False}, b)
            else:
                # A guide outlines a field on a page the agent already opened: with none open it never starts a blank
                # browser for the person to look at (nor replaces another task's), it answers "open a URL first".
                b = browser(start=action != "guide")
            sent = None
            try:
                # One action at a time in each browser; two desks' browsers act in parallel. The fence runs once the
                # lock is held and before the command binds a tab: a step that waited for the lock while the person
                # took the browser or the desk over touches nothing. On this machine's own browser the step's fence
                # then stays on, before every DevTools message, so a takeover mid-step stops it at its next one.
                step = b.step(fence) if not env and hasattr(b, "step") else contextlib.nullcontext()
                with fenced_lock(), step as sent, self._browser_command(b, want_tab):
                    if origins is not None and action == "click":
                        href = b.click_href(selector=selector, text=None if selector else text)
                        if href and not origins_allow(href, origins):
                            raise Fault("not_allowed", "the link is outside the task's origins")
                    if action == "open":
                        out = b.open(url)
                    elif action == "page_check":
                        out = b.page_check(url, check_widths, check_themes, check_shots)
                    elif action == "read":
                        out = b.read()
                    # This Browser command has no attested owner-profile transport. Never pass the
                    # private snapshot switch from command data, even for a named desk.
                    elif action == "profile_export":
                        out = b.profile_export()
                    elif action == "profile_import":
                        out = b.profile_import(v["profile"])
                    elif action == "profile_sign_out":
                        out = b.profile_sign_out(v["site"])
                    elif action == "active_origin":
                        out = b.active_origin()
                    elif action == "blind_fill":
                        try:
                            out = b.blind_fill(v["request_id"], v["origin"], v["username"], v["password"], v.get("code", ""), v["submit"])
                        finally:
                            # Python strings are immutable; overwrite the request slots and drop local references promptly.
                            for secret in ("username", "password", "code"):
                                value = v.get(secret)
                                if isinstance(value, str):
                                    v[secret] = "\x00" * len(value)
                            del value
                    elif action == "screenshot":
                        out = b.screenshot(width)
                    elif action == "guide":
                        # It may have waited for the lock behind another command: what its command really has left
                        # now bounds the drawing, so a guide past its deadline never replaces the person's outline,
                        # and one with under a second left (a routine's answer margin is not a guide's) still draws.
                        left = None if deadline is None or deadline[0] is None else deadline[0] - deadline[1]()
                        if left is not None and left <= 0:
                            raise Fault("expired", "its deadline passed while it waited for the browser: nothing was drawn")
                        out = b.guide(selector, why, expect, left=left)
                    elif action == "guide_check":
                        out = b.guide_check()
                    elif action == "guide_end":
                        out = b.guide_end()
                    elif action == "click":
                        out = b.click(selector=selector, text=None if selector else text)
                    elif action == "fill":
                        out = b.fill(selector, text)
                    elif action == "press":
                        out = b.press(key)
                    elif action == "routine":
                        return labelled(routine_run(b), b)
                    else:
                        out = b.back()
                    self._browser_result(b, out)
                    self._tab_receipt(b, out, action)
                    if isinstance(out, dict) and "text" in out and "url" in out and "watching" not in out:
                        named = watching.page(out)   # the page, named for the Now card (a post is its title)
                        if named:
                            out["watching"] = named
                    if isinstance(out, dict):
                        self._desk_stream_saw_url(out.get("url"))
                        current = out.get("url")
                        if origins is not None and isinstance(current, str) and current not in ("", "about:blank") and not origins_allow(current, origins):
                            raise Fault("not_allowed", "the browser left the task's origins")
                    return labelled(out, b)
            except BrowserError as e:
                if taken and acting and getattr(sent, "messages", 0):
                    # The takeover stopped it part way: what it already sent (a click, a key, a navigation) may have
                    # acted. "Send it again" would act twice after the hand back; the agent reads the page first.
                    raise Fault("local_stop", "the person took over this browser while this step ran: it may have acted. "
                                "Read the page once they give it back before sending it again")
                raise Fault(e.code, e.message)

        def taken_now():
            """Whether the person has taken this browser (or this desk) over since the step was sent."""
            try:
                fence()
            except (BrowserError, Fault):
                return True
            return False

        def routine_run(b):
            """Replay under the browser's lock. The receipt carries no page content, so even a browser a stop retired
            answers it: whoever sent the routine learns which step may have happened."""
            if held is not None:
                with self.mu:   # used once: a second resume of the same hold finds nothing
                    if self.routine_held.pop(resume, None) is not held:
                        raise Fault("not_allowed", "this held routine resumed already: start it again")
            if level == "ask" or person_first:   # the person at the machine approved this revision just now
                self._routine_approved(plan, revision)
            authorized = RANK["ask"] if (level == "ask" or person_first) else RANK[level]

            def guard():   # asked before every effect, not once per command
                if self._generation_changed() or getattr(b, "retired", False):
                    return "stopped"
                if taken_now():   # the person took this browser or desk over mid-replay: not one more click or fill
                    return "taken_over"
                now = self.effective_level()
                if now == "observe":
                    return "stopped"
                if RANK[now] < authorized:
                    return "level"
                if deadline is not None and deadline[1]() >= deadline[0] - ROUTINE_STEP_S:
                    return "expired"   # held while its answer can still reach the core, never after the deadline
                return None

            left = None if deadline is None else (lambda: deadline[0] - ROUTINE_ANSWER_S - deadline[1]())
            out = _routine.replay(plan, v.get("inputs", {}), b.routine_driver(left=left), held["start"] if held else 0,
                                  v.get("confirm") or [], guard=guard, uncertain=bool(held and held["uncertain"]))
            if out["state"] == "held":
                out["resume"] = self._routine_hold({"revision": revision, "inputs": fingerprint, "start": out["checkpoint"],
                                                    "uncertain": "uncertain" in out, "desk": lock_key})
            if not env and taken_now():
                # Taken over while it ran: its receipt (which step held, which may have happened) still answers, but
                # reading the tabs would be one more message to the person's browser.
                return out
            # The tab it ran on and the tab in front now, as on every browser answer (plan item 22): handles, no page
            # content. Its focus reading ends in time too, so the hold and its resume token still reach the core.
            return self._tab_receipt(b, out, action, timeout_s=None if left is None else max(0.0, left()))

        acting = action in BROWSER_ACTS

        where = "" if not env else (" on the private desk" if desk == "private" else " on desk %s" % desk)
        if action == "open":
            summary = "open %s in the browser%s" % (_plain(url), where)
        elif action == "page_check":
            summary = "check %s at %s px in the browser%s" % (_plain(url), " and ".join(str(x) for x in check_widths), where)
        elif action == "click":
            summary = "click %s in the browser%s" % (
                _plain(selector) if selector else "the %r button or link" % _plain(text)[:120], where)
        elif action == "fill":
            shown = _plain(text) if len(_plain(text)) <= 120 else None
            summary = ("type %d characters into %s in the browser%s: %r" % (len(text), _plain(selector)[:200], where, shown)
                       if shown is not None else
                       "type %d characters into %s in the browser%s, sha256 %s"
                       % (len(text), _plain(selector)[:200], where, _digest(text.encode("utf-8"))))
        elif action == "press":
            summary = "press %s in the browser%s" % (_plain(key), where)
        elif action == "back":
            summary = "go back in the browser%s" % where
        elif action == "guide":
            summary = "outline %s for the person in the browser%s: %s" % (_plain(selector)[:200], where, why)
        elif action == "routine":
            start, steps = held["start"] if held else 0, plan["steps"]
            typed = ", ".join("%s (%d characters)" % (n, len(t)) for n, t in sorted(v.get("inputs", {}).items()))
            new = "" if not person_first or self._routine_known(plan, revision) else (
                ", new on this machine: %s" % ", ".join("%s (%s%s)" % (s["id"], s["do"], ", confirm" if s.get("confirm") else "")
                                                     for s in steps)[:400])
            again = ("; step %s may have happened: it is looked at again, never sent again" % steps[start]["id"]
                     if held and held["uncertain"] else "")
            summary = "run the routine %r version %d (revision %s%s) on %s in the browser%s: steps %d to %d of %d%s%s%s" % (
                _plain(plan["name"])[:80], plan["version"], revision[:16], _plain(new), plan["origin"], where,
                start + 1, len(steps), len(steps), again,
                "; types " + typed if typed else "", "; confirms " + ", ".join(v["confirm"]) if v.get("confirm") else "")
        else:
            summary = "%s the browser%s" % (action, where)
        run.person_first = person_first
        return run, summary, acting

    def _input_tool(self):
        """xdotool on an X11 session, cliclick on macOS, else None (Wayland has no general input tool yet)."""
        if self.platform == "darwin" and self.which("cliclick"):
            return "cliclick"
        if self.platform.startswith("linux") and self.env.get("DISPLAY") and not self.env.get("WAYLAND_DISPLAY") and self.which("xdotool"):
            return "xdotool"
        return None

    def _input_op(self, tool, v, env=None, desk=None, lent=None, app=None):
        """(run, summary) for one input action; nothing touches the screen until run() (after approval at ask). With env,
        on a desk (its display; points scale to the desk's own size). tool "page": a browser desk's page, through the
        browser's pipe (points scale to the page's size). With app (plan 129, attach), inside that app's window alone: a
        point scales into the window's own box and a step with no point needs the pointer inside it (see _attach_at)."""
        action = v.get("action")
        if app is not None:
            # Inside one app nothing falls back to the whole screen: a step this machine cannot do there is refused here,
            # before the person is asked, never read from the screen around the app.
            if v.get("target") is not None:
                raise Fault("unsupported", "target is not offered inside one app yet: give x and y in the picture of its window")
            if v.get("receipt") is True:
                raise Fault("unsupported", "a receipt is not offered inside one app yet")
            if v.get("seq") is not None:
                raise Fault("bad_value", "seq names a picture of a desk: app is an app open on your own screen")
        if action not in INPUT_ACTIONS:
            raise Fault("bad_value", "action is one of %s" % ", ".join(sorted(INPUT_ACTIONS)))
        point = None
        # A point by its words (automations step 1): target "Save" clicks the middle of where "Save" is written, read
        # from the screen when the action runs (after any approval), never a guessed pixel.
        target = None
        if v.get("target") is not None:
            if action not in POINT_ACTIONS:
                raise Fault("bad_value", "target is for move, click, double_click and right_click")
            if v.get("x") is not None or v.get("y") is not None:
                raise Fault("bad_value", "give target or x and y, not both")
            if tool == "page" or lent is not None:
                raise Fault("unsupported", "target works on this machine's screen and its desks")
            target = self._find_query(v.get("target"))
        receipt = v.get("receipt") is True
        method = method_for(tool, own_display=env is not None, lent=lent is not None)
        if target is not None:
            pass
        elif action in POINT_ACTIONS or (action == "scroll" and v.get("x") is not None):
            x = _int(v.get("x"), "x", 0, 16384, None)
            y = _int(v.get("y"), "y", 0, 16384, None)
            if x is None or y is None:
                raise Fault("bad_value", "%s needs x and y" % action)
            w = _int(v.get("width"), "width", 1, 16384, None)
            h = _int(v.get("height"), "height", 1, 16384, None)
            if (w is None) != (h is None):
                raise Fault("bad_value", "width and height come together")
            point = (x, y, w, h)
        if app is not None and point:
            # Measured in the picture of the app's window (screen with app), which is all the agent may aim at: a point
            # outside it is refused here, never clamped onto the window's edge and never read as a place on the screen.
            if not point[2]:
                raise Fault("bad_value", "x and y inside one app are measured in the picture of its window (screen with app): give width and height too")
            if point[0] >= point[2] or point[1] >= point[3]:
                raise Fault("bad_value", "%d, %d is outside the %d×%d picture of %s's window: nothing outside that window is ever touched"
                            % (point[0], point[1], point[2], point[3], app))
        seq = v.get("seq")
        if seq is not None:
            # Aimed at a picture of the desk (plan item 170): mapped with that picture's own size, refused when old.
            if isinstance(seq, bool) or not isinstance(seq, int) or seq < 1:
                raise Fault("bad_value", "seq is the number of a desk's picture (its frame's seq), 1 or more")
            if point is None:
                raise Fault("bad_value", "seq is for a point given by x and y")
            if not desk:
                raise Fault("bad_value", "seq names a picture of a desk (screen with desk answers it in frame)")
            point = point[:2] + self._aimed(desk, seq, point[2], point[3])
        if action == "scroll":
            dy = _int(v.get("dy"), "dy", -20, 20, None)
            if not dy:
                raise Fault("bad_value", "scroll needs dy (clicks, -20 to 20, not 0)")
            if tool not in ("xdotool", "page"):
                raise Fault("unsupported", "scrolling needs xdotool (Linux X11)")
        if action == "type":
            text = v.get("text")
            if not isinstance(text, str) or not text or len(text) > MAX_TYPE or "\x00" in text:
                raise Fault("bad_value", "text is 1 to %d characters" % MAX_TYPE)
        if action == "key":
            keys = v.get("keys")
            if not isinstance(keys, str) or not keys or len(keys) > 64 or not set(keys) <= KEYS_OK or keys.startswith("-"):
                raise Fault("bad_value", "keys is one key or chord, for example Return or ctrl+s")
            if tool == "xdotool":
                _x11_chord(keys)   # an unknown name is refused here, before any approval, not skipped by xdotool
            elif tool == "cliclick":
                self._input_argv(tool, action, None, v)   # the same for macOS: refused before the approval
            elif tool == "page":
                try:
                    page_chord(keys)   # and for a browser desk's page, which presses only the keys it has
                except BrowserError as e:
                    raise Fault(e.code, e.message)

        def run():
            nonlocal point
            self._check_identity()
            if seq is not None:
                self._aimed(desk, seq, *point[2:])   # still the desk's picture now (after any wait for approval)?
            if tool == "page":
                out = self._on_page(desk, lambda b: self._page_input(b, action, point, v), env=env)
                # The browser's own actions carry a receipt with them (browser.py), asked for or not; label every
                # receipt that exists, and a requested one that does not, leaving plain acknowledgements untouched.
                if isinstance(out, dict) and (receipt or "receipt" in out):
                    if isinstance(out.get("receipt"), dict):
                        out["receipt"] = {**out["receipt"], "method": method}
                    elif "receipt" not in out:
                        out["receipt"] = {"available": False, "method": method}
                    out["method"] = method
                return out
            if lent is None and (target is not None or receipt):
                shot_tool = self._x11_tool() if env else self._screen_tool()
                if target is not None:
                    if not shot_tool:
                        raise Fault("unsupported", "no screen capture tool on this machine")
                    found = self._find_on_screen(shot_tool, 2560, target, env=env)
                    if not found["matches"]:
                        raise Fault("bad_value", 'no "%s" on the screen' % target[:60])
                    best = found["matches"][0]
                    point = (best["cx"], best["cy"], found["width"], found["height"])
                before = self._receipt_shot(shot_tool, env) if receipt and shot_tool else None
                out = run_point()
                if target is not None:
                    out["target"] = {"text": best["text"], "box": [best["x"], best["y"], best["w"], best["h"]],
                                     "width": found["width"], "height": found["height"]}
                if receipt:
                    got = self._receipt(shot_tool, before, env) if before is not None else {"available": False}
                    got["method"] = method
                    out["receipt"] = got
                    out["method"] = method
                return out
            if lent is not None:
                out = run_point()
                if receipt:
                    out["receipt"] = {"available": False, "method": method}
                    out["method"] = method
                return out
            return run_point()

        def run_point():
            if lent is not None:
                # A lent desktop: the same xdotool command, run inside its sandbox by its helper.
                at = self._desk_scale(point, desk) if point else None
                res = lent.xdotool(self._input_argv("xdotool", action, at, v))
                with self.mu:
                    self.input_ended = self.clock()
                if not res["ok"]:
                    raise Fault("hardware", "xdotool failed: %s" % res["err"][:200])
                out = {"done": True, "action": action}
                if at:
                    out["x"], out["y"] = at
                return out
            if app is not None:
                # One app the person has open (plan 129): their own screen, so it still waits for their stillness and its
                # typing gets the sign-in check (plan 315) like any typing there, and then it acts inside that app's
                # window and nowhere else (the window is read last, right before the keys go).
                self._person_first()
                if action == "type" or (action == "key" and _key_types(v["keys"])):
                    self._signin_on_screen(None)
                at, win = self._attach_at(app, point)
            else:
                if not env:
                    self._person_first()   # the person's own screen: never while they are using it
                if action == "type" or (action == "key" and _key_types(v["keys"])):
                    self._signin_on_screen((desk or "private") if env else None)
                at = (self._desk_scale(point, desk) if env else self._scale(tool, point)) if point else None
            argv = self._input_argv(tool, action, at, v)
            proc = self._spawn(argv, kind="input", stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                               stderr=subprocess.PIPE, start_new_session=True,
                               **({"env": env} if env else {}))
            try:
                _, err = proc.communicate(timeout=30)
            except subprocess.TimeoutExpired:
                self._kill(proc)
                raise Fault("hardware", "%s did not finish in 30 s" % tool)
            finally:
                try:
                    alive = proc.poll() is None   # the driver must not outlive the command it was approved for
                except AttributeError:
                    alive = False
                if alive:
                    self._kill(proc)
                self._forget(proc, "input")
                with self.mu:
                    self.input_ended = self.clock()
                    if not env:
                        self.screen_input_ended = self.input_ended
            if proc.returncode != 0:
                raise Fault("hardware", "%s failed: %s" % (tool, (err or b"").decode("utf-8", "replace")[:200]))
            out = {"done": True, "action": action}
            if at:
                out["x"], out["y"] = at
            if app is not None:
                out.update({"app": app, "window": win, "watching": watching.app(app)})
            return out

        where = (" on the private desk" if desk == "private" else " on desk %s" % desk) if (env or lent is not None) else ""
        if app is not None:
            where = " in %s" % app
        if action == "type":
            text = v["text"]
            shown = _plain(text) if len(_plain(text)) <= 120 else None
            summary = ("type %d characters%s: %r" % (len(text), where, shown) if shown is not None else
                       "type %d characters%s, sha256 %s" % (len(text), where, _digest(text.encode("utf-8"))))
            if desk:
                # A person may be typing a sign-in on this desk. Keep neither text nor a password digest in history.
                summary = "type %d characters%s" % (len(text), where)
        elif action == "key":
            pressed = _x11_chord(v["keys"]) if tool == "xdotool" else v["keys"]
            summary = "press %s%s%s" % (_plain(v["keys"]), " (%s)" % pressed if pressed != v["keys"] else "", where)
        elif action == "scroll":
            summary = "scroll %s %d%s" % ("up" if v["dy"] < 0 else "down", abs(v["dy"]), where)
        elif target is not None:
            summary = "%s on the text %r%s" % (action.replace("_", " "), _plain(target)[:80], where)
        else:
            x, y, w, h = point
            picture = (" of a %d×%d picture of %s" % (w, h, "its window" if app is not None else "the screen")) if w else ""
            summary = "%s at %d, %d%s%s" % (action.replace("_", " "), x, y, picture, where)
        if receipt:
            summary += ", with a receipt"
        return run, summary

    def _signin_on_screen(self, desk):
        """Plan 315 for keys typed with xdotool or cliclick: the agent's browser shown on that screen (a whole desk's,
        desk; the person's own screen, None) never gets them in a sign-in field. They go to whichever of its pages has
        the window's focus, which its pipe cannot tell, so every page it has is asked (Browser.signin_anywhere); a
        sign-in field there, or a check that cannot see or fails, refuses the keys before any goes. A headless browser
        has no window for them, and no browser is nothing to check. Other programs on that screen are not checked."""
        with self.mu:
            b = self.desk_browsers.get(desk) if desk else self.browser
        if b is None or getattr(b, "headless", True) or not b.alive():
            return
        check = getattr(b, "signin_anywhere", None)
        try:
            if check is None:
                raise BrowserError("not_allowed", "this browser cannot be checked for a sign-in field")
            check()
        except BrowserError as e:
            raise Fault("not_allowed", "nothing was typed: the agent's browser on this screen %s" % (
                "has the focus in a sign-in field (a password or a one-time code), or where the check cannot see; sign "
                "in yourself, or with a blind fill you approve in the Companion" if e.code == "not_allowed"
                else "could not be checked for a sign-in field (%s)" % e.code))

    def _aimed(self, desk, seq, width, height):
        """The size of picture seq of a desk, or a Fault: expired when the desk shows another picture now."""
        try:
            return self.desk_frames.aimed(desk, seq, width, height)
        except _frames.Stale as e:
            raise Fault("expired", str(e))
        except ValueError as e:
            raise Fault("bad_value", str(e))

    def _desk_scale(self, point, desk="private"):
        """A point in a picture of the desk, on the desk's own display (the desk the command names, at its size)."""
        x, y, w, h = point
        st = self.desks.status(desk or "private")
        if not w or not st.get("running") or not st.get("width"):
            return x, y
        return min(st["width"] - 1, round(x * st["width"] / w)), min(st["height"] - 1, round(y * st["height"] / h))

    @staticmethod
    def _page_input(b, action, point, v):
        """One input action on a browser desk's page. A point in a picture of the page scales to the page's own size;
        a scroll without a point is at the page's middle. Its typing is checked for a sign-in (plan 315)."""
        vw, vh = b.viewport()
        if point:
            x, y, w, h = point
            if w:
                x, y = round(x * vw / w), round(y * vh / h)
            x, y = min(max(0, x), vw - 1), min(max(0, y), vh - 1)
        else:
            x, y = vw // 2, vh // 2
        if action in POINT_ACTIONS:
            out = b.mouse(action, x, y)
        elif action == "scroll":
            out = b.wheel(x, y, v["dy"])
        elif action == "type":
            out = b.insert(v["text"])
        else:
            out = b.keys(v["keys"])
        out = dict(out, action=action)
        if point:
            out["x"], out["y"] = x, y
        return out

    def _screen_size(self, tool):
        """The screen's size in the units the input tool uses: pixels for xdotool, points for cliclick (a Retina
        screen's picture is twice as many pixels)."""
        if tool == "xdotool":
            out = subprocess.run(["xdotool", "getdisplaygeometry"], capture_output=True, text=True, timeout=10, env=self._tool_env())
            parts = out.stdout.split()
        else:
            out = subprocess.run(["osascript", "-e", "tell application \"Finder\" to get bounds of window of desktop"],
                                 capture_output=True, text=True, timeout=10)
            parts = [p.strip() for p in out.stdout.split(",")][2:4]
        if out.returncode != 0 or len(parts) != 2 or not all(p.isdigit() for p in parts):
            raise Fault("hardware", "could not read the screen size")
        return int(parts[0]), int(parts[1])

    def _scale(self, tool, point):
        x, y, w, h = point
        if not w:
            return x, y
        sw, sh = self.screen_size(tool)
        return min(sw - 1, round(x * sw / w)), min(sh - 1, round(y * sh / h))

    def _tool_env(self):
        env = dict(os.environ)
        env.update({k: v for k, v in self.env.items() if k in ("DISPLAY", "XAUTHORITY")})
        return env

    @staticmethod
    def _input_argv(tool, action, at, v):
        if tool == "xdotool":
            # No --sync: it waits for the pointer to leave where it was, so a move to where it already is (a fresh
            # desk's centre, the same point twice) never ends. One xdotool sends the move and the click in order on
            # one X connection, so the click still lands at the new point.
            move = ["mousemove", str(at[0]), str(at[1])] if at else []
            if action == "move":
                return ["xdotool"] + move
            if action in ("click", "double_click", "right_click"):
                button = "3" if action == "right_click" else "1"
                repeat = ["--repeat", "2"] if action == "double_click" else []
                return ["xdotool"] + move + ["click"] + repeat + [button]
            if action == "scroll":
                return ["xdotool"] + move + ["click", "--repeat", str(abs(v["dy"])), "4" if v["dy"] < 0 else "5"]
            if action == "type":
                return ["xdotool", "type", "--delay", "12", "--", v["text"]]
            return ["xdotool", "key", "--", _x11_chord(v["keys"])]
        # cliclick (macOS): c: click, dc: double, rc: right, m: move, t: type, kd/ku: modifier down/up, kp: a named key.
        if action in POINT_ACTIONS:
            verb = {"move": "m", "click": "c", "double_click": "dc", "right_click": "rc"}[action]
            return ["cliclick", "%s:%d,%d" % (verb, at[0], at[1])]
        if action == "type":
            return ["cliclick", "t:" + v["text"]]
        parts = v["keys"].split("+")
        mods = [MODIFIERS.get(p.lower()) for p in parts[:-1]]
        if None in mods:
            raise Fault("bad_value", "unknown modifier in %s" % v["keys"])
        key = parts[-1]
        if len(key) == 1:
            press = ["t:" + key]
        elif key.lower() in CLICLICK_KEYS:
            press = ["kp:" + CLICLICK_KEYS[key.lower()]]
        elif key.lower().startswith("f") and key[1:].isdigit() and 1 <= int(key[1:]) <= 16:
            press = ["kp:" + key.lower()]
        else:
            raise Fault("unsupported", "the key %s is not supported on macOS" % key)
        mods = ["cmd" if m == "super" else m for m in mods]
        return ["cliclick"] + ["kd:" + m for m in mods] + press + ["ku:" + m for m in reversed(mods)]

    # ---- screen ----------------------------------------------------------------------------------------------------
    def _screen_tool(self):
        """(name, argv builder) for this machine's screen capture, or None."""
        if self.platform == "darwin" and self.which("screencapture"):
            return ("screencapture", lambda out: ["screencapture", "-x", "-t", "png", out])
        if self.platform.startswith("linux"):
            if self.env.get("WAYLAND_DISPLAY") and self.which("grim"):
                return ("grim", lambda out: ["grim", out])
            if self.env.get("DISPLAY"):
                if self.which("import"):
                    return ("import", lambda out: ["import", "-window", "root", out])
                if self.which("scrot"):
                    return ("scrot", lambda out: ["scrot", "-o", out])
                if self.which("gnome-screenshot"):
                    return ("gnome-screenshot", lambda out: ["gnome-screenshot", "-f", out])
        return None

    # ---- an app the person has open (plan 129, attach) ----------------------------------------------------------------
    def _attach_tool(self):
        """The argv for a picture of one X11 window (wid, out), or None: attach needs X11, xdotool, xprop, xwininfo (what
        lies over the window) and import."""
        if not self.platform.startswith("linux") or not self.env.get("DISPLAY") or self.env.get("WAYLAND_DISPLAY"):
            return None
        if not all(self.which(t) for t in ("xdotool", "xprop", "xwininfo", "import")):
            return None
        return lambda wid, out: ["import", "-silent", "-window", wid, out]

    def _attach_op(self, cmd, v):
        if v.get("desk", "main") != "main" or v.get("find") is not None:
            raise Fault("bad_value", "app is an app open on your own screen: it takes no desk and no find")
        tool = self._attach_tool()
        if not self.attach_apps or tool is None:
            raise Fault("unsupported", "attaching to an app you have open is off on this machine (attach_apps, on X11)")
        if v.get("apps") is True and "app" not in v:
            return self._start(cmd, self._attach_list)
        if "apps" in v:
            raise Fault("bad_value", "apps is true to list the apps you allow, or leave it out and name one app")
        app = v.get("app")
        if not isinstance(app, str) or not _attach.APP_RE.match(app):
            raise Fault("bad_value", "app is the name of an app (its WM_CLASS, like firefox)")
        app = app.lower()
        self._attach_allowed(app)
        width = _int(v.get("max_width"), "max_width", 320, 3840, 1280)
        return self._start(cmd, lambda: self._attach_shot(tool, app, width))

    def _attach_allowed(self, app):
        # Read again right before each look and after each picture: the person's list is the only yes there is.
        if app not in self.attach_apps:
            raise Fault("not_allowed", "you have not let agents attach to %s on this machine (attach_apps)" % app)

    def _attach_list(self):
        """The apps the person allows, each open or not and in front or not; no other app and no window title."""
        env = self._tool_env()
        try:
            top = _attach.front(self.attach_run, env)
            apps = []
            for app in self.attach_apps:
                ids = _attach.windows(self.attach_run, env, app)
                apps.append({"app": app, "open": bool(ids), "front": bool(top) and top in ids})
        except _attach.AttachError as e:
            raise Fault("hardware", "could not tell which apps are open: %s" % e)
        return {"apps": apps}

    def _attach_shot(self, tool, app, width):
        """A picture of app's window alone, taken only while it is the front window and still that app's after."""
        env = self._tool_env()
        self._attach_allowed(app)
        try:
            wid = _attach.front(self.attach_run, env)
            if not wid or _attach.app_of(self.attach_run, env, wid) != app:
                if not _attach.windows(self.attach_run, env, app):
                    raise Fault("not_ready", "%s is not open on this computer" % app)
                raise Fault("not_ready", "%s is open but not in front: bring it to the front so the agent sees only it" % app)
            # In front is not enough: X11 puts whatever lies over the window (a window kept above, a panel, a popup) in
            # its picture, so a window with anything over it gives none.
            if _attach.covered(self.attach_run, env, wid):
                raise Fault("not_ready", "another window lies over %s: move it away so the agent sees only %s" % (app, app))
            shot = self._screen(("attach", lambda out: tool(wid, out)), width, env=env)
            same = _attach.front(self.attach_run, env) == wid and _attach.app_of(self.attach_run, env, wid) == app
            bare = same and not _attach.covered(self.attach_run, env, wid)
        except _attach.AttachError as e:
            raise Fault("hardware", "could not find %s's window: %s" % (app, e))
        if not same:
            raise Fault("not_ready", "%s left the front while its picture was taken: nothing was sent" % app)
        if not bare:
            raise Fault("not_ready", "another window came over %s while its picture was taken: nothing was sent" % app)
        self._attach_allowed(app)
        shot.update({"app": app, "watching": watching.app(app)})
        return shot

    def _attach_input(self, cmd, v, level):
        """Mouse and keyboard inside one app the person has open (plan 129, attach), and nowhere else on their screen.
        An acting command like any input: observe refuses it, ask waits for the person's approval, and the window is
        looked at before the person is asked (so nothing is asked for a step that cannot run) and again when it runs."""
        if v.get("desk", "main") != "main":
            raise Fault("bad_value", "app is an app open on your own screen: it takes no desk")
        tool = self._input_tool()
        if not self.attach_apps or self._attach_tool() is None or tool != "xdotool" or not self.allow_input:
            raise Fault("unsupported", "the mouse and keyboard inside an app you have open are off on this machine "
                                       "(attach_apps and allow_input, on X11 with xdotool)")
        app = v.get("app")
        if not isinstance(app, str) or not _attach.APP_RE.match(app):
            raise Fault("bad_value", "app is the name of an app (its WM_CLASS, like firefox)")
        app = app.lower()
        self._attach_allowed(app)
        copilot = self._copilot_wanted(v)
        run, summary = self._input_op(tool, v, app=app)   # every check, before any proposal or approval
        self._refuse_below_ask(level)                     # observe refuses it before the screen is looked at
        self._attach_window(app)                          # and the app must be there to act in, before anyone is asked
        if copilot:
            return self._propose(cmd, level, self._attach_input_plan(tool, v, app))
        return self._act(cmd, level, self._driving(run), summary, threaded=True)

    def _attach_input_plan(self, tool, v, app):
        """A step inside one app, proposed in words: the app's window is not outlined (its place is found when the step
        runs, inside that window), and a typing step's text can be changed by the person."""
        action = v["action"]
        step = {k: val for k, val in v.items() if k != "copilot"}
        at = (v["x"], v["y"]) if v.get("x") is not None and v.get("y") is not None else None

        def prepare():
            run, _ = self._input_op(tool, step, app=app)
            edit = None
            if action == "type":
                def edit(text):
                    again, _ = self._input_op(tool, dict(step, text=text), app=app)
                    return self._driving(again)
            say = _copilot.say_input(action, v, at=at, where=" in %s" % app, digest=_digest, plain=_plain)
            return _copilot.Plan(self._driving(run), say, edit=edit,
                                 unplaced="a step inside one app is proposed in words: its window is not outlined")
        return prepare

    def _attach_window(self, app):
        """The app's window as it is now, as (id, box), or a Fault. It must be the front window, still that app's, with
        nothing lying over it: a point inside the window's box must not land on another window, and keys must not go to
        one. A lookup that failed is an error, never "not open"."""
        env = self._tool_env()
        self._attach_allowed(app)
        try:
            wid = _attach.front(self.attach_run, env)
            if not wid or _attach.app_of(self.attach_run, env, wid) != app:
                if not _attach.windows(self.attach_run, env, app):
                    raise Fault("not_ready", "%s is not open on this computer" % app)
                raise Fault("not_ready", "%s is open but not in front: bring it to the front so the agent acts only in it" % app)
            if _attach.covered(self.attach_run, env, wid):
                raise Fault("not_ready", "another window lies over %s: move it away so nothing else takes the click" % app)
            win = _attach.box(self.attach_run, env, wid)
        except _attach.AttachError as e:
            raise Fault("hardware", "could not find %s's window: %s" % (app, e))
        return wid, {"x": win["x"], "y": win["y"], "width": win["width"], "height": win["height"]}

    def _attach_at(self, app, point):
        """Where a step inside app acts on the real screen (None: where the pointer is), and the window it stayed inside.
        A point is measured in the picture of that window (screen with app) and lands inside the window's own box; a step
        with no point (typing, a key, a scroll without one) acts where the pointer is, so the pointer must be inside the
        window too. Nothing is ever clamped onto another window or the rest of the screen."""
        _, win = self._attach_window(app)
        if point:
            x, y, w, h = point
            at = (win["x"] + min(win["width"] - 1, round(x * win["width"] / w)),
                  win["y"] + min(win["height"] - 1, round(y * win["height"] / h)))
            # A window can hang off the screen: X would hold the pointer at the screen's edge, which may be outside the
            # window, so a point in a part of the window that is not on the screen is refused, never clamped.
            try:
                sw, sh = _attach.screen(self.attach_run, self._tool_env())
            except _attach.AttachError as e:
                raise Fault("hardware", "could not read the screen size: %s" % e)
            if not (0 <= at[0] < sw and 0 <= at[1] < sh):
                raise Fault("not_ready", "that part of %s's window is off the screen: bring the window onto the screen, "
                                         "or aim inside the part that shows" % app)
            return at, win
        try:
            px, py = _attach.pointer(self.attach_run, self._tool_env())
        except _attach.AttachError as e:
            raise Fault("hardware", "could not read where the mouse pointer is: %s" % e)
        if not (win["x"] <= px < win["x"] + win["width"] and win["y"] <= py < win["y"] + win["height"]):
            raise Fault("not_ready", "the mouse pointer is outside %s's window: move it inside %s first, so the keys "
                                     "and the scroll land there" % (app, app))
        return None, win

    # ---- text on the screen and receipts (automations step 1) ----------------------------------------------------------
    @staticmethod
    def _find_query(value):
        if not isinstance(value, str) or not value.strip() or len(value) > _ocr.MAX_QUERY or "\x00" in value:
            raise Fault("bad_value", "the text to find is 1 to %d characters" % _ocr.MAX_QUERY)
        return value.strip()

    def _find_on_screen(self, tool, max_width, query, env=None):
        """Where a text is written on the screen: {width, height, matches: [{text, x, y, w, h, cx, cy, score}]}."""
        if not _ocr.available(self.which):
            raise Fault("unsupported", "finding text needs tesseract (apt install tesseract-ocr, brew install tesseract)")
        shot = self._screen(tool, max_width, env=env)
        try:
            words = _ocr.read_words(base64.b64decode(shot["content_b64"]))
        except _ocr.OcrError as e:
            raise Fault("hardware", str(e))
        return {"width": shot["width"], "height": shot["height"], "query": query, "matches": _ocr.find(words, query)}

    def _receipt_shot(self, tool, env=None):
        """A small picture of the screen before an input, for its receipt; None when there is no way to take or compare one."""
        if not self._have_pillow():
            return None
        try:
            return self._screen(tool, RECEIPT_WIDTH, env=env)
        except Fault:
            return None

    def _receipt(self, tool, before, env=None):
        """What an input changed on the screen: whether anything did, where (in the receipt picture's pixels), and a
        crop of that part after the change. "Nothing changed" usually means the input missed."""
        import io
        from PIL import Image, ImageChops
        time.sleep(RECEIPT_SETTLE_S)
        after = self._receipt_shot(tool, env)
        if after is None:
            return {"available": False}
        a = Image.open(io.BytesIO(base64.b64decode(before["content_b64"]))).convert("L")
        b_rgb = Image.open(io.BytesIO(base64.b64decode(after["content_b64"]))).convert("RGB")
        b = b_rgb.convert("L")
        if a.size != b.size:
            return {"available": True, "changed": True, "box": [0, 0, b.size[0], b.size[1]], "width": b.size[0], "height": b.size[1], "note": "the screen changed size"}
        # JPEG noise is a few levels; a real change is more.
        box = ImageChops.difference(a, b).point(lambda px: 255 if px > RECEIPT_THRESHOLD else 0).getbbox()
        out = {"available": True, "changed": bool(box), "width": b.size[0], "height": b.size[1]}
        if box:
            x0, y0, x1, y1 = box
            out["box"] = [x0, y0, x1 - x0, y1 - y0]
            pad = 12
            crop = b_rgb.crop((max(0, x0 - pad), max(0, y0 - pad), min(b.size[0], x1 + pad), min(b.size[1], y1 + pad)))
            buf = io.BytesIO()
            crop.save(buf, format="JPEG", quality=70)
            out["crop"] = {"format": "jpeg", "width": crop.size[0], "height": crop.size[1], "content_b64": base64.b64encode(buf.getvalue()).decode("ascii")}
        return out

    def _screen(self, tool, max_width, env=None):
        self._check_identity()
        # Link v0.78: on X11, ov-desk takes the picture in-process (MIT-SHM, shrunk and encoded as JPEG by
        # libjpeg-turbo) instead of a forked tool writing a PNG that Pillow opens, shrinks and encodes again. An older
        # ov-desk (no `shot`) or any failure falls back to the tool.
        native = self._native_shot(tool, max_width, env)
        if native is not None:
            return native
        fd, out = tempfile.mkstemp(prefix="openvibe-screen-", suffix=".png")
        os.close(fd)
        proc = None
        try:
            proc = self._spawn(tool[1](out), kind="capture", stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                               stderr=subprocess.PIPE, start_new_session=True, **({"env": env} if env else {}))
            try:
                _, err = proc.communicate(timeout=15)
            except subprocess.TimeoutExpired:
                self._kill(proc)
                raise Fault("hardware", "the screen capture did not finish in 15 s")
            if proc.returncode != 0 or not os.path.getsize(out):
                raise Fault("hardware", "screen capture failed: %s" % (err or b"").decode("utf-8", "replace")[:200])
            return self._encode(out, max_width)
        finally:
            if proc is not None:
                self._forget(proc, "capture")
            if os.path.exists(out):
                os.unlink(out)

    def _native_shot(self, tool, max_width, env=None):
        """The screen as ov-desk takes it, or None (not X11, no ov-desk, OPENVIBE_SCREEN_SHOT=0, or it failed). Raises
        local_stop or expired when a stop came or the command's deadline passed meanwhile: then no picture at all, not
        one from a fallback."""
        if tool is None or tool[0] not in ("import", "scrot", "gnome-screenshot") or self.env.get("OPENVIBE_SCREEN_SHOT") == "0":
            return None
        exe = self._native_display()
        if not exe or not os.path.basename(exe).startswith("ov-desk") or getattr(self, "_shot_unsupported", False):
            return None
        e = env or self.env
        life = self._shot_life()
        if self.env.get("OPENVIBE_SCREEN_SHOTS_KEEP") == "1":
            kept = self._kept_shot(exe, e, max_width, life)
            if kept is not None:
                return kept
            self._shot_current(life)
        left = life["end"] - time.monotonic()
        if left <= 0:
            return None   # the one deadline went to the kept helper: the tool takes it, as when `shot` fails
        argv = [exe, "shot", "-display", e.get("DISPLAY", ":0"), "-max-width", str(int(max_width)), "-max-bytes", str(SCREEN_MAX_BYTES)]
        try:
            out = subprocess.run(argv, capture_output=True, timeout=left, env=dict(e))
        except (OSError, subprocess.SubprocessError):
            return None
        self._shot_current(life)   # taken across a stop or past the deadline: dropped
        if out.returncode == 2:
            self._shot_unsupported = True   # an ov-desk older than v0.78
            return None
        if out.returncode != 0:
            return None
        try:
            doc = json.loads(out.stdout)
        except ValueError:
            return None
        return self._shot_picture(doc, max_width)

    def _shot_life(self):
        """What a picture belongs to: the stop generation its command runs in, the command's deadline (on the
        monotonic clock) and the one deadline of the whole picture (SHOT_DEADLINE_S, never past the command's)."""
        gen = self._gate_generation()
        if gen is None:
            with self.mu:
                gen = self.generation
        now = time.monotonic()
        expires, clock = getattr(self._gate, "expires", None), getattr(self._gate, "clock", None)
        cmd_end = None
        if expires is not None and clock is not None:
            try:
                cmd_end = now + (expires - clock())
            except TypeError:
                cmd_end = None
        end = now + SHOT_DEADLINE_S if cmd_end is None else min(now + SHOT_DEADLINE_S, cmd_end)
        return {"gen": gen, "cmd_end": cmd_end, "end": end}

    def _shot_current(self, life):
        """Raise when the picture's lifecycle is over: a stop since it began, or its command's deadline passed."""
        with self.mu:
            if life["gen"] != self.generation:
                raise Fault("local_stop", "stopped on the machine while the screen was taken")
        if life["cmd_end"] is not None and time.monotonic() >= life["cmd_end"]:
            raise Fault("expired", "its deadline passed while the screen was taken")

    @staticmethod
    def _shot_picture(doc, max_width, rid=None):
        """An ov-desk answer as a picture, or None unless it is one: (for the kept helper) the answer to request rid,
        ok, a JPEG of a sane size no wider than asked, in base64 that decodes to a JPEG."""
        if not isinstance(doc, dict):
            return None
        if rid is not None and (type(doc.get("id")) is not int or doc["id"] != rid or doc.get("ok") is not True):
            return None
        w, h, b64 = doc.get("width"), doc.get("height"), doc.get("content_b64")
        if doc.get("format") != "jpeg" or type(w) is not int or type(h) is not int or not isinstance(b64, str):
            return None
        if not (0 < w <= max(64, int(max_width)) and 0 < h <= 32768) or not b64:
            return None
        try:
            pic = base64.b64decode(b64, validate=True)
        except ValueError:
            return None
        if not pic.startswith(b"\xff\xd8"):
            return None
        return {"format": "jpeg", "width": w, "height": h, "content_b64": b64}

    def _kept_shot(self, exe, env, max_width, life):
        """The screen from one kept `ov-desk shots` helper, or None (then `ov-desk shot` runs once, as before). Off
        unless OPENVIBE_SCREEN_SHOTS_KEEP=1. A find or an input's two receipt pictures then start no process each: the
        helper keeps the display open and answers a JSON line per picture. The helper belongs to the stop generation it
        was started in: a stop, a plugin exit (which stops first) or SHOTS_IDLE_S without a picture retires it, and a
        helper from before a stop is never asked again. Everything here keeps to life's one deadline; an answer that is
        not exactly this request's picture retires the helper (its pipe can no longer be trusted)."""
        if getattr(self, "_shots_unsupported", False) or not hasattr(os, "read"):
            return None
        key = (exe, env.get("DISPLAY", ":0"), env.get("XAUTHORITY", ""))
        # Another picture may hold the helper (and wait for it up to its own deadline): this one waits only within its own.
        if not self._shots_mu.acquire(timeout=max(0.0, life["end"] - time.monotonic())):
            self._shot_current(life)
            return None
        try:
            return self._kept_shot_locked(exe, env, key, max_width, life)
        except Fault:
            with self.mu:
                stopped = self._shots is not None and self._shots["gen"] != self.generation
            if stopped:   # the stop could not tidy up while this picture held the lock: it is done here
                self._end_kept_shots_locked()
            raise
        finally:
            self._shots_mu.release()

    def _kept_shot_locked(self, exe, env, key, max_width, life):
        for _ in range(2):   # a helper that ended while idle is started once more
            self._shot_current(life)
            srv = self._shots
            if srv is not None and (srv["key"] != key or srv["gen"] != life["gen"] or srv["proc"].poll() is not None
                                    or time.monotonic() - srv["used"] >= SHOTS_IDLE_S):
                self._end_kept_shots_locked()
                srv = None
            if srv is None:
                srv = self._start_kept_shots(exe, env, key, life)
                if srv is None:
                    return None
            srv["id"] += 1
            rid, srv["used"] = srv["id"], time.monotonic()
            line = json.dumps({"id": rid, "max_width": int(max_width), "max_bytes": SCREEN_MAX_BYTES})
            try:
                srv["proc"].stdin.write((line + "\n").encode())
                srv["proc"].stdin.flush()
            except (OSError, ValueError):
                self._end_kept_shots_locked()
                continue
            doc = self._kept_line(srv, life["end"])
            if doc is None or srv["buf"]:
                self._end_kept_shots_locked()   # it ended, hung, said more than one line or something not JSON
                if doc is None and time.monotonic() < life["end"]:
                    continue
                self._shot_current(life)
                return None
            pic = self._shot_picture(doc, max_width, rid)
            if pic is None:
                self._end_kept_shots_locked()
                self._shot_current(life)
                return None
            srv["used"] = time.monotonic()
            self._shot_current(life)   # a picture taken across a stop or past the deadline is dropped
            return pic
        return None

    def _start_kept_shots(self, exe, env, key, life):
        argv = [exe, "shots", "-display", key[1], "-idle-seconds", str(SHOTS_IDLE_S)]
        try:
            proc = self._spawn(argv, kind="capture", generation=life["gen"], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                               stderr=subprocess.DEVNULL, start_new_session=True, env=dict(env))
        except OSError:
            return None
        srv = {"key": key, "proc": proc, "buf": b"", "id": 0, "gen": life["gen"], "used": time.monotonic()}
        self._shots = srv
        hello = self._kept_line(srv, min(life["end"], time.monotonic() + 5))
        if not isinstance(hello, dict) or hello.get("ready") is not True or hello.get("helper") != "ov-desk" or srv["buf"]:
            if hello is None:   # it closed its output: let an ov-desk without `shots` say so (exit 2) before the kill
                try:
                    proc.wait(timeout=max(0.0, min(1.0, life["end"] - time.monotonic())))
                except subprocess.TimeoutExpired:
                    pass
            self._end_kept_shots_locked()
            if proc.returncode == 2:
                self._shots_unsupported = True   # an ov-desk without `shots`: `shot` once per picture, as before
            return None
        return srv

    @staticmethod
    def _kept_line(srv, end):
        """The helper's next JSON line before the monotonic instant end, or None (it ended, hung, sent a line too long
        to be a picture, or something else)."""
        import select
        fd = srv["proc"].stdout.fileno()
        while b"\n" not in srv["buf"]:
            left = end - time.monotonic()
            if left <= 0 or len(srv["buf"]) > SHOTS_LINE_MAX or not select.select([fd], [], [], left)[0]:
                return None
            chunk = os.read(fd, 1 << 16)
            if not chunk:
                return None
            srv["buf"] += chunk
        line, srv["buf"] = srv["buf"].split(b"\n", 1)
        if len(line) > SHOTS_LINE_MAX:
            return None
        try:
            doc = json.loads(line)
        except ValueError:
            return None
        return doc if isinstance(doc, dict) else None

    def _retire_kept_shots(self, idle=False):
        """A stop or a plugin exit (which stops first) ends the kept helper now: the kill comes first and needs no
        lock, so a picture being asked for sees the pipe close at once and its thread tidies up (it holds the lock).
        idle (poll): only a helper no picture is using and none asked of for SHOTS_IDLE_S."""
        if idle:
            if not self._shots_mu.acquire(blocking=False):
                return   # a picture is being taken: it is not idle
            try:
                srv = self._shots
                if srv is not None and time.monotonic() - srv["used"] >= SHOTS_IDLE_S:
                    self._end_kept_shots_locked()
            finally:
                self._shots_mu.release()
            return
        srv = self._shots
        if srv is None:
            return
        if srv["proc"].poll() is None:
            self._kill(srv["proc"])
        if self._shots_mu.acquire(blocking=False):
            try:
                if self._shots is srv:
                    self._end_kept_shots_locked()
            finally:
                self._shots_mu.release()

    def _end_kept_shots_locked(self):
        srv, self._shots = self._shots, None
        if srv is None:
            return
        proc = srv["proc"]
        if proc.poll() is None:
            self._kill(proc)
        try:
            proc.wait(timeout=2)
        except subprocess.TimeoutExpired:
            pass
        for f in (proc.stdin, proc.stdout):
            try:
                f.close()
            except OSError:
                pass
        self._forget(proc, "capture")

    # ---- the live screen --------------------------------------------------------------------------------------------
    @staticmethod
    def _have_pillow():
        try:
            import PIL.Image  # noqa: F401
        except ImportError:
            return False
        return True

    @staticmethod
    def _native_jpeg(tool, path):
        """The capture tool writing JPEG itself (for machines without Pillow), or None when it only writes PNG."""
        name = tool[0]
        if name == "screencapture":
            return ["screencapture", "-x", "-t", "jpg", path]
        if name == "grim":
            return ["grim", "-t", "jpeg", "-q", str(STREAM_QUALITY), path]
        if name == "import":
            return ["import", "-silent", "-window", "root", "-quality", str(STREAM_QUALITY), path]
        if name == "scrot":
            return ["scrot", "-o", "-q", str(STREAM_QUALITY), path]
        return None

    def _stream_capable(self, tool):
        return self._have_pillow() or self._native_jpeg(tool, "x.jpg") is not None

    # ---- the agent's desk stream (Agent Streams S1) ---------------------------------------------------------------
    def _desk_stream_op(self, cmd, v, level):
        """desk.stream: start/stop/status/curtain one agent stream. The core mints the wpt_ ticket and publishes; the
        plugin says how to capture and runs the curtain's detectors (fail closed)."""
        action = v.get("action")
        if action == "status":
            return self._desk_stream_status()
        if action == "stop":
            return {"streaming": False, "stopped": self._stop_desk_stream("stopped by its owner", sid=v.get("sid"))}
        if action == "curtain":
            with self.desk_stream_mu:
                st = self.desk_stream
            if st is None or (v.get("sid") is not None and st["sid"] != v["sid"]):
                raise Fault("not_ready", "no desk stream is running")
            up = v.get("up") is True
            reason = v.get("reason") if v.get("reason") in ("manual", "site", "detector") else "manual"
            if up:
                st["curtain"].raise_(reason)
            else:
                st["curtain"].lower()
            return self._desk_stream_status()
        if action != "start":
            raise Fault("bad_value", "action is start, stop, status or curtain")
        if not self.allow_desk_stream:
            raise Fault("unsupported", "this machine does not stream its desks (allow_desk_stream is off)")
        if self._shared():
            raise Fault("not_allowed", "a desk host for other people shows a desk as pictures, never live")
        desk = v.get("desk") or "main"
        if desk == "main":
            return self._start_desk_stream(v, desk, None)
        env = self._desk_env({"desk": desk})
        with self._desk_lifecycle_lock(desk):
            self._check_desk_instance(desk, env)
            return self._start_desk_stream(v, desk, env)

    def _start_desk_stream(self, v, desk, env):
        with self.mu:
            generation = self.generation
            if self.runtime is not None and self.runtime.estopped:
                raise Fault("local_stop", "stopped on the machine")
        allow_sites = v.get("allow_sites")
        if not isinstance(allow_sites, list):
            allow_sites = self.desk_stream_allow_sites
        allow_sites = [u for u in allow_sites if isinstance(u, str) and u][:50]
        self._stop_desk_stream("replaced")
        browser_desk = desk != "main" and self.desks.kind(desk) == "browser"
        screencast = None
        if browser_desk:
            status = self.desks.status(desk)
            width, height = status.get("width") or 1280, status.get("height") or 800
            browser = self._desk_browser(desk, env=env)
            try:
                screencast = PageScreencast(browser, width=width, height=height).start()
            except ValueError as e:
                raise Fault("unsupported", str(e))
            capture = {"kind": "browser", "pipe": screencast.fifo, "width": width, "height": height}
        else:
            if desk == "main":
                if not self.allow_screen_stream:
                    raise Fault("unsupported", "this machine does not show its screen (allow_screen_stream is off)")
                if not self._screen_tool():
                    raise Fault("unsupported", "no screen capture tool on this machine")
                env = self.env
                width, height = self._display_size(env)
            else:
                status = self.desks.status(desk)
                width, height = status.get("width") or 1280, status.get("height") or 800
            try:
                capture = desktop_capture(self.platform, env, width, height,
                                          ffmpeg=self.which("ffmpeg") or "ffmpeg")
            except ValueError as e:
                raise Fault("unsupported", str(e))
        sid = v.get("sid")  # Core supplies its unique stream id before the capture is started.
        if not isinstance(sid, str) or not (1 <= len(sid) <= 128):
            sid = os.urandom(8).hex()
        current_url = (lambda: browser.last_navigation) if browser_desk else None
        detectors = self._desk_stream_detectors(allow_sites, env if not browser_desk else None, current_url,
                                                desk_env=env if desk != "main" and not browser_desk else None)
        curtain = Curtain(detectors=list(detectors.values()),
                          on_change=lambda up, reason: self._desk_stream_curtain_changed(sid, up, reason))
        # Fail closed: the picture starts blank and only clears after every detector has been clear for two seconds.
        curtain.raise_("detector")
        curtain.start()
        hotkey = Hotkey(self._desk_stream_toggle, self.desk_stream_hotkey)
        hotkey.start()
        if self._sigusr1_old is None:
            self._sigusr1_old = install_sigusr1(self._desk_stream_toggle)
        st = {"sid": sid, "desk": desk, "capture": capture, "screencast": screencast,
              "curtain": curtain, "hotkey": hotkey, "detectors": detectors, "allow_sites": allow_sites,
              "since": self.clock()}
        stop = threading.Event()
        st["heartbeat"], st["heartbeat_thread"] = stop, threading.Thread(
            target=self._desk_stream_heartbeat, args=(st, stop), name="computer-curtain-beat", daemon=True)
        with self.mu:
            stopped = generation != self.generation or (self.runtime is not None and self.runtime.estopped)
            if not stopped:
                with self.desk_stream_mu:
                    self.desk_stream = st
                    st["heartbeat_thread"].start()
        if stopped:
            self._dispose_desk_stream(st, "stopped on the machine")
            raise Fault("local_stop", "stopped on the machine")
        return {"streaming": True, "sid": st["sid"], "capture": capture, "curtain": curtain.snapshot(),
                "detectors": sorted(detectors), "hotkey": self.desk_stream_hotkey}

    def _desk_stream_heartbeat(self, st, stop):
        """Tell the core the curtain state every second. Its watchdog blanks the desk if this goes quiet for two
        seconds, so a hung plugin cannot leave a picture up; a clear state still has to last two seconds there."""
        while not stop.is_set():
            if self._desk_cast_finished(st):
                return
            snap = st["curtain"].snapshot()
            try:
                self.emit_event("curtain", sid=st["sid"], up=bool(snap["up"]),
                                reason=snap["reason"] or "detector", heartbeat=True)
            except Exception:
                pass
            stop.wait(DESK_STREAM_HEARTBEAT_S)

    def _desk_stream_status(self):
        with self.desk_stream_mu:
            st = self.desk_stream
        if st is None or self._desk_cast_finished(st):
            return {"streaming": False}
        out = {"streaming": True, "sid": st["sid"], "desk": st["desk"], "capture": st["capture"],
               "curtain": st["curtain"].snapshot(), "detectors": sorted(st["detectors"]), "allow_sites": st["allow_sites"]}
        cast = st.get("screencast")
        if cast is not None:
            out["page"] = cast.status()
        return out

    def _desk_cast_finished(self, st):
        cast = st.get("screencast")
        if cast is None or not cast.finished.is_set():
            return False
        self._stop_desk_stream("browser capture exited", expected=st)
        return True

    def _stop_desk_stream(self, reason, desk=None, browser=None, sid=None, expected=None):
        with self.desk_stream_mu:
            st = self.desk_stream
            if (st is None or (desk is not None and st["desk"] != desk)
                    or (sid is not None and st["sid"] != sid) or (expected is not None and st is not expected)):
                return False
            if browser is not None and getattr(st.get("screencast"), "browser", None) is not browser:
                return False
            self.desk_stream = None
            st["heartbeat"].set()
        # End the matching publisher even if ffmpeg is paused (there need not be a FIFO reader).
        # Local cleanup must finish even when the link carrying the event has closed.
        try:
            self.emit_event("desk_stream_ended", sid=st["sid"])
        except Exception:
            pass
        self._dispose_desk_stream(st, reason)
        return True

    def _dispose_desk_stream(self, st, reason):
        beat = st.get("heartbeat")
        if beat is not None:
            beat.set()
        cast = st.get("screencast")
        if cast is not None:
            cast.stop()
        thread = st.get("heartbeat_thread")
        if thread is not None and thread is not threading.current_thread() and thread.is_alive():
            thread.join(1.0)
        st["hotkey"].stop()
        st["curtain"].stop()
        for det in st["detectors"].values():
            close = getattr(det, "close", None)
            if close is not None:
                try:
                    close()   # a desk's focus helper ends with its stream
                except Exception:  # noqa: BLE001 - the rest of the teardown still runs
                    pass
        if self._sigusr1_old is not None:
            try:
                signal.signal(signal.SIGUSR1, self._sigusr1_old)
            except (ValueError, OSError):
                pass  # a background exit leaves the no-op handler for the next main-thread start/stop
            else:
                self._sigusr1_old = None
        self.log("desk stream ended (%s)", reason)

    def _desk_stream_detectors(self, allow_sites, env=None, current_url=None, desk_env=None):
        wanted = self.desk_stream_detectors or ("password_field", "secret_file", "env_print", "site")
        out = {}
        if "password_field" in wanted:
            # The walk stops while the person types (18.1#7): no accessibility reading under their hands.
            # A whole desk's focus is on that desk's own AT-SPI bus, never the plugin's (the owner's): a desk without
            # one is unsure, so its curtain stays up (DESK-02).
            probe = DeskFocusProbe(desk_env) if desk_env is not None else None
            out["password_field"] = PasswordFieldDetector(probe=probe, person_active=self._person_active_now)
        if "secret_file" in wanted:
            out["secret_file"] = SecretFileDetector(window=(lambda: _active_window(env)) if env else None)
        if "env_print" in wanted:
            out["env_print"] = EnvPrintDetector()
        if "site" in wanted and allow_sites:
            out["site"] = SiteDetector(allow_sites, current_url=current_url)
        return out

    def _desk_stream_curtain_changed(self, sid, up, reason):
        self.emit_event("curtain", sid=sid, up=bool(up), reason=reason)
        self.log("curtain %s (%s)", "up" if up else "down", reason)

    def _desk_stream_toggle(self, _reason="manual"):
        with self.desk_stream_mu:
            st = self.desk_stream
        if st is None:
            return
        if st["curtain"].snapshot()["up"]:
            st["curtain"].lower()
        else:
            st["curtain"].raise_("manual")

    def _desk_stream_saw_path(self, path):
        with self.desk_stream_mu:
            st = self.desk_stream
        if st is not None and "secret_file" in st["detectors"]:
            st["detectors"]["secret_file"].saw_path(path)

    def _desk_stream_saw_output(self, argv, out):
        with self.desk_stream_mu:
            st = self.desk_stream
        if st is None or "env_print" not in st["detectors"]:
            return
        text = ""
        if isinstance(out, dict):
            text = (out.get("stdout") or "") + "\n" + (out.get("stderr") or "")
        st["detectors"]["env_print"].saw_output(argv, text)
        if "secret_file" in st["detectors"]:
            for a in argv:
                st["detectors"]["secret_file"].saw_path(a)

    def _desk_stream_saw_url(self, url):
        with self.desk_stream_mu:
            st = self.desk_stream
        if st is not None and "site" in st["detectors"]:
            st["detectors"]["site"].saw_url(url)

    def _display_size(self, env):
        """The display's pixel size for x11grab, or 1920×1080 where there is no xdotool."""
        if not (env or {}).get("DISPLAY"):
            return 1920, 1080
        try:
            r = subprocess.run(["xdotool", "getdisplaygeometry"], capture_output=True, text=True, timeout=3,
                               env=self._child_env(env) if env is not None else None)
            w, h = [int(x) for x in r.stdout.split()]
            if w >= 320 and h >= 180:
                return w, h
        except (OSError, ValueError, subprocess.SubprocessError):
            pass
        return 1920, 1080

    def _screen_stream(self, v, env=None, desk=None, page=False):
        action = v.get("action")
        if action == "stop":
            # With a sid, the core ends only that capture: one whose start it did not publish, never a newer one.
            sid = v.get("sid")
            if sid is not None and (not isinstance(sid, str) or not sid):
                raise Fault("bad_value", "sid is the id of a screen stream")
            return {"streaming": False, "stopped": self._end_stream_for(v, "stopped by its owner", sid=sid)}
        if action != "start":
            raise Fault("bad_value", "action is start or stop")
        with self.mu:   # refused before anything is prepared; checked again as it ends the old one
            self._grant_spares_held(v)
        if not self.allow_screen_stream:
            raise Fault("unsupported", "this machine does not show its screen live (allow_screen_stream is off)")
        if self.runtime is not None and self.runtime.estopped:
            raise Fault("local_stop", "stopped on the machine")
        # ov-desk shows the main screen itself where it can (Link v0.75): no capture tool or Pillow is needed then.
        native = None if (env or page) else self._native_stream()
        if not native:
            tool = ("page", None) if page else (self._x11_tool() if env else self._screen_tool())
            if not tool:
                raise Fault("unsupported", "no screen capture tool on this machine")
            if not page and not self._stream_capable(tool):
                raise Fault("unsupported", "%s only writes PNG: install Pillow (pip install pillow) to show the screen live" % tool[0])
        seconds = _int(v.get("seconds"), "seconds", 30, 1800, 600)
        fps = _int(v.get("fps"), "fps", 1, 5, 2)
        self._end_stream_for(v, "replaced")
        if native:
            # ov-desk shows the screen itself (Link v0.75): the core runs `ov-desk stream` (MIT-SHM and H.264 in one
            # process, 15 a second) and this plugin only keeps the stream's time and its ending.
            stream = {"sid": os.urandom(8).hex(), "until": self.clock() + seconds, "fps": fps, "tool": ("ov-desk", None),
                      "dir": None, "stop": threading.Event(), "env": None, "desk": None, "capture": None, "native": True}
            stream["thread"] = threading.Thread(target=self._stream_wait, args=(stream,), name="computer-screen-stream",
                                                daemon=True)
            with self.stream_mu:
                self.stream = stream
            stream["thread"].start()
            self._notify_stream(seconds)
            # sid_scoped: this plugin's frames name their capture and a stop with a sid ends only that one, so the core
            # may rely on both (a plugin without it gets neither).
            return {"streaming": True, "sid": stream["sid"], "seconds": seconds, "fps": fps, "tool": "ov-desk",
                    "desk": "main", "native": native, "sid_scoped": True}
        frames = tempfile.mkdtemp(prefix="openvibe-screen-stream-")  # 0700, this account only
        stream = {"sid": os.urandom(8).hex(), "until": self.clock() + seconds, "fps": fps, "tool": tool, "dir": frames,
                  "stop": threading.Event(), "env": env, "desk": desk, "capture": None}
        stream["thread"] = threading.Thread(target=self._stream_loop, args=(stream,), name="computer-screen-stream",
                                            daemon=True)
        with self.stream_mu:
            self.stream = stream
        stream["thread"].start()
        if not env:   # the private desk is not the owner's screen: nothing of theirs goes live
            self._notify_stream(seconds)
        return {"streaming": True, "sid": stream["sid"], "seconds": seconds, "fps": fps, "tool": tool[0],
                "desk": (desk or "private") if env else "main", "sid_scoped": True}

    def _native_stream(self):
        """ov-desk for the live screen, where it can show it: an X11 session (DISPLAY, no WAYLAND_DISPLAY) on Linux with
        ov-desk installed (OPENVIBE_DESK_EXE, else on PATH) → {exe, display, xauthority}, else None (the frames path)."""
        if not self.platform.startswith("linux") or self.env.get("WAYLAND_DISPLAY") or not self.env.get("DISPLAY"):
            return None
        if str(self.env.get("OPENVIBE_SCREEN_NATIVE", "1")).lower() in ("0", "false", "no", "off"):
            return None
        exe = self.env.get("OPENVIBE_DESK_EXE") or self.which("ov-desk")
        if not exe or os.path.basename(exe) != "ov-desk" or not os.path.isabs(exe):
            return None
        out = {"exe": exe, "display": self.env["DISPLAY"]}
        if self.env.get("XAUTHORITY"):
            out["xauthority"] = self.env["XAUTHORITY"]
        return out

    def _stream_wait(self, stream):
        """A native stream's time: the core shows the screen; this ends it on time or on stop, and says so."""
        reason = "time is up"
        try:
            while not stream["stop"].is_set():
                left = stream["until"] - self.clock()
                if left <= 0:
                    break
                stream["stop"].wait(min(left, 1.0))
        finally:
            with self.stream_mu:
                if self.stream is stream:
                    self.stream = None
            self.emit_event("screen_stream_ended", sid=stream["sid"], reason=stream.get("reason") or reason, frames=0)

    def _grant_spares_held(self, v):
        """A start or stop another machine's grant sent (the core says so: by machine) never ends a live screen the
        person took a desk over from: the hold ends with that live screen, and the desk would be the agents' again.
        Called holding self.mu."""
        if v.get("by") != "machine":
            return
        stream = self.stream
        if stream is not None and not stream["stop"].is_set() and stream["sid"] in self.desks_held.values():
            raise Fault("not_allowed", "the person took over a desk from this live screen: another machine's grant "
                                       "does not end or replace it")

    def _end_stream_for(self, v, reason, sid=None):
        """_end_stream for a screen_stream start or stop (a stop with a sid ends only that capture). From another
        machine's grant the check that no desk is held from it and the ending are one step under self.mu, which a take
        holds too: a take either lands first (refused here) or finds the live screen ended."""
        if v.get("by") != "machine":
            return self._end_stream(reason, sid=sid)
        with self.mu:
            self._grant_spares_held(v)
            with self.stream_mu:
                stream = self.stream
            ended = self._end_stream(reason, join=False, sid=sid)
        thread = stream.get("thread") if ended and stream is not None else None
        if thread is not None and thread is not threading.current_thread() and thread.is_alive():
            thread.join(CAPTURE_JOIN_S)
        return ended

    def _end_stream(self, reason, desk=None, join=True, sid=None):
        """End the matching live screen (by desk or by its sid), if one runs; do not join a page capture while holding
        its lifecycle lock."""
        with self.stream_mu:
            stream = self.stream
            if stream is None or (desk is not None and stream["desk"] != desk) or (sid is not None and stream["sid"] != sid):
                return False
            self.stream = None
            stream["reason"] = reason
            stream["stop"].set()
        capture = stream.get("capture")
        if capture is not None:
            self._kill(capture)
        thread = stream.get("thread")
        if join and thread is not None and thread is not threading.current_thread() and thread.is_alive():
            thread.join(CAPTURE_JOIN_S)
        return True

    def _stream_loop(self, stream):
        period = 1.0 / stream["fps"]
        n, failures, reason = 0, 0, "time is up"
        try:
            while not stream["stop"].is_set():
                started = self.clock()
                if started >= stream["until"]:
                    break
                path = os.path.join(stream["dir"], "frame-%d.jpg" % (n % 3))  # the core reads each one at once
                try:
                    self._stream_frame(stream["tool"], path, env=stream.get("env"), desk=stream.get("desk"), stream=stream)
                    if stream["stop"].is_set():
                        break
                    n += 1
                    failures = 0
                    # The core publishes a frame only for the capture whose sid its start's answer named.
                    self.emit_video(path, stream="screen", sid=stream["sid"])
                except Fault as f:
                    failures += 1
                    if failures >= STREAM_MAX_FAILURES:
                        reason = "the screen capture failed: %s" % f.message
                        break
                stream["stop"].wait(max(0.0, period - (self.clock() - started)))
        finally:
            shutil.rmtree(stream["dir"], ignore_errors=True)
            with self.stream_mu:
                if self.stream is stream:
                    self.stream = None
            # The core ends the stream with the same id (a newer one that replaced it carries its own).
            self.emit_event("screen_stream_ended", sid=stream["sid"], reason=stream.get("reason") or reason, frames=n)

    def _stream_frame(self, tool, path, env=None, desk=None, stream=None):
        """One JPEG frame of the screen at path, at most STREAM_WIDTH wide when Pillow can resize it. On a browser desk,
        a picture of its page from the browser itself (JPEG and scaled there: no capture tool, no Pillow)."""
        if tool[0] == "page":
            # Not under the desk's action lock: the live view keeps moving while an action waits for a page to load.
            try:
                b = self._desk_browser(desk, env=env)
                self._browser_result(b, b.frame(path, STREAM_WIDTH, STREAM_QUALITY))
            except BrowserError as e:
                raise Fault(e.code, e.message)
            return
        if self._have_pillow():
            fd, png = tempfile.mkstemp(prefix="openvibe-screen-", suffix=".png")
            os.close(fd)
            try:
                self._capture(tool[1](png), env=env, owner=stream)
                from PIL import Image
                with Image.open(png) as im:
                    im = im.convert("RGB")
                    if im.width > STREAM_WIDTH:
                        im = im.resize((STREAM_WIDTH, max(1, round(im.height * STREAM_WIDTH / im.width))))
                    im.save(path + ".part", "JPEG", quality=STREAM_QUALITY)
                os.replace(path + ".part", path)
            finally:
                if os.path.exists(png):
                    os.unlink(png)
            return
        self._capture(self._native_jpeg(tool, path + ".part.jpg"), env=env, owner=stream)
        os.replace(path + ".part.jpg", path)

    def _capture(self, argv, env=None, owner=None):
        """One screen capture process, tracked so a stream stop can kill it and join its frame loop."""
        proc = self._spawn(argv, kind="capture", stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                           stderr=subprocess.PIPE, start_new_session=True, **({"env": env} if env else {}))
        if owner is not None:
            with self.stream_mu:
                owner["capture"] = proc
        try:
            try:
                _, err = proc.communicate(timeout=10)
            except subprocess.TimeoutExpired:
                self._kill(proc)
                raise Fault("hardware", "the screen capture did not finish in 10 s")
            if proc.returncode != 0:
                raise Fault("hardware", (err or b"").decode("utf-8", "replace")[:200] or "the capture tool failed")
        finally:
            self._forget(proc, "capture")
            if owner is not None:
                with self.stream_mu:
                    if owner.get("capture") is proc:
                        owner["capture"] = None

    def _notify_stream(self, seconds):
        """Say on the desktop that the screen is live, and how to end it (config `notify`). Best effort."""
        if not self.notify:
            return
        title = "Your screen is live on OpenVibe"
        body = "Shown to your own account for %d min. Run `openvibe-link stop` to end it now." % max(1, seconds // 60)
        argv = None
        if self.platform.startswith("linux") and (self.env.get("DISPLAY") or self.env.get("WAYLAND_DISPLAY")) and self.which("notify-send"):
            argv = ["notify-send", "--app-name=OpenVibe Link", "--", title, body]
        elif self.platform == "darwin" and self.which("osascript"):
            quote = lambda s: '"%s"' % s.replace("\\", "\\\\").replace('"', '\\"')
            argv = ["osascript", "-e", "display notification %s with title %s" % (quote(body), quote(title))]
        if argv is None:
            return
        try:
            self.popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                       start_new_session=True)
        except OSError:
            pass

    @staticmethod
    def _encode(path, max_width):
        try:
            from PIL import Image
        except ImportError:
            with open(path, "rb") as f:
                png = f.read()
            if len(png) > SCREEN_MAX_BYTES:
                raise Fault("unsupported", "install Pillow (pip install pillow) to send screens larger than 300 KB")
            return {"format": "png", "content_b64": base64.b64encode(png).decode("ascii")}
        import io
        with Image.open(path) as im:
            im = im.convert("RGB")
            width = min(max_width, im.width)
            quality = 75
            while True:
                height = max(1, round(im.height * width / im.width))
                frame = im.resize((width, height)) if width != im.width else im
                buf = io.BytesIO()
                frame.save(buf, "JPEG", quality=quality, optimize=True)
                if buf.tell() <= SCREEN_MAX_BYTES or width <= 320:
                    break
                if quality > 50:
                    quality -= 15
                else:
                    width = max(320, int(width * 0.75))
        return {"format": "jpeg", "width": width, "height": height,
                "content_b64": base64.b64encode(buf.getvalue()).decode("ascii")}
