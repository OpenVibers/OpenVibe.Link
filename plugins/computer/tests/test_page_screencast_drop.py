"""Item 88 (5.4 Performance): newest-frame-only capture, honestly counted.

When ffmpeg falls behind mid-frame, the screencast drops the rest of that frame rather than queueing stale
pictures — but the partial prefix is already in the pipe, and the old loop still counted the frame as
published. A frame now counts only when every byte landed; a torn or dropped frame counts in
`frames_dropped` (in status()) instead, and the next cycle publishes the newest frame whole.

The write fakes here land real bytes (a partial write really writes its prefix), filter to the FIFO fd
(the frame file write must not consume the script), and count attempts at the first write of each frame
so the counters can be checked disjoint: every attempted frame is published XOR dropped (the one
attempt a reader's departure breaks is counted by neither — the writer closes and reconnects).
"""
import os
import stat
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

FRAME = b"0123456789"  # 10 bytes: a torn prefix is visible in the reader's stream


def wait_until(cond, timeout=10.0):
    deadline = time.time() + timeout
    while time.time() < deadline:
        if cond():
            return True
        time.sleep(0.01)
    return cond()


class CastRig:
    """A PageScreencast over a fake browser, with a scripted FIFO writer and a collecting reader."""

    def __init__(self, script):
        self.state = {"frame": 0, "attempts": 0, "started": False}
        self.script = script            # (frame_no, write_no_in_frame, fd, data) -> int | raise
        self.drained = []
        rig = self

        class FakeBrowser:
            def frame(self, path, width, quality):
                rig.state["frame"] += 1
                rig.state["started"] = False
                with open(path, "wb") as handle:
                    handle.write(FRAME)

        self.cast = PageScreencast(FakeBrowser(), width=64, height=48, fps=50)
        self._real_write = os.write
        self._fifo_key = None

    def _write(self, fd, data):
        try:
            mode = os.fstat(fd).st_mode
        except OSError:
            mode = 0
        if self._fifo_key is None:
            try:
                st = os.stat(self.cast.fifo)
                self._fifo_key = (st.st_dev, st.st_ino)
            except OSError:
                self._fifo_key = False
        is_fifo = stat.S_ISFIFO(mode) and self._fifo_key and \
            (os.fstat(fd).st_dev, os.fstat(fd).st_ino) == self._fifo_key
        if not is_fifo:
            return self._real_write(fd, data)
        if not self.state["started"]:
            self.state["started"] = True
            self.state["attempts"] += 1
            self.state["write_no"] = 0
        self.state["write_no"] += 1
        return self.script(self, fd, data)

    def start_reader(self):
        def drain():
            with open(self.cast.fifo, "rb") as f:
                while True:
                    chunk = f.read(64)
                    if not chunk:
                        break
                    self.drained.append(chunk)
        self.reader = threading.Thread(target=drain, daemon=True)
        self.reader.start()
        return self.reader

    def run(self):
        self.patch = mock.patch.object(sm.os, "write", side_effect=self._write)
        self.patch.start()
        self.cast.start()

    def stop(self):
        self.cast.stop()
        if self.patch:
            self.patch.stop()
        if getattr(self, "reader", None) is not None:
            self.reader.join(5)

    @property
    def bytes_read(self):
        return b"".join(self.drained)


@unittest.skipUnless(hasattr(os, "mkfifo"), "the browser FIFO is Linux/macOS only")
class FrameDropTest(unittest.TestCase):
    def test_partial_backpressure_tears_one_frame_then_whole_frames_resume(self):
        def script(rig, fd, data):
            if rig.state["frame"] == 1 and rig.state["write_no"] == 1:
                return rig._real_write(fd, bytes(data[:4]))   # the prefix really lands…
            if rig.state["frame"] == 1:
                raise BlockingIOError("ffmpeg is behind")     # …then the pipe is full
            return rig._real_write(fd, data)

        rig = CastRig(script)
        self.addCleanup(rig.stop)
        rig.start_reader()
        rig.run()
        self.assertTrue(wait_until(lambda: rig.cast.status()["frames_dropped"] >= 1),
                        "the torn frame is counted dropped")
        self.assertEqual(rig.cast.status()["frames"], 0,
                         "nothing was published before a whole frame landed (zero published before recovery)")
        self.assertTrue(wait_until(lambda: rig.cast.status()["frames"] >= 2),
                        "later whole frames still publish (newest-frame-only resumes)")
        rig.stop()
        status = rig.cast.status()
        self.assertEqual(status["frames_dropped"], 1)
        self.assertEqual(rig.state["attempts"], status["frames"] + status["frames_dropped"],
                         "counters are disjoint: every attempted frame is published xor dropped")
        self.assertEqual(rig.bytes_read, FRAME[:4] + FRAME * status["frames"],
                         "the reader got the torn prefix, then whole frames only — no torn frame counted in")

    def test_immediate_and_zero_writes_drop_without_bytes_chunked_writes_publish(self):
        def script(rig, fd, data):
            frame_no = rig.state["frame"]
            if frame_no == 1:
                raise BlockingIOError("pipe already full")    # immediate backpressure: zero bytes
            if frame_no == 2:
                return 0                                      # a zero write lands nothing
            return rig._real_write(fd, bytes(data[:3]))       # chunked: 3 bytes at a time

        rig = CastRig(script)
        self.addCleanup(rig.stop)
        rig.start_reader()
        rig.run()
        self.assertTrue(wait_until(lambda: rig.cast.status()["frames"] >= 2),
                        "chunked writes eventually land whole frames")
        rig.stop()
        status = rig.cast.status()
        self.assertEqual(status["frames_dropped"], 2, "the immediate and zero-write frames both dropped")
        self.assertEqual(rig.state["attempts"], status["frames"] + status["frames_dropped"],
                         "counters are disjoint across immediate, zero and chunked writes")
        self.assertEqual(rig.bytes_read, FRAME * status["frames"],
                         "dropped frames contributed zero bytes; published frames are whole")

    def test_reader_departure_reconnects_and_publishes_wholly_afterwards(self):
        rig = CastRig(lambda rig, fd, data: rig._real_write(fd, data))
        self.addCleanup(rig.stop)
        first = []
        reader_done = threading.Event()

        def drain_first():
            with open(rig.cast.fifo, "rb") as f:
                while b"".join(first).__len__() < 2 * len(FRAME):
                    chunk = f.read(len(FRAME))
                    if not chunk:
                        break
                    first.append(chunk)
            reader_done.set()   # closing our end: the writer's next write breaks its pipe

        t1 = threading.Thread(target=drain_first, daemon=True)
        t1.start()
        rig.run()
        self.assertTrue(wait_until(lambda: rig.cast.status()["frames"] >= 2), "frames flow before the reader leaves")
        self.assertTrue(reader_done.wait(10), "the first reader leaves")
        t1.join(5)
        time.sleep(0.4)   # the broken write lands, the writer closes the fd and waits to reopen
        published_at_departure = rig.cast.status()["frames"]
        time.sleep(0.5)
        self.assertEqual(rig.cast.status()["frames"], published_at_departure,
                         "with no reader the writer is waiting to reconnect, not publishing")
        rig.start_reader()
        self.assertTrue(wait_until(lambda: rig.cast.status()["frames"] > published_at_departure + 1),
                        "after a reader returns the writer reconnects and publishes again")
        rig.stop()
        status = rig.cast.status()
        self.assertEqual(status["frames_dropped"], 0,
                         "the broken-pipe attempt is counted by neither counter (disjoint, reconnect pending)")
        self.assertGreaterEqual(status["frames"], published_at_departure + 2)
        self.assertEqual(b"".join(first), FRAME * 2)
        self.assertEqual(rig.bytes_read[:len(FRAME)], FRAME)
        self.assertEqual(len(rig.bytes_read) % len(FRAME), 0, "every byte after reconnect is whole frames")
        self.assertEqual(rig.bytes_read, FRAME * (len(rig.bytes_read) // len(FRAME)))

    def test_status_starts_at_zero_dropped(self):
        cast = PageScreencast(type("B", (), {"frame": staticmethod(lambda *a: None)})(),
                              width=64, height=48, fps=10)
        self.addCleanup(cast.stop)
        self.assertEqual(cast.status()["frames_dropped"], 0)


if __name__ == "__main__":
    unittest.main()
