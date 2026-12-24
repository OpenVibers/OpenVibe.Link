"""Name the observed page, file or folder for the Now card.

A named observation carries ``watching`` with a surface, a short label, and
detail (the page's host or the file's path). Labels and details are clipped
and stripped of control characters for display. A screenshot carries no
title because the capture backends return only the image and its dimensions.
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


def app(name):
    """Watching for one app the person has open (plan 129, attach): its name, never its window's title."""
    label = _short(name, MAX_LABEL)
    if not label:
        return None
    return {"surface": "app", "label": label, "detail": "an app you have open"}
