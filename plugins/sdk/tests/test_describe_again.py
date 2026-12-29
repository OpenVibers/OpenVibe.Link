"""describe_again: a plugin tells the core what it offers now, after hello's describe (made before setup) is out of date.

The ai plugin's first describe is made before setup starts its models, and status reports the last describe the core
received, so without a second one Link would keep saying what was true at start."""
import io
import json
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))

from openvibe_plugin import PROTOCOL_VERSION, Plugin, Runtime  # noqa: E402


class Changing(Plugin):
    driver = "changing"
    version = "2.1"
    motion_kinds = frozenset({"arm"})
    strict_timing = True

    def __init__(self):
        self.models = []
        self.raises = False

    def describe(self, config):
        if self.raises:
            raise RuntimeError("cannot read it now")
        return {"ai": {"models": list(self.models), "ready": bool(self.models), "k": config.get("k")}}


def make():
    out = io.StringIO()
    p = Changing()
    rt = Runtime(p, infile=io.StringIO(""), outfile=out, clock=lambda: 100.0, shared_clock=None)
    return rt, p, out


def lines(out):
    return [json.loads(x) for x in out.getvalue().splitlines() if x]


class DescribeAgainTest(unittest.TestCase):
    def test_it_sends_what_describe_says_now_in_hellos_shape(self):
        rt, p, out = make()
        rt.feed_line(json.dumps({"op": "hello", "config": {"k": "v"}}))
        first = lines(out)[0]
        p.models = ["tiny"]
        self.assertTrue(p.describe_again())
        again = lines(out)[-1]
        self.assertEqual(again["op"], "describe")
        self.assertEqual(again["capabilities"], {"ai": {"models": ["tiny"], "ready": True, "k": "v"}}, "the config hello gave")
        # The same line as hello's but for what it offers: the driver, its version, protocol, timing and motion kinds.
        self.assertEqual({k: v for k, v in again.items() if k != "capabilities"}, {k: v for k, v in first.items() if k != "capabilities"})
        self.assertEqual((again["driver"], again["version"], again["protocol"], again["motion_kinds"], again["timing"]),
                         ("changing", "2.1", PROTOCOL_VERSION, ["arm"], "strict"))

    def test_nothing_before_hello_in_probe_mode_or_once_closing(self):
        rt, p, out = make()
        self.assertFalse(p.describe_again(), "before hello there is no describe to follow")
        self.assertEqual(lines(out), [])
        rt, p, out = make()
        rt.feed_line(json.dumps({"op": "hello", "config": {}, "probe": True}))
        self.assertFalse(p.describe_again(), "a probe describes itself once")
        self.assertEqual([m["op"] for m in lines(out)], ["describe"])
        rt, p, out = make()
        rt.feed_line(json.dumps({"op": "hello", "config": {}}))
        rt.shutdown("eof")
        sent = len(lines(out))
        self.assertFalse(p.describe_again(), "a closing plugin says nothing new")
        self.assertEqual(len(lines(out)), sent)
        self.assertFalse(Changing().describe_again(), "without a runtime")

    def test_a_describe_that_fails_now_offers_nothing(self):
        # What it offered must not stay published once it cannot say what it offers: {} as at hello.
        rt, p, out = make()
        p.models = ["tiny"]
        rt.feed_line(json.dumps({"op": "hello", "config": {}}))
        p.raises = True
        p.log = lambda *a: None
        self.assertTrue(p.describe_again())
        self.assertEqual(lines(out)[-1]["capabilities"], {})


if __name__ == "__main__":
    unittest.main()
