"""Cloud desk startup integration, kept separate from the browser's blind-fill code.

Only a desk name crosses the process boundary. The Node reads its assigned session from Network;
credentials stay in the Node's proxy process and never enter Chrome's arguments or the model's tools.
"""
import threading
import time

from openvibe_computer import NO_PAGE_OPEN, Computer
from openvibe_plugin import Fault

LATE = "--link-egress-late"   # desk-sandbox: a warm browser whose bridge reaches nothing until a lease binds its plan
BIND_S = 15.0                 # the most a lease waits for its plan to be bound (the Network's reply takes up to 10 s)


def is_cloud_desk(name):
    """A cloud desk assigned by Run (internal/egress IsCloudDesk): its egress goes through the Network."""
    return name.startswith("desk-s") and len(name) == 22


class LinkComputer(Computer):
    warm_cloud = False   # the last browser desk started here was a cloud desk: the next warm browsers start as one

    # The base's whole signature (12-13: #156 added origins to Computer._desk_browser and to the browser command's call,
    # not here, so every browser command on a desk host answered "takes from 2 to 4 positional arguments but 5 were
    # given": Computer's Go and Back on ov-node-01 did nothing). fence (plan item 22) is the browser command's check that
    # the person has not taken the desk over; without it here every browser command on a desk answered "unexpected
    # keyword argument 'fence'".
    # start=False (a guide): only a browser the agent already opened a page in; a warm one still waiting for its plan
    # has had no command yet, so it has no page: refused (not_ready), never bound or started cold for a guide.
    def _desk_browser(self, desk, binary=None, env=None, origins=None, fence=None, start=True):
        browser = super()._desk_browser(desk, binary=binary, env=env, origins=origins, fence=fence, start=start)
        if getattr(browser, "egress_late", False):
            if not start:
                raise Fault("not_ready", NO_PAGE_OPEN)
            return self._bind_warm(desk, browser, binary, env, origins, fence)
        if self._shared() and is_cloud_desk(desk):
            if browser.sandbox and "--link-egress-desk" not in browser.sandbox:
                separator = browser.sandbox.index("--")
                browser.sandbox[separator:separator] = ["--link-egress-desk", desk]
        return browser

    # Warm browsers (warm.py). Where desks are cloud desks, one starts as a cloud desk's does: its own sandbox, its
    # bridge in place (desk-sandbox --link-egress-late), reaching nothing until the lease that takes it has its plan
    # bound there (_bind_warm). A plain warm browser (no bridge: direct egress) never goes to a cloud desk, a cloud one
    # never to any other desk: each desk takes only one started as its own would be, or starts its own (cold).
    def _take_warm(self, desk):
        self.warm_cloud = self._shared() and is_cloud_desk(desk)
        return super()._take_warm(desk)

    def _warm_fits(self, desk, browser):
        cloud = self._shared() and is_cloud_desk(desk)
        return bool(getattr(browser, "egress_late", False)) == cloud and super()._warm_fits(desk, browser)

    def _warm_wanted(self, browser):
        return bool(getattr(browser, "egress_late", False)) == bool(self.warm_cloud and self._shared())

    def _warm_egress(self, browser):
        if self.warm_cloud and self._shared() and browser.sandbox:
            separator = browser.sandbox.index("--")
            browser.sandbox[separator:separator] = [LATE]
            browser.egress_late = True

    def _bind_warm(self, desk, browser, binary, env, origins, fence):
        """A warm browser's first command on the cloud desk that took it: that desk's plan is bound to its bridge before
        the command goes on. One that cannot be bound is ended, and the desk starts its own browser (cold)."""
        with self._desk_lifecycle_lock(desk):
            if not browser.egress_late or self.desk_browsers.get(desk) is not browser:
                return self._desk_browser(desk, binary, env, origins, fence=fence)   # bound or replaced meanwhile
            t0 = time.monotonic()
            bound = is_cloud_desk(desk) and bind_late(browser.proc, desk)
            took = time.monotonic() - t0
            if bound:
                # A restart of this browser process starts as a cold cloud desk's does, with this desk's plan.
                i = browser.sandbox.index(LATE)
                browser.sandbox[i:i + 1] = ["--link-egress-desk", desk]
                browser.egress_late = False
                self.log("desk %s: its warm browser took this desk's browsing plan in %.1f s", desk, took)
                return browser
            self.log("desk %s: its warm browser could not take this desk's browsing plan (%.1f s): it ends, and a cold "
                     "one starts", desk, took)
            self._close_desk_browser(desk)
            return self._desk_browser(desk, binary, env, origins, fence=fence)


def bind_late(proc, desk, timeout_s=None):
    """Name the cloud desk that took a warm browser to its desk-sandbox (one line on its stdin) and wait for "bound";
    anything else, or nothing within timeout_s, is False. Both pipes are closed after: one desk, once.

    The answer is read on a thread of its own, not with select: Windows selects only sockets, so there every bind was
    refused (an OSError) and no warm browser ever served a cloud desk. Its stdout is closed by that thread once the read
    ends (the answer, or the sandbox ended): closing it here while the read waits would wait for the read."""
    stdin, stdout = getattr(proc, "stdin", None), getattr(proc, "stdout", None)
    timeout_s = BIND_S if timeout_s is None else timeout_s
    if stdin is None or stdout is None:
        _close(stdin, stdout)
        return False
    try:
        stdin.write((desk + "\n").encode("ascii"))
        stdin.flush()
    except (OSError, ValueError):
        _close(stdout)
        return False
    finally:
        _close(stdin)
    answer = []

    def read():
        try:
            answer.append(stdout.readline(16))
        except (OSError, ValueError):
            pass
        finally:
            _close(stdout)
    reader = threading.Thread(target=read, name="computer-egress-bind", daemon=True)
    reader.start()
    reader.join(timeout_s)
    return bool(answer) and answer[0].strip() == b"bound"


def _close(*pipes):
    for pipe in pipes:
        try:
            if pipe is not None:
                pipe.close()
        except (OSError, ValueError):
            pass
