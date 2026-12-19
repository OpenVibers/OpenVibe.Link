"""Measurement format and cleanup on synthetic fixtures; no Chrome, root, network or real cgroups."""
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest import mock

from desk_measure import _batch_current, _timing_summary, counters, enabled, exercise_desks, owned_cgroup


class DeskMeasureTest(unittest.TestCase):
    def test_only_this_wrappers_group_can_supply_counters(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            identity = root / "self"
            identity.write_text("0::/fixture/openvibe-link\n")
            fixture = root / "fixture"
            fixture.mkdir()
            ours = fixture / "openvibe-job-72-1"
            ours.mkdir()
            (fixture / "openvibe-job-73-2").mkdir()
            (ours / "memory.current").write_text("4096\n")
            (ours / "memory.peak").write_text("not a number")
            (ours / "cpu.stat").write_text("usage_usec 123\nuser_usec 99\n")
            self.assertEqual(owned_cgroup(72, identity=identity, hierarchy=root), ours)
            self.assertIsNone(owned_cgroup(73, identity=identity, hierarchy=root))
            self.assertEqual(counters(ours), {"memory_current_bytes": 4096, "memory_peak_bytes": None,
                                              "cpu_usage_usec": 123, "pids_peak": None})
            identity.write_text("0::/fixture/../openvibe-link\n")
            self.assertIsNone(owned_cgroup(72, identity=identity, hierarchy=root))
            self.assertEqual(counters(None), {key: None for key in counters(ours)})

    def test_summaries_do_not_treat_missing_counters_as_zero_or_sum_peaks(self):
        rows = [
            {"memory_current_bytes": 30, "memory_peak_bytes": 90,
             "start_ack_ms": 2, "first_screen_call_ms": 4, "start_to_first_screen_ms": 8, "stop_to_exit_ms": 5},
            {"memory_current_bytes": 20, "memory_peak_bytes": 80,
             "start_ack_ms": 4, "first_screen_call_ms": 2, "start_to_first_screen_ms": 6, "stop_to_exit_ms": 1},
        ]
        self.assertEqual(_batch_current(rows), 50)
        self.assertEqual(_timing_summary(rows), {
            "start_ack_ms": {"median": 3, "slowest": 4},
            "first_screen_call_ms": {"median": 3, "slowest": 4},
            "start_to_first_screen_ms": {"median": 7, "slowest": 8},
            "stop_to_exit_ms": {"median": 3, "slowest": 5},
        })
        rows[1]["memory_current_bytes"] = None
        self.assertIsNone(_batch_current(rows))

    def test_fixture_default_and_opt_in_rounds(self):
        with mock.patch.dict("os.environ", {"OPENVIBE_DESK_HOST_BENCHMARK": "false"}):
            self.assertFalse(enabled())
        with mock.patch.dict("os.environ", {"OPENVIBE_DESK_HOST_BENCHMARK": "1"}):
            self.assertTrue(enabled())
        for measure in (False, True):
            live, output, seen, screened, steps = {}, [], [], set(), []

            class Process:
                pid = 42

                def poll(self):
                    return None if self in live.values() else 0

            def command(kind, body):
                if kind == "desk" and body["action"] == "list":
                    return {"op": "ack", "data": {"desks": list(live)}}
                desk = body["desk"]
                steps.append((kind, body.get("action"), desk))
                if kind == "desk":
                    if body["action"] == "start":
                        live[desk] = Process()
                    else:
                        del live[desk]
                        screened.remove(desk)
                if kind == "screen":
                    screened.add(desk)
                return {"op": "ack"}

            def exercise(desk, shot):
                seen.append(len(live))
                self.assertEqual(screened, set(live), "all resident browser desks have started their lazy browser")
                self.assertEqual(shot["op"], "ack")
                return live[desk]

            with mock.patch("desk_measure.Path") as fake_path:
                fake_path.return_value.glob.return_value = []
                exercise_desks(self, "browser", command, exercise, measure=measure, group_for=lambda _: None,
                               output=output.append)
            self.assertFalse(live)
            if not measure:
                self.assertEqual(seen, [1])
                self.assertEqual(output, [])
                self.assertEqual([step[:2] for step in steps], [("desk", "start"), ("screen", None), ("desk", "stop")])
            else:
                reports = [json.loads(line) for line in output]
                self.assertEqual(seen, [1] * 3 + [2] * 6)
                self.assertEqual([(r["resident_desks"], r["rounds"], r["desk_samples"]) for r in reports],
                                 [(1, 3, 3), (2, 3, 6)])
                for r in reports:
                    self.assertEqual(r["batch_memory_current_bytes"], [None] * 3)
                    self.assertTrue(all(s["cgroup_removed"] is None and s["cpu_usage_usec"] is None for s in r["samples"]))
                    self.assertEqual([j["desk"] for j in r["samples"]], list(range(1, r["resident_desks"] + 1)) * 3)


if __name__ == "__main__":
    unittest.main()
