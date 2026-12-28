"""Warm browsers on a desk host for other people (desk_isolation sandbox, Link v0.95): ``desk_warm`` browsers started
ahead, blank and unused, so a new browser desk's first page does not wait for the browser's cold start (3 to 16 s
measured on 2026-12-28; a warm one is ready at once).

Each is a browser desk's browser as any other: in its own ``openvibe-link desk-sandbox``, a fresh profile inside it,
the default size and the default egress, no port (the pipe). ``take`` hands one to ONE desk and forgets it: it ends
with that desk, never comes back here, and the next one starts in the background NEXT_S later. A warm one counts as a
browser desk against max_desks (``cost``), gives way at once when a real desk needs the room (``give_way``), is not
started while the machine is short of memory (the plugin's ``room``), is renewed after RENEW_S and after a browser
update (``stamp`` changed), and when it dies or fails to start the next try waits 5, 10, 20 … s, at most PAUSE_MAX_S.
It is no desk: no list shows it and no command reaches it.

Giving way and stopping end what they free before they return, the one still starting too (``start`` hands it over
through ``made`` before it waits for the browser): a desk that needs the room never runs beside a browser that holds it.
One that will not end is kept (``stuck``): it still counts, and the next tick, give-way and stop try it again.
"""

import threading
import time

RENEW_S = 3600.0
NEXT_S = 5.0
PAUSE_S = 5.0
PAUSE_MAX_S = 600.0
SPARE_MB = 512   # what the machine keeps free beyond a desk's own memory before one more is started ahead


def mem_available_mb(meminfo="/proc/meminfo"):
    """The memory the kernel says is available now, in MiB; None where it cannot say."""
    try:
        with open(meminfo) as f:
            for line in f:
                if line.startswith("MemAvailable:"):
                    return int(line.split()[1]) // 1024
    except (OSError, ValueError, IndexError):
        pass
    return None


def _spawn(fn):
    threading.Thread(target=fn, name="computer-warm", daemon=True).start()


class WarmBrowsers:
    """start(made) -> a started browser (raises when it cannot; made(browser) is called before it waits for the start, so
    a give-way or stop can end it meanwhile); stamp() -> the browser binary as it is now (renewed when it
    changes); room() -> whether one more may start now (the plugin's max_desks and memory rules, this one counted)."""

    def __init__(self, start, stamp, room, log, clock=time.monotonic, spawn=_spawn, fits=None):
        self.start, self.stamp, self.room, self.log = start, stamp, room, log
        self.fits = fits          # fits(browser): whether a ready one is what start would make now; one that is not, ends
        self.clock, self.spawn = clock, spawn
        self.want = 0
        self.mu = threading.Lock()
        self.ready = []           # [browser, started at, stamp, took s]
        self.starting = False
        self.cancel = False       # the one starting gave way or was stopped: it is ended when it comes up
        self.pending = None       # the one starting, once made: a give-way or stop ends it at once
        self.stuck = []           # ones whose end could not be confirmed: counted, and tried again
        self.fails = 0
        self.not_before = 0.0

    def cost(self):
        """Browser desks' worth held here: the ready ones, the one starting and any that would not end."""
        with self.mu:
            return len(self.ready) + len(self.stuck) + (1 if self.starting and not self.cancel else 0)

    def take(self, fits=None):
        """A warm browser for one desk, as (browser, its cold start in s), or None: it is that desk's from now on. Only
        one fits(browser) says yes to; the others stay for a desk they fit."""
        dead = []
        with self.mu:
            got = None
            for item in list(self.ready):
                b, _, _, took = item
                if not b.alive():
                    self.ready.remove(item)
                    dead.append(b)
                elif fits is None or fits(b):
                    self.ready.remove(item)
                    got = (b, took)
                    break
            if got:
                self.fails = 0
                self.not_before = max(self.not_before, self.clock() + NEXT_S)
        self._end(dead)
        return got

    def give_way(self, units):
        """Free up to `units` browser desks' worth for a real desk, ended before this returns: the desk that needs the
        room starts only after they are gone (cost() then says what is still held)."""
        with self.mu:
            stuck, self.stuck = self.stuck, []
        units -= self._end(stuck)   # ones that would not end before: what ends now is room
        with self.mu:
            freed = self.ready[:max(0, units)]
            del self.ready[:len(freed)]
            pending = None
            if len(freed) < units and self.starting and not self.cancel:
                self.cancel, pending = True, self.pending
        ended = [f[0] for f in freed] + ([pending] if pending is not None else [])
        if ended:
            self.log("%d warm browser(s) gave way to a desk", len(ended))
        self._end(ended)

    def stop_all(self):
        """End every warm browser now (a stop, a change of config), the one starting too: the next tick starts new ones."""
        with self.mu:
            gone, self.ready = self.ready, []
            stuck, self.stuck = self.stuck, []
            pending = None
            if self.starting:
                self.cancel, pending = True, self.pending
        self._end(stuck + [g[0] for g in gone] + ([pending] if pending is not None else []))

    def tick(self):
        """Called from the plugin's poll: renew old ones, replace dead ones, and start one when one is missing."""
        now, stamp = self.clock(), self.stamp()
        died = 0
        with self.mu:
            drop, self.stuck = self.stuck, []   # tried again; one that still will not end stays counted
            keep = []
            for item in self.ready:
                b, born, was, _ = item
                if not b.alive():
                    died += 1
                    drop.append(b)
                elif now - born >= RENEW_S or was != stamp or len(keep) >= self.want or (self.fits and not self.fits(b)):
                    drop.append(b)
                else:
                    keep.append(item)
            self.ready = keep
            if died:
                self._failed(now)
            go = not self.starting and len(self.ready) < self.want and now >= self.not_before
            if go:
                self.starting, self.cancel = True, False
        self._end(drop)
        if died:
            self.log("a warm browser ended by itself: the next starts in %d s", self.not_before - now)
        if not go:
            return
        if not self.room():
            with self.mu:
                self.starting = False
            return
        self.spawn(lambda: self._run(stamp))

    def _made(self, b):
        """The browser being started, before it waits for its start: a give-way or stop since ends it now."""
        with self.mu:
            self.pending = b
            cancelled = self.cancel
        if cancelled:
            self._end([b])

    def _run(self, stamp):
        t0 = self.clock()
        try:
            b = self.start(self._made)
        except Exception as e:   # noqa: BLE001 - whatever stopped it, the next try waits longer
            with self.mu:
                cancelled, self.starting, self.cancel, self.pending = self.cancel, False, False, None
                if not cancelled:   # ended on purpose (a give-way or stop) is no failure
                    self._failed(self.clock())
                pause = self.not_before - self.clock()
            if not cancelled:
                self.log("a warm browser did not start (%s): the next try in %d s", getattr(e, "message", e), pause)
            return
        took = self.clock() - t0
        with self.mu:
            keep = not self.cancel and len(self.ready) < self.want
            self.starting = self.cancel = False
            self.pending = None
            if keep:
                self.ready.append([b, self.clock(), stamp, took])
        if keep:
            self.log("a warm browser is ready (it took %.1f s to start)", took)
        else:
            self._end([b])

    def _failed(self, now):
        self.fails += 1
        self.not_before = now + min(PAUSE_MAX_S, PAUSE_S * 2 ** min(self.fails - 1, 10))

    def _end(self, browsers):
        """End each, and say how many ended; one whose end cannot be confirmed is kept in stuck (counted, tried again),
        never forgotten."""
        ended = 0
        for b in browsers:
            try:
                (getattr(b, "retire", None) or b.close)()
                ended += 1
            except Exception as e:   # noqa: BLE001 - one that will not end must not keep the others
                self.log("a warm browser did not end: %s", getattr(e, "message", e))
                with self.mu:
                    if not any(s is b for s in self.stuck):
                        self.stuck.append(b)
        return ended
