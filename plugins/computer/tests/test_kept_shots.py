"""One kept `ov-desk shots` helper answers many screenshots (OPENVIBE_SCREEN_SHOTS_KEEP=1): no process per picture."""
import os
import shutil
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer  # noqa: E402

# A stand-in ov-desk: it logs each start, answers `shot` once, and `shots` (when it knows it) a line per request.
FAKE = """#!%(python)s
import json, sys
with open(%(log)r, "a") as f:
    f.write(" ".join(sys.argv[1:]) + "\\n")
pic = {"format": "jpeg", "height": 400, "content_b64": "/9j/AAAA"}
if sys.argv[1] == "shot":
    print(json.dumps(dict(pic, width=int(sys.argv[sys.argv.index("-max-width") + 1]))))
    sys.exit(0)
if sys.argv[1] != "shots" or %(old)r:
    sys.exit(2)
print(json.dumps({"ready": True, "helper": "ov-desk"}), flush=True)
for line in sys.stdin:
    req = json.loads(line)
    print(json.dumps(dict(pic, id=req["id"], ok=True, width=req["max_width"])), flush=True)
"""


@unittest.skipIf(sys.platform == "win32", "X11 and a script ov-desk: Linux and macOS only")
class KeptShots(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.d, True)
        self.log = os.path.join(self.d, "starts")
        self.exe = os.path.join(self.d, "ov-desk")
        p = mock.patch.object(Computer, "_native_display", return_value=self.exe)
        p.start()
        self.addCleanup(p.stop)

    def fake(self, old=False):
        with open(self.exe, "w") as f:
            f.write(FAKE % {"python": sys.executable, "log": self.log, "old": old})
        os.chmod(self.exe, 0o755)

    def computer(self, keep):
        env = {"DISPLAY": ":7"}
        if keep:
            env["OPENVIBE_SCREEN_SHOTS_KEEP"] = "1"
        c = Computer(which=lambda n: "/usr/bin/" + n if n == "import" else None, env=env, platform="linux")
        self.addCleanup(self.end, c)
        return c

    @staticmethod
    def end(c):
        with c._shots_mu:
            c._end_kept_shots_locked()

    def starts(self):
        with open(self.log) as f:
            return [line.split()[0] for line in f.read().splitlines()]

    def test_one_helper_answers_every_picture(self):
        self.fake()
        c = self.computer(keep=True)
        widths = [c._native_shot(c._screen_tool(), w)["width"] for w in (640, 320, 1280)]
        self.assertEqual(widths, [640, 320, 1280])
        self.assertEqual(self.starts(), ["shots"], "three pictures, one process")
        self.assertIn(c._shots["proc"], c.captures, "the helper is a capture process: a stop kills it")
        # It ended (idle, or a stop killed it): the next picture starts a new one.
        c._shots["proc"].kill()
        c._shots["proc"].wait()
        self.assertEqual(c._native_shot(c._screen_tool(), 200)["width"], 200)
        self.assertEqual(self.starts(), ["shots", "shots"])

    def test_off_by_default_one_process_per_picture(self):
        self.fake()
        c = self.computer(keep=False)
        for w in (640, 320):
            self.assertEqual(c._native_shot(c._screen_tool(), w)["width"], w)
        self.assertEqual(self.starts(), ["shot", "shot"])
        self.assertIsNone(c._shots)

    def test_an_older_ov_desk_keeps_shot(self):
        self.fake(old=True)
        c = self.computer(keep=True)
        self.assertEqual(c._native_shot(c._screen_tool(), 640)["width"], 640)
        self.assertEqual(c._native_shot(c._screen_tool(), 320)["width"], 320)
        self.assertEqual(self.starts(), ["shots", "shot", "shot"], "`shots` is not asked again")
        self.assertEqual(c.captures, set())


if __name__ == "__main__":
    unittest.main()
