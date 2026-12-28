"""OpenVibe Link ai plugin: the person's own models for their own OpenVibe work (contracts 0.219.0, kind ``ai``).

Many people already run models at home (Ollama, llama.cpp's server, LM Studio). This plugin lets OpenVibe use them for
their owner, for Vibe's answers or an agent's thinking, with no open port: OpenVibe.AI asks OpenVibe.Bot, Bot sends
the Link one ``ai`` command over the connection the Link already keeps, and this plugin relays it to the local model
server and answers with the reply. Whether a prompt then stays on this machine is said only once a privacy review has
confirmed it (privacy.py, ``describe``'s ``ai.local``).

It reaches one place only, the server in its config, and it reads and changes nothing else on the machine. A request
runs at once up to the owner's ``offer.concurrency`` (1 by default: a model is heavy); another is refused as busy,
never queued. The owner turns it on twice: by adding the plugin here, and by "Let my AI use this computer's models" on
openvibe.link/machines.

Offer to the network (the /sell settings, plugin 0.3.0): ``offer.enabled`` lets other people's requests that opt in to
community capacity run here; the plugin advertises the offer in ``describe`` (status.capabilities.ai.ai.offer), Bot
publishes it as a Network user-owned offer, and OpenVibe.AI places verified, opted-in requests on it. The plugin
enforces enabled, the local-time ``hours``, the ``models`` offered and ``concurrency``; the router enforces
``audience`` (everyone, followers, or one group) because only it can resolve a requester's followers. The prompt is
visible to this machine, so only requests that opt in ever come here, and every answer says so.

Three separate things (AW-03): ``describe`` reports the owner's own use, sharing (the offer) and the desktop/browser
apart, as ``ai.uses.own``, ``ai.uses.sharing`` and ``ai.uses.desktop``, each with its own words; what own use and
sharing are doing now is in every telemetry (``ai_own``, ``ai_sharing``), since describe goes out at start and again
only when a model's readiness changes. One
never turns on or implies another, and this plugin never grants the screen, keyboard, files or browser.

Config (the plugin's block in config.json):

* ``endpoint``: the model server's OpenAI-compatible base, without ``/v1``. By default the first one that answers of
  Ollama (``http://127.0.0.1:11434``), LM Studio (``http://127.0.0.1:1234``) and llama.cpp's server
  (``http://127.0.0.1:8080``).
* ``models``: the models offered (a list); by default every model the server lists.
* ``extra_endpoints``: more OpenAI-compatible servers on this machine (bases without ``/v1``, at most 4), each answering
  the models it lists (plan 3.3b, 12-11: Vision's CLIP server at ``http://127.0.0.1:7997`` beside Ollama). An embedding
  for one of their models goes to its own server, even while the main one is down.
* ``max_tokens``: the most a reply may be (default 2048, at most 32768).
* ``timeout_s``: how long one reply may take (default 180, at most 900).
* ``offer``: the network offer, off unless ``enabled`` is true: ``models`` (default: the served ones), ``hours``
  (``{start, end, tz}``, HH:MM local time, an overnight window allowed, start == end means all day), ``concurrency``
  (1-8), ``price`` (``{in_per_million, out_per_million}`` credits, 0 to volunteer) and ``audience``
  (``everyone``, ``followers``, or ``group`` with a ``group`` id), ``idle_only`` (default true: pause while the GPU,
  a game/OBS/Steam process or the person at the keyboard is using the machine) and ``quiet_minutes`` (default 5) before
  it resumes. The offer also carries the privacy sentence shown when it is turned on: a community machine sees the
  prompt, only opted-in requests come here, and every answer is labelled.

Command ``ai`` ``{"model", "messages": [{"role", "content"}], "max_tokens"?, "temperature"?, "tools"?, "tool_choice"?}``
→ ``{model, message: {role: "assistant", content, tool_calls?}, usage?, finish_reason?}``.

Tools (contracts 0.277.0, plugin 0.2.0): the functions the model may ask for, passed to the model server as written.
The plugin never runs one: it hands back the calls the model asked for, and the caller (an agent on OpenVibe) runs
them and sends the next command with the assistant's message (its ``tool_calls``) and one ``tool`` message per call.
``describe`` says ``tools: true`` so a caller knows this machine can.

Read-aloud (plugin 0.7.0, bot.command@1 1.2.0, plan 141): with ``speech`` set (``{endpoint, voices, model?, format?,
timeout_s?}``, the machine's own OpenAI-compatible ``/v1/audio/speech`` server such as Kokoro), ``ai``
``{"model", "input": text, "voice", "speed"?}`` from the owner reads one finished answer aloud and answers
``{model, voice, mime_type, audio: base64}``; ``describe`` then says ``speech: true`` and lists ``voices``. Without
``speech`` nothing of the kind is offered or tried. The words and the sound are passed on, never kept or logged.

Machine pools (plugin 0.4.0, Linux; the pooled machines design, 2026-11-06): with ``pool_directory`` set, this machine
serves one model together with other machines of the same owner on the same local network, through llama.cpp RPC
(``rpc-server`` on the members, ``llama-server --rpc`` on the head). The pool is proposed on openvibe.link/machines
and approved on each machine with ``python -m openvibe_ai.pool_cli approve``; until then the plugin announces the
machine every minute (``pool_credential_file``, ``pool_address``, ``pool_port``). ``pool_engine`` names the engine:
``{rpc_binary, llama_binary, model_path, model: {model, parameters_b, memory_mb}, context?}``. The RPC engine is
reachable only through the pool's private, mutually authenticated link and only from the head; idle-only and the kill
switch on any machine pause the whole pool; leaving the pool drops the link and the key (docs/ai.md, "Machine pools").
"""

import base64
import datetime
import http.client
import ipaddress
import json
import os
import re
import shutil
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

from openvibe_plugin import Deferred, Fault, Plugin

from openvibe_ai import privacy
from openvibe_ai import serve as served_models

VERSION = "0.7.0"
_LOCAL_NETWORKS = tuple(ipaddress.ip_network(n) for n in ("127.0.0.0/8", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "::1/128", "fc00::/7", "fe80::/10"))
DEFAULT_ENDPOINTS = ("http://127.0.0.1:11434", "http://127.0.0.1:1234", "http://127.0.0.1:8080")
# A private or link-local address: a model server on the owner's own network, not this machine and not elsewhere.
_OWN_NETWORKS = tuple(ipaddress.ip_network(n) for n in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "fc00::/7", "fe80::/10"))
_WHERE_ORDER = ("this machine", "your network", "elsewhere")
MAX_REPLY_CHARS = 200 * 1024     # well inside the core's answer limit (512 KB)
MAX_MESSAGES = 200
# A speed is current for 15 minutes after the answer that measured it; older, it is no longer shown (AW-03).
SPEED_FRESH_S = 15 * 60
MAX_EMBED_INPUTS = 64         # bot.command@1 1.1.0 (contracts 0.448.0): an embedding request's texts
MAX_EMBED_CHARS = 8192
MAX_EMBED_IMAGES = 8          # plan 3.3b: an embedding item may be {"image": base64} (CLIP), at most 8 per request
MAX_EMBED_IMAGE_BYTES = 2 * 1024 * 1024
_B64 = re.compile(r"^(?:data:image/[a-z0-9.+-]+;base64,)?[A-Za-z0-9+/=\s]+$", re.I)


def _embed_item_ok(t):
    """One embedding input: a text, {"text"} or {"image": base64 of at most 2 MB}."""
    if isinstance(t, str):
        return 0 < len(t) <= MAX_EMBED_CHARS
    if isinstance(t, dict) and list(t) == ["text"]:
        return isinstance(t["text"], str) and 0 < len(t["text"]) <= MAX_EMBED_CHARS
    if isinstance(t, dict) and list(t) == ["image"] and isinstance(t["image"], str):
        raw = t["image"].split(",", 1)[1] if t["image"].startswith("data:") else t["image"]
        return bool(raw) and _B64.match(t["image"]) is not None and len(raw) * 3 // 4 <= MAX_EMBED_IMAGE_BYTES
    return False
# Read-aloud in the owner's own voice (bot.command@1 1.2.0, plan 141): one finished answer's words, read by the
# machine's own speech server. The audio goes back as base64 inside the core's 512 KB answer, so it is held to 360 KB.
MAX_SPEECH_CHARS = 1000
MAX_SPEECH_AUDIO = 360 * 1024
MAX_VOICES = 64
SPEECH_KEYS = frozenset(("model", "input", "voice", "speed"))
VOICE = re.compile(r"^[A-Za-z0-9_.:-]{1,100}$")
SPEECH_FORMATS = {"mp3": "audio/mpeg", "wav": "audio/wav", "opus": "audio/ogg"}
SPEECH_MIMES = {"audio/mpeg": "audio/mpeg", "audio/mp3": "audio/mpeg", "audio/wav": "audio/wav", "audio/x-wav": "audio/wav",
                "audio/wave": "audio/wav", "audio/ogg": "audio/ogg", "audio/opus": "audio/ogg"}


def _speech_config(raw):
    """The owner's own speech server (``speech`` in config), or None: read-aloud is off until the owner names one.

    ``endpoint`` is an OpenAI-compatible base on this machine's own network (Kokoro-FastAPI, or Piper behind one);
    ``voices`` the voice ids the owner offers (none are guessed from the server); ``model`` the model name it is asked
    for (``kokoro``); ``format`` mp3, wav or opus; ``timeout_s`` how long one reading may take (60, at most 300)."""
    if raw is None:
        return None
    if not isinstance(raw, dict):
        raise Fault("bad_value", "speech is {endpoint, voices, model?, format?, timeout_s?}")
    unknown = sorted(set(raw) - {"endpoint", "voices", "model", "format", "timeout_s"})
    if unknown:
        raise Fault("bad_value", "speech has no setting %s" % unknown[0])
    endpoint = _local_base(raw.get("endpoint"), "speech.endpoint")
    voices = raw.get("voices")
    if (not isinstance(voices, list) or not 0 < len(voices) <= MAX_VOICES
            or not all(isinstance(x, str) and VOICE.match(x) for x in voices)):
        raise Fault("bad_value", "speech.voices is a list of 1 to %d voice ids this machine's speech server has, such as af_heart" % MAX_VOICES)
    model = raw.get("model", "kokoro")
    if not isinstance(model, str) or not 0 < len(model) <= 200:
        raise Fault("bad_value", "speech.model is the model the speech server is asked for, such as kokoro")
    fmt = raw.get("format", "mp3")
    if fmt not in SPEECH_FORMATS:
        raise Fault("bad_value", "speech.format is mp3, wav or opus")
    return {"endpoint": endpoint, "voices": list(dict.fromkeys(voices)), "model": model, "format": fmt,
            "timeout_s": _int(raw.get("timeout_s"), "speech.timeout_s", 5, 300, 60)}


MAX_EMBED_REPLY = 450 * 1024    # the vectors as JSON, inside the core's answer limit (512 KB)
MAX_CONTENT = 64 * 1024
ROLES = ("system", "user", "assistant", "tool")
MAX_TOOLS = 64
MAX_CALLS = 32
MAX_TOOLS_BYTES = 256 * 1024
NAME = re.compile(r"^[A-Za-z0-9_.-]{1,64}$")
HOUR = re.compile(r"^([01][0-9]|2[0-3]):([0-5][0-9])$")
AUDIENCES = ("everyone", "followers", "group")


def _call(c):
    """One tool call as the contract has it, or None."""
    if not isinstance(c, dict) or c.get("type", "function") != "function":
        return None
    fn = c.get("function") if isinstance(c.get("function"), dict) else {}
    name, args, cid = fn.get("name"), fn.get("arguments"), c.get("id")
    if not isinstance(name, str) or not NAME.match(name):
        return None
    if isinstance(args, (dict, list)):
        args = json.dumps(args)   # Ollama may give the arguments as an object
    if args is None:
        args = "{}"
    if not isinstance(args, str) or len(args) > MAX_CONTENT:
        return None
    if cid is not None and (not isinstance(cid, str) or not cid or len(cid) > 200):
        return None
    return {"id": cid, "type": "function", "function": {"name": name, "arguments": args}}


def _message(m):
    """A message as the model server gets it, or None when it breaks the contract."""
    if not isinstance(m, dict) or m.get("role") not in ROLES or not isinstance(m.get("content"), str) or len(m["content"]) > MAX_CONTENT:
        return None
    out = {"role": m["role"], "content": m["content"]}
    calls, call_id = m.get("tool_calls"), m.get("tool_call_id")
    if calls is not None:
        if m["role"] != "assistant" or not isinstance(calls, list) or not 0 < len(calls) <= MAX_CALLS:
            return None
        made = [_call(c) for c in calls]
        if any(c is None or c["id"] is None for c in made):
            return None
        out["tool_calls"] = made
    if m["role"] == "tool":
        if not isinstance(call_id, str) or not call_id or len(call_id) > 200:
            return None
        out["tool_call_id"] = call_id
    elif call_id is not None:
        return None
    return out


def _tools(tools):
    """The tools as the model server gets them, or None when they break the contract."""
    if not isinstance(tools, list) or not 0 < len(tools) <= MAX_TOOLS:
        return None
    out = []
    for t in tools:
        fn = t.get("function") if isinstance(t, dict) else None
        if not isinstance(fn, dict) or t.get("type") != "function" or not isinstance(fn.get("name"), str) or not NAME.match(fn["name"]):
            return None
        one = {"name": fn["name"]}
        if fn.get("description") is not None:
            if not isinstance(fn["description"], str) or len(fn["description"]) > 4096:
                return None
            one["description"] = fn["description"]
        if fn.get("parameters") is not None:
            if not isinstance(fn["parameters"], dict):
                return None
            one["parameters"] = fn["parameters"]
        out.append({"type": "function", "function": one})
    if len(json.dumps(out)) > MAX_TOOLS_BYTES:
        return None
    return out


def _int(v, name, lo, hi, default):
    if v is None:
        return default
    if isinstance(v, bool) or not isinstance(v, (int, float)):
        raise Fault("bad_value", "%s must be a number" % name)
    return int(max(lo, min(hi, v)))


def _where(url):
    """Where a model server's base is, from its address alone (no lookup): "this machine" (loopback or localhost),
    "your network" (a private or link-local address) or "elsewhere" (anything else, a host name included)."""
    try:
        host = (urllib.parse.urlsplit(url).hostname or "").lower()
    except (ValueError, AttributeError):
        return "elsewhere"
    if host == "localhost":
        return "this machine"
    try:
        ip = ipaddress.ip_address(host)
    except ValueError:
        return "elsewhere"
    if getattr(ip, "ipv4_mapped", None):
        ip = ip.ipv4_mapped
    if ip.is_loopback:
        return "this machine"
    if any(ip.version == net.version and ip in net for net in _OWN_NETWORKS):
        return "your network"
    return "elsewhere"


def _local_base(value, name):
    """A model-server base URL on this machine's own network (loopback, private or link-local).

    Own local inference is local-only: a public endpoint is refused before any connection, so a prompt
    is never sent to a remote substitute. Hostnames other than localhost are refused here rather than
    resolved (a DNS lookup could itself reach out); IP literals are checked directly.
    """
    if not isinstance(value, str) or len(value) > 2048 or not value.startswith(("http://", "https://")):
        raise Fault("bad_value", "%s is the model server's http(s) base, for example http://127.0.0.1:11434" % name)
    try:
        host = urllib.parse.urlsplit(value).hostname
    except ValueError:
        host = None
    if not host:
        raise Fault("bad_value", "%s is the model server's http(s) base, for example http://127.0.0.1:11434" % name)
    local = host.lower() == "localhost"
    if not local:
        try:
            ip = ipaddress.ip_address(host)
        except ValueError:
            ip = None
        if ip is not None:
            if isinstance(ip, ipaddress.IPv6Address) and ip.ipv4_mapped:
                ip = ip.ipv4_mapped
            local = any(ip.version == net.version and ip in net for net in _LOCAL_NETWORKS)
    if not local:
        raise Fault("not_allowed", "%s must be on this machine's own network (loopback, private or link-local addresses); %s is never contacted" % (name, host))
    return value.rstrip("/")


def _local_request_url(req):
    """The request URL must stay on an approved local address at the point of contact too."""
    url = req.full_url if isinstance(req, urllib.request.Request) else str(req)
    try:
        _local_base(url, "model server request")
    except Fault as e:
        raise OSError(e.message)


class _RefuseRedirects(urllib.request.HTTPRedirectHandler):
    """A local model server answers its own request; a redirect is never followed to another (or remote) host."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise urllib.error.HTTPError(req.full_url, code,
                                     "the model server answered a redirect; local transport refuses redirects", headers, fp)


class _DefaultLocalOpener:
    """The default model-server transport: no proxy environment, no redirects, a checked local URL on every call."""

    def __init__(self):
        self._opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), _RefuseRedirects())

    def __call__(self, req, timeout=None):
        _local_request_url(req)
        return self._opener.open(req, timeout=timeout)


class _LocalOnlyOpener:
    """Wrap an injected opener for inference, still refusing any request that leaves the local network."""

    def __init__(self, inner):
        self._inner = inner

    def __call__(self, req, timeout=None):
        _local_request_url(req)
        return self._inner(req, timeout=timeout)


def _amount(v, name):
    """A price per million tokens: a number from 0 to 1,000,000 credits (0 volunteers the model)."""
    if isinstance(v, bool) or not isinstance(v, (int, float)) or not 0 <= v <= 1000000:
        raise Fault("bad_value", "%s must be a number from 0 to 1000000" % name)
    return float(v)


def _offer_config(cfg, served):
    """The owner's offer to the network (the /sell settings), normalized; enabled is false by default.

    ``offer.models`` defaults to the models this machine serves; ``hours`` is one local-time window (start == end
    means all day and an overnight window is allowed); ``concurrency`` caps how many community replies run at once;
    ``price`` is credits per million input and output tokens (0 is volunteering); ``audience`` is everyone, followers
    or one group. The Link enforces enabled, hours, models and concurrency; the router enforces the audience, since
    only it can resolve a requester's followers and groups.
    """
    raw = cfg.get("offer")
    if raw is None:
        raw = {}
    if not isinstance(raw, dict):
        raise Fault("bad_value", "offer is the network-offer settings object")
    enabled = raw.get("enabled", False)
    if not isinstance(enabled, bool):
        raise Fault("bad_value", "offer.enabled is true or false")
    models = raw.get("models", served)
    if not isinstance(models, list) or not all(isinstance(m, str) and 0 < len(m) <= 200 for m in models):
        raise Fault("bad_value", "offer.models is a list of model names this machine serves")
    models = [m for m in models if m in served] if served else []
    hours = raw.get("hours") or {}
    if not isinstance(hours, dict):
        raise Fault("bad_value", "offer.hours is {start, end, tz}")
    start = hours.get("start", "00:00")
    end = hours.get("end", "00:00")
    if not isinstance(start, str) or not HOUR.match(start) or not isinstance(end, str) or not HOUR.match(end):
        raise Fault("bad_value", "offer.hours.start and offer.hours.end are HH:MM (24-hour)")
    tz = hours.get("tz", "UTC")
    if not isinstance(tz, str) or not tz or len(tz) > 64:
        raise Fault("bad_value", "offer.hours.tz is an IANA time zone such as UTC or Europe/Lisbon")
    if tz != "UTC":   # Windows Python has no system zone database unless the tzdata package is installed; UTC never needs it.
        try:
            from zoneinfo import ZoneInfo
            ZoneInfo(tz)
        except Exception:
            raise Fault("bad_value", "offer.hours.tz is an IANA time zone such as UTC or Europe/Lisbon")
    concurrency = _int(raw.get("concurrency"), "offer.concurrency", 1, 8, 1)
    price = raw.get("price") or {}
    if not isinstance(price, dict):
        raise Fault("bad_value", "offer.price is {in_per_million, out_per_million}")
    in_per_million = _amount(price.get("in_per_million", 0), "offer.price.in_per_million")
    out_per_million = _amount(price.get("out_per_million", 0), "offer.price.out_per_million")
    audience = raw.get("audience", "everyone")
    if audience not in AUDIENCES:
        raise Fault("bad_value", "offer.audience is everyone, followers or group")
    idle_only = raw.get("idle_only", True)
    if not isinstance(idle_only, bool):
        raise Fault("bad_value", "offer.idle_only is true or false")
    quiet_minutes = _int(raw.get("quiet_minutes"), "offer.quiet_minutes", 0, 120, 5)
    busy_gpu_percent = _int(raw.get("busy_gpu_percent"), "offer.busy_gpu_percent", 1, 100, 20)
    busy_processes = raw.get("busy_processes", ["obs", "obs64", "obs-studio", "steam", "steamwebhelper", "lutris", "heroic", "gameoverlayui"])
    if not isinstance(busy_processes, list) or not all(isinstance(x, str) and 0 < len(x) <= 80 for x in busy_processes):
        raise Fault("bad_value", "offer.busy_processes is a list of process names")
    group = raw.get("group")
    if audience == "group" and (not isinstance(group, str) or not group.strip() or len(group) > 80):
        raise Fault("bad_value", "offer.group is the group id whose members may use this offer")
    if audience != "group":
        group = None
    return {
        "enabled": enabled,
        "models": models,
        "hours": {"start": start, "end": end, "tz": tz},
        "concurrency": concurrency,
        "price": {"in_per_million": in_per_million, "out_per_million": out_per_million},
        "audience": audience,
        "group": group,
        "idle_only": idle_only,
        "quiet_minutes": quiet_minutes,
        "busy_gpu_percent": busy_gpu_percent,
        "busy_processes": [x.lower() for x in busy_processes],
    }


def _pool_engine(raw):
    """The pool's engine (pool_engine in config): llama.cpp's rpc-server and llama-server built with GGML_RPC, the
    model file, its name, size and the memory it needs (weights and context), and the context length."""
    if not isinstance(raw, dict):
        raise Fault("bad_value", "pool_engine is {rpc_binary, llama_binary, model_path, model: {model, parameters_b, memory_mb}, context?}")
    for key in ("rpc_binary", "llama_binary", "model_path"):
        if not isinstance(raw.get(key), str) or not raw[key] or len(raw[key]) > 1024 or not os.path.isabs(raw[key]):
            raise Fault("bad_value", "pool_engine.%s is an absolute path on this machine" % key)
    model = raw.get("model")
    if not isinstance(model, dict) or not isinstance(model.get("model"), str) or not 0 < len(model["model"]) <= 200:
        raise Fault("bad_value", "pool_engine.model.model is the model's name")
    size = model.get("parameters_b")
    if isinstance(size, bool) or not isinstance(size, (int, float)) or not 0 < size <= 4000:
        raise Fault("bad_value", "pool_engine.model.parameters_b is the model's size in billions of parameters")
    memory = _int(model.get("memory_mb"), "pool_engine.model.memory_mb", 1, 16 * 1024 * 1024, None)
    if memory is None:
        raise Fault("bad_value", "pool_engine.model.memory_mb is the memory the model needs, weights and context")
    return {"rpc_binary": raw["rpc_binary"], "llama_binary": raw["llama_binary"], "model_path": raw["model_path"],
            "context": _int(raw.get("context"), "pool_engine.context", 256, 131072, 2048),
            "model": {"model": model["model"], "parameters_b": float(size), "memory_mb": memory}}


def _gpu_compute_pids():
    """The processes on the NVIDIA GPUs (nvidia-smi), or None when they cannot be listed."""
    if not shutil.which("nvidia-smi"):
        return None
    out = _run(["nvidia-smi", "--query-compute-apps=pid", "--format=csv,noheader,nounits"])
    try:
        return {int(x) for x in out.split()}
    except ValueError:
        return None


def _minutes(hhmm):
    return int(hhmm[:2]) * 60 + int(hhmm[3:])


def _run(cmd, timeout=2.0):
    """A short local probe's output, or '' when the tool is absent, times out or fails."""
    try:
        return subprocess.run(cmd, capture_output=True, text=True, timeout=timeout).stdout
    except (OSError, subprocess.SubprocessError, ValueError):
        return ""


def _gpu_busy(threshold):
    """NVIDIA (nvidia-smi) or AMD (rocm-smi) utilization over the threshold; unknown tools mean 'not busy'."""
    if shutil.which("nvidia-smi"):
        out = _run(["nvidia-smi", "--query-gpu=utilization.gpu", "--format=csv,noheader,nounits"])
        for part in re.split(r"[,\s]+", out):
            if part.isdigit() and int(part) >= threshold:
                return True
    if shutil.which("rocm-smi"):
        out = _run(["rocm-smi", "--showuse"])
        for pct in re.findall(r"(?:GPU use|GPU utilization)[^0-9]*(\d+)", out, re.I):
            if int(pct) >= threshold:
                return True
    return False


def _process_busy(names):
    """A game, OBS or another heavy process the owner listed is running."""
    if not names:
        return False
    if sys.platform == "win32":
        out = _run(["tasklist", "/FO", "CSV", "/NH"], 3.0)
    else:
        out = _run(["ps", "-A", "-o", "comm="], 3.0)
    low = out.lower()
    return any(name in low for name in names)


def _input_idle_ms():
    """How long since the person last touched the keyboard or mouse, or None when it cannot be read."""
    try:
        if sys.platform == "win32":
            import ctypes
            class LASTINPUTINFO(ctypes.Structure):
                _fields_ = [("cbSize", ctypes.c_uint), ("dwTime", ctypes.c_uint)]
            info = LASTINPUTINFO()
            info.cbSize = ctypes.sizeof(info)
            if ctypes.windll.user32.GetLastInputInfo(ctypes.byref(info)):
                return max(0, int(ctypes.windll.kernel32.GetTickCount()) - int(info.dwTime))
        elif sys.platform == "darwin":
            out = _run(["ioreg", "-c", "IOHIDSystem"], 2.0)
            m = re.search(r'"HIDIdleTime"\s*=\s*(\d+)', out)
            if m:
                return int(m.group(1)) // 1000000
        elif shutil.which("xprintidle"):
            out = _run(["xprintidle"], 1.0).strip()
            if out.isdigit():
                return int(out)
    except Exception:
        return None
    return None


class Ai(Plugin):
    driver = "ai"
    version = VERSION
    motion_kinds = frozenset()   # it moves nothing

    def __init__(self, opener=None, clock=time.monotonic, now=None, busy_probe=None):
        # Provisioning downloads use the raw opener (a model or llama.cpp build can be fetched from its public URL);
        # inference never uses it: model-server discovery, chat and embeddings go through local-only transport.
        self.default_opener = opener or urllib.request.urlopen
        self.local_opener = _DefaultLocalOpener() if opener is None or opener is urllib.request.urlopen else _LocalOnlyOpener(opener)
        self.opener = self.local_opener
        self.clock = clock
        self.now = now or (lambda: datetime.datetime.now(datetime.timezone.utc))
        # Injected in tests: returns (busy, reason). In production this reads GPU use, heavy processes and input idle.
        self.busy_probe = busy_probe
        self.quiet_since = None
        self.busy_reason = None
        self._busy_cache = (0.0, False, None)
        self.endpoint = None
        self.models = []
        self.max_tokens = 2048
        self.timeout_s = 180
        # The owner's own speech server for read-aloud (_speech_config), None while it is not set up.
        self.speech = None
        # The community offer: how many replies may run at once and how many are running now. The owner's own
        # requests and the network's share the same slots; nothing is queued.
        self.offer = _offer_config({}, [])
        self.active = 0
        self.lock = threading.Lock()
        self.cfg = {}
        self.reachable = False
        # How fast each model answers here, in tokens a second of its reply (an average that favours the latest
        # answers), when it was last measured (self.clock), the server that answered it, and the model that answered
        # last: the telemetry Bot shows beside the machine's models. Only current observations are shown: a speed goes
        # when it is older than SPEED_FRESH_S, when its model is no longer offered, its server stops answering or another
        # server answers it now, and an answer that started before the server or the offered models changed is not
        # counted (speed_generation). Answers are ordered by when they began (speed_seq): one that began before the
        # model's last counted answer or failure is late and changes nothing (speed_seen).
        self.speed = {}
        self.last_model = None
        self.speed_generation = 0
        self.speed_state = None
        self.speed_seq = 0
        self.speed_seen = {}
        # What this machine served to the network, as sensors and for the /sell view: tokens counted by the local
        # server's usage, never the prompt or the answer.
        self.community = {"requests": 0, "tokens_in": 0, "tokens_out": 0}
        # A machine pool (pool_directory in config): its runtime once every machine approved, the thread that waits
        # for that, the kill switch latch, and the last problem, shown in describe.
        self.pool_runtime = None
        self.pool_thread = None
        self.pool_stopped = threading.Event()
        self.pool_killed = threading.Event()
        self.pool_allow_start = False
        self.pool_cfg = None
        self.pool_error = None
        # Models this machine runs itself (plugin 0.5.0, Link v0.79, plan §AD.23): alias → served_models.Served once
        # running, and what each one is doing while it is fetched and started (for describe).
        self.served = {}
        self.serve_state = {}
        # What was measured of each model's fit (plan 243): alias → (the numbers, whether it fits), for describe.
        self.serve_fit = {}
        self.serve_specs = ()
        self.serve_lock = threading.Lock()
        # How room is measured (the disk, the memory free now, a server's resident memory); tests set their own.
        self.disk_free, self.memory_free, self.resident = served_models.disk_free, served_models.memory_free, served_models.resident
        self.nice_scope = served_models.nice_scope   # where a served model's nice counts (AW-03)
        # The privacy review that lets describe say a prompt stays on this machine (privacy.REVIEW: none yet).
        self.review = privacy.REVIEW
        # What the last describe was made from (_readiness): when it changes, poll sends describe again, so status never
        # keeps saying what was true at start (no model, or a confirmation for a model that has stopped).
        self.described_as = None

    # ---- the model server -----------------------------------------------------------------------------------------
    def _open(self, req, timeout):
        _local_request_url(req)
        return self.opener(req, timeout=timeout)

    def _open_local(self, req, timeout):
        """The speech server is the owner's own, never the pool's tunnel: always the local-only transport."""
        _local_request_url(req)
        return self.local_opener(req, timeout=timeout)

    def _get(self, url, timeout):
        req = urllib.request.Request(url, headers={"Accept": "application/json"})
        with self._open(req, timeout=timeout) as r:
            return json.loads(r.read(1024 * 1024).decode("utf-8"))

    def _list_models(self, endpoint, timeout=3.0):
        """The models a server lists (OpenAI-compatible /v1/models), or None when it does not answer."""
        try:
            doc = self._get(endpoint.rstrip("/") + "/v1/models", timeout)
        except (OSError, ValueError, urllib.error.URLError):
            return None
        data = doc.get("data") if isinstance(doc, dict) else None
        if not isinstance(data, list):
            return None
        return [str(m.get("id")) for m in data if isinstance(m, dict) and m.get("id")][:100]

    def _configure(self, config, start=None, force_serve=False):
        # The speech block is checked first and kept only when the whole config is taken.
        speech = _speech_config(config.get("speech")) if isinstance(config, dict) else None
        self._configure_mode(config, start=start, force_serve=force_serve)
        if speech is not None and speech == self.speech:
            # The same setup applied again while read-aloud stayed on (the config checked again, describe): it is the
            # same setup object, so a reading under way goes on. Any other setup is a new object, compared by identity
            # in _speak_reply: a reading begun before read-aloud was turned off never comes back, even when it is
            # turned on again with the very same settings before that reading is done.
            speech = self.speech
        self.speech = speech
        self._settle_speed()

    def _settle_speed(self):
        """After a (re)configure: a change of server, reachability, offered models or the server any model is answered
        by starts a new generation (an answer begun before it is late and not measured), and speeds of models that are
        not answerable now, or were measured on another server than the one that answers them now, go."""
        extra = getattr(self, "extra", {})
        sources = {m: self._source_for(m) for m in self.models}
        live = {m for m in self.models if self.reachable or m in extra}
        state = (self.endpoint, self.reachable, tuple(sorted(sources.items())))
        with self.lock:
            if state != self.speed_state:
                self.speed_state = state
                self.speed_generation += 1
            self.speed = {m: v for m, v in self.speed.items() if m in live and v[2] == sources[m]}
            self.speed_seen = {m: n for m, n in self.speed_seen.items() if m in sources}
            if self.last_model not in self.speed:
                self.last_model = None

    def _source_for(self, model):
        """The server that answers this model now: a model this machine runs itself (its file and port), a pool's head,
        or an http(s) server's base. A speed belongs to the server that measured it."""
        running = self.served.get(model)
        if running is not None and running.ready:
            return ("served", str(running.spec.get("sha256")), str(running.endpoint))
        if self.cfg.get("pool_directory"):
            runtime = self.pool_runtime
            return ("pool", str(runtime.doc.get("id")) if runtime else "", str(runtime.doc.get("head")) if runtime else "")
        return ("server", str(self._endpoint_for(model) or ""))

    def _begin_answer(self, model):
        """What an answer is measured against: the generation, the server answering the model and the answer's place in
        the order answers began."""
        source = self._source_for(model)
        with self.lock:
            self.speed_seq += 1
            return {"generation": self.speed_generation, "source": source, "seq": self.speed_seq}

    def _current_speed(self):
        """{model: tokens a second} measured within SPEED_FRESH_S; call with self.lock held."""
        if not self.speed:
            return {}
        now = self.clock()
        return {m: v[0] for m, v in self.speed.items() if 0 <= now - v[1] <= SPEED_FRESH_S}

    def _configure_mode(self, config, start=None, force_serve=False):
        if config is None:
            cfg = {}
        elif isinstance(config, dict):
            cfg = config
        else:
            raise Fault("bad_value", "config is an object")
        if start is None:
            start = bool(self.pool_allow_start)
        max_tokens = _int(cfg.get("max_tokens"), "max_tokens", 1, 32768, 2048)
        timeout_s = _int(cfg.get("timeout_s"), "timeout_s", 5, 900, 180)
        wanted = cfg.get("models")
        if wanted is not None and (not isinstance(wanted, list) or not all(isinstance(m, str) and m for m in wanted)):
            raise Fault("bad_value", "models is a list of model names")
        # Validate the offer's complete shape before contacting a model server or touching provisioning.
        _offer_config(cfg, [])
        before = self.offer.get("idle_only")
        if cfg.get("pool_directory"):
            cand = self._pool_candidate(cfg)
            self.cfg = cfg
            self.max_tokens = max_tokens
            self.timeout_s = timeout_s
            self.models = cand["models"]
            self.offer = cand["offer"]
            self.endpoint = cand["endpoint"]
            self.reachable = cand["reachable"]
            self.extra = {}
            self.serve_specs = ()
            self.pool_cfg = cand["pool_cfg"]
            if before is None or before != self.offer["idle_only"]:
                self.quiet_since = None
                self._busy_cache = (0.0, False, None)
            if start and not self.pool_thread and not self.pool_stopped.is_set():
                self.pool_thread = threading.Thread(target=self._pool_loop, name="ai-pool", daemon=True)
                self.pool_thread.start()
            return
        if cfg.get("serve") is not None:
            cand = self._serve_candidate(cfg, wanted)
            changed = cand["specs"] != self.serve_specs
            self.cfg = cfg
            self.max_tokens = max_tokens
            self.timeout_s = timeout_s
            self.serve_specs = cand["specs"]
            self.models = cand["models"]
            self.reachable = cand["reachable"]
            self.endpoint = None
            self.extra = {}
            self.offer = cand["offer"]
            if before is None or before != self.offer["idle_only"]:
                self.quiet_since = None
                self._busy_cache = (0.0, False, None)
            if start and (changed or force_serve):
                self._apply_serve(cand["specs"])
            return
        endpoint = cfg.get("endpoint")
        if endpoint is not None:
            endpoint = _local_base(endpoint, "endpoint")
        extra = cfg.get("extra_endpoints")
        if extra is not None and (not isinstance(extra, list) or len(extra) > 4):
            raise Fault("bad_value", "extra_endpoints is a list of at most 4 http(s) bases, for example http://127.0.0.1:7997")
        if extra is not None:
            extra = [_local_base(e, "extra_endpoints") for e in extra]
        listed = None
        chosen = None
        reachable = False
        for candidate in ([endpoint] if endpoint else DEFAULT_ENDPOINTS):
            listed = self._list_models(candidate)
            if listed is not None:
                chosen = candidate.rstrip("/")
                reachable = True
                break
        if not reachable:
            chosen = endpoint.rstrip("/") if endpoint else None
        models = [m for m in (listed or []) if wanted is None or m in wanted] if listed is not None else list(wanted or [])
        extra_map = {}
        for e in extra or []:
            for m in self._list_models(e) or []:
                if (wanted is None or m in wanted) and m not in models and m not in extra_map:
                    extra_map[m] = e.rstrip("/")
        models = models + list(extra_map)
        offer = _offer_config(cfg, models)
        self.cfg = cfg
        self.max_tokens = max_tokens
        self.timeout_s = timeout_s
        self.endpoint = chosen
        self.reachable = reachable
        self.models = models
        self.extra = extra_map
        self.serve_specs = ()
        self.offer = offer
        if before is None or before != self.offer["idle_only"]:
            self.quiet_since = None
            self._busy_cache = (0.0, False, None)

    def _serve_root(self):
        return self.cfg.get("models_dir") or os.path.join(os.environ.get("OPENVIBE_LINK_STATE") or os.path.expanduser("~/.local/state/openvibe-link"), "ai-models")

    def _serve_candidate(self, cfg, wanted):
        raw = cfg.get("serve")
        if not isinstance(raw, list) or len(raw) > 8:
            raise Fault("bad_value", "serve is a list of up to 8 models: {model} from the catalog, or {alias, url, sha256}")
        try:
            specs = tuple(served_models.spec_of(e) for e in raw)
        except served_models.ServeError as e:
            raise Fault("bad_value", str(e))
        if len({s["alias"] for s in specs}) != len(specs):
            raise Fault("bad_value", "two served models share an alias")
        ready = [a for a, s in self.served.items() if s.ready]
        models = [a for a in ready if not wanted or a in wanted]
        return {"specs": specs, "models": models, "reachable": bool(ready), "offer": _offer_config(cfg, models)}

    def _apply_serve(self, specs):
        """Stops the models no longer listed and fetches and starts the new ones, each on a thread of its own (a model
        is gigabytes: the plugin answers meanwhile and says what each one is doing)."""
        keep = {s["alias"]: s for s in specs}
        for alias in list(self.served):
            if alias not in keep or self.served[alias].spec != keep[alias]:
                self.served.pop(alias).stop()
                self.serve_state.pop(alias, None)
                self.serve_fit.pop(alias, None)
        for s in specs:
            if s["alias"] in self.served or self.serve_state.get(s["alias"], {}).get("state") in ("fetching", "starting"):
                continue
            self.serve_state[s["alias"]] = {"state": "fetching"}
            threading.Thread(target=self._provision, args=(s,), name="ai-provision-" + s["alias"], daemon=True).start()

    def _provision(self, spec):
        alias = spec["alias"]
        try:
            root = self._serve_root()
            binary = served_models.llama_server(root, opener=self.default_opener, log=self.log)
            model = served_models.fetch_checked(spec["url"], spec["sha256"], os.path.join(root, "models", spec["sha256"] + ".gguf"),
                                                opener=self.default_opener, log=self.log, size=spec.get("size"),
                                                free=self.disk_free)
            measured = served_models.check_memory(alias, model, free=self.memory_free)
            measured["disk_free_mb"] = round(self.disk_free(model) / served_models.MB)
            with self.serve_lock:
                if spec not in self.serve_specs:
                    return
                self.serve_state[alias] = {"state": "starting"}
                self.serve_fit[alias] = (measured, True)
                self.served[alias] = served_models.Served(spec, binary, model, log=self.log).start()
        except (served_models.ServeError, OSError, ValueError) as e:
            if getattr(e, "fit", None):
                self.serve_fit[alias] = (e.fit, False)
            self.serve_state[alias] = {"state": "problem", "problem": str(e)[:200]}
            self.log("could not serve %s: %s" % (alias, e))

    def _serve_view(self):
        out = []
        for s in self.serve_specs:
            running = self.served.get(s["alias"])
            if running is not None:
                state = {"state": "ready" if running.ready else "starting", **({"problem": running.problem} if running.problem else {})}
            else:
                state = self.serve_state.get(s["alias"]) or {"state": "waiting"}
            measured, fits = self.serve_fit.get(s["alias"], (None, False))
            fit = served_models.fit_view(measured, fits, running, rss=self.resident)
            # How far below the person's programs its server runs, read from the system while it runs (AW-03), and where
            # that nice counts: in a CPU group of its own (the installed service) it does not rank it below the desktop.
            proc = getattr(running, "proc", None)
            live = running is not None and running.ready and proc is not None and proc.poll() is None
            nice = served_models.priority(proc.pid) if live else None
            scope = self.nice_scope(proc.pid) if nice is not None else None
            out.append({"model": s["alias"], "embedding": s["embedding"], **state, **({"fit": fit} if fit else {}),
                        **({"nice": nice} if nice is not None else {}), **({"nice_scope": scope} if scope else {})})
        return out

    def _route(self, model):
        """Where a prompt for this model goes now: ("served", url) its own llama-server, ("pool", url) the pool's head,
        ("server", url) a server the person runs, or ("none", None). A served model that is not ready goes nowhere, never
        to another server; the reply paths and describe's ``ai.local`` both read this."""
        if self.cfg.get("pool_directory"):
            return "pool", self.endpoint
        running = self.served.get(model)
        if running is not None and running.ready:
            return "served", running.endpoint
        if self.cfg.get("serve") is not None:
            return "none", None
        url = getattr(self, "extra", {}).get(model) or self.endpoint
        return ("server", url) if url else ("none", None)

    def _endpoint_for(self, model):
        return self._route(model)[1]

    def _local_route(self, model):
        """_route for describe's ``ai.local``, with read-aloud: the words read aloud go to the owner's speech server, a
        server the person runs (main's rule for ``ai.uses.own.where`` counts it too), so its model is never confirmed."""
        if self.speech and model == self.speech["model"]:
            return "server", self.speech["endpoint"]
        return self._route(model)

    def _proxied(self, url):
        """Whether the transport that sends a prompt now would pass it through a proxy. The default local transport has
        no proxy at all; any other (injected, or a pool's) is judged by urllib's own rule, and unknown counts as proxied."""
        if isinstance(self.opener, _DefaultLocalOpener):
            return False
        return privacy._proxied(url)

    def _raw_busy(self):
        """(busy, reason) from the injected probe or the machine's own signals, cached for five seconds."""
        if not self.offer["idle_only"]:
            return False, None
        now = self.clock()
        if self._busy_cache[0] and now - self._busy_cache[0] < 5.0:
            return self._busy_cache[1], self._busy_cache[2]
        if self.busy_probe is not None:
            busy, reason = self.busy_probe()
        else:
            if _gpu_busy(self.offer["busy_gpu_percent"]) and not self._gpu_is_ours():
                busy, reason = True, "gpu"
            elif _process_busy(self.offer["busy_processes"]):
                busy, reason = True, "process"
            else:
                idle = _input_idle_ms()
                if idle is not None and idle < (self.offer["quiet_minutes"] or 0) * 60000:
                    busy, reason = True, "keyboard"
                else:
                    busy, reason = False, None
        self._busy_cache = (now, bool(busy), reason)
        return bool(busy), reason

    def _paused(self):
        """Idle-only: busy now, or not yet quiet for the owner's minutes. Never pauses the owner's own requests."""
        if not self.offer["idle_only"]:
            return False
        busy, reason = self._raw_busy()
        if busy:
            self.quiet_since = None
            self.busy_reason = reason
            return True
        if self.quiet_since is None:
            self.quiet_since = self.clock()
        if self.clock() - self.quiet_since < (self.offer["quiet_minutes"] or 0) * 60:
            self.busy_reason = "quiet"
            return True
        self.busy_reason = None
        return False

    def _within_hours(self):
        """Is the offer open now, in its own time zone? start == end is all day; an overnight window wraps."""
        h = self.offer["hours"]
        try:
            if h["tz"] == "UTC":
                at = self.now().astimezone(datetime.timezone.utc)
            else:
                from zoneinfo import ZoneInfo
                at = self.now().astimezone(ZoneInfo(h["tz"]))
        except Exception:
            return False
        start, end = _minutes(h["start"]), _minutes(h["end"])
        minute = at.hour * 60 + at.minute
        if start == end:
            return True
        if start < end:
            return start <= minute < end
        return minute >= start or minute < end

    def _offer_view(self):
        """The offer as Bot, Network and AI see it (status.capabilities.ai.offer)."""
        open_now = self._within_hours()
        paused = self._paused() if self.offer["enabled"] else False
        view = {
            "enabled": self.offer["enabled"],
            "models": list(self.offer["models"]),
            "hours": dict(self.offer["hours"]),
            "concurrency": self.offer["concurrency"],
            "price": dict(self.offer["price"]),
            "audience": self.offer["audience"],
            "group": self.offer["group"],
            "idle_only": self.offer["idle_only"],
            "quiet_minutes": self.offer["quiet_minutes"],
            "open_now": open_now,
            "paused": paused,
            "busy_reason": self.busy_reason,
            "privacy": "A community machine sees the prompt. Only requests that allow community capacity are sent here, and every answer is labelled Community.",
            "ready": bool(self.offer["enabled"] and self.reachable and self.offer["models"] and open_now and not paused),
        }
        if self.cfg.get("pool_directory"):
            # A pool's offer is the head's, ready only while the whole pool runs (Network adds the pool from its own
            # record; this is what the machine itself sees). A member never offers on its own while it is in a pool.
            runtime = self.pool_runtime
            if runtime:
                view["pool"] = {"machines": sorted(m["id"] for m in runtime.doc["machines"]), "head": runtime.doc["head"]}
            view["ready"] = bool(view["ready"] and self._pool_serving())
        return view

    def _own_where(self):
        """Where the owner's own prompts go, from every server configured to answer them: the farthest counts. An extra
        server counts whether or not it answered when this was read: a request for a model not known yet reads the
        servers again and goes to the extra one that lists it. No proxy is on the way: the model-server transport
        ignores the proxy settings and refuses redirects (_DefaultLocalOpener), and a base off this machine's own
        network is refused before contact (_local_base), so "elsewhere" is only the fallback for an address it cannot
        read."""
        if self.cfg.get("pool_directory"):
            return "your network"   # the pool's head may be another of the owner's machines on the same network
        if self.serve_specs:
            bases = ["http://127.0.0.1"]   # the models this machine runs itself listen on loopback only (serve.py)
        else:
            bases = [self.endpoint] if self.endpoint else list(DEFAULT_ENDPOINTS)
            bases += [e for e in (self.cfg.get("extra_endpoints") or []) if isinstance(e, str)]
        if self.speech:
            bases.append(self.speech["endpoint"])   # a finished answer read aloud goes to the owner's speech server
        return max((_where(b) for b in bases), key=_WHERE_ORDER.index, default="this machine")

    def _answering_extra(self):
        """The extra servers' models that are among the models now (a mode without extra servers leaves none)."""
        return {m: e for m, e in getattr(self, "extra", {}).items() if m in self.models}

    def _use_states(self, offer):
        """What the owner's own use and sharing are doing now, from what was last observed: (own, sharing). Reported in
        every telemetry (ai_own, ai_sharing), because describe is read once, when the plugin starts. Own is offline when
        no server answered the last check (a request checks again, and is never sent elsewhere), busy while every slot
        is answering, else ready. Sharing follows the offer: off, offline, closed (outside its hours), paused (the
        machine in use), ready, or waiting (a pool)."""
        with self.lock:
            capacity = self.offer["concurrency"] if self.offer["enabled"] else 1
            answering = self.active >= capacity
        # The models that answer: the main server's while it answers, else only the extra servers' (an embedding for
        # one of their models goes to its own server even while the main one is down).
        if not (self.models if self.reachable else self._answering_extra()):
            own = "offline"
        elif answering:
            own = "busy"
        else:
            own = "ready"
        if not offer["enabled"]:
            sharing = "off"
        elif not (self.reachable and offer["models"]):
            sharing = "offline"
        elif not offer["open_now"]:
            sharing = "closed"
        elif offer["paused"]:
            sharing = "paused"
        elif offer["ready"]:
            sharing = "ready"
        else:
            sharing = "waiting"
        return own, sharing

    def _uses_view(self, offer):
        """Three separate things, each with its own words (AW-03): the owner's own use of these models, sharing them
        with the network (the offer), and the desktop/browser. Turning one on never turns on or implies another: own use
        is this plugin being here, sharing is offer.enabled alone, and this plugin never grants the screen, keyboard,
        files or browser (that is the computer plugin's own permission). Only what the configuration fixes is here:
        describe is read once, when the plugin starts, so what each is doing now is in the telemetry (ai_own,
        ai_sharing), and ``states`` holds the words for each of those states."""
        where = self._own_where()
        own_says = {"this machine": "Your own requests use the models on this machine.",
                    "your network": "Your own requests use a model server on your own network.",
                    }.get(where, "Your own requests go to a model server that is not on this machine or your network.")
        return {
            "own": {"on": True, "where": where, "models": list(self.models), "says": own_says,
                    "states": {"ready": "A model answers your requests here.",
                               "busy": "A model here is answering now. A new request is refused until it is done, not sent elsewhere.",
                               "offline": "No model answers now. Your requests are refused until one does; they are sent nowhere else."}},
            "sharing": {"on": offer["enabled"], "models": list(offer["models"]) if offer["enabled"] else [],
                        "says": ("On. Opted-in requests from other people may use the offered models. This machine sees those prompts."
                                 if offer["enabled"] else "Off. Other people's requests never come here."),
                        "states": {"off": "Off. Other people's requests never come here.",
                                   "offline": "On, but no offered model answers here now.",
                                   "closed": "On, but outside its hours now.",
                                   "paused": "On, but paused while this machine is in use.",
                                   "ready": "On. Opted-in requests from other people may use the offered models. This machine sees those prompts.",
                                   "waiting": "On, but waiting for this machine's pool."}},
            "desktop": {"on": False, "state": "separate",
                        "says": "Using or sharing these models gives no one the screen, keyboard, files or browser. That is the computer plugin's own permission."},
        }

    # ---- a machine pool (pool.py, pool_runtime.py, pool_registry.py) ---------------------------------------------
    def _pool_candidate(self, cfg):
        """Pool mode (``pool_directory`` set): this machine serves one model together with the other machines of its
        pool. The model server is the pool's own ``llama-server`` on the head, reached through a private Unix socket;
        the offer's settings apply to the whole pool. Nothing starts before setup, and nothing runs until every machine
        has approved the pool on itself."""
        from pathlib import Path
        if sys.platform != "linux":
            raise Fault("unsupported", "machine pools run on Linux only: the RPC engine must be isolated in its own network namespace")
        engine = _pool_engine(cfg.get("pool_engine"))
        raw_directory = cfg.get("pool_directory")
        if not isinstance(raw_directory, str) or not raw_directory:
            raise Fault("bad_value", "pool_directory is an absolute path on this machine")
        directory = Path(raw_directory)
        if not directory.is_absolute():
            raise Fault("bad_value", "pool_directory is an absolute path on this machine")
        address = cfg.get("pool_address")
        if address is not None and not isinstance(address, str):
            raise Fault("bad_value", "pool_address is this machine's private address and prefix, such as 192.168.1.2/24")
        port = _int(cfg.get("pool_port"), "pool_port", 1024, 65535, 50053)
        models = [engine["model"]["model"]]
        return {"pool_cfg": {"directory": directory, "engine": engine, "address": address, "port": port},
                "models": models, "offer": _offer_config(cfg, models),
                "endpoint": "http://localhost", "reachable": self._pool_serving()}

    def _pool_serving(self):
        """This machine is the head of a running, unpaused pool."""
        runtime = self.pool_runtime
        return bool(runtime and runtime.machine == runtime.doc["head"] and not runtime.paused and not runtime.stopped.is_set())

    def _pool_ready(self):
        """What this machine renews on Network: its part of the pool is running and not paused."""
        runtime = self.pool_runtime
        return bool(runtime and not runtime.paused and runtime.status()["ready"])

    def _pool_busy(self):
        """Idle-only and the kill switch for a pool member: the kill switch latched, the offer off or outside its hours,
        or the machine in use. Any member busy pauses the whole pool (the head asks every member every half second)."""
        if self.pool_killed.is_set():
            return True
        if not self.offer["enabled"] or not self._within_hours():
            return True
        return self._paused()

    def _gpu_is_ours(self):
        """While this machine runs its pool's engine, the GPU's use is the pool's own, unless another program is on it
        (NVIDIA lists the processes; elsewhere the listed busy processes and the keyboard still count)."""
        runtime = self.pool_runtime
        ours = runtime.engine_pids() if runtime else set()
        if not ours:
            return False
        others = _gpu_compute_pids()
        return others is None or not (others - ours)

    def _pool_loop(self):
        """Announce this machine until a pool is approved here, then run it. A pool this machine left (revoked,
        removed, signed out, another owner) ends here: its key is gone and the machine announces itself again."""
        from .pool_registry import Membership, Registry, local_address
        from .pool_runtime import PoolRuntime
        cfg = self.pool_cfg
        directory, approval_file = cfg["directory"], cfg["directory"] / "approval.json"
        announced = 0.0
        while not self.pool_stopped.is_set():
            try:
                if not approval_file.exists():
                    # Not approved here: stay on the owner's "Pool these machines" list (Network forgets after 5 min).
                    if self.cfg.get("pool_credential_file") and time.monotonic() - announced > 60:
                        from .pool_cli import memory
                        registry = Registry(self.cfg["pool_credential_file"])
                        registry.announce(local_address(cfg["address"]), cfg["port"], memory())
                        announced = time.monotonic()
                    self.pool_stopped.wait(5)
                    continue
                approval = json.loads(approval_file.read_text())
                key = directory / "identity" / "key.pem"
                registry = Registry(approval["credential_file"])
                membership = Membership(registry, approval["pool_id"], key, ready=self._pool_ready)
                doc = membership()
                if doc is None or doc["owner"] != approval["owner"] or doc["head"] != approval["head"] or \
                        sorted(m["id"] for m in doc["machines"]) != approval["machines"]:
                    # Left, revoked or changed: drop the key and the approval at once; a new pool needs a new approval.
                    shutil.rmtree(str(directory / "identity"), ignore_errors=True)
                    approval_file.unlink(missing_ok=True)
                    self.pool_error = "this machine is no longer in pool %s" % approval["pool_id"]
                    continue
                machine = registry.credentials()["device_id"]
                # Raises ValueError until every machine has approved on itself.
                runtime = PoolRuntime(doc, machine, directory, cfg["engine"], self._pool_busy, membership)
                if self.pool_stopped.is_set():
                    return
                self.pool_runtime = runtime
                self.opener = runtime.opener
                runtime.start()
                self.pool_error = None
                while not runtime.stopped.wait(1):
                    self.pool_error = runtime.last_error
                if self.pool_stopped.is_set():
                    return
                # The runtime left the pool (its key is deleted): forget it and announce again.
                self.pool_runtime = None
                self.opener = self.local_opener
                approval_file.unlink(missing_ok=True)
            except (OSError, KeyError, ValueError, TypeError) as error:
                self.pool_error = "%s: %s" % (type(error).__name__, str(error)[:200])
                self.pool_stopped.wait(2)

    def on_stop(self, info):
        """The kill switch on this machine (an stop) stops the whole pool now and holds it until the latch is
        cleared; the Link stopping closes it and keeps the key. A turn's halt, a lost link or a command's timeout is not
        about the pool. Without a pool, every stop is as before (nothing moves here)."""
        if not self.cfg.get("pool_directory"):
            return Plugin.on_stop(self, info)
        if info.emergency:
            self.pool_killed.set()
            runtime = self.pool_runtime
            if runtime:
                runtime.halt()
        elif info.cause == "shutdown":
            self.close()

    def on_resume(self, info):
        """The stop latch was cleared by its owner: the pool may run again, after every member's own checks."""
        self.pool_killed.clear()

    def close(self):
        """The plugin is ending: stop the pool's engines and its private link now; the key stays for the next start."""
        self.pool_stopped.set()
        runtime = self.pool_runtime
        if runtime:
            runtime.close()
        # The models it runs go with it.
        for running in list(self.served.values()):
            running.stop()
        self.served.clear()

    def _readiness(self):
        """What describe's models, ready and ai.local follow, read without asking any server: each served model's
        readiness and address, the models and server found, the pool's state, read-aloud, the review and, for each
        model, where a prompt goes now and whether a proxy would carry it. A change means the published describe is out
        of date."""
        runtime = self.pool_runtime
        speech = self.speech
        served = tuple(sorted((a, bool(s.ready), str(s.endpoint)) for a, s in list(self.served.items())))
        models = list(self.models) + ([speech["model"]] if speech else [])
        routes = tuple((m, self._local_route(m)) for m in models)
        return (served, tuple(self.models), bool(self.reachable), self.endpoint, tuple(sorted(getattr(self, "extra", {}).items())),
                (bool(runtime), bool(runtime and runtime.paused), self._pool_serving(), self.pool_killed.is_set()),
                speech and (speech["model"], speech["endpoint"]), repr(self.review),
                tuple((m, kind, url, privacy._safe(self._proxied, url) if url else None) for m, (kind, url) in routes))

    def describe(self, config):
        try:
            self._configure(config, start=False)
        except Fault:
            self.described_as = None
            return {}
        # What this describe is made from, read before it is made: a model that becomes ready (or stops) while it is
        # made then differs from it at the next poll, which describes again, instead of matching a line that missed it.
        try:
            made_from = self._readiness()
        except Exception:
            made_from = None   # unknown: poll describes again
        offer = self._offer_view()
        out = {"ai": {"models": self.models, "ready": self.reachable and bool(self.models),
                      "max_tokens": self.max_tokens, "tools": True, "embed": True,
                      "speed": {m: round(r, 1) for m, r in self._speed_view().items()},
                      "offer": offer, "uses": self._uses_view(offer)}}
        if self.speech:
            # The speech model is listed with the others, as bot.command@1 1.2.0 asks, but it is never offered to the
            # network and a chat or embedding for it is refused: it only reads aloud, for the owner.
            out["ai"]["models"] = self.models + [m for m in (self.speech["model"],) if m not in self.models]
            out["ai"]["speech"] = True
            out["ai"]["voices"] = list(self.speech["voices"])
        out["ai"]["local"] = privacy.local_view(out["ai"]["models"], self._local_route, self.review, VERSION,
                                                served_models.LLAMA_BUILD, proxied=self._proxied)
        if self.serve_specs:
            out["ai"]["serving"] = self._serve_view()
        if self.cfg.get("pool_directory"):
            runtime = self.pool_runtime
            state = ("stopped" if self.pool_killed.is_set() else "waiting" if not runtime
                     else "serving" if not runtime.paused else "paused")
            out["ai"]["pool"] = {"id": runtime.doc["id"] if runtime else None,
                                 "role": (("head" if runtime.machine == runtime.doc["head"] else "member") if runtime else None),
                                 "state": state,
                                 "problem": (self.pool_error or "")[:200] or None,
                                 # Its engine's priority as the system reports it while it serves (AW-03): never beside
                                 # "paused" or "stopped", even while a paused head still keeps its engine alive.
                                 **(runtime.engine_priority() if runtime and state == "serving" else {})}
        self.described_as = made_from
        return out

    def setup(self, config):
        self._configure(config, start=True, force_serve=True)
        self.pool_allow_start = True
        if self.endpoint is None and not (config or {}).get("serve"):
            self.log("no model server answers yet (Ollama, LM Studio or llama.cpp's server, or the endpoint in config)")

    # ---- one reply --------------------------------------------------------------------------------------------------
    def handle(self, cmd):
        if cmd.kind == "ai" and isinstance(cmd.value, dict) and "voice" in cmd.value:
            return self._speak(cmd, cmd.value)
        if self.cfg.get("pool_directory") and not self._pool_serving():
            raise Fault("not_ready", "this machine's pool is paused, waiting for every machine to approve, or served by its head")
        if cmd.kind != "ai":
            raise Fault("unsupported", "the ai plugin takes ai commands only")
        v = cmd.value if isinstance(cmd.value, dict) else {}
        model = v.get("model")
        messages = v.get("messages")
        # The router marks a community request with the community/ model prefix (the ai command's value is closed to
        # extra fields); strip it before the local server sees the name. v.community is accepted for older callers.
        community = v.get("community") is True or (isinstance(model, str) and model.startswith("community/"))
        if isinstance(model, str) and model.startswith("community/"):
            model = model[len("community/"):]
        if not isinstance(model, str) or not model or len(model) > 200:
            raise Fault("bad_value", "model is the name of a model this machine offers")
        if community:
            if not self.offer["enabled"]:
                raise Fault("not_allowed", "this machine is not offering its models to the network")
            if not self._within_hours():
                raise Fault("not_allowed", "the owner\'s offer is outside its hours")
            if self._paused():
                raise Fault("not_allowed", "the machine is in use or has not been quiet for %d minutes" % (self.offer["quiet_minutes"] or 0))
            if model not in self.offer["models"]:
                raise Fault("bad_value", "this machine does not offer %s to the network (it offers: %s)" % (model, ", ".join(self.offer["models"][:20]) or "none"))
        if v.get("input") is not None:
            return self._embed(cmd, v, model, community)
        sent = [_message(m) for m in messages] if isinstance(messages, list) and 0 < len(messages) <= MAX_MESSAGES else None
        if not sent or any(m is None for m in sent):
            raise Fault("bad_value", "messages are 1 to %d of {role: system|user|assistant|tool, content: text}; tool_calls on an assistant message, tool_call_id on a tool one" % MAX_MESSAGES)
        tools = None
        if v.get("tools") is not None:
            tools = _tools(v.get("tools"))
            if tools is None:
                raise Fault("bad_value", "tools are 1 to %d of {type: function, function: {name, description?, parameters?}}" % MAX_TOOLS)
        tool_choice = v.get("tool_choice")
        if tool_choice is not None and tool_choice not in ("auto", "none"):
            raise Fault("bad_value", "tool_choice is auto or none")
        if not self.reachable:
            self._configure_again()
        if not self.reachable:
            raise Fault("not_ready", "no model server answers on this machine (start Ollama, LM Studio or llama.cpp's server)")
        if model not in self.models:
            self._configure_again()
            if model not in self.models:
                raise Fault("bad_value", "this machine does not offer %s (it offers: %s)" % (model, ", ".join(self.models[:20]) or "none"))
        max_tokens = _int(v.get("max_tokens"), "max_tokens", 1, self.max_tokens, self.max_tokens)
        temperature = v.get("temperature")
        if temperature is not None and (isinstance(temperature, bool) or not isinstance(temperature, (int, float)) or not 0 <= temperature <= 2):
            raise Fault("bad_value", "temperature is 0 to 2")
        capacity = self.offer["concurrency"] if self.offer["enabled"] else 1
        with self.lock:
            if self.active >= capacity:
                raise Fault("not_ready", "the model is answering another request on this machine: try again in a moment")
            self.active += 1
        body = {"model": model, "messages": sent, "max_tokens": max_tokens, "stream": False}
        if temperature is not None:
            body["temperature"] = temperature
        if tools:
            body["tools"] = tools
            body["tool_choice"] = tool_choice or "auto"
        try:
            threading.Thread(target=self._reply, args=(cmd.id, body, community), name="ai-reply", daemon=True).start()
        except Exception:
            self._release()
            raise
        raise Deferred()

    def _speak(self, cmd, v):
        """Read-aloud (bot.command@1 1.2.0, plan 141): {model, input, voice, speed?} → {model, voice, mime_type, audio}
        from the owner's own speech server's /v1/audio/speech. Off until the owner names the server and its voices;
        only for the machine's owner, never a community request; the words and the sound are passed on, never kept."""
        speech = self.speech
        if not speech:
            raise Fault("unsupported", "this machine does not read aloud: its owner has not set up a speech server here")
        role = (cmd.operator or {}).get("role")
        model = v.get("model")
        if v.get("community") is True or (isinstance(model, str) and model.startswith("community/")) or role != "owner":
            raise Fault("not_allowed", "this machine reads aloud for its owner only")
        unknown = sorted(set(v) - SPEECH_KEYS)
        if unknown:
            raise Fault("bad_value", "a reading is {model, input, voice, speed?}; %s is not taken (the volume stays in the browser)" % unknown[0])
        text, voice, speed = v.get("input"), v.get("voice"), v.get("speed", 1)
        if not isinstance(text, str) or not text.strip() or len(text) > MAX_SPEECH_CHARS:
            raise Fault("bad_value", "input is the words to read, 1 to %d characters" % MAX_SPEECH_CHARS)
        if isinstance(speed, bool) or not isinstance(speed, (int, float)) or not 0.5 <= speed <= 2:
            raise Fault("bad_value", "speed is 0.5 to 2")
        if model != speech["model"]:
            raise Fault("bad_value", "this machine reads aloud with %s" % speech["model"])
        if not isinstance(voice, str) or voice not in speech["voices"]:
            raise Fault("bad_value", "this machine does not have that voice (it has: %s)" % ", ".join(speech["voices"][:20]))
        capacity = self.offer["concurrency"] if self.offer["enabled"] else 1
        with self.lock:
            if self.active >= capacity:
                raise Fault("not_ready", "this machine is answering another request: try again in a moment")
            self.active += 1
        body = {"model": model, "input": text, "voice": voice, "speed": speed, "response_format": speech["format"]}
        try:
            threading.Thread(target=self._speak_reply, args=(cmd.id, body, speech), name="ai-speech", daemon=True).start()
        except Exception:
            self._release()
            raise
        raise Deferred()

    def _speak_reply(self, cid, body, speech):
        try:
            req = urllib.request.Request(speech["endpoint"] + "/v1/audio/speech", data=json.dumps(body).encode("utf-8"),
                                         headers={"Content-Type": "application/json", "Accept": SPEECH_FORMATS[speech["format"]]})
            with self._open_local(req, timeout=speech["timeout_s"]) as r:
                kind = (r.headers.get("Content-Type") or "").split(";")[0].strip().lower()
                audio = r.read(MAX_SPEECH_AUDIO + 1)
                # What the server said it would send but did not: a connection that closed early reads short, not as
                # an error, and would otherwise go out as a whole reading.
                missing = getattr(r, "length", None)
            if kind and kind not in SPEECH_MIMES and kind != "application/octet-stream":
                return self.fail(cid, "hardware", "the speech server gave no audio (%s)" % kind[:60])
            if not audio:
                return self.fail(cid, "hardware", "the speech server gave no audio")
            if len(audio) <= MAX_SPEECH_AUDIO and isinstance(missing, int) and missing > 0:
                return self.fail(cid, "hardware", "the speech server's sound was cut off")
            if len(audio) > MAX_SPEECH_AUDIO:
                return self.fail(cid, "bad_value", "the reading is too long for one answer: send fewer words")
            if self.speech is not speech:
                # The owner turned read-aloud off (even if on again since), or changed its server or voices, while
                # this one was read.
                return self.fail(cid, "not_allowed", "read-aloud changed on this machine while it was reading")
            self.complete(cid, {"model": body["model"], "voice": body["voice"],
                                "mime_type": SPEECH_MIMES.get(kind) or SPEECH_FORMATS[speech["format"]],
                                "audio": base64.b64encode(audio).decode("ascii")})
        except urllib.error.HTTPError as e:
            self.fail(cid, "hardware", "the speech server answered %d" % e.code)
        except http.client.HTTPException:
            # A chunked reply that broke off (IncompleteRead) or a malformed one: fail now, never leave it unanswered.
            self.fail(cid, "hardware", "the speech server's sound was cut off")
        except (OSError, ValueError, urllib.error.URLError) as e:
            self.fail(cid, "hardware", "the speech server did not answer: %s" % (getattr(e, "reason", None) or e))
        finally:
            self._release()

    def _embed(self, cmd, v, model, community):
        """An embedding request (contracts 0.448.0, Link v0.82.0): {model, input: [text, ...]} → {model, embeddings, usage?}
        from the model server's OpenAI-compatible /v1/embeddings, one vector per text in the order given. The owner, 11-18:
        heavy work runs on the shared node via Link; embeddings were the last model on production."""
        texts = v.get("input")
        if (not isinstance(texts, list) or not 0 < len(texts) <= MAX_EMBED_INPUTS or v.get("messages") is not None
                or any(not _embed_item_ok(t) for t in texts)
                or sum(1 for t in texts if isinstance(t, dict) and "image" in t) > MAX_EMBED_IMAGES):
            raise Fault("bad_value", "input is 1 to %d items (texts of at most %d characters, or {\"image\": base64} of at most 2 MB, %d images at most), without messages" % (MAX_EMBED_INPUTS, MAX_EMBED_CHARS, MAX_EMBED_IMAGES))
        own_server = model in getattr(self, "extra", {})
        if not self.reachable and not own_server:
            self._configure_again()
        if not self.reachable and not own_server:
            raise Fault("not_ready", "no model server answers on this machine (start Ollama, LM Studio or llama.cpp's server)")
        if model not in self.models:
            self._configure_again()
            if model not in self.models:
                raise Fault("bad_value", "this machine does not offer %s (it offers: %s)" % (model, ", ".join(self.models[:20]) or "none"))
        capacity = self.offer["concurrency"] if self.offer["enabled"] else 1
        with self.lock:
            if self.active >= capacity:
                raise Fault("not_ready", "the model is answering another request on this machine: try again in a moment")
            self.active += 1
        try:
            threading.Thread(target=self._embed_reply, args=(cmd.id, {"model": model, "input": texts}, community), name="ai-embed", daemon=True).start()
        except Exception:
            self._release()
            raise
        raise Deferred()

    def _embed_reply(self, cid, body, community=False):
        try:
            req = urllib.request.Request((self._endpoint_for(body.get("model")) or "") + "/v1/embeddings", data=json.dumps(body).encode("utf-8"),
                                         headers={"Content-Type": "application/json", "Accept": "application/json"})
            started = self.clock()
            with self._open(req, timeout=self.timeout_s) as r:
                doc = json.loads(r.read(16 * 1024 * 1024).decode("utf-8"))
            rows = doc.get("data") if isinstance(doc, dict) else None
            if not isinstance(rows, list) or len(rows) != len(body["input"]):
                return self.fail(cid, "hardware", "the model server gave no embeddings")
            rows = sorted(rows, key=lambda x: x.get("index", 0) if isinstance(x, dict) else 0)
            vectors = []
            for row in rows:
                vec = row.get("embedding") if isinstance(row, dict) else None
                if not isinstance(vec, list) or not vec or any(isinstance(x, bool) or not isinstance(x, (int, float)) for x in vec):
                    return self.fail(cid, "hardware", "the model server gave an embedding that is not numbers")
                vectors.append([round(float(x), 6) for x in vec])
            out = {"model": str(doc.get("model") or body["model"]), "embeddings": vectors, "ms": int((self.clock() - started) * 1000)}
            usage = doc.get("usage")
            if isinstance(usage, dict):
                out["usage"] = {k: int(usage[k]) for k in ("prompt_tokens", "total_tokens") if isinstance(usage.get(k), (int, float))}
            if len(json.dumps(out)) > MAX_EMBED_REPLY:
                return self.fail(cid, "bad_value", "the vectors are too large for one answer: send fewer texts")
            if community:
                with self.lock:
                    self.community["requests"] += 1
                    self.community["tokens_in"] += int((out.get("usage") or {}).get("prompt_tokens") or 0)
                out["community"] = True
            self.complete(cid, out)
        except urllib.error.HTTPError as e:
            self.fail(cid, "hardware", "the model server answered %d" % e.code)
        except (OSError, ValueError, urllib.error.URLError) as e:
            self.fail(cid, "hardware", "the model server did not answer: %s" % (getattr(e, "reason", None) or e))
        finally:
            self._release()

    def _speed_view(self):
        with self.lock:
            return self._current_speed()

    def _current_answer(self, model, answer):
        """Whether an answer's result may change the model's speed; call with self.lock held. Not when it began before
        the server or the offered models changed, when another server answers the model now, or when an answer that
        began after it was already counted or failed (it is late: the newer observation stands)."""
        return (answer["generation"] == self.speed_generation and model in self.models
                and answer["source"] == self._source_for(model) and answer["seq"] > self.speed_seen.get(model, 0))

    def _measure(self, model, tokens, ms, at, answer):
        """Keeps how fast this model answered: the reply's tokens over the whole answer's time (reading the prompt
        included, so it is what a person waits), averaged with the earlier current answers of the same server, the
        latest counting most. A late answer (see _current_answer) is not counted."""
        if not isinstance(tokens, int) or tokens < 1 or not ms or ms < 1:
            return
        rate = tokens / (ms / 1000.0)
        with self.lock:
            if not self._current_answer(model, answer):
                return
            self.speed_seen[model] = answer["seq"]
            before = self.speed.get(model)
            if before is not None and (before[2] != answer["source"] or at - before[1] > SPEED_FRESH_S):
                before = None   # an old average, or another server's, is not mixed into a new observation
            self.speed[model] = (rate if before is None else before[0] * 0.7 + rate * 0.3,
                                 at if before is None else max(at, before[1]), answer["source"])
            self.last_model = model

    def _forget_speed(self, model, answer):
        """The model's answer failed: its earlier speed is no longer what this machine does now, unless the failure is
        late (see _current_answer): an answer begun after it, or on the server that answers now, stands."""
        with self.lock:
            if not self._current_answer(model, answer):
                return
            self.speed_seen[model] = answer["seq"]
            self.speed.pop(model, None)
            if self.last_model == model:
                self.last_model = None

    def _release(self):
        with self.lock:
            self.active = max(0, self.active - 1)

    def poll(self):
        """Sensors: whether a model is answering now (ai_busy), what own use and sharing are doing now (ai_own,
        ai_sharing: the states of describe's ai.uses), the last model's speed here (ai_model, ai_tokens_per_s) once one
        has answered, and what this machine served to the network (ai_community_*)."""
        with self.lock:
            busy = 1 if self.active else 0
            served = dict(self.community)
            current = self._current_speed()
            last = self.last_model
        try:
            self._describe_if_changed()
        except Exception as e:   # the sensors still go out
            self.log("describe again failed: %r" % (e,))
        sensors = {"ai_busy": busy}
        # What own use and sharing are doing now (AW-03): describe goes out at start and again only when a model's
        # readiness changes, so it cannot say this.
        sensors["ai_own"], sensors["ai_sharing"] = self._use_states(self._offer_view())
        if last is not None and last in current:
            sensors["ai_model"] = last[:120]
            sensors["ai_tokens_per_s"] = round(current[last], 1)
        if served["requests"]:
            sensors["ai_community_requests"] = served["requests"]
            sensors["ai_community_tokens_in"] = served["tokens_in"]
            sensors["ai_community_tokens_out"] = served["tokens_out"]
        return {"sensors": sensors}

    def _describe_if_changed(self):
        """Send describe again once what it was made from has changed (a served model became ready or stopped, the
        server or pool came or went). Status reports the last describe Link received, and the first is made before setup
        starts any model: without this it would say "No model answers on this machine now" while one does, and keep a
        confirmation for a model that has stopped. A readiness that cannot be read counts as changed."""
        try:
            now = self._readiness()
        except Exception:
            now = None
        if now is None or now != self.described_as:
            again = getattr(self, "describe_again", None)   # an SDK from before describe_again has none
            if again is not None:
                again()

    def _configure_again(self):
        try:
            self._configure(self.cfg)
        except Fault:
            pass

    def _reply(self, cid, body, community=False):
        answer = self._begin_answer(body["model"])
        try:
            req = urllib.request.Request((self._endpoint_for(body.get("model")) or "") + "/v1/chat/completions", data=json.dumps(body).encode("utf-8"),
                                         headers={"Content-Type": "application/json", "Accept": "application/json"})
            started = self.clock()
            with self._open(req, timeout=self.timeout_s) as r:
                doc = json.loads(r.read(4 * 1024 * 1024).decode("utf-8"))
            choice = (doc.get("choices") or [{}])[0] if isinstance(doc, dict) else {}
            msg = choice.get("message") if isinstance(choice, dict) else None
            content = msg.get("content") if isinstance(msg, dict) else None
            calls = []
            if isinstance(msg, dict) and isinstance(msg.get("tool_calls"), list) and body.get("tools"):
                for i, c in enumerate(msg["tool_calls"][:MAX_CALLS]):
                    made = _call(c)
                    if made is not None:
                        made["id"] = made["id"] or "call_%d" % (i + 1)   # some servers give no id
                        calls.append(made)
            if not isinstance(content, str):
                if not calls:
                    self._forget_speed(body["model"], answer)
                    return self.fail(cid, "hardware", "the model server gave no reply")
                content = ""
            ended = self.clock()
            out = {"model": str(doc.get("model") or body["model"]),
                   "message": {"role": "assistant", "content": content[:MAX_REPLY_CHARS]},
                   "ms": int((ended - started) * 1000)}
            if calls:
                out["message"]["tool_calls"] = calls
            if isinstance(choice.get("finish_reason"), str):
                out["finish_reason"] = choice["finish_reason"]
            usage = doc.get("usage")
            if isinstance(usage, dict):
                out["usage"] = {k: int(usage[k]) for k in ("prompt_tokens", "completion_tokens", "total_tokens")
                                if isinstance(usage.get(k), (int, float))}
            self._measure(body["model"], (out.get("usage") or {}).get("completion_tokens"), out["ms"], ended, answer)
            if community:
                usage = out.get("usage") or {}
                with self.lock:
                    self.community["requests"] += 1
                    self.community["tokens_in"] += int(usage.get("prompt_tokens") or 0)
                    self.community["tokens_out"] += int(usage.get("completion_tokens") or 0)
                out["community"] = True
            self.complete(cid, out)
        except urllib.error.HTTPError as e:
            self._forget_speed(body["model"], answer)
            self.fail(cid, "hardware", "the model server answered %d" % e.code)
        except (OSError, ValueError, urllib.error.URLError) as e:
            self._forget_speed(body["model"], answer)
            self.fail(cid, "hardware", "the model server did not answer: %s" % (getattr(e, "reason", None) or e))
        finally:
            self._release()
