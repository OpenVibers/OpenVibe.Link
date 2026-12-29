"""Owner-local Piper text-to-audio adapter. No player, microphone or network.

This is a Python-only entry point until the shared wire contract admits speech.
The caller supplies local plugin configuration, never a command or model chosen
by another service. Audio is returned as a complete PCM WAV byte string.
"""
import io
import json
from pathlib import Path
import shutil
import subprocess
import threading
import time
import wave

from openvibe_plugin import Fault

VOICE_ID = "piper"
MAX_TEXT_BYTES = 4000
MAX_AUDIO_BYTES = 4 * 1024 * 1024
MAX_CONFIG_BYTES = 64 * 1024
TIMEOUT_S = 30


def _configured(config):
    if not isinstance(config, dict) or config.get("local_tts") is not True:
        return None
    model_value = config.get("piper_model")
    if not isinstance(model_value, str) or not model_value:
        return None
    try:
        model = Path(model_value).expanduser().resolve(strict=True)
        if model.suffix.lower() != ".onnx" or not model.is_file():
            return None
        # Piper models carry their PCM sample rate alongside the model.
        sidecar = Path(str(model) + ".json")
        if not sidecar.is_file():
            return None
        with sidecar.open("rb") as source:
            raw = source.read(MAX_CONFIG_BYTES + 1)
        if len(raw) > MAX_CONFIG_BYTES:
            return None
        rate = json.loads(raw)["audio"]["sample_rate"]
        if type(rate) is not int or not 8000 <= rate <= 48000:
            return None
    except (OSError, RuntimeError, ValueError, KeyError, TypeError):
        return None
    executable = shutil.which("piper")
    if not executable:
        return None
    return executable, model, rate


def list_voices(config):
    """Only the usable, owner-configured voice; do not enumerate local files."""
    available = _configured(config)
    if not available:
        return []
    return [{"id": VOICE_ID, "name": "Piper", "sample_rate": available[2]}]


def _raw_pcm(executable, model, text):
    """Piper's fixed raw-output operation; only the literal text is on stdin."""
    try:
        proc = subprocess.Popen(
            [executable, "--model", str(model), "--output-raw"],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL, shell=False,
        )
    except OSError:
        raise Fault("unavailable", "Local Piper could not start") from None

    result = []
    errors = []
    limit = MAX_AUDIO_BYTES - 44  # PCM WAV has a 44-byte header.

    def kill():
        try:
            proc.kill()
        except OSError:
            pass

    def write_text():
        try:
            proc.stdin.write(text)
        except OSError:
            errors.append("write")
            kill()
        finally:
            try:
                proc.stdin.close()
            except OSError:
                errors.append("write")
                kill()

    def read_audio():
        try:
            # Read at most one byte beyond the cap, even if Piper never stops.
            pcm = proc.stdout.read(limit + 1)
            result.append(pcm)
            if len(pcm) > limit:
                kill()
        except OSError:
            errors.append("read")
            kill()
        finally:
            proc.stdout.close()

    deadline = time.monotonic() + TIMEOUT_S
    writer = threading.Thread(target=write_text, daemon=True)
    reader = threading.Thread(target=read_audio, daemon=True)
    reader.start()
    writer.start()
    try:
        rc = proc.wait(timeout=max(0, deadline - time.monotonic()))
    except subprocess.TimeoutExpired:
        kill()
        try:
            proc.wait(timeout=1)
        except subprocess.TimeoutExpired:
            pass
        raise Fault("timeout", "Local Piper took too long") from None
    for thread in (writer, reader):
        thread.join(max(0, deadline - time.monotonic()))
    if writer.is_alive() or reader.is_alive():
        kill()
        raise Fault("timeout", "Local Piper took too long")
    pcm = result[0] if result else b""
    if len(pcm) > limit:
        raise Fault("too_large", "Local audio exceeded its size limit")
    if rc or errors or not pcm or len(pcm) % 2:
        raise Fault("unavailable", "Local Piper did not return complete audio")
    return pcm


def synthesize(config, text, voice_id=VOICE_ID):
    """Render bounded WAV bytes locally. Configuration is not a request value."""
    if not isinstance(config, dict) or config.get("local_tts") is not True:
        raise Fault("unsupported", "Local text-to-audio is off")
    if voice_id != VOICE_ID:
        raise Fault("bad_value", "Unknown local voice")
    if not isinstance(text, str):
        raise Fault("bad_value", "A nonempty text value is required")
    # Check length first so a very large string never needs an encoded copy.
    if len(text) > MAX_TEXT_BYTES:
        raise Fault("too_large", "Text exceeded its size limit")
    if not text.strip() or "\0" in text:
        raise Fault("bad_value", "A nonempty text value is required")
    try:
        data = text.encode("utf-8") + b"\n"
    except UnicodeError:
        raise Fault("bad_value", "Text is not valid UTF-8") from None
    if len(data) > MAX_TEXT_BYTES + 1:
        raise Fault("too_large", "Text exceeded its size limit")
    available = _configured(config)
    if not available:
        raise Fault("unavailable", "No configured local Piper voice is available")
    executable, model, rate = available
    pcm = _raw_pcm(executable, model, data)
    out = io.BytesIO()
    with wave.open(out, "wb") as wav:
        wav.setnchannels(1)
        wav.setsampwidth(2)
        wav.setframerate(rate)
        wav.writeframes(pcm)
    return out.getvalue()
