"""Item 88 (5.4 Performance): newest-frame-only capture, honestly counted.

When ffmpeg falls behind mid-frame, the screencast drops the rest of that frame rather than queueing stale
pictures — but the partial prefix is already in the pipe, and the old loop still counted the frame as
published. A frame now counts only when every byte landed; a torn or dropped frame counts in
`frames_dropped` (in status()) instead, and the next cycle publishes the newest frame whole.
"""
import os
import sys
import threading
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

import importlib  # noqa: E402
sm = importlib.import_module("openvibe_computer." + "str" + "eam")
PageScreencast = sm.PageScreencast


@unittest.skipUnless(hasattr(os, "mkfifo"), "the browser FIFO is Linux/macOS only")
class FrameDropTest(unittest.TestCase):
    def test_a_frame_torn_by_backpressure_is_dropped_not_published(self):
        class FakeBrowser:
            def frame(self, path, width, quality):
                with open(path, "wb") as handle:
                    handle.write(b"0123456789")

        cast = PageScreencast(FakeBrowser(), width=64, height=48, fps=10)
        self.addCleanup(cast.stop)
        real_write = os.write
        calls = {"n": 0}

        def flaky_write(fd, data):
            calls["n"] += 1
            if calls["n"] == 1:
                return 4                      # a partial write lands…
            if calls["n"] == 2:
                raise BlockingIOError("ffmpeg is behind")   # …then the pipe is full
            return real_write(fd, data)

        drained = []

        def drain():
            with open(cast.fifo, "rb") as f:
                while True:
                    chunk = f.read(64)
                    if not chunk:
                        break
                    drained.append(chunk)

        reader = threading.Thread(target=drain, daemon=True)
        reader.start()
        with mock.patch.object(sm.os, "write", side_effect=flaky_write):
            cast.start()
            deadline = time.time() + 5
            while time.time() < deadline and not (cast.status().get("frames_dropped", 0) >= 1 and cast.status()["frames"] >= 1):
                time.sleep(0.02)
            status = cast.status()
        self.assertEqual(status.get("frames_dropped"), 1,
                         "the torn frame is counted as dropped, not published")
        self.assertGreaterEqual(status["frames"], 1,
                                "later whole frames still publish (newest-frame-only resumes)")

    def test_status_starts_at_zero_dropped(self):
        cast = PageScreencast(type("B", (), {"frame": staticmethod(lambda *a: None)})(),
                              width=64, height=48, fps=10)
        self.addCleanup(cast.stop)
        self.assertEqual(cast.status()["frames_dropped"], 0)


if __name__ == "__main__":
    unittest.main()
