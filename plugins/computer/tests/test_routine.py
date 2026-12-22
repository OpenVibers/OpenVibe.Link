"""Plan item 310: model-free replay of an approved browser routine, on inert synthetic pages only."""

import io
import json
import os
import shutil
import socketserver
import sys
import tempfile
import threading
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer import routine as R  # noqa: E402
from openvibe_computer.browser import KEY_CODES, Browser, RoutineDriver, find_binary  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402
from test_browser import PUBLIC, FakeBrowser, Handler  # noqa: E402
from test_computer import Out, reply  # noqa: E402

ORIGIN = "https://example.org"
SECRET = "hunter2-private-value"


def routine(**over):
    r = {"name": "Send a note", "version": 3, "origin": ORIGIN, "inputs": ["note"], "steps": [
        {"id": "type", "do": "fill", "match": [["#note"]], "input": "note"},
        {"id": "send", "do": "click", "match": [["button", ".primary"], ["#send"]], "expect": {"text": "Sent"}, "confirm": True},
    ]}
    r.update(over)
    return r


class Page:
    """A made-up page: counts per selector set, what each act does, and what it then shows."""

    def __init__(self, counts=None, shows=("Sent",), origin=ORIGIN, act=None):
        self.counts, self.shows, self.at, self.acts, self.act_answer = counts or {}, list(shows), origin, [], act or {}

    def origin(self):
        return self.at

    def locate(self, match):
        return [self.counts.get(tuple(c), 1) for c in match]

    def act(self, step, pick, origin, value):
        self.acts.append((step["id"], pick, value))
        return self.act_answer.get(step["id"], "ok")

    def seen(self, expect):
        return expect.get("text") in self.shows if "text" in expect else False

    def pause(self):
        pass


def check(r, inputs=None, start=0, confirmed=None):
    return R.check(r, {"note": SECRET} if inputs is None else inputs, lambda o: o == ORIGIN, KEY_CODES, 2000, start, confirmed)


class ReplayTest(unittest.TestCase):
    def test_runs_each_step_once_and_the_receipt_carries_no_value(self):
        page = Page(counts={("button", ".primary"): 2})   # the first candidate is ambiguous: the exact second one is used
        out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"])
        self.assertEqual(out, {"routine": "Send a note", "version": 3, "state": "done", "checkpoint": 2, "steps": [
            {"id": "type", "do": "fill", "tries": 1, "outcome": "sent", "candidate": 0, "chars": len(SECRET)},
            {"id": "send", "do": "click", "tries": 1, "outcome": "verified", "candidate": 1}]})
        self.assertEqual(page.acts, [("type", 0, SECRET), ("send", 1, None)])
        self.assertNotIn(SECRET, json.dumps(out))

    def test_a_step_that_asks_holds_until_it_is_confirmed(self):
        page = Page()
        out = R.replay(check(routine()), {"note": SECRET}, page)
        self.assertEqual((out["state"], out["hold"], out["at"], out["checkpoint"]), ("held", "confirm", "send", 1))
        self.assertEqual([a[0] for a in page.acts], ["type"], "nothing is clicked before the confirmation")
        out = R.replay(check(routine(), start=1, confirmed=["send"]), {"note": SECRET}, page, start=1, confirmed=["send"])
        self.assertEqual((out["state"], out["checkpoint"]), ("done", 2))

    def test_a_failed_step_is_never_a_checkpoint_and_retries_are_bounded(self):
        r = routine()
        r["steps"][1].update(retries=2, confirm=False)
        page = Page(shows=())
        out = R.replay(check(r), {"note": SECRET}, page)
        self.assertEqual((out["hold"], out["at"], out["checkpoint"], out["tries"]), ("not_verified", "send", 1, 3))
        self.assertEqual([s["id"] for s in out["steps"]], ["type"], "the failed step is not in the receipt as done")
        self.assertEqual([a[0] for a in page.acts], ["type", "send", "send", "send"])
        page.shows = ["Sent"]
        again = R.replay(check(r, start=out["checkpoint"]), {"note": SECRET}, page, start=out["checkpoint"])
        self.assertEqual((again["state"], again["checkpoint"]), ("done", 2), "resumes at the failed step, not past it")

    def test_no_unique_element_holds_without_acting_or_healing(self):
        for counts, why in (({("button", ".primary"): 2, ("#send",): 3}, "ambiguous"), ({("button", ".primary"): 0, ("#send",): 0}, "not_found")):
            page = Page(counts=counts)
            out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"])
            self.assertEqual((out["hold"], out["at"], out["counts"]), (why, "send", list(counts.values())))
            self.assertEqual([a[0] for a in page.acts], ["type"])

    def test_it_holds_off_its_origin_when_stopped_and_on_a_refused_element(self):
        self.assertEqual(R.replay(check(routine()), {"note": SECRET}, Page(origin="https://other.example"))["hold"], "left_origin")
        self.assertEqual(R.replay(check(routine()), {"note": SECRET}, Page(), stopped=lambda: True)["hold"], "stopped")
        page = Page(act={"send": "outside_origin"})
        out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"])
        self.assertEqual((out["hold"], out["checkpoint"]), ("outside_origin", 1))

    def test_what_it_refuses_before_anything_runs(self):
        bad_steps = [
            [{"id": "a", "do": "click", "match": [["#x"]]}],                                  # no expect
            [{"id": "a", "do": "fill", "match": [["#x"]], "input": "other", "expect": {"text": "x"}}],
            [{"id": "a", "do": "click", "match": [["#x"]], "expect": {"url": "https://evil.example/"}}],
            [{"id": "a", "do": "click", "match": [["a"] * 5], "expect": {"text": "x"}}],
            [{"id": "a", "do": "click", "match": [["#x"]], "expect": {"text": "x"}, "retries": 9}],
            [{"id": "a", "do": "open", "url": "https://example.org/", "expect": {"text": "x"}}],
        ]
        for steps in bad_steps:
            with self.assertRaises(R.RoutineError, msg=steps):
                check(routine(steps=steps))
        for r, inputs, confirmed in ((routine(origin="https://other.example"), None, None), (routine(), {}, None),
                                     (routine(), {"note": "x", "more": "y"}, None), (routine(), None, ["type"])):
            with self.assertRaises(R.RoutineError):
                check(r, inputs, confirmed=confirmed)


class RoutineBrowser(FakeBrowser):
    def __init__(self, *a):
        super().__init__(*a)
        self.page = Page()

    def routine_driver(self):
        self.calls.append(("routine",))
        return self.page


class PluginTest(unittest.TestCase):
    def boot(self, level):
        self.made, self.out, self.n = [], Out(), 0

        def factory(binary, profile, headless):
            self.made.append(RoutineBrowser(binary, profile, headless))
            return self.made[-1]

        self.plugin = Computer(env={}, platform="linux", which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                               browser_factory=factory, resolve=lambda h: PUBLIC.get(h, []))
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [HERE]}})

    def cmd(self, value):
        self.n += 1
        cid = "r%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": "browser", "value": value, "deadline_ms": 30000})
        return cid

    def test_trusted_runs_it_up_to_the_confirmation(self):
        self.boot("trusted")
        data = reply(self.out, self.cmd({"action": "routine", "routine": routine(), "inputs": {"note": SECRET}}))["data"]
        self.assertEqual((data["state"], data["hold"], data["checkpoint"]), ("held", "confirm", 1))
        self.assertNotIn(SECRET, json.dumps(self.out.msgs()), "no input value is in any answer or event")

    def test_a_confirmation_is_the_person_at_the_machine_even_at_full(self):
        self.boot("full")
        cid = self.cmd({"action": "routine", "routine": routine(), "inputs": {"note": SECRET}, "from": 1, "confirm": ["send"]})
        ev = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval")
        self.assertEqual(ev["summary"], "run the routine 'Send a note' version 3 on https://example.org in the browser: "
                                        "steps 2 to 2 of 2; types note (%d characters); confirms send" % len(SECRET))
        self.assertEqual(self.made, [], "nothing runs before the person confirms")
        self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["data"]["state"], "done")
        self.assertNotIn(SECRET, json.dumps(self.out.msgs()))

    def test_refused_at_observe_and_outside_the_tasks_origins(self):
        self.boot("observe")
        r = reply(self.out, self.cmd({"action": "routine", "routine": routine(), "inputs": {"note": "x"}}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"))
        self.boot("trusted")
        r = reply(self.out, self.cmd({"action": "routine", "routine": routine(), "inputs": {"note": "x"}, "origins": ["https://other.example"]}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"))
        r = reply(self.out, self.cmd({"action": "routine", "routine": routine(), "inputs": {"note": "x"}, "copilot": True}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"))
        self.assertEqual(self.made, [])


FIXTURE = (b"<!doctype html><title>Routine</title><input id=note><button class=primary>Draft</button>"
           b"<button class=primary id=send>Send</button><button id=off disabled>Off</button>"
           b"<div style='position:relative'><button id=under>Under</button><div style='position:absolute;inset:0'></div></div>"
           b"<a id=away href='https://elsewhere.example/'>Away</a><p id=out></p>"
           b"<script>send.onclick = () => { out.textContent = 'Sent ' + note.value.length; };</script>")


@unittest.skipUnless(find_binary(shutil.which, sys.platform), "no Chromium-family browser on this machine")
class RealPageTest(unittest.TestCase):
    def test_the_page_script_finds_one_element_by_all_its_selectors_and_refuses_the_rest(self):
        Handler.PAGES["/routine"] = FIXTURE
        srv = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        base = "http://127.0.0.1:%d" % srv.server_address[1]
        profile = tempfile.mkdtemp(prefix="ov-routine-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        b = Browser(find_binary(shutil.which, sys.platform), profile, extra_args=["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(b.close)
        b.open(base + "/routine")
        d = RoutineDriver(b, sleep=lambda s: None)
        self.assertEqual(d.locate([["button.primary"], ["button", ".primary", "#send"], ["#nope"], ["::bad("]]), [2, 1, 0, -1])
        fill = {"id": "t", "do": "fill", "match": [["#note"]], "input": "note"}
        self.assertEqual(d.act(fill, 0, base, "four"), "ok")
        click = {"id": "s", "do": "click", "match": [["button.primary"], ["button", ".primary", "#send"]]}
        self.assertEqual(d.act(click, 0, base, None), "ambiguous")
        self.assertEqual(d.act(click, 1, base, None), "ok")
        self.assertTrue(d.seen({"text": "Sent 4"}))
        self.assertFalse(d.seen({"text": "Never shown"}, tries=1))
        for match, why in (([["#off"]], "disabled"), ([["#under"]], "covered"), ([["#away"]], "outside_origin")):
            self.assertEqual(d.act({"id": "x", "do": "click", "match": match}, 0, base, None), why)
        self.assertTrue(b.summary()["url"].startswith(base), "the link that leaves the origin was not followed")


if __name__ == "__main__":
    unittest.main()
