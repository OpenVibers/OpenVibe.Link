"""Synthetic owner-local audio rendering; no executable, model or player is used."""
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from types import SimpleNamespace
from unittest.mock import patch
import wave

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_plugin import Fault
from openvibe_voice import Voice
try:
    from openvibe_voice import local_tts
except ImportError:
    local_tts = None  # The first assertion also runs against main.


class CapabilityAvailableTest(unittest.TestCase):
    def test_local_voice_api_returns_list(self):
        self.assertTrue(callable(getattr(Voice, "list_local_voices", None)), "list voices locally")
        self.assertTrue(callable(getattr(Voice, "synthesize_local", None)), "render bytes locally")
        self.assertEqual(Voice().list_local_voices(), [])


class Input:
    def __init__(self):
        self.data = b""
        self.closed = False

    def write(self, data):
        self.data += data

    def close(self):
        self.closed = True


class Output(io.BytesIO):
    def read(self, n=-1):
        self.size_requested = n
        return super().read(n)


class FakePiper:
    def __init__(self, raw=b"\x01\x00\xff\xff", rc=0, times_out=False):
        self.stdin = Input()
        self.stdout = Output(raw)
        self.rc = rc
        self.times_out = times_out
        self.killed = False
        self.waits = []

    def kill(self):
        self.killed = True

    def wait(self, timeout):
        self.waits.append(timeout)
        if self.times_out and not self.killed:
            raise subprocess.TimeoutExpired("fixture", timeout)
        return self.rc


class LocalTtsTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.model = Path(self.dir.name) / "installed.onnx"
        self.model.touch()
        self.sidecar = Path(str(self.model) + ".json")
        self.sidecar.write_text(json.dumps({"audio": {"sample_rate": 24000}}))
        self.config = {"local_tts": True, "piper_model": str(self.model)}
        self.voice = Voice()
        self.voice.cfg = self.config
        self.which = patch.object(local_tts.shutil, "which", return_value="/fixture/piper")
        self.which.start()
        self.addCleanup(self.which.stop)
        self.process = FakePiper()
        self.start = patch.object(local_tts.subprocess, "Popen", return_value=self.process)
        self.spawn = self.start.start()
        self.addCleanup(self.start.stop)

    def error(self, code, fn, *args):
        with self.assertRaises(Fault) as caught:
            fn(*args)
        self.assertEqual(caught.exception.code, code)

    def test_disabled_not_advertised_and_missing_model_or_binary(self):
        self.voice.cfg = {"piper_model": str(self.model)}
        self.assertEqual(self.voice.list_local_voices(), [])
        self.error("unsupported", self.voice.synthesize_local, "Hello")
        self.voice.cfg = {**self.config, "local_tts": "true"}
        self.assertEqual(self.voice.list_local_voices(), [])
        self.error("unsupported", self.voice.synthesize_local, "Hello")
        self.voice.cfg = self.config
        self.assertEqual(self.voice.list_local_voices(), [{"id": "piper", "name": "Piper", "sample_rate": 24000}])
        with patch.object(local_tts.shutil, "which", return_value=None):
            self.assertEqual(self.voice.list_local_voices(), [])
            self.error("unavailable", self.voice.synthesize_local, "Hello")
        self.sidecar.write_text('{"audio":{"sample_rate":false}}')
        self.assertEqual(self.voice.list_local_voices(), [])
        self.error("unavailable", self.voice.synthesize_local, "Hello")
        self.sidecar.unlink()
        self.assertEqual(self.voice.list_local_voices(), [])
        self.error("unavailable", self.voice.synthesize_local, "Hello")
        self.spawn.assert_not_called()

    def test_returns_bounded_wav_bytes_and_uses_only_fixed_piper_args(self):
        text = "Reading a sentence. (α)"
        output = self.voice.synthesize_local(text, "piper")
        self.assertIsInstance(output, bytes)
        with wave.open(io.BytesIO(output), "rb") as wav:
            self.assertEqual((wav.getnchannels(), wav.getsampwidth(), wav.getframerate()), (1, 2, 24000))
            self.assertEqual(wav.readframes(2), b"\x01\x00\xff\xff")
        self.assertEqual(self.process.stdin.data, text.encode("utf-8") + b"\n")
        self.assertTrue(self.process.stdin.closed)
        self.assertEqual(self.process.stdout.size_requested, local_tts.MAX_AUDIO_BYTES - 44 + 1)
        args, kwargs = self.spawn.call_args
        self.assertEqual(args[0], ["/fixture/piper", "--model", str(self.model.resolve()), "--output-raw"])
        self.assertFalse(kwargs["shell"])
        self.assertLessEqual(self.process.waits[0], local_tts.TIMEOUT_S)
        self.assertNotIn(str(self.model), str(self.voice.list_local_voices()))

    def test_bad_text_selection_and_size_never_start_piper(self):
        for text in [None, 42, "", " \n", "a\0b", "\ud800"]:
            self.error("bad_value", self.voice.synthesize_local, text)
        self.error("bad_value", self.voice.synthesize_local, "text", "missing")
        self.error("too_large", self.voice.synthesize_local, "a" * (local_tts.MAX_TEXT_BYTES + 1))
        self.error("too_large", self.voice.synthesize_local, "é" * (local_tts.MAX_TEXT_BYTES // 2 + 1))
        self.spawn.assert_not_called()
        self.assertTrue(self.voice.synthesize_local("é" * (local_tts.MAX_TEXT_BYTES // 2)))

    def test_oversize_timeout_bad_output_and_missing_piper_fail_without_audio(self):
        for raw, rc, times_out, code in [
            (b"abcdefghi", 0, False, "too_large"),
            (b"abcd", 0, True, "timeout"),
            (b"a", 0, False, "unavailable"),
            (b"", 0, False, "unavailable"),
            (b"ab", 1, False, "unavailable"),
        ]:
            with self.subTest(code=code, raw=raw, rc=rc):
                process = FakePiper(raw, rc, times_out)
                self.spawn.return_value = process
                with patch.object(local_tts, "MAX_AUDIO_BYTES", 52):
                    self.error(code, self.voice.synthesize_local, "Read")
                self.assertLessEqual(process.stdout.size_requested, 9)
                if code in ("too_large", "timeout"):
                    self.assertTrue(process.killed)
        self.spawn.return_value = FakePiper(b"abcdefgh")
        with patch.object(local_tts, "MAX_AUDIO_BYTES", 52):
            self.assertEqual(len(self.voice.synthesize_local("Read")), 52, "the exact byte boundary is allowed")
        self.spawn.side_effect = FileNotFoundError()
        self.error("unavailable", self.voice.synthesize_local, "Read")

    def test_stopped_and_busy_do_not_render_or_change_command_capability(self):
        # The plugin's local methods must not advertise or execute wire commands.
        self.assertNotIn("local_tts", self.voice.describe(self.config)["voice"])
        self.error("unsupported", self.voice.handle, None)
        with patch.object(self.voice, "_stopped", return_value=True):
            self.assertEqual(self.voice.list_local_voices(), [])
            self.error("unsupported", self.voice.synthesize_local, "Read")
        self.voice.local_tts_lock.acquire()
        try:
            self.error("busy", self.voice.synthesize_local, "Read")
        finally:
            self.voice.local_tts_lock.release()
        self.spawn.assert_not_called()
        # Stopped at admission, after the slot is taken, or before the audio is returned: refused each time.
        for answers in ([True], [False, True], [False, False, True]):
            with patch.object(self.voice, "_stopped", side_effect=answers):
                self.error("unsupported", self.voice.synthesize_local, "Read")
        self.assertFalse(self.voice.local_tts_lock.locked())

    def test_stop_then_resume_during_render_does_not_return_old_audio(self):
        pcm = b"\x01\x00"
        with patch.object(local_tts, "_raw_pcm") as render:
            def finish(*_args):
                self.voice.on_stop(SimpleNamespace(emergency=True, latched=True, cause="fixture"))
                return pcm
            # The runtime's stopped flag can already be clear again when old synthesis returns.
            render.side_effect = finish
            self.error("unsupported", self.voice.synthesize_local, "Read")
            render.side_effect = None
            render.return_value = pcm
            self.assertTrue(self.voice.synthesize_local("Read again"))

    def refresh(self, config):
        # The owner's config refresh: the runtime calls setup again with the new block.
        self.voice.setup({"engine": "file", "heard_file": os.path.join(self.dir.name, "heard"), **config})

    def test_revoked_config_discards_pending_result(self):
        pcm = b"\x01\x00"
        other = Path(self.dir.name) / "other.onnx"
        other.touch()
        Path(str(other) + ".json").write_text(json.dumps({"audio": {"sample_rate": 16000}}))
        self.refresh(self.config)
        changes = [
            ("opt-in turned off", lambda: self.refresh({**self.config, "local_tts": False})),
            ("config replaced", lambda: self.refresh({**self.config, "piper_model": str(other)})),
            ("same config refreshed", lambda: self.refresh(dict(self.config))),
            ("opt-in removed in place", lambda: self.voice.cfg.pop("local_tts")),
            ("config object swapped", lambda: setattr(self.voice, "cfg", dict(self.voice.cfg))),
        ]
        for name, change in changes:
            with self.subTest(name), patch.object(local_tts, "_raw_pcm") as render:
                self.refresh(self.config)

                def finish(*_args, change=change):
                    change()
                    return pcm
                render.side_effect = finish
                self.error("unsupported", self.voice.synthesize_local, "Read")
                self.assertEqual(render.call_count, 1)
                self.assertFalse(self.voice.local_tts_lock.locked())
        # An unchanged config still gets its audio, rendered with the configured model.
        self.refresh(self.config)
        with patch.object(local_tts, "_raw_pcm", return_value=pcm) as render:
            self.assertTrue(self.voice.synthesize_local("Read"))
            self.assertEqual(render.call_args[0][1], self.model.resolve())

    def test_stop_crossing_admission_does_not_render(self):
        voice = self.voice
        voice.runtime = SimpleNamespace(estopped=False, send=lambda _msg: None)
        real = voice.local_tts_lock

        class CrossingLock:
            """The stop lands after the stopped check, while the render slot is being taken."""
            def __init__(self, crossing):
                self.crossing = crossing

            def acquire(self, blocking=True):
                self.crossing()
                return real.acquire(blocking)

            def release(self):
                real.release()

            def locked(self):
                return real.locked()

        def latched_stop():
            voice.runtime.estopped = True
            voice.on_stop(SimpleNamespace(emergency=True, latched=True, cause="fixture"))

        def stop_then_resume():
            latched_stop()
            voice.runtime.estopped = False

        def refresh_off():
            self.refresh({**self.config, "local_tts": False})

        with patch.object(local_tts, "_raw_pcm", return_value=b"\x01\x00") as render:
            for name, crossing in [("stop", latched_stop), ("stop and resume", stop_then_resume),
                                   ("opt-in revoked", refresh_off)]:
                with self.subTest(name):
                    voice.runtime.estopped = False
                    voice.cfg = dict(self.config)
                    voice.local_tts_lock = CrossingLock(crossing)
                    self.error("unsupported", voice.synthesize_local, "Read")
                    self.assertFalse(real.locked())
            render.assert_not_called()
            voice.runtime.estopped = False
            voice.cfg = dict(self.config)
            voice.local_tts_lock = CrossingLock(lambda: None)
            self.assertTrue(voice.synthesize_local("Read"))
            self.assertEqual(render.call_count, 1)


if __name__ == "__main__":
    unittest.main()
