"""Model-free replay of an approved browser routine (plan item 310).

A routine is a versioned list of steps someone taught and approved elsewhere (Actor keeps them). It runs on the page
already in front, on one exact https origin, without a model: each step names its element by candidates, each candidate
a list of CSS selectors that must all match the same single element (an AND); the first candidate that matches exactly
one element is used, and nothing is ever healed or guessed. Each step is checked after it acts (its `expect`), a failed
step is never a checkpoint, and a step marked `confirm` waits until the person at the machine confirms it.

An effect (a click, a fill, a key) is sent at most once. Before each one the run is checked again: the Link's stop, the
level, the command's deadline (the caller's guard), the page in front and its origin. After it the step is either
verified (its `expect` shows), sent (a fill that is not read back) or uncertain (it may have happened, or not): an
uncertain step is never sent again, here or on a resume; a resume only looks again for what it expects.

The answer is a masked receipt: step ids, which candidate matched, tries, and for typing only the number of characters.
No input value and no page text is in it, so a receipt can be kept and shown.
"""

import hashlib
import json
import re

MAX_STEPS = 50
MAX_CANDIDATES = 4
MAX_AND = 4
MAX_SELECTOR = 300
MAX_RETRIES = 2
MAX_INPUTS = 20
MAX_EXPECT = 200
STEP_ID = re.compile(r"[a-z0-9][a-z0-9_-]{0,39}")
DOES = ("click", "fill", "press")


class RoutineError(ValueError):
    """A routine, its inputs or its resume point that cannot be honored: refused before anything runs."""


def canonical(value):
    """The one byte form of a routine or its inputs: what a revision's digest and an approval are taken over."""
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode("utf-8")


def digest(value):
    """The revision's identity: sha256 over its canonical form. Any change to any step is another revision."""
    return hashlib.sha256(canonical(value)).hexdigest()


def _selectors(match, where):
    if not isinstance(match, list) or not 1 <= len(match) <= MAX_CANDIDATES:
        raise RoutineError("%s: match is one to %d candidates" % (where, MAX_CANDIDATES))
    for cand in match:
        if not isinstance(cand, list) or not 1 <= len(cand) <= MAX_AND or not all(
                isinstance(s, str) and s.strip() and len(s) <= MAX_SELECTOR and "\x00" not in s for s in cand):
            raise RoutineError("%s: each candidate is one to %d CSS selectors on the same element" % (where, MAX_AND))
    return match


def check(routine, inputs, origin_ok, keys, max_type, start=0, confirmed=None):
    """The routine as it will run, or RoutineError. origin_ok(origin) says whether its origin is an exact https origin
    the task allows; keys are the keys press may send; max_type caps each input."""
    if not isinstance(routine, dict):
        raise RoutineError("routine is an object")
    name, version, origin, steps = (routine.get(k) for k in ("name", "version", "origin", "steps"))
    if not isinstance(name, str) or not name.strip() or len(name) > 80:
        raise RoutineError("routine name is 1 to 80 characters")
    if not isinstance(version, int) or isinstance(version, bool) or not 1 <= version <= 1_000_000:
        raise RoutineError("routine version is a whole number from 1")
    if not isinstance(origin, str) or not origin_ok(origin):
        raise RoutineError("routine origin is one exact https origin the task allows")
    declared = routine.get("inputs", [])
    if not isinstance(declared, list) or len(declared) > MAX_INPUTS or not all(isinstance(n, str) and STEP_ID.fullmatch(n) for n in declared):
        raise RoutineError("routine inputs are up to %d short names" % MAX_INPUTS)
    if not isinstance(steps, list) or not 1 <= len(steps) <= MAX_STEPS:
        raise RoutineError("routine steps are 1 to %d steps" % MAX_STEPS)
    seen = set()
    for i, step in enumerate(steps):
        where = "step %d" % (i + 1)
        if not isinstance(step, dict) or not isinstance(step.get("id"), str) or not STEP_ID.fullmatch(step["id"]) or step["id"] in seen:
            raise RoutineError("%s: id is a short name of its own" % where)
        seen.add(step["id"])
        do = step.get("do")
        if do not in DOES:
            raise RoutineError("%s: do is click, fill or press" % where)
        if do != "press" or "match" in step:
            _selectors(step.get("match"), where)
        if do == "fill" and step.get("input") not in declared:
            raise RoutineError("%s: fill types one of the routine's declared inputs" % where)
        # Each value is checked for its type before it is looked up: a list where a name belongs is refused here, never
        # a TypeError out of the handler (which the runtime answers with a stop of everything the plugin runs).
        if do == "press" and not (isinstance(step.get("key"), str) and step["key"] in keys):
            raise RoutineError("%s: key is one of %s" % (where, ", ".join(sorted(keys))))
        expect = step.get("expect")
        if expect is None and (do != "fill" or i == len(steps) - 1):
            raise RoutineError("%s: expect says what the page shows after it (the last step and every click and press)" % where)
        if expect is not None and not (isinstance(expect, dict) and len(expect) == 1 and (
                (isinstance(expect.get("text"), str) and 0 < len(expect["text"]) <= MAX_EXPECT)
                or (isinstance(expect.get("url"), str) and expect["url"].startswith(origin + "/") and len(expect["url"]) <= 2048))):
            raise RoutineError("%s: expect is {text} on the page or {url} it starts with, on the routine's origin" % where)
        retries = step.get("retries", 0)
        if not isinstance(retries, int) or isinstance(retries, bool) or not 0 <= retries <= MAX_RETRIES:
            raise RoutineError("%s: retries is 0 to %d" % (where, MAX_RETRIES))
        if not isinstance(step.get("confirm", False), bool):
            raise RoutineError("%s: confirm is true or false" % where)
    if not isinstance(inputs, dict) or set(inputs) != set(declared) or not all(
            isinstance(v, str) and len(v) <= max_type and "\x00" not in v for v in inputs.values()):
        raise RoutineError("inputs give each declared input once, at most %d characters each" % max_type)
    if not isinstance(start, int) or isinstance(start, bool) or not 0 <= start < len(steps):
        raise RoutineError("from is a step index of this routine")
    confirmed = [] if confirmed is None else confirmed
    if not isinstance(confirmed, list) or not all(isinstance(c, str) for c in confirmed) or not set(confirmed) <= {
            s["id"] for s in steps[start:] if s.get("confirm")}:
        raise RoutineError("confirm names steps still ahead that ask for it")
    # A copy of its own, taken from the canonical form: what was checked (and what the person approves) is what runs,
    # whatever happens to the command's value afterwards.
    return json.loads(canonical(routine))


def replay(routine, inputs, driver, start=0, confirmed=(), guard=lambda: None, uncertain=False):
    """Run the steps from `start` on driver (context, origin, locate, act, seen, pause). guard() is asked before every
    effect and answers None or why the run must hold (the Link's stop, the level, the deadline). With uncertain, the
    step at `start` was sent before and its outcome was not known: it is never sent again, only looked at.

    Returns the masked receipt: state done, or held with why, the step it held at and the checkpoint (steps before it
    are verified or sent). A hold "uncertain" names the step that may have happened in `uncertain`."""
    steps, origin, done = routine["steps"], routine["origin"], []
    head = {"routine": routine["name"], "version": routine["version"]}

    def held(i, why, **more):
        return dict(head, state="held", hold=why, at=steps[i]["id"], checkpoint=i, steps=done, **more)

    def unsure(i, tries, pick):
        row = {"id": steps[i]["id"], "do": steps[i]["do"], "tries": tries}
        if pick is not None:
            row["candidate"] = pick
        return held(i, "uncertain", uncertain=row)

    try:
        context = driver.context()
    except Exception:   # noqa: BLE001 - no page to act on: nothing was sent
        return held(start, guard() or "lost")

    def before_effect():
        """Why the next effect must not be sent, or None: asked right before each one, never only per step. The guard is
        the last look: a deadline or a stop that lands while the page in front and its origin are looked up still holds."""
        if driver.context() != context:
            return guard() or "context"
        if driver.origin() != origin:
            return guard() or "left_origin"
        return guard()

    def verified(expect):
        return driver.seen(expect) and driver.origin() == origin and driver.context() == context

    for i in range(start, len(steps)):
        step = steps[i]
        if uncertain and i == start:
            # Sent before, outcome unknown: look again, never send it again.
            try:
                why = before_effect()
                if why:
                    return held(i, why, uncertain={"id": step["id"], "do": step["do"], "tries": 0})
                ok = verified(step["expect"]) if step.get("expect") is not None else False
            except Exception:   # noqa: BLE001
                ok = False
            if not ok:
                return unsure(i, 0, None)
            done.append({"id": step["id"], "do": step["do"], "tries": 0, "outcome": "verified"})
            continue
        try:
            why = before_effect()
        except Exception:   # noqa: BLE001 - the page went away before this step sent anything
            why = guard() or "lost"
        if why:
            return held(i, why)
        if step.get("confirm") and step["id"] not in confirmed:
            return held(i, "confirm")
        tries, limit, pick = 0, 1 + step.get("retries", 0), None
        while True:   # retries look for the element again; an effect is never sent twice
            tries += 1
            try:
                if "match" in step:
                    counts = driver.locate(step["match"])
                    pick = next((n for n, c in enumerate(counts) if c == 1), None)
                    if pick is None:
                        if tries < limit:
                            driver.pause()
                            continue
                        why = "ambiguous" if any(c > 1 for c in counts) else "not_found"
                        return held(i, why, tries=tries, counts=counts)
                why = before_effect()
            except Exception:   # noqa: BLE001 - nothing sent yet
                why = guard() or "lost"
            if why:
                return held(i, why, tries=tries)
            value = inputs[step["input"]] if step["do"] == "fill" else None   # only a fill types (checked: declared)
            try:
                acted = driver.act(step, pick, origin, value)
            except Exception:   # noqa: BLE001 - it may have clicked or typed before the browser failed: uncertain
                return unsure(i, tries, pick)
            if acted in ("not_found", "ambiguous") and tries < limit:   # the page script refused: nothing was sent
                driver.pause()
                continue
            if acted != "ok":   # refused in the page before acting: nothing was sent, never followed
                return held(i, acted, tries=tries)
            break
        expect = step.get("expect")
        if expect is not None:
            try:
                ok = verified(expect)
            except Exception:   # noqa: BLE001
                ok = False
            if not ok:
                return unsure(i, tries, pick)
        row = {"id": step["id"], "do": step["do"], "tries": tries, "outcome": "verified" if expect is not None else "sent"}
        if pick is not None:
            row["candidate"] = pick
        if step["do"] == "fill":
            row["chars"] = len(inputs[step["input"]])
        done.append(row)
    return dict(head, state="done", checkpoint=len(steps), steps=done)
