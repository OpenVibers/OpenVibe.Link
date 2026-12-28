"""Someone at the machine keeps working while their own model answers (plan card 15, AW-03).

A throwaway model server, local-only (127.0.0.1, OpenAI-compatible like Ollama's and llama.cpp's), is packed like
llama.cpp's release and started by the plugin's ``serve``. While it answers, it keeps busy worker processes, as a model
does. Meanwhile the "person" (this test, at its normal priority) does CPU work of their own on the same core. It checks:

* the server and its workers run below the person (their nice value, read from the system), and describe says so;
* the person gets at least twice the CPU of one of the model's workers (about the same without the change);
* someone at the keyboard pauses community requests, never the owner's own one;
* the answer carries a word only this run's local server knows, and nothing beyond loopback is contacted.

It measures this machine only: serve runs llama.cpp's Linux builds, so it runs on Linux and is skipped elsewhere.
docs/ai.md lists the platforms where it was actually run; a platform not listed there was not measured.
"""
import hashlib
import io
import json
import os
import platform
import secrets
import shutil
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.parse
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
from openvibe_plugin import Runtime  # noqa: E402
from openvibe_ai import Ai  # noqa: E402
from openvibe_ai import serve  # noqa: E402
from test_serve import GGUF, Out, tarball  # noqa: E402

LOAD_S = 8.0
WINDOW_S = 3.0
WORKERS = 4
# The person and the model share one core for the test, so what else the machine runs cannot blur who gets it. There the
# person gets at least this many times the CPU of one of the model's workers: about 9 at nice 0 against 10, 2.4 for a
# person already at nice 15 (the model is then held at 19), 1 when the model runs at the person's level. How much of the
# core this test gets at all depends on everything else the machine runs: that is reported, not failed.
MIN_RATIO = 2.0

# The throwaway server: answers only on 127.0.0.1; while it answers it runs WORKERS busy processes for LOAD_S seconds and
# writes their pids to MARK, then answers with this run's sentinel.
SERVER = r'''#!%(py)s
import http.server, json, os, subprocess, sys, time
args = sys.argv[1:]
port = int(args[args.index("--port") + 1]); alias = args[args.index("--alias") + 1]
SPIN = "import time\nend = time.monotonic() + %(load)r\nwhile time.monotonic() < end: pass\n"
class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def _send(self, doc):
        b = json.dumps(doc).encode(); self.send_response(200); self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(b))); self.end_headers(); self.wfile.write(b)
    def do_GET(self):
        if self.path == "/health": return self._send({"status": "ok"})
        if self.path == "/v1/models": return self._send({"data": [{"id": alias}]})
        self.send_response(404); self.end_headers()
    def do_POST(self):
        n = int(self.headers.get("Content-Length") or 0); self.rfile.read(n)
        workers = [subprocess.Popen([sys.executable, "-c", SPIN]) for _ in range(%(workers)d)]
        with open(%(mark)r + ".part", "w") as f:
            json.dump({"server": os.getpid(), "workers": [w.pid for w in workers]}, f)
        os.replace(%(mark)r + ".part", %(mark)r)
        for w in workers: w.wait()
        self._send({"choices": [{"message": {"role": "assistant", "content": "local %(sentinel)s"}, "finish_reason": "stop"}],
                    "usage": {"prompt_tokens": 3, "completion_tokens": 3}})
http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
'''


class LoopbackOnly:
    """The plugin's opener: serves the downloads from memory, lets 127.0.0.1 through, and refuses anything else
    without contacting it (each refusal is kept)."""

    def __init__(self, files):
        self.files, self.refused = files, []

    def __call__(self, req, timeout=None):
        url = req.full_url if hasattr(req, "full_url") else req
        if url.startswith("https://test.invalid/"):
            return io.BytesIO(self.files[url.rsplit("/", 1)[-1]])
        if urllib.parse.urlsplit(url).hostname != "127.0.0.1":
            self.refused.append(url)
            raise urllib.error.URLError("not loopback: refused by the test")
        return urllib.request.urlopen(req, timeout=timeout)


def cpu_s(pid):
    """Seconds of CPU a process has used (user + system, from /proc), or None once it is gone."""
    try:
        with open("/proc/%d/stat" % pid) as f:
            fields = f.read().rsplit(")", 1)[1].split()
        return (int(fields[11]) + int(fields[12])) / os.sysconf("SC_CLK_TCK")
    except (OSError, ValueError, IndexError):
        return None


def work(seconds):
    """The person's own work, at normal priority (a build, a game, a busy page): the CPU seconds it got."""
    start, end = time.thread_time(), time.monotonic() + seconds
    while time.monotonic() < end:
        sum(i * i for i in range(10000))
    return time.thread_time() - start


def autogroup_nice(pid):
    try:
        with open("/proc/%d/autogroup" % pid) as f:
            return int(f.read().split()[-1])
    except (OSError, ValueError, IndexError):
        return None


@unittest.skipUnless(sys.platform.startswith("linux"), "serve runs llama.cpp's Linux builds; other platforms were not measured")
class AttendedTest(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.root, True)
        self.mark = os.path.join(self.root, "load.json")
        self.sentinel = secrets.token_hex(8)
        script = SERVER % {"py": sys.executable, "load": LOAD_S, "workers": WORKERS, "mark": self.mark, "sentinel": self.sentinel}
        llama = tarball([("build/bin/llama-server", script.encode(), 0o755)])
        saved = dict(serve.LLAMA)
        self.addCleanup(lambda: (serve.LLAMA.clear(), serve.LLAMA.update(saved)))
        serve.LLAMA["x86_64"] = serve.LLAMA["aarch64"] = ("https://test.invalid/llama.tgz", hashlib.sha256(llama).hexdigest())
        self.opener = LoopbackOnly({"llama.tgz": llama, "m.gguf": GGUF})

    def test_the_person_keeps_working_while_their_model_answers(self):
        # One core for the person and, inherited, the plugin, its server and their workers (set before any of them starts).
        cores = os.sched_getaffinity(0)
        os.sched_setaffinity(0, {max(cores)})
        self.addCleanup(os.sched_setaffinity, 0, cores)
        # Below the person: YIELD_NICE lower than the person runs, and never past nice's floor of 19.
        below = min(19, os.getpriority(os.PRIO_PROCESS, 0) + serve.YIELD_NICE)
        out = Out()
        # Someone is at the keyboard for the whole test.
        p = Ai(opener=self.opener, busy_probe=lambda: (True, "keyboard"))
        p.log = lambda *a: None
        rt = Runtime(p, infile=io.StringIO(""), outfile=out)
        self.addCleanup(p.close)
        cfg = {"models_dir": self.root, "offer": {"enabled": True},
               "serve": [{"alias": "tiny", "url": "https://test.invalid/m.gguf", "sha256": hashlib.sha256(GGUF).hexdigest()}]}
        rt.feed_line(json.dumps({"op": "hello", "config": cfg}))
        end = time.monotonic() + 20
        while time.monotonic() < end:
            view = p.describe(cfg)["ai"]
            if view["serving"][0]["state"] == "ready" and view["ready"]:
                break
            time.sleep(0.1)
        served = view["serving"][0]
        self.assertEqual(served["state"], "ready", served)
        self.assertGreaterEqual(served.get("nice", -20), below, "describe reports the server's measured nice: %s" % served)

        # Someone at the keyboard pauses a community request before it reaches the server.
        ask = lambda cid, model: rt.feed_line(json.dumps({"op": "command", "id": cid, "kind": "ai", "deadline_ms": 60000,  # noqa: E731
                                                          "value": {"model": model, "messages": [{"role": "user", "content": "hi"}]}}))
        ask("c0", "community/tiny")
        refused = out.wait_for(lambda m: m.get("id") == "c0" and m.get("op") in ("ack", "nack"))
        self.assertEqual(refused.get("op"), "nack", refused)
        self.assertIn("in use", json.dumps(refused))
        self.assertFalse(os.path.exists(self.mark), "a paused community request never reaches the model")

        ask("c1", "tiny")   # the owner's own request: someone at the keyboard does not pause it
        end = time.monotonic() + 15
        while not os.path.exists(self.mark) and time.monotonic() < end:
            time.sleep(0.01)
        self.assertTrue(os.path.exists(self.mark), "the model started answering")
        with open(self.mark) as f:
            load = json.load(f)
        time.sleep(0.5)   # every worker has started
        alive = [pid for pid in load["workers"] if cpu_s(pid) is not None]
        start = {pid: cpu_s(pid) for pid in alive}
        t0 = time.monotonic()
        mine = work(WINDOW_S)
        wall = time.monotonic() - t0
        theirs = [cpu_s(pid) - start[pid] for pid in alive if cpu_s(pid) is not None]
        nices = {pid: serve.priority(pid) for pid in [load["server"]] + load["workers"]}
        group = autogroup_nice(load["server"])
        done = out.wait_for(lambda m: m.get("id") == "c1" and m.get("op") in ("ack", "nack"), timeout=LOAD_S + 30)

        worker = statistics.median(theirs)
        sys.stderr.write("\nattended: %s %s, %d logical cores, autogroup %s, %d busy workers on the person's core for %.1f s: "
                         "the person got %.0f%% of what ran there, one worker %.0f%% (x%.1f)\n"
                         % (platform.system(), platform.machine(), os.cpu_count() or 0, "nice %s" % group if group is not None else "off",
                            WORKERS, wall, 100 * mine / (mine + sum(theirs)), 100 * worker / (mine + sum(theirs)), mine / max(worker, 1e-3)))
        self.assertEqual(done.get("op"), "ack", done)
        self.assertEqual(done["data"]["message"]["content"], "local " + self.sentinel, "answered by this run's local server")
        self.assertEqual(self.opener.refused, [], "nothing beyond loopback was asked")
        self.assertEqual(len(theirs), WORKERS, "every worker ran through the person's window")
        self.assertTrue(all(n is not None and n >= below for n in nices.values()), "everything it runs is below the person: %s" % nices)
        if group is not None:
            self.assertGreaterEqual(group, serve.YIELD_NICE, "its session group is lowered too")
        self.assertGreaterEqual(mine, MIN_RATIO * worker, "the person gets the CPU before the model's work does")

    @unittest.skipUnless(autogroup_nice(os.getpid()) is not None, "Linux's autogroup is off here")
    def test_its_session_group_is_lowered_when_another_start_took_the_kernels_slot(self):
        # The kernel takes one autogroup change per 0.1 s from the whole machine, and the plugin provisions its models on
        # threads of their own: a second model starting just after the first must not keep the person's group priority.
        binary = os.path.join(self.root, "llama-server")
        with open(binary, "w") as f:
            f.write("#!/bin/sh\nexec sleep 30\n")
        os.chmod(binary, 0o755)
        other = subprocess.Popen(["sleep", "30"], start_new_session=True)
        self.addCleanup(other.wait)
        self.addCleanup(other.kill)
        self.assertTrue(serve.yield_group(other.pid), "the other start lowered its group")
        probed, asked = threading.Event(), []
        spec = serve.spec_of({"alias": "second", "url": "https://test.invalid/m.gguf", "sha256": "0" * 64})

        def ready(_):
            asked.append(1)
            if len(asked) >= 2:   # the watch loop has come round once: past the kernel's slot
                probed.set()
            return False
        running = serve.Served(spec, binary, os.path.join(self.root, "m.gguf"), ready=ready).start()
        self.addCleanup(running.stop)
        self.assertTrue(probed.wait(10), "the server is watched")
        self.assertGreaterEqual(autogroup_nice(running.proc.pid), serve.YIELD_NICE, "its session group is lowered too")


if __name__ == "__main__":
    unittest.main()
