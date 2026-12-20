"""What the agent is looking at, named the same way on every surface (item 16).

The Now card (Actor /you, the Dock tab) shows one line under the current step:
what it is looking at — the page title, the post, the file, the native window.
Each observation answer from this plugin therefore carries ``watching``:

    {"surface": "page"|"file"|"folder"|"window", "label": <short name>, "detail": <where>}

``label`` is the human name (a page or window title, a file's basename);
``detail`` is where it lives (the page's host, a file's path). Both are clipped
and stripped of control characters: titles come from other people's pages and
windows, so they are display text, never trusted markup. A surface with no
name (an untitled window, a page with neither title nor URL) answers ``None``
and the caller leaves ``watching`` out rather than inventing one.
"""
from __future__ import annotations

import os
import re
import urllib.parse

MAX_LABEL = 200
MAX_DETAIL = 300

_WS = re.compile(r"\s+")


def _short(value, limit):
    if not isinstance(value, str):
        return ""
    text = _WS.sub(" ", "".join(ch for ch in value if ord(ch) >= 0x20 and ord(ch) != 0x7F)).strip()
    return text[:limit]


def page(summary):
    """Watching for a browser page answer ({url, title}; a post is a page whose title names it)."""
    if not isinstance(summary, dict):
        return None
    url = summary.get("url") if isinstance(summary.get("url"), str) else ""
    host = ""
    if url:
        try:
            host = urllib.parse.urlsplit(url).hostname or ""
        except ValueError:
            host = ""
    label = _short(summary.get("title"), MAX_LABEL) or _short(host, MAX_LABEL) or _short(url, MAX_LABEL)
    if not label:
        return None
    return {"surface": "page", "label": label, "detail": _short(host or url, MAX_DETAIL)}


def file(path):
    """Watching for a file: its basename is the name, its path is where."""
    label = _short(os.path.basename(path.rstrip("/")) if isinstance(path, str) else "", MAX_LABEL)
    if not label:
        return None
    return {"surface": "file", "label": label, "detail": _short(path, MAX_DETAIL)}


def folder(path):
    """Watching for a folder listing: its basename, or the path itself at a root."""
    label = _short(os.path.basename(path.rstrip("/")) if isinstance(path, str) else "", MAX_LABEL) \
        or _short(path, MAX_LABEL)
    if not label:
        return None
    return {"surface": "folder", "label": label, "detail": _short(path, MAX_DETAIL)}


def window(title):
    """Watching for a native window by its title; an untitled window names nothing."""
    label = _short(title, MAX_LABEL)
    if not label:
        return None
    return {"surface": "window", "label": label, "detail": ""}
