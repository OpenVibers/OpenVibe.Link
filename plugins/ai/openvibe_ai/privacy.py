"""May this machine say that an owner's prompt stays on it? (plan card 15 AW-03)

No screen may say that a prompt stays on this machine until a privacy review has confirmed it. Even then, it may say so
only for the path the review covered, on the build it reviewed, and only while a prompt really takes that path.
``REVIEW`` is that review's record. It is None until a review is done, so today the plugin confirms nothing and says so.

A prompt reaches this machine through OpenVibe.AI and OpenVibe.Bot. What a review can confirm here is the part after
that: once the prompt is on this machine, it goes nowhere else. The only path a review can cover is a model this plugin
runs itself (``serve``): the pinned llama.cpp build on 127.0.0.1, with a model file checked against its sha256. These
paths are never confirmed:

* A model server the person runs (Ollama, LM Studio, a gateway), even on loopback. It may pass a prompt on (Ollama's
  cloud models, a gateway to a hosted API), and the plugin cannot see past it.
* A pool. Its prompt goes to the pool's head, and the work is shared with other machines.
* Any path while a proxy would carry the request. The plugin's own inference transport ignores every proxy, so this
  can only happen with another transport (urllib's default uses ``http_proxy`` even for 127.0.0.1 unless ``no_proxy``
  names it).

Anything that cannot be read counts as not confirmed.
"""

import ipaddress
import urllib.parse
import urllib.request

# The privacy review that confirmed that served models keep the prompt on this machine, or None while none has. Its form:
# {"by": who reviewed, "on": "YYYY-MM-DD", "ref": a link to the review, "plugin": the ai plugin VERSION it reviewed,
#  "llama": the llama.cpp build it reviewed (serve.LLAMA_BUILD), "covers": ["served"]}
REVIEW = None

SAYS_CONFIRMED = "A privacy review confirmed it: once a prompt for %s reaches this machine, it is answered here and sent nowhere else."
# Said of every path a review has not confirmed, so it names no place: a server the person runs may be a hosted API, another
# machine or an Ollama cloud model, and a pool shares the work with other machines.
SAYS_NOT_CONFIRMED = "It is not confirmed where a prompt for your models is answered or that it stays on this machine, so OpenVibe does not say it does."
SAYS_NONE = "No model answers on this machine now."


def review_state(review, version, llama_build):
    """none (no review), current (it covers served models on this plugin and llama.cpp build) or not_current."""
    if review is None:
        return "none"
    if not isinstance(review, dict):
        return "not_current"
    named = all(isinstance(review.get(k), str) and review.get(k).strip() for k in ("by", "on", "ref"))
    covers = review.get("covers")
    if (named and review.get("plugin") == version and review.get("llama") == llama_build
            and isinstance(covers, list) and "served" in covers):
        return "current"
    return "not_current"


def _loopback(url):
    try:
        host = urllib.parse.urlsplit(url).hostname
        return bool(host) and ipaddress.ip_address(host).is_loopback
    except ValueError:
        return False


def _proxied(url):
    """Whether urllib would send a request for url through a proxy (the environment's, or the system's on macOS)."""
    try:
        parts = urllib.parse.urlsplit(url)
        return bool(urllib.request.getproxies().get(parts.scheme)) and not urllib.request.proxy_bypass(parts.netloc)
    except Exception:
        return True   # unknown counts as proxied


def _safe(proxied, url):
    try:
        return bool(proxied(url))
    except Exception:
        return True   # unknown counts as proxied


def local_view(models, route, review, version, llama_build, proxied=_proxied):
    """What describe says about whether prompts stay on this machine (status.capabilities.ai.ai.local).

    route(model) is where a prompt for that model goes now: ("served", url), ("server", url), ("pool", url) or
    ("none", None). proxied(url) is whether the transport that sends the prompt would pass it through a proxy: by
    default urllib's own rule; the plugin's proxy-free inference transport says never. → {confirmed, models,
    not_confirmed: {model: why}, review, says}. confirmed is true only when every model offered now is confirmed."""
    state = review_state(review, version, llama_build)
    confirmed, why = [], {}
    for model in models:
        try:
            kind, url = route(model)
        except Exception:
            kind, url = "none", None
        if kind == "pool":
            why[model] = "pool"
        elif kind == "server":
            why[model] = "own_server"
        elif kind != "served" or not url:
            why[model] = "not_ready"
        elif not _loopback(url):
            why[model] = "not_loopback"
        elif _safe(proxied, url):
            why[model] = "proxy"
        elif state != "current":
            why[model] = "no_review" if state == "none" else "review_not_current"
        else:
            confirmed.append(model)
    if not models:
        says = SAYS_NONE
    elif confirmed:
        says = SAYS_CONFIRMED % ", ".join(confirmed)
    else:
        says = SAYS_NOT_CONFIRMED
    return {"confirmed": bool(models) and not why, "models": confirmed, "not_confirmed": why, "review": state, "says": says}
