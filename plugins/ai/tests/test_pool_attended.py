"""Someone at a pool machine keeps working while the pool's engine runs there (plan card 15, AW-03).

A member of a machine pool runs the pool's `rpc-server` in its own network namespace (bubblewrap or unshare), started by
the plugin's real PoolRuntime and Namespace. Here a throwaway `rpc-server` (it listens only inside that namespace and is
reached only through the member's private socket) keeps busy worker processes, as an engine does while it computes.
Meanwhile the "person" (this test, at its normal priority) does CPU work of their own on the same core. It checks:

* the namespace, the engine and its workers run below the person (their nice value, read from the system), and the
  plugin's describe says so from the same reading;
* the person gets at least twice the CPU of one of the engine's workers (about the same without the change);
* the answer through the private socket carries a word only this run's engine knows, and the plugin's opener is never
  asked for anything (nothing beyond the machine is contacted).

The head's `llama-server --rpc` starts through the same Namespace. Machine pools run on Linux only; docs/ai.md lists the
platform where this was run, and a platform not listed there was not measured.
"""
import json
import os
from pathlib import Path
import platform
import secrets
import shutil
import subprocess
import socket
import statistics
import sys
import tempfile
import threading
import time
import unittest

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
sys.path.insert(0, str(HERE.parent))
sys.path.insert(0, str(HERE.parent.parent / "sdk"))
from openvibe_ai import Ai, pool_runtime, serve  # noqa: E402
from openvibe_ai.pool import Identity  # noqa: E402
from openvibe_ai.pool_runtime import Namespace, PoolRuntime, isolation_method  # noqa: E402
from test_attended import LOAD_S, MIN_RATIO, WINDOW_S, WORKERS, autogroup_nice, cpu_s, work  # noqa: E402
from test_pool import ENGINE, HEAD, MEMBER, LoopbackRuntime, free_port, record  # noqa: E402

METHOD = isolation_method() if sys.platform == "linux" else None

# The throwaway rpc-server: on each connection it runs WORKERS busy processes for LOAD_S seconds, writes its own and their
# pids to MARK, and answers with this run's sentinel.
RPC = r'''#!%(py)s
import json, os, socket, subprocess, sys
args = dict(zip(sys.argv[1::2], sys.argv[2::2]))
SPIN = "import time\nend = time.monotonic() + %(load)r\nwhile time.monotonic() < end: pass\n"
s = socket.socket(); s.bind((args["--host"], int(args["--port"]))); s.listen(4)
while True:
    c, _ = s.accept(); c.recv(64)
    workers = [subprocess.Popen([sys.executable, "-c", SPIN]) for _ in range(%(workers)d)]
    with open(%(mark)r + ".part", "w") as f:
        json.dump({"server": os.getpid(), "workers": [w.pid for w in workers]}, f)
    os.replace(%(mark)r + ".part", %(mark)r)
    c.sendall(b"rpc %(sentinel)s"); c.close()
    for w in workers: w.wait()
'''


class Refused:
    """The plugin's opener: refuses every request without contacting anything, and keeps it."""

    def __init__(self):
        self.asked = []

    def __call__(self, req, timeout=None):
        self.asked.append(getattr(req, "full_url", req))
        raise OSError("refused by the test")


@unittest.skipIf(METHOD is None, "machine pools run on Linux, in a namespace bubblewrap or unshare can make here")
class PoolAttendedTest(unittest.TestCase):
    def test_the_person_keeps_working_while_the_pools_engine_runs(self):
        root = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, root, True)
        mark, sentinel = root / "load.json", secrets.token_hex(8)
        rpc = root / "rpc-server"
        rpc.write_text(RPC % {"py": sys.executable, "load": LOAD_S, "workers": WORKERS, "mark": str(mark), "sentinel": sentinel})
        rpc.chmod(0o755)
        directories = {HEAD: root / "head", MEMBER: root / "member"}
        doc = record(*(Identity.approve(directories[m] / "identity") for m in (HEAD, MEMBER)))
        engine = dict(ENGINE, rpc_binary=str(rpc))

        # One core for the person and, inherited, the namespace, the engine and its workers (set before any of them starts).
        cores = os.sched_getaffinity(0)
        os.sched_setaffinity(0, {max(cores)})
        self.addCleanup(os.sched_setaffinity, 0, cores)
        below = min(19, os.getpriority(os.PRIO_PROCESS, 0) + serve.YIELD_NICE)

        # This machine is the pool's member: the real runtime starts its rpc-server in the real namespace.
        runtime = PoolRuntime(doc, MEMBER, directories[MEMBER], engine, lambda: False, lambda: doc)
        self.addCleanup(runtime.close)
        opener = Refused()
        plugin = Ai(opener=opener, busy_probe=lambda: (False, None))
        cfg = {"pool_directory": str(directories[MEMBER]), "pool_engine": engine, "offer": {"enabled": True}}
        plugin._configure(cfg, start=False)
        plugin.pool_runtime = runtime
        self.assertNotIn("nice", plugin.describe(cfg)["ai"]["pool"], "no engine runs yet: no nice is claimed")
        # The head said RUN: the member's own tick unpauses it and starts its engine, as its watch thread would.
        runtime.head_running = True
        runtime.tick()
        self.assertFalse(runtime.paused, runtime.last_error)

        socket_path = directories[MEMBER] / "rpc.sock"
        answer, until = b"", time.monotonic() + 15
        while not answer and time.monotonic() < until:
            try:   # the private socket may be up a moment before rpc-server listens
                with socket.socket(socket.AF_UNIX) as conn:
                    conn.settimeout(5)
                    conn.connect(str(socket_path))
                    conn.sendall(b"tensor")
                    answer = conn.recv(64)
            except OSError:
                time.sleep(.1)
        self.assertEqual(answer, b"rpc " + sentinel.encode(), "answered by this run's engine, through its private socket")
        with open(mark) as f:
            load = json.load(f)
        time.sleep(0.5)   # every worker has started
        alive = [pid for pid in load["workers"] if cpu_s(pid) is not None]
        start = {pid: cpu_s(pid) for pid in alive}
        t0 = time.monotonic()
        mine = work(WINDOW_S)
        wall = time.monotonic() - t0
        theirs = [cpu_s(pid) - start[pid] for pid in alive if cpu_s(pid) is not None]
        namespace = runtime.worker.process.pid
        nices = {pid: serve.priority(pid) for pid in [namespace, load["server"]] + load["workers"]}
        group = autogroup_nice(load["server"])
        pool = plugin.describe(cfg)["ai"]["pool"]

        worker = statistics.median(theirs)
        sys.stderr.write("\npool attended: %s %s, %d logical cores, autogroup %s, %d busy engine workers on the person's core "
                         "for %.1f s: the person got %.0f%% of what ran there, one worker %.0f%% (x%.1f)\n"
                         % (platform.system(), platform.machine(), os.cpu_count() or 0,
                            "nice %s" % group if group is not None else "off", WORKERS, wall,
                            100 * mine / (mine + sum(theirs)), 100 * worker / (mine + sum(theirs)), mine / max(worker, 1e-3)))
        self.assertEqual(len(theirs), WORKERS, "every worker ran through the person's window")
        self.assertTrue(all(n is not None and n >= below for n in nices.values()),
                        "the namespace and everything the engine runs is below the person: %s" % nices)
        self.assertGreaterEqual(pool.get("nice", -20), below, "describe reports the engine's measured nice: %s" % pool)
        self.assertEqual(pool.get("nice_scope"), serve.nice_scope(namespace), "and where it counts, as the system says")
        if group is not None:
            self.assertGreaterEqual(group, serve.YIELD_NICE, "its session group is lowered too")
        self.assertEqual(opener.asked, [], "nothing beyond this machine was asked")
        self.assertGreaterEqual(mine, MIN_RATIO * worker, "the person gets the CPU before the engine's work does")

        runtime.pause()
        self.assertNotIn("nice", plugin.describe(cfg)["ai"]["pool"], "a paused pool claims no nice")

    def contended_start(self, taken):
        """A real Namespace whose first `taken` tries each lose the kernel's slot to another start just before them
        (a served model's and its sibling's, or any other program). → (engine, the result of every try, an Event set
        when one succeeds)"""
        root = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, root, True)
        rpc = root / "rpc-server"
        rpc.write_text("#!%s\nimport time\ntime.sleep(30)\n" % sys.executable)
        rpc.chmod(0o755)
        other = subprocess.Popen(["sleep", "30"], start_new_session=True)
        self.addCleanup(other.wait)
        self.addCleanup(other.kill)
        real, tries, lowered = pool_runtime.yield_group, [], threading.Event()

        def contended(pid):
            if len(tries) < taken:
                serve.yield_group(other.pid)   # another start, just before this try
            tries.append(real(pid))
            if tries[-1]:
                lowered.set()
            return tries[-1]
        pool_runtime.yield_group = contended
        self.addCleanup(setattr, pool_runtime, "yield_group", real)
        engine = Namespace({"role": "member", "rpc_binary": str(rpc), "rpc_port": 50052, "rpc_socket": str(root / "rpc.sock")})
        self.addCleanup(engine.close)
        return engine, tries, lowered

    @unittest.skipUnless(autogroup_nice(os.getpid()) is not None, "Linux's autogroup is off here")
    def test_its_session_group_is_lowered_when_another_start_took_the_kernels_slot(self):
        # The kernel takes one autogroup change per 0.1 s from the whole machine: a served model (or anything else)
        # lowering its own group just before the pool's engine starts makes the engine's first try fail.
        engine, tries, _ = self.contended_start(1)
        self.assertEqual(tries[:2], [False, True], "the first try lost the slot, the start's own second try won it")
        self.assertGreaterEqual(autogroup_nice(engine.process.pid), serve.YIELD_NICE, "the engine's session group too")

    @unittest.skipUnless(autogroup_nice(os.getpid()) is not None, "Linux's autogroup is off here")
    def test_its_session_group_is_lowered_when_the_slot_was_taken_at_both_tries(self):
        # The engine runs for as long as the pool does: it keeps trying, as a served model does, instead of keeping the
        # person's group priority for its whole run while describe reports its lowered nice.
        engine, tries, lowered = self.contended_start(2)
        self.assertEqual(tries[:2], [False, False], "both of the start's tries lost the slot")
        self.assertTrue(lowered.wait(5), "it tried again while the engine ran: %s" % tries)
        self.assertGreaterEqual(autogroup_nice(engine.process.pid), serve.YIELD_NICE, "the engine's session group too")

    @unittest.skipUnless(autogroup_nice(os.getpid()) is not None, "Linux's autogroup is off here")
    def test_it_stops_trying_once_the_engine_is_closed(self):
        engine, tries, _ = self.contended_start(10 ** 6)
        self.assertEqual(tries[:2], [False, False], "both of the start's tries lost the slot")
        self.assertTrue([t for t in threading.enumerate() if t.name == "pool engine group"],
                        "it keeps trying while it runs")
        engine.close()
        self.assertFalse([t for t in threading.enumerate() if t.name == "pool engine group"],
                         "nothing is left to write a group after the pool paused: %s" % tries)


class NicedEngine:
    """What the namespace factory returns, with a real process started as Namespace starts one (under nice, in a
    session of its own), so the runtime reads a real nice value from the system."""

    def __init__(self, cfg):
        self.cfg = cfg
        self.process = subprocess.Popen(serve.yielding(["sleep", "60"]), start_new_session=True)

    def close(self):
        if self.process.poll() is None:
            self.process.kill()
        self.process.wait()


@unittest.skipUnless(sys.platform == "linux", "machine pools run on Linux")
class PausedPoolPriorityTest(unittest.TestCase):
    """A paused pool claims no priority, also while the head keeps its engine alive (docs/ai.md, AW-03)."""

    def test_a_paused_head_that_keeps_its_engine_claims_no_nice(self):
        root = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, root, True)
        dirs = {HEAD: root / "head", MEMBER: root / "member"}
        doc = record(*(Identity.approve(dirs[m] / "identity") for m in (HEAD, MEMBER)))
        LoopbackRuntime.ports = {HEAD: free_port(), MEMBER: free_port()}
        engines = []

        def factory(cfg):
            engines.append(NicedEngine(cfg))
            return engines[-1]
        self.addCleanup(lambda: [e.close() for e in engines])
        head, member = (LoopbackRuntime(doc, m, dirs[m], dict(ENGINE), lambda: False, lambda: doc, namespace_factory=factory)
                        for m in (HEAD, MEMBER))
        member.start(watch=False)
        head.start(watch=False)
        self.addCleanup(head.close)
        self.addCleanup(member.close)
        plugin = Ai(opener=Refused(), busy_probe=lambda: (False, None))
        cfg = {"pool_directory": str(dirs[HEAD]), "pool_engine": ENGINE, "offer": {"enabled": True}}
        plugin._configure(cfg, start=False)
        plugin.pool_runtime = head
        for _ in range(4):
            head.tick()
            member.tick()
        self.assertFalse(head.paused, head.last_error)
        serving = plugin.describe(cfg)["ai"]["pool"]
        self.assertEqual(serving["state"], "serving")
        self.assertGreaterEqual(serving.get("nice", -20), serve.priority(head.worker.process.pid),
                                "a serving head reports the nice it reads: %s" % serving)

        # The member's rpc-server exits (before the member's next tick restarts it): the head, not busy but not every
        # member ready, pauses without closing its own engine.
        member.worker.process.kill()
        member.worker.process.wait()
        kept = head.worker
        head.tick()
        self.assertTrue(head.paused, head.last_error)
        self.assertIs(head.worker, kept, "the head keeps its engine while the member is not ready")
        self.assertIsNone(kept.process.poll(), "and that engine is still alive")
        self.assertEqual(head.engine_priority(), {}, "a paused pool claims no priority")
        pool = plugin.describe(cfg)["ai"]["pool"]
        self.assertEqual(pool["state"], "paused")
        self.assertNotIn("nice", pool, "paused, so no nice beside it: %s" % pool)
        self.assertNotIn("nice_scope", pool, "nor where it counts: %s" % pool)


if __name__ == "__main__":
    unittest.main()
