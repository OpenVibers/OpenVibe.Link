"""The robot's speaker: speech made on OpenVibe, played aloud on the robot.

The owner, 2026-12-02: a USB speaker plugged into the robot reads the channel's chat TTS out loud, and the speech comes
from openvibe.live, because people equip their own voices there. So the robot never synthesizes anything itself: a
``say`` command carries the clip OpenVibe Chat made (``audio_b64`` and its ``mime``), and this plays it with ffmpeg on
an ALSA device, one clip after another on a worker thread. ``handle()`` only queues, so the ack is immediate.

``find_device("auto")`` picks the first USB sound card (``plughw:CARD=<id>``, which converts rate and channels for
it); a setting that names a device is used as it is, and ``off`` (or no device) leaves the robot without speech.

Loud and quiet (the owner, 2026-12-03: "the tts speaker is kinda quiet … it also makes a buzzing noise … when no one
is talking dont make it on"): ``Mixer`` turns the card's own volume up while a clip plays and mutes it when the queue
is empty, each clip is evened out (loudnorm) and limited, and starts after a short lead-in, so a speaker waking from
USB suspend does not lose the first word.
"""

import base64
import binascii
import os
import queue
import re
import shutil
import subprocess
import tempfile
import threading

from openvibe_plugin import Fault

# The kinds of clip OpenVibe Chat sends (Polly and the other engines answer MP3; a few answer WAV or Ogg).
MIMES = {
    "audio/mpeg": ".mp3", "audio/mp3": ".mp3", "audio/wav": ".wav", "audio/x-wav": ".wav", "audio/wave": ".wav",
    "audio/ogg": ".ogg", "audio/opus": ".opus", "audio/webm": ".webm", "audio/aac": ".aac", "audio/mp4": ".m4a",
}
MAX_BYTES = 768 * 1024  # about a minute and a half of TTS; Link reads at most 1 MiB a frame from Bot
QUEUE = 8
PLAY_TIMEOUT_S = 150
LEAD_IN_MS = 250  # silence before each clip: a USB card waking up (and its amplifier) swallows the first moment
TAIL_S = 0.3  # and after it, so the last word is out before the device closes
CARDS_PATH = "/proc/asound/cards"
_USB_CARD = re.compile(r"^\s*\d+\s+\[(\S+)\s*\]:\s*USB-Audio", re.M)


def read_cards():
    try:
        with open(CARDS_PATH) as f:
            return f.read()
    except OSError:
        return ""


def find_device(setting, cards=None):
    """The ALSA device to play on, or None: a named device as given, "auto" the first USB sound card."""
    if setting in (None, False, "", "off", "none"):
        return None
    if setting != "auto":
        return str(setting)
    m = _USB_CARD.search(read_cards() if cards is None else cards)
    return "plughw:CARD=%s" % m.group(1) if m else None


def card_of(device):
    """The ALSA card of a device name (plughw:CARD=Device, hw:3,0, default:CARD=X), or None."""
    m = re.search(r"CARD=([^,]+)", device or "")
    if m:
        return m.group(1)
    m = re.match(r"^(?:plug)?hw:([^,]+)", device or "")
    return m.group(1) if m else None


def _amixer(argv):
    return subprocess.run(argv, stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=5,
                          check=True).stdout


class Mixer:
    """A card's own playback volume: ``percent`` (and unmuted) while a clip plays, muted while the speaker rests.
    ``run`` (argv → stdout) is replaced in tests. A card with no playback volume, or no amixer, is left alone."""

    def __init__(self, card, percent, log, run=None):
        self.card = card
        self.percent = max(0, min(100, int(percent)))
        self.log = log
        self.run = run or _amixer
        self.control = None  # ("PCM,0", whether it has a mute switch)
        self.broken = False

    def _find(self):
        """The first simple control with a playback volume."""
        name, caps = None, []
        for line in self.run(["amixer", "-c", self.card, "scontents"]).splitlines() + ["Simple mixer control 'end',0"]:
            m = re.match(r"^Simple mixer control '(.+)',(\d+)", line)
            if m:
                if name and "pvolume" in caps:
                    return name, "pswitch" in caps
                name, caps = "%s,%s" % (m.group(1), m.group(2)), []
            elif line.strip().startswith("Capabilities:"):
                caps = line.split(":", 1)[1].split()
        return None

    def set(self, playing):
        if self.broken:
            return
        try:
            if self.control is None:
                self.control = self._find()
                if self.control is None:
                    self.broken = True
                    self.log("adeept_adr036: speaker: card %s has no playback volume; left as it is", self.card)
                    return
            name, switch = self.control
            if playing:
                args = ["%d%%" % self.percent] + (["unmute"] if switch else [])
            else:
                args = ["mute"] if switch else ["0%"]
            self.run(["amixer", "-q", "-c", self.card, "sset", name] + args)
        except Exception as e:
            self.broken = True
            self.log("adeept_adr036: speaker: could not set the volume of card %s: %s", self.card, e)


def clip_of(value):
    """(bytes, file suffix) of a say command's clip, or a bad_value Fault."""
    mime = str(value.get("mime") or "audio/mpeg").split(";")[0].strip().lower()
    if mime not in MIMES:
        raise Fault("bad_value", "say: audio type %s is not one of %s" % (mime[:40], ", ".join(sorted(MIMES))))
    raw = value.get("audio_b64")
    if not isinstance(raw, str) or not raw:
        raise Fault("bad_value", "say: audio_b64 must be base64 text")
    if len(raw) > MAX_BYTES * 4 // 3 + 4:
        raise Fault("bad_value", "say: the clip is over %d KiB" % (MAX_BYTES // 1024))
    try:
        data = base64.b64decode(raw, validate=True)
    except (binascii.Error, ValueError):
        raise Fault("bad_value", "say: audio_b64 is not base64")
    if not data:
        raise Fault("bad_value", "say: the clip is empty")
    return data, MIMES[mime]


class Speaker:
    """Plays clips on one ALSA device in order. ``run`` (argv → None, raising on failure) is replaced in tests."""

    def __init__(self, device, ffmpeg, volume=1.0, log=None, run=None, loudness=-14, mixer_percent=100, rest=True,
                 mixer_run=None):
        self.device = device
        self.ffmpeg = ffmpeg
        self.volume = max(0.0, min(4.0, float(volume)))
        self.loudness = max(-40.0, min(-5.0, float(loudness))) if loudness else 0.0
        self.log = log or (lambda *a: None)
        self.run = run or self._run_ffmpeg
        card = card_of(device)
        self.mixer = Mixer(card, mixer_percent, self.log, run=mixer_run) if card and mixer_percent else None
        self.rest = bool(rest)
        self.q = queue.Queue(maxsize=QUEUE)
        self.proc = None
        self.played = 0
        self.failed = 0
        self._lock = threading.Lock()
        self._dir = tempfile.mkdtemp(prefix="openvibe-adeept-say-")
        self._n = 0
        self._thread = threading.Thread(target=self._worker, name="adeept-say", daemon=True)
        self._thread.start()

    def filters(self):
        af = []
        if self.loudness:
            # A small speaker makes no bass; without it the words can be louder before they distort.
            af += ["highpass=f=120", "loudnorm=I=%g:TP=-1.5:LRA=9" % self.loudness, "aresample=48000"]
        af += ["volume=%.2f" % self.volume, "alimiter=limit=0.9:level=disabled",
               "adelay=%d:all=1" % LEAD_IN_MS, "apad=pad_dur=%g" % TAIL_S]
        return ",".join(af)

    def argv(self, path):
        return [self.ffmpeg, "-nostdin", "-hide_banner", "-loglevel", "error", "-i", path,
                "-af", self.filters(), "-f", "alsa", self.device]

    def play(self, value):
        data, suffix = clip_of(value)
        self._n += 1
        path = os.path.join(self._dir, "say-%d%s" % (self._n, suffix))
        with open(path, "wb") as f:
            f.write(data)
        try:
            self.q.put_nowait(path)
        except queue.Full:
            os.remove(path)
            raise Fault("busy", "the speaker has %d clips waiting" % QUEUE)

    def skip(self):
        """Stop the clip playing now and drop the waiting ones."""
        while True:
            try:
                path = self.q.get_nowait()
            except queue.Empty:
                break
            if path:
                _remove(path)
        with self._lock:
            p = self.proc
        if p is not None and p.poll() is None:
            p.kill()

    def close(self):
        self.skip()
        try:
            self.q.put_nowait(None)
        except queue.Full:
            pass
        self._thread.join(timeout=2)
        shutil.rmtree(self._dir, ignore_errors=True)

    def _run_ffmpeg(self, argv):
        with self._lock:
            self.proc = subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                         stderr=subprocess.PIPE)
        try:
            _, err = self.proc.communicate(timeout=PLAY_TIMEOUT_S)
        except subprocess.TimeoutExpired:
            self.proc.kill()
            self.proc.communicate()
            raise RuntimeError("playing took over %d s" % PLAY_TIMEOUT_S)
        finally:
            code = self.proc.returncode
            with self._lock:
                self.proc = None
        if code not in (0, -9):  # -9: skipped
            raise RuntimeError((err or b"").decode("utf-8", "replace").strip()[-300:] or "ffmpeg exited %s" % code)

    def _worker(self):
        if self.mixer and self.rest:
            self.mixer.set(False)  # quiet from the start
        while True:
            path = self.q.get()
            if path is None:
                return
            if self.mixer:
                self.mixer.set(True)
            try:
                self.run(self.argv(path))
                self.played += 1
            except Exception as e:
                self.failed += 1
                self.log("adeept_adr036: speaker: %s", e)
            finally:
                _remove(path)
            if self.mixer and self.rest and self.q.empty():
                self.mixer.set(False)


def _remove(path):
    try:
        os.remove(path)
    except OSError:
        pass
