"""The method ladder (plan section 4.1, "the universal order"): every way this plugin can act on a screen, best first,
and what each way does to the person's own desktop.

The runtime picks the highest rung that works for the target and writes the answers into the receipt. The five
questions, all about the person's desktop (never the desk's own display):

- pointer: does the person's real cursor move
- focus: does their active app or keyboard focus change
- clipboard: is the shared clipboard touched
- visible: does anything appear on their screen
- needs_screen: does the method need a real monitor or logged-in visible desktop

What Link reaches today: a page addressed through the browser's own pipe is rung 3, including a headed host browser
(which is visible and needs the person's display). A private or lent desk's native input is rung 1
(its own display, the person is not there); input on the machine's own session is rung 6 (the person's screen, their
pointer and focus: guarded by the person-first idle wait and, at level ask, their approval of that action). Rungs 2
(semantic background), 4 (window-addressed input) and 5 (an agent seat: a second pointer and keyboard on the person's
own desktop, X11 MPX or a Wayland transient seat) are not built, so capabilities say so instead of implying them.
"""

ANSWERS = ("pointer", "focus", "clipboard", "visible", "needs_screen")

# (rung, id, name, answers in ANSWERS order). The answers describe the method itself; whether Link can use the rung
# at all is method_for's business, below.
RUNGS = (
    (1, "own_space", "Own space, own input", (False, False, False, False, False)),
    (2, "semantic_background", "Semantic background", (False, False, False, False, False)),
    (3, "exact_browser", "Exact browser route", (False, False, False, False, False)),
    (4, "window_addressed", "Window-addressed background input", (False, False, False, False, False)),
    (5, "agent_seat", "Agent seat", (False, False, False, True, True)),
    (6, "foreground", "Foreground with consent", (True, True, False, True, True)),
)

_BY_ID = {id_: rung for rung, id_, _name, _answers in RUNGS}


def rung_dict(rung):
    """One rung as the dict receipts and capabilities carry: rung, id, name and the five answers. A fresh copy."""
    _rung, id_, name, answers = next(row for row in RUNGS if row[0] == rung)
    out = {"rung": rung, "id": id_, "name": name}
    out.update(zip(ANSWERS, answers))
    return out


def method_for(tool=None, *, own_display=False, lent=False, browser_headless=True):
    """A page uses the exact browser route. A headed browser on the host is visible and needs its display, but still
    doesn't move the person's pointer or keyboard focus. A browser inside a desk doesn't use the person's display."""
    if tool == "page":
        method = rung_dict(_BY_ID["exact_browser"])
        if not browser_headless and not (own_display or lent):
            method.update(visible=True, needs_screen=True)
        return method
    if lent or own_display:
        return rung_dict(_BY_ID["own_space"])
    return rung_dict(_BY_ID["foreground"])
