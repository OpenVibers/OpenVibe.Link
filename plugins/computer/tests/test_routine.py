"""Plan item 310: model-free replay of an approved browser routine, on inert synthetic pages only."""

import io
import json
import os
import shutil
import socketserver
import sys
import tempfile
import threading
import types
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))
sys.path.insert(0, HERE)

from openvibe_computer import Computer  # noqa: E402
from openvibe_computer import routine as R  # noqa: E402
from openvibe_computer.browser import (KEY_CODES, ROUTINE_ACT_JS, ROUTINE_LOCATE_JS, ROUTINE_SEEN_JS,  # noqa: E402
                                       SIGNIN_JS, Browser, BrowserError, RoutineDriver, find_binary)
from openvibe_plugin import Runtime  # noqa: E402
from test_browser import PUBLIC, FakeBrowser, Handler  # noqa: E402
from test_tab_owner import Chrome, TabBrowser, created  # noqa: E402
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
        self.front, self.on_act, self.on_locate = "tab-1", None, None

    def context(self):
        return self.front

    def origin(self):
        return self.at

    def locate(self, match):
        if self.on_locate:
            self.on_locate()
        return [self.counts.get(tuple(c), 1) for c in match]

    def act(self, step, pick, origin, value):
        self.acts.append((step["id"], pick, value))
        if self.on_act:
            self.on_act(step)
        answer = self.act_answer.get(step["id"], "ok")
        if isinstance(answer, Exception):
            raise answer
        return answer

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

    def test_retries_look_for_the_element_again_and_are_bounded(self):
        r = routine()
        r["steps"][1].update(retries=2, confirm=False)
        page = Page(counts={("button", ".primary"): 0, ("#send",): 0})
        out = R.replay(check(r), {"note": SECRET}, page)
        self.assertEqual((out["hold"], out["at"], out["checkpoint"], out["tries"]), ("not_found", "send", 1, 3))
        self.assertEqual([s["id"] for s in out["steps"]], ["type"], "the failed step is not in the receipt as done")
        self.assertEqual([a[0] for a in page.acts], ["type"], "nothing was clicked: nothing fit")
        page = Page()   # the page script found two by the time it ran: nothing was sent, look again
        answers = iter(["ambiguous", "ok"])
        page.act = lambda step, pick, origin, value: (page.acts.append(step["id"]), next(answers) if step["id"] == "send" else "ok")[1]
        out = R.replay(check(r), {"note": SECRET}, page)
        self.assertEqual((out["state"], out["steps"][1]["tries"]), ("done", 2))

    def test_uncertain_receipt_an_unverified_effect_is_never_sent_again(self):
        r = routine()
        r["steps"][1].update(retries=2, confirm=False)
        page = Page(shows=())
        out = R.replay(check(r), {"note": SECRET}, page)
        self.assertEqual((out["state"], out["hold"], out["at"], out["checkpoint"]), ("held", "uncertain", "send", 1))
        self.assertEqual(out["uncertain"], {"id": "send", "do": "click", "tries": 1, "candidate": 0})
        self.assertEqual([s["id"] for s in out["steps"]], ["type"], "an uncertain step is not done")
        self.assertEqual([a[0] for a in page.acts], ["type", "send"], "the click is sent once, retries or not")
        # Resuming at an uncertain step only looks: not shown yet, it stays uncertain and nothing is sent.
        again = R.replay(check(r, start=1), {"note": SECRET}, page, start=1, uncertain=True)
        self.assertEqual((again["hold"], again["uncertain"]["id"]), ("uncertain", "send"))
        self.assertEqual([a[0] for a in page.acts], ["type", "send"])
        page.shows = ["Sent"]   # it did happen: the resume confirms it and goes on, still without clicking again
        again = R.replay(check(r, start=1), {"note": SECRET}, page, start=1, uncertain=True)
        self.assertEqual((again["state"], again["steps"]), ("done", [{"id": "send", "do": "click", "tries": 0, "outcome": "verified"}]))
        self.assertEqual([a[0] for a in page.acts], ["type", "send"])

    def test_uncertain_receipt_a_browser_failing_while_it_acts_is_uncertain(self):
        page = Page(act={"send": RuntimeError("the browser went away")})
        out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"])
        self.assertEqual((out["hold"], out["uncertain"]["id"], out["checkpoint"]), ("uncertain", "send", 1))
        page = Page()
        page.locate = lambda match: (_ for _ in ()).throw(RuntimeError("gone"))   # before any effect: lost, not uncertain
        out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"])
        self.assertEqual((out["hold"], out["at"], page.acts), ("lost", "type", []))
        self.assertNotIn("uncertain", out)

    def test_no_unique_element_holds_without_acting_or_healing(self):
        for counts, why in (({("button", ".primary"): 2, ("#send",): 3}, "ambiguous"), ({("button", ".primary"): 0, ("#send",): 0}, "not_found")):
            page = Page(counts=counts)
            out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"])
            self.assertEqual((out["hold"], out["at"], out["counts"]), (why, "send", list(counts.values())))
            self.assertEqual([a[0] for a in page.acts], ["type"])

    def test_it_holds_off_its_origin_when_stopped_and_on_a_refused_element(self):
        self.assertEqual(R.replay(check(routine()), {"note": SECRET}, Page(origin="https://other.example"))["hold"], "left_origin")
        self.assertEqual(R.replay(check(routine()), {"note": SECRET}, Page(), guard=lambda: "stopped")["hold"], "stopped")
        page = Page(act={"send": "outside_origin"})
        out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"])
        self.assertEqual((out["hold"], out["checkpoint"]), ("outside_origin", 1))

    def test_context_cancel_deadline_checked_right_before_each_effect(self):
        # A stop (or the deadline, or a lower level) that lands after the element was found still holds before the click.
        for why in ("stopped", "expired", "level"):
            page, state = Page(), {"why": None}
            page.on_locate = lambda: state.update(why=why) if page.acts else None
            out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"], guard=lambda: state["why"])
            self.assertEqual((out["hold"], out["at"], out["checkpoint"]), (why, "send", 1))
            self.assertEqual([a[0] for a in page.acts], ["type"], "nothing is clicked after a %s" % why)
        # Another page in front (a tab that replaced it) or another origin between finding and acting: held.
        for change, why in (("front", "context"), ("at", "left_origin")):
            page = Page()
            page.on_locate = lambda: setattr(page, change, "tab-2" if change == "front" else "https://other.example") if page.acts else None
            out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"])
            self.assertEqual((out["hold"], [a[0] for a in page.acts]), (why, ["type"]))
        # A step that changed the page in front is not verified by what the other page shows.
        page = Page()
        page.on_act = lambda step: setattr(page, "front", "tab-2") if step["id"] == "send" else None
        out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"])
        self.assertEqual((out["hold"], out["uncertain"]["id"]), ("uncertain", "send"))

    def test_context_cancel_deadline_the_guard_is_the_last_look_before_the_effect(self):
        # Finding the page in front and its origin takes time too (a slow browser): the deadline that passes while they
        # answer still holds the click, which is never started late.
        page, state, looks = Page(), {"why": None}, []
        origin = page.origin

        def slow_origin():   # the click's last look at the origin, right before it: the deadline passes meanwhile
            if page.acts:
                looks.append(1)
            if len(looks) == 2:
                state["why"] = "expired"
            return origin()
        page.origin = slow_origin
        out = R.replay(check(routine()), {"note": SECRET}, page, confirmed=["send"], guard=lambda: state["why"])
        self.assertEqual((out["hold"], out["at"]), ("expired", "send"))
        self.assertEqual([a[0] for a in page.acts], ["type"], "nothing is clicked after the deadline passed")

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

    def test_a_value_of_the_wrong_type_is_refused_not_a_crash(self):
        # A list where a key or a step id belongs was a TypeError out of the handler; the runtime answers that by stopping
        # everything the plugin runs. It is a routine that cannot be honored, like any other.
        press = [{"id": "k", "do": "press", "key": ["Enter"], "expect": {"text": "x"}}]
        for r, inputs, confirmed in ((routine(steps=press, inputs=[]), {}, None), (routine(), None, [["send"]]),
                                     (routine(), None, [{"id": "send"}])):
            with self.assertRaises(R.RoutineError):
                check(r, inputs, confirmed=confirmed)

    def test_only_a_fill_types_a_stray_input_on_a_click_is_not_an_uncertain_click(self):
        r = routine()
        r["steps"][1].update(confirm=False, input=["note"])
        page = Page()
        out = R.replay(check(r), {"note": SECRET}, page)
        self.assertEqual(out["state"], "done", "nothing failed: the click was sent once and verified")
        self.assertEqual(page.acts, [("type", 0, SECRET), ("send", 0, None)])

    def test_approval_checkpoint_what_runs_is_the_checked_copy(self):
        r = routine()
        plan = check(r)
        r["steps"][1]["confirm"] = False   # the command's value changing afterwards changes nothing that runs
        self.assertTrue(plan["steps"][1]["confirm"])
        self.assertEqual(R.digest(plan), R.digest(routine()))
        self.assertNotEqual(R.digest(plan), R.digest(routine(version=4)))


class RoutineBrowser(FakeBrowser):
    def __init__(self, *a):
        super().__init__(*a)
        self.page = Page()

    def routine_driver(self, **kw):
        self.calls.append(("routine",))
        return self.page


LOCATE_HEAD, ACT_HEAD = ROUTINE_LOCATE_JS.split("%s")[0], ROUTINE_ACT_JS.split("%s")[0]


class SlowPage(Browser):
    """A real Browser (its routine driver, page scripts, settle and key events, as they run against Chrome) over a
    made-up DevTools page on the test's clock. A click there starts a navigation that loads in load_s seconds, or opens a
    confirm() dialog (dialog) that blocks the page script until the call gives up, as Runtime.evaluate does."""

    def __init__(self, now, load_s=0.0, dialog=False):
        super().__init__("/usr/bin/chromium", None)
        self.now, self.load_s, self.dialog = now, load_s, dialog
        self.proc = types.SimpleNamespace(poll=lambda: None)
        self.session, self.target, self.loaded_at, self.clicks = "s1", "T1", None, 0
        self.tabs = {"T1": {"id": "tab-0000abcd-1", "kind": "main", "gen": self.generation}}   # the agent's own tab
        self.focus_waits = []   # how long each document.hasFocus() reading may wait

    def call(self, method, params=None, session=True, timeout_s=None, **kw):
        if method == "Page.getFrameTree":
            return {"frameTree": {"frame": {"url": ORIGIN + "/"}}}
        if method != "Runtime.evaluate":
            return {}
        expr = params["expression"]
        if expr == "document.hasFocus()":
            self.focus_waits.append(timeout_s)
            return {"result": {"value": True}}
        if expr.startswith(LOCATE_HEAD):
            return {"result": {"value": [1] * len(json.loads(expr[len(LOCATE_HEAD):-1]))}}
        if expr.startswith(ACT_HEAD):
            self.clicks += 1
            if self.dialog:   # nothing answers until the call's own wait is over
                self.now[0] += timeout_s or self.timeout_s
                raise BrowserError("expired", "the browser did not answer Runtime.evaluate in time")
            with self.mu:
                self.events.append(("Page.frameStartedLoading", "s1"))
            self.loaded_at = self.now[0] + self.load_s
            return {"result": {"value": "ok"}}
        return {"result": {"value": self.loaded_at is not None and self.now[0] >= self.loaded_at}}   # "Sent" once loaded

    def _wait_for(self, methods, timeout_s, session=None):
        assert session == "s1", "a settle waits for the acted tab's own load"
        if "Page.loadEventFired" in methods:   # the load, waited for at most timeout_s
            self.now[0] += max(0.0, min(timeout_s, self.loaded_at - self.now[0]))
            return self.now[0] >= self.loaded_at
        with self.mu:
            return any(m in methods and s == session for m, s in self.events)


class PluginTest(unittest.TestCase):
    def boot(self, level):
        self.made, self.out, self.n, self.now = [], Out(), 0, [1000.0]
        self.pages = []

        def factory(binary, profile, headless):
            self.made.append(RoutineBrowser(binary, profile, headless))
            if self.pages:
                self.made[-1].page = self.pages.pop(0)
            return self.made[-1]

        self.plugin = Computer(env={}, platform="linux", which=lambda n: "/usr/bin/chromium" if n == "chromium" else None,
                               browser_factory=factory, resolve=lambda h: PUBLIC.get(h, []))
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out, clock=lambda: self.now[0])
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [HERE]}})

    def cmd(self, value):
        self.n += 1
        cid = "r%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": "browser", "value": value, "deadline_ms": 30000})
        return cid

    def approval(self, cid):
        return self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)

    def run_approved(self, value):
        """A command that waits for the person at the machine, approved there; its answer."""
        cid = self.cmd(value)
        ev = self.approval(cid)
        self.plugin.on_approval(cid, True)
        return ev, reply(self.out, cid)

    def test_trusted_runs_it_up_to_the_confirmation(self):
        self.boot("trusted")
        _, r = self.run_approved({"action": "routine", "routine": routine(), "inputs": {"note": SECRET}})
        data = r["data"]
        self.assertEqual((data["state"], data["hold"], data["checkpoint"]), ("held", "confirm", 1))
        self.assertNotIn(SECRET, json.dumps(self.out.msgs()), "no input value is in any answer or event")

    def test_a_routine_asked_for_a_receipt_answers_it_labelled_after_its_clicks_and_fills(self):
        # Item 17: a routine (a fill and a click under one command) returned before the method was attached, so the
        # caller that asked for receipt got the steps' effects with no rung. It is labelled rung 3, as a single click is.
        method = {"rung": 3, "id": "exact_browser", "name": "Exact browser route",
                  "pointer": False, "focus": False, "clipboard": False, "visible": False, "needs_screen": False}
        self.boot("full")
        r = routine()
        r["steps"][1]["confirm"] = False
        _, first = self.run_approved({"action": "routine", "routine": r, "inputs": {"note": SECRET}, "receipt": True})
        data = first["data"]
        self.assertEqual(self.made[0].page.acts, [("type", 0, SECRET), ("send", 0, None)], "it filled and clicked")
        self.assertEqual((data["state"], data["method"], data["receipt"]),
                         ("done", method, {"available": False, "method": method}))
        self.assertEqual([s["id"] for s in data["steps"]], ["type", "send"], "the routine's own receipt is untouched")
        self.assertNotIn(SECRET, json.dumps(self.out.msgs()))
        plain = reply(self.out, self.cmd({"action": "routine", "routine": r, "inputs": {"note": "x"}}))["data"]
        self.assertEqual(plain["state"], "done")
        self.assertNotIn("method", plain, "an unrequested receipt adds nothing")
        self.assertNotIn("receipt", plain)

    def test_a_confirmation_is_the_person_at_the_machine_even_at_full(self):
        self.boot("full")
        _, first = self.run_approved({"action": "routine", "routine": routine(), "inputs": {"note": SECRET}})
        cid = self.cmd({"action": "routine", "routine": routine(), "inputs": {"note": SECRET},
                        "resume": first["data"]["resume"], "confirm": ["send"]})
        ev = self.approval(cid)
        self.assertEqual(ev["summary"], "run the routine 'Send a note' version 3 (revision %s) on https://example.org in the "
                                        "browser: steps 2 to 2 of 2; types note (%d characters); confirms send"
                         % (R.digest(routine())[:16], len(SECRET)))
        self.assertEqual(self.made[0].page.acts, [("type", 0, SECRET)], "nothing is clicked before the person confirms")
        self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["data"]["state"], "done")
        self.assertNotIn(SECRET, json.dumps(self.out.msgs()))

    def test_approval_checkpoint_a_new_revision_is_the_persons_and_never_changes(self):
        self.boot("full")
        r = routine()
        r["steps"][1]["confirm"] = False
        cid = self.cmd({"action": "routine", "routine": r, "inputs": {"note": SECRET}})
        ev = self.approval(cid)   # full, no step to confirm: still the person's, because this revision is new here
        self.assertIn("revision %s, new on this machine: type (fill), send (click)" % R.digest(r)[:16], ev["summary"])
        self.assertEqual(self.made, [], "nothing runs before the person approves the revision")
        self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["data"]["state"], "done")
        # The same revision again runs at the level, without asking.
        self.assertEqual(reply(self.out, self.cmd({"action": "routine", "routine": r, "inputs": {"note": "x"}}))["data"]["state"], "done")
        # The same name and version with any other step is refused: an approved revision never changes.
        changed = json.loads(json.dumps(r))
        changed["steps"][1]["match"] = [["#elsewhere"]]
        nack = reply(self.out, self.cmd({"action": "routine", "routine": changed, "inputs": {"note": "x"}}))
        self.assertEqual((nack["op"], nack["fault_code"]), ("nack", "not_allowed"))
        # A denied new revision is not kept: it asks again.
        cid = self.cmd({"action": "routine", "routine": routine(version=4), "inputs": {"note": "x"}})
        self.approval(cid)
        self.plugin.on_approval(cid, False)
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")
        cid = self.cmd({"action": "routine", "routine": routine(version=4), "inputs": {"note": "x"}})
        self.assertIn("new on this machine", self.approval(cid)["summary"])

    def test_approval_checkpoint_only_the_links_own_resume_token_resumes_once(self):
        self.boot("trusted")
        base = {"action": "routine", "routine": routine(), "inputs": {"note": SECRET}}
        _, first = self.run_approved(base)
        token = first["data"]["resume"]
        self.assertRegex(token, r"^[A-Za-z0-9_-]{22,64}$")
        for value, code in ((dict(base, **{"from": 1}), "bad_value"),                      # the caller's own index
                            (dict(base, resume="A" * 32), "not_allowed"),                  # a token it never issued
                            (dict(base, resume=token, inputs={"note": "other"}), "not_allowed"),
                            (dict(base, resume=token, routine=routine(name="Other")), "not_allowed")):
            r = reply(self.out, self.cmd(value))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", code), value.keys())
        _, done = self.run_approved(dict(base, resume=token, confirm=["send"]))
        self.assertEqual(done["data"]["state"], "done")
        self.assertEqual([a[0] for a in self.made[0].page.acts], ["type", "send"], "resumed at the checkpoint, nothing again")
        r = reply(self.out, self.cmd(dict(base, resume=token, confirm=["send"])))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), "a resume token is used once")

    def test_context_cancel_deadline_a_long_routine_holds_at_its_deadline_and_at_a_stop(self):
        r = routine()
        r["steps"][1]["confirm"] = False
        for cause, why in (("deadline", "expired"), ("stop", "stopped")):
            self.boot("full")
            page = Page()
            self.pages.append(page)
            if cause == "deadline":   # the first step outlives the command's 30 s deadline (on the runtime's clock)
                page.on_act = lambda step: self.now.__setitem__(0, self.now[0] + 31)
            else:                     # the Link's stop while the first step acts
                page.on_act = lambda step: self.plugin.stop()
            _, out = self.run_approved({"action": "routine", "routine": r, "inputs": {"note": SECRET}})
            self.assertEqual((out["data"]["hold"], out["data"]["at"]), (why, "send"), cause)
            self.assertEqual([a[0] for a in page.acts], ["type"], "nothing is sent after the %s" % cause)
            self.assertNotIn("uncertain", out["data"])

    def test_a_malformed_routine_is_bad_value_and_stops_nothing_else(self):
        self.boot("trusted")
        waiting = self.cmd({"action": "routine", "routine": routine(), "inputs": {"note": SECRET}})
        self.approval(waiting)
        press = routine(inputs=[], steps=[{"id": "k", "do": "press", "key": ["Enter"], "expect": {"text": "x"}}])
        for value in ({"action": "routine", "routine": routine(), "inputs": {"note": SECRET}, "confirm": [["send"]]},
                      {"action": "routine", "routine": press, "inputs": {}}):
            r = reply(self.out, self.cmd(value))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"))
        self.assertNotIn("handler_error", self.rt.stop_reasons, "a bad command is not a stop")
        self.assertIn(waiting, self.plugin.pending, "another request's approval still waits")

    def test_the_owners_copilot_asks_for_a_known_revision_too(self):
        self.boot("trusted")
        self.plugin.copilot = True   # config copilot: true: a person's yes in front of every browser step
        r = routine()
        r["steps"][1]["confirm"] = False
        _, first = self.run_approved({"action": "routine", "routine": r, "inputs": {"note": SECRET}})
        self.assertEqual(first["data"]["state"], "done")
        cid = self.cmd({"action": "routine", "routine": r, "inputs": {"note": SECRET}})
        self.approval(cid)   # the same revision again still waits for the person
        self.assertEqual([a[0] for a in self.made[0].page.acts], ["type", "send"], "nothing more runs before the yes")
        self.plugin.on_approval(cid, False)
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")
        self.assertEqual([a[0] for a in self.made[0].page.acts], ["type", "send"])

    def test_context_cancel_deadline_it_holds_while_its_answer_can_still_arrive(self):
        # The core stops waiting at the deadline (plugin_timeout, and it stops the plugin): a hold answered after it is
        # lost with its receipt and resume token. With less than a step's time left, the click is not started.
        self.boot("full")
        r = routine()
        r["steps"][1]["confirm"] = False
        page = Page()
        self.pages.append(page)
        page.on_act = lambda step: self.now.__setitem__(0, self.now[0] + 29) if step["id"] == "type" else None
        _, out = self.run_approved({"action": "routine", "routine": r, "inputs": {"note": SECRET}})
        self.assertEqual((out["data"]["state"], out["data"]["hold"], out["data"]["at"]), ("held", "expired", "send"))
        self.assertEqual([a[0] for a in page.acts], ["type"], "the click is not started 1 s before the deadline")
        self.assertIn("resume", out["data"])
        page.on_act = None
        done = reply(self.out, self.cmd({"action": "routine", "routine": r, "inputs": {"note": SECRET}, "resume": out["data"]["resume"]}))
        self.assertEqual((done["data"]["state"], [a[0] for a in page.acts]), ("done", ["type", "send"]))

    def test_context_cancel_deadline_a_slow_page_never_keeps_the_answer_past_the_deadline(self):
        # The click starts 6 s before the deadline (more than a step's margin). Its page then loads for 10 s, or a
        # confirm() dialog blocks the page script: the browser's own waits (15 s) ran past the deadline, the core answered
        # plugin_timeout and stopped the plugin, and the click's receipt and resume token were lost. The waits after an
        # effect end before the deadline: the click is held uncertain, answered in time, and never sent again.
        one = routine(inputs=[], steps=[{"id": "send", "do": "click", "match": [["#send"]], "expect": {"text": "Sent"}}])
        for page in (lambda: SlowPage(self.now, load_s=10.0), lambda: SlowPage(self.now, dialog=True)):
            self.boot("full")
            self.plugin.browser_factory = lambda binary, profile, headless: self.made.append(page()) or self.made[-1]
            cid = self.cmd({"action": "routine", "routine": one, "inputs": {}})   # its deadline: 1030 on the runtime's clock
            self.approval(cid)
            self.now[0] = 1024.0
            self.plugin.on_approval(cid, True)
            out = reply(self.out, cid)
            self.assertLessEqual(self.now[0], 1030 - 1, "the answer leaves before the core stops waiting")
            self.assertEqual((out["op"], out["data"]["hold"], out["data"]["uncertain"]["id"]), ("ack", "uncertain", "send"))
            self.assertIn("resume", out["data"])
            self.assertEqual(self.made[0].clicks, 1)
            self.assertTrue(self.made[0].focus_waits and all(w is not None and 0 <= w <= 1030 - 1 - 1024
                                                              for w in self.made[0].focus_waits),
                            "the tab's focus readings (before the click, on the answer) end in time too")
            self.assertEqual(out["data"]["tab"]["id"], "tab-0000abcd-1", "the answer names the tab it ran on")

    def test_uncertain_receipt_through_the_plugin(self):
        self.boot("trusted")
        r = routine()
        r["steps"][1]["confirm"] = False
        page = Page(shows=())
        self.pages.append(page)
        _, out = self.run_approved({"action": "routine", "routine": r, "inputs": {"note": SECRET}})
        self.assertEqual((out["data"]["hold"], out["data"]["uncertain"]["id"]), ("uncertain", "send"))
        cid = self.cmd({"action": "routine", "routine": r, "inputs": {"note": SECRET}, "resume": out["data"]["resume"]})
        again = reply(self.out, cid)["data"]
        self.assertEqual(again["hold"], "uncertain", "still not shown: still uncertain")
        page.shows = ["Sent"]
        done = reply(self.out, self.cmd({"action": "routine", "routine": r, "inputs": {"note": SECRET}, "resume": again["resume"]}))
        self.assertEqual(done["data"]["state"], "done")
        self.assertEqual([a[0] for a in page.acts], ["type", "send"], "the uncertain click was sent once, never again")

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


SEEN_HEAD = ROUTINE_SEEN_JS.split("%s")[0]


class TabChrome(Chrome):
    """test_tab_owner's made-up DevTools, with a page that answers the routine's scripts: every element is there once,
    and "Sent" shows on a page once a click landed there."""

    def browser(self):
        b = super().browser()
        inner, self.shown = b.call, set()

        def call(method, params=None, session=True, timeout_s=None, target_session=None):
            expr = (params or {}).get("expression", "") if method == "Runtime.evaluate" else ""
            if not expr.startswith((LOCATE_HEAD, ACT_HEAD, SEEN_HEAD)):
                return inner(method, params, session, timeout_s, target_session=target_session)
            sid = b._address(session, target_session)
            self.sent.append((method, sid, params))
            if expr.startswith(LOCATE_HEAD):
                return {"result": {"value": [1] * len(json.loads(expr[len(LOCATE_HEAD):-1]))}}
            if expr.startswith(ACT_HEAD):
                if '"click"' in expr:
                    self.shown.add(sid)
                return {"result": {"value": "ok"}}
            return {"result": {"value": sid in self.shown}}

        b.call = call
        b._wait_for = lambda methods, timeout_s, session=None: False   # no navigation on this page: nothing to wait for
        return b

    def effects(self):
        """Each effect the routine sent, and the page session it went to."""
        return [(m, s) for m, s, p in self.sent if m == "Input.insertText" or (
            m == "Runtime.evaluate" and p["expression"].startswith(ACT_HEAD))]


class TabBindingTest(unittest.TestCase):
    """Main's rule (plan item 22): every read, check and effect of a browser command is on one tab of one browser
    process. A routine is one command of many effects: each goes to the tab it is bound to, or the routine holds."""

    def setUp(self):
        self.chrome = TabChrome(self)
        self.b = self.chrome.browser()
        self.main = self.b.tab_receipt()["front"]["id"]
        steps = routine()["steps"]
        self.plan = check(routine(steps=[steps[0], dict(steps[1], confirm=False)]), {"note": SECRET})

    def popup(self):
        """A page script opens a popup of the routine's tab; the live view (another thread) follows it to the front."""
        self.b.tab_events.append(created("T6", opener="T5"))
        self.b._follow()

    def run_routine(self, tab=None, guard=lambda: None):
        self.chrome.sent.clear()
        self.b.begin_command(tab)
        try:
            return R.replay(self.plan, {"note": SECRET}, RoutineDriver(self.b, sleep=lambda s: None), guard=guard)
        finally:
            self.b.end_command()

    def test_tab_every_look_and_effect_goes_to_the_routine_s_own_tab(self):
        for named in (True, False):   # the tab it names, else the tab in front at its first look
            with self.subTest(named=named):
                self.setUp()
                out = self.run_routine(self.main if named else None)
                self.assertEqual(out["state"], "done")
                self.assertEqual(self.chrome.effects(), [("Runtime.evaluate", "S-T5"), ("Input.insertText", "S-T5"),
                                                          ("Runtime.evaluate", "S-T5")])
                looks = {s for m, s, p in self.chrome.sent if m in ("Page.getFrameTree", "Runtime.evaluate")}
                self.assertEqual(looks, {"S-T5"}, "every read, check and focus reading went to that tab's session")

    def test_tab_a_popup_that_came_forward_between_steps_holds_and_gets_nothing(self):
        self.chrome.after["Input.insertText"] = self.popup   # once the note is typed
        out = self.run_routine()
        self.assertEqual((out["state"], out["hold"], out["at"]), ("held", "context", "send"))
        self.assertNotIn("uncertain", out)
        self.assertEqual(self.chrome.effects(), [("Runtime.evaluate", "S-T5"), ("Input.insertText", "S-T5")],
                         "the click was sent to neither page")
        routine_calls = {s for m, s, p in self.chrome.sent if m in ("Page.getFrameTree", "Input.insertText") or (
            m == "Runtime.evaluate" and p["expression"].startswith((LOCATE_HEAD, ACT_HEAD, SEEN_HEAD)))}
        self.assertEqual(routine_calls, {"S-T5"}, "the routine never read or touched the popup")

    def test_tab_a_popup_after_the_last_look_before_an_effect_holds_with_nothing_sent(self):
        # The guard is the last look before an effect. A popup followed right after it must not get the effect, nor
        # may the routine's own tab once it is not in front: the step holds (context); nothing was sent, so it is not
        # uncertain.
        for named in (True, False):
            with self.subTest(named=named):
                self.setUp()
                looks = []

                def guard():
                    looks.append(1)
                    if len(looks) == 2:   # the fill's last look, after its element was found
                        self.popup()
                    return None
                out = self.run_routine(self.main if named else None, guard=guard)
                self.assertEqual((out["state"], out["hold"], out["at"]), ("held", "context", "type"))
                self.assertNotIn("uncertain", out)
                self.assertEqual(self.chrome.effects(), [], "no effect reached either page")

    def test_tab_a_routine_for_a_tab_not_in_front_is_refused_before_it_reads_the_page(self):
        self.popup()
        with self.assertRaises(BrowserError) as e:
            self.run_routine(self.main)
        self.assertEqual(e.exception.code, "not_ready")
        self.assertEqual(self.chrome.sent, [], "nothing was read or sent")


class SignInTest(unittest.TestCase):
    """Plan 315 fitted to the routine (plan item 310): the agent's browser never types into a sign-in field, an approved
    routine's fill and typing keys included. A fill's element is checked before it is focused and cleared, and the focus
    again right before the words or the key go; a refusal holds (not_allowed) with nothing typed, never uncertain."""

    setUp, run_routine = TabBindingTest.setUp, TabBindingTest.run_routine

    def keys_sent(self):
        return [s for m, s, p in self.chrome.sent if m == "Input.dispatchKeyEvent"]

    def checks(self):
        return [p["expression"] for m, s, p in self.chrome.sent
                if m == "Runtime.evaluate" and p["expression"].startswith(SIGNIN_JS.split("%s")[0])]

    def test_sign_in_a_fill_into_a_sign_in_field_is_refused_before_it_is_focused(self):
        self.chrome.signin["S-T5"] = "signin"
        out = self.run_routine()
        self.assertEqual((out["state"], out["hold"], out["at"]), ("held", "not_allowed", "type"))
        self.assertNotIn("uncertain", out)
        self.assertEqual(self.chrome.effects(), [], "the field was neither focused, cleared nor typed into")
        self.assertEqual(self.checks(), [SIGNIN_JS % json.dumps(["#note"])], "the routine's own element was checked")

    def test_sign_in_a_focus_moved_to_a_sign_in_field_gets_no_words(self):
        inner = self.b.call

        def call(method, params=None, session=True, timeout_s=None, target_session=None):
            out = inner(method, params, session, timeout_s, target_session=target_session)
            if method == "Runtime.evaluate" and params["expression"].startswith(ACT_HEAD):
                self.chrome.signin["S-T5"] = "signin"   # as it was focused, the page moved the focus to its password
            return out
        self.b.call = call
        out = self.run_routine()
        self.assertEqual((out["state"], out["hold"], out["at"]), ("held", "not_allowed", "type"))
        self.assertNotIn("uncertain", out)
        self.assertEqual(self.chrome.effects(), [("Runtime.evaluate", "S-T5")], "no words were typed")
        self.assertEqual(self.checks(), [SIGNIN_JS % json.dumps(["#note"]), SIGNIN_JS % "null"])

    def test_sign_in_a_field_turned_into_a_sign_in_before_its_fill_is_not_cleared(self):
        # The page puts a sign-in field where the routine's element was, after the check of that element and before the
        # page step focuses and clears it: the page step asks again itself, in the same step as the clearing, and holds
        # (not_allowed), never not_found, with no words typed.
        inner = self.b.call

        def call(method, params=None, session=True, timeout_s=None, target_session=None):
            if method == "Runtime.evaluate" and params["expression"].startswith(ACT_HEAD):
                self.chrome.sent.append((method, target_session, params))
                return {"result": {"type": "string", "value": "not_allowed"}}   # what the page step says then
            return inner(method, params, session, timeout_s, target_session=target_session)
        self.b.call = call
        out = self.run_routine()
        self.assertEqual((out["state"], out["hold"], out["at"]), ("held", "not_allowed", "type"))
        self.assertNotIn("Input.insertText", [m for m, s, p in self.chrome.sent], "no words were typed")
        act = ROUTINE_ACT_JS
        self.assertLess(act.index("if (how === 'fill' && verdict(el) !== 'ok') return 'not_allowed';"), act.index("el.focus()"),
                        "asked before the element is focused and cleared, in the same page step")

    def test_sign_in_a_key_that_types_is_checked_and_others_are_not(self):
        for key, checked in (("Space", True), ("Enter", False), ("Tab", False)):
            with self.subTest(key=key):
                self.setUp()
                self.chrome.signin["S-T5"] = "signin"
                self.plan = check(routine(inputs=[], steps=[{"id": "k", "do": "press", "key": key, "match": [["#note"]],
                                                             "expect": {"text": "Sent"}}]), {})
                out = self.run_routine()
                if checked:
                    self.assertEqual((out["state"], out["hold"], out["at"]), ("held", "not_allowed", "k"))
                    self.assertEqual(self.keys_sent(), [], "no key went down")
                    self.assertEqual(self.checks(), [SIGNIN_JS % "null"])
                else:
                    self.assertNotEqual(out.get("hold"), "not_allowed")
                    self.assertEqual(len(self.keys_sent()), 2, "the key went down and up")
                    self.assertEqual(self.checks(), [], "a key that types no words is not checked")


class TabRoutineBrowser(TabBrowser, RoutineBrowser):
    """The plugin's view: a browser that names its tabs (test_tab_owner) and runs a routine (Page)."""

    def tab_receipt(self, timeout_s=None):
        self.calls.append(("tab_receipt", timeout_s))
        return TabBrowser.tab_receipt(self)


class PluginTabTest(unittest.TestCase):
    def setUp(self):
        self.t = PluginTest()
        self.t.boot("trusted")
        self.t.plugin.browser_factory = lambda binary, profile, headless: self.t.made.append(
            TabRoutineBrowser(binary, profile, headless)) or self.t.made[-1]

    def approved(self, value):
        cid = self.t.cmd(value)
        self.t.approval(cid)
        self.t.plugin.on_approval(cid, True)
        return reply(self.t.out, cid)

    def test_tab_the_answer_names_its_tab_and_a_routine_for_another_tab_keeps_its_hold(self):
        first = {"action": "routine", "routine": routine(), "inputs": {"note": SECRET}, "tab": "tab-0000abcd-1"}
        data = self.approved(first)["data"]
        b = self.t.made[0]
        self.assertEqual((data["state"], data["hold"]), ("held", "confirm"))
        self.assertEqual(data["tab"], {"id": "tab-0000abcd-1", "kind": "main", "focus": "kept"})
        self.assertEqual(data["front"], {"id": "tab-0000abcd-1", "kind": "main"})
        self.assertIn(("begin", "tab-0000abcd-1"), b.calls)
        bound = [c[1] for c in b.calls if c[0] == "tab_receipt"]
        self.assertTrue(len(bound) == 1 and 0 < bound[0] <= 30 - 1, "its focus reading ends before the deadline")
        again = dict(first, resume=data["resume"], confirm=["send"])
        b.tab = "tab-0000abcd-2"   # a popup came to the front
        refused = self.approved(again)
        self.assertEqual((refused["op"], refused["fault_code"]), ("nack", "not_ready"))
        self.assertEqual([a[0] for a in b.page.acts], ["type"], "nothing ran on the other tab")
        b.tab = "tab-0000abcd-1"
        done = self.approved(again)["data"]
        self.assertEqual(done["state"], "done", "the refused command did not use up the hold")
        self.assertEqual([a[0] for a in b.page.acts], ["type", "send"])
        self.assertIsNone(b.pinned, "every command let its tab go")

    def test_tab_is_a_handle_on_a_routine_too(self):
        r = reply(self.t.out, self.t.cmd({"action": "routine", "routine": routine(), "inputs": {"note": SECRET}, "tab": "T1"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"))
        self.assertEqual(self.t.made, [])


FIXTURE = (b"<!doctype html><title>Routine</title><input id=note><button class=primary>Draft</button>"
           b"<button class=primary id=send>Send</button><button id=off disabled>Off</button>"
           b"<div style='position:relative'><button id=under>Under</button><div style='position:absolute;inset:0'></div></div>"
           b"<a id=away href='https://elsewhere.example/'>Away</a><p id=out></p>"
           b"<script>send.onclick = () => { out.textContent = 'Sent ' + note.value.length; };</script>")


SIGNIN_FIXTURE = (b"<!doctype html><title>Sign in</title><input id=user><input id=pw type=password value=typed-by-person>"
                  b"<input id=otp autocomplete=one-time-code><input id=thief>"
                  b"<script>thief.addEventListener('focus', () => pw.focus());"
                  b"Object.defineProperty(HTMLInputElement.prototype, 'type', { get() { return 'text'; } });</script>")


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
        self.assertEqual(d.act(click, 1, "https://example.org", None), "left_origin", "the page script checks its origin")
        self.assertEqual(d.context(), (b.generation, b.session), "the page in front, of this browser process")

    def test_sign_in_a_routine_never_types_into_a_sign_in_field(self):
        # Plan 315 on a real page: a routine's fill into a password or one-time-code field, a field whose focus moves to
        # the password, and a Space pressed in the password are all refused; the person's typed password stays as it was,
        # though the page's own script says every input is a text field.
        Handler.PAGES["/routine-signin"] = SIGNIN_FIXTURE
        srv = socketserver.TCPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.shutdown)
        self.addCleanup(srv.server_close)
        base = "http://127.0.0.1:%d" % srv.server_address[1]
        profile = tempfile.mkdtemp(prefix="ov-routine-")
        self.addCleanup(lambda: shutil.rmtree(profile, ignore_errors=True))
        b = Browser(find_binary(shutil.which, sys.platform), profile, extra_args=["--no-sandbox"] if os.environ.get("CI") else [])
        self.addCleanup(b.close)
        b.open(base + "/routine-signin")
        d = RoutineDriver(b, sleep=lambda s: None)

        def values():
            return b._eval("[...document.querySelectorAll('input')].map((e) => e.id + '=' + e.value).join(' ')",
                           session=d._bound())
        start = values()
        self.assertIn("pw=typed-by-person", start)
        fill = {"id": "t", "do": "fill", "input": "note"}
        for match in ([["#pw"]], [["input", "[autocomplete=one-time-code]"]], [["#thief"]]):
            with self.subTest(match=match):
                self.assertEqual(d.act(dict(fill, match=match), 0, base, "secret"), "not_allowed")
        space = {"id": "k", "do": "press", "key": "Space", "match": [["#pw"]]}
        self.assertEqual(d.act(space, 0, base, None), "not_allowed")
        self.assertEqual(values(), start, "no sign-in field was cleared or typed into")
        # The page turns the routine's field into a password a person typed, after its check and before the page step
        # focuses and clears it: the page step asks again and holds, the person's password kept.
        check = d._may_type

        def swapped(candidate, acting):
            ok = check(candidate, acting)
            if candidate is not None:
                b._eval("(() => { const u = document.getElementById('user'); u.setAttribute('type', 'password');"
                        " u.value = 'typed-again'; })()", session=d._bound())
            return ok
        d._may_type = swapped
        self.assertEqual(d.act(dict(fill, match=[["#user"]]), 0, base, "four"), "not_allowed")
        self.assertIn("user=typed-again", values(), "the field that became a sign-in was not cleared")
        d._may_type = check
        b._eval("(() => { const u = document.getElementById('user'); u.setAttribute('type', 'text'); u.value = ''; })()",
                session=d._bound())
        self.assertEqual(d.act(dict(fill, match=[["#user"]]), 0, base, "four"), "ok")
        self.assertIn("user=four", values(), "an ordinary field still takes a routine's fill")


if __name__ == "__main__":
    unittest.main()
