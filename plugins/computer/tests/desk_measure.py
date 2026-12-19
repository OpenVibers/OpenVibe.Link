"""Opt-in measurement for the normal real desk fixtures. Never enter a desk or change its limits."""
import json
import os
from pathlib import Path, PurePosixPath
from statistics import median
from time import monotonic_ns

ENV = "OPENVIBE_DESK_HOST_BENCHMARK"


def enabled():
    return os.environ.get(ENV) == "1"


def owned_cgroup(pid, *, identity=Path("/proc/self/cgroup"), hierarchy=Path("/sys/fs/cgroup")):
    """Find only this fixture's desk wrapper group in the existing CI runner's delegated scope.

    Every real desk gets a new Link wrapper process; its first and only group is
    openvibe-job-<wrapper pid>-1. Do not enumerate or read sibling groups.
    """
    if type(pid) is not int or pid < 1:
        return None
    try:
        record = next(line[3:] for line in identity.read_text().splitlines() if line.startswith("0::"))
    except (OSError, StopIteration):
        return None
    relative = PurePosixPath(record)
    if not relative.is_absolute() or relative.name != "openvibe-link" or ".." in relative.parts:
        return None
    group = hierarchy.joinpath(*relative.parts[1:-1], "openvibe-job-%d-1" % pid)
    return group if group.is_dir() and not group.is_symlink() else None


def number(path, field=None):
    try:
        value = path.read_text().strip()
        if field:
            value = next(line.split()[1] for line in value.splitlines() if line.split()[:1] == [field])
        result = int(value)
        return result if result >= 0 else None
    except (OSError, ValueError, StopIteration, IndexError):
        return None


def counters(group):
    def read(name, field=None):
        return number(group / name, field) if group is not None else None

    return {
        "memory_current_bytes": read("memory.current"),
        "memory_peak_bytes": read("memory.peak"),
        "cpu_usage_usec": read("cpu.stat", "usage_usec"),
        "pids_peak": read("pids.peak"),
    }


def _millis(start, end):
    return round((end - start) / 1_000_000, 3)


def _timing_summary(rows):
    return {key: {"median": median(row[key] for row in rows), "slowest": max(row[key] for row in rows)}
            for key in ("start_ack_ms", "first_screen_call_ms", "start_to_first_screen_ms", "stop_to_exit_ms")}


def _batch_current(rows):
    values = [row["memory_current_bytes"] for row in rows]
    return sum(values) if values and all(value is not None for value in values) else None


def exercise_desks(test, kind, command, exercise, *, measure=False, clock=monotonic_ns, group_for=owned_cgroup,
                   output=print):
    """Do one existing fixture by default. Opt-in: fixed 3 rounds each of 1 and 2 resident desks."""
    for resident in (1, 2) if measure else (1,):
        all_rows, batches = [], []
        for trial in range(1, 4) if measure else (1,):
            live = {}
            try:
                for desk in ("desk-a", "desk-b")[:resident]:
                    started = clock()
                    result = command("desk", {"action": "start", "desk": desk, "kind": kind,
                                              "width": 800, "height": 600})
                    test.assertEqual(result["op"], "ack", result)
                    live[desk] = {"started": started, "registered": clock()}

                # A browser starts lazily on its first screen. Take those screens first so both
                # sandboxes, not merely both logical slots, are resident for the measured workload.
                for desk, state in live.items():
                    state["screen_dispatch"] = clock()
                    state["shot"] = command("screen", {"desk": desk, "max_width": 400})
                    state["first_screen"] = clock()
                for desk, state in live.items():
                    state["proc"] = exercise(desk, state.pop("shot"))

                if measure:
                    for index, state in enumerate(live.values(), 1):
                        proc = state["proc"]
                        test.assertIsNone(proc.poll(), "the fixture desk exited before the reading")
                        state["group"] = group_for(proc.pid)
                        state["row"] = {
                            "round": trial,
                            "desk": index,
                            "start_ack_ms": _millis(state["started"], state["registered"]),
                            "first_screen_call_ms": _millis(state["screen_dispatch"], state["first_screen"]),
                            "start_to_first_screen_ms": _millis(state["started"], state["first_screen"]),
                            **counters(state["group"]),
                        }
                        all_rows.append(state["row"])
                    batches.append(_batch_current([s["row"] for s in live.values()]))
            finally:
                for desk, state in reversed(list(live.items())):
                    stop = clock()
                    command("desk", {"action": "stop", "desk": desk})
                    after = clock()
                    proc = state.get("proc")
                    if proc is not None:
                        test.assertIsNotNone(proc.poll(), "the desk sandbox ended with it")
                    if "row" in state:
                        group = state["group"]
                        gone = None if group is None else not group.exists()
                        test.assertIsNot(gone, False, "the measured desk cgroup remained after stop")
                        state["row"].update(stop_to_exit_ms=_millis(stop, after), cgroup_removed=gone)
            if measure:
                listed = command("desk", {"action": "list"})
                test.assertEqual(listed["op"], "ack", listed)
                test.assertEqual(listed["data"]["desks"], [], "none of the fixture's desk slots remain occupied")
            # RunDesk creates roots in /tmp regardless of TMPDIR. This is the dedicated fixture runner.
            test.assertEqual([d.name for d in Path("/tmp").glob("openvibe-desk-*")], [],
                             "the sandbox removed its root (SIGTERM, not killed)")
        if measure:
            output(json.dumps({
                "schema": "link.desk-host-benchmark@1", "kind": kind, "resident_desks": resident,
                "rounds": len(batches), "desk_samples": len(all_rows), "latency_ms": _timing_summary(all_rows),
                "batch_memory_current_bytes": batches, "samples": all_rows,
            }, sort_keys=True))
