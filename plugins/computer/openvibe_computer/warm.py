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
    """start() -> a started browser (raises when it cannot); stamp() -> the browser binary as it is now (renewed when it
    changes); room() -> whether one more may start now (the plugin's max_desks and memory rules, this one counted)."""

    def __init__(self, start, stamp, room, log, clock=time.monotonic, spawn=_spawn):
        self.start, self.stamp, self.room, self.log = start, stamp, room, log
        self.clock, self.spawn = clock, spawn
        self.want = 0
        self.mu = threading.Lock()
        self.ready = []           # [browser, started at, stamp, took s]
        self.starting = False
        self.cancel = False       # the one starting gave way or was stopped: it is ended when it comes up
        self.fails = 0
        self.not_before = 0.0

    def cost(self):
        """Browser desks' worth held here: the ready ones and the one starting."""
        with self.mu:
            return len(self.ready) + (1 if self.starting and not self.cancel else 0)

    def take(self):
        """A warm browser for one desk, as (browser, its cold start in s), or None: it is that desk's from now on."""
        dead = []
        with self.mu:
            got = None
            while self.ready and got is None:
                b, _, _, took = self.ready.pop(0)
                if b.alive():
                    got = (b, took)
                else:
                    dead.append(b)
            if got:
                self.fails = 0
                self.not_before = max(self.not_before, self.clock() + NEXT_S)
        self._end(dead)
        return got

    def give_way(self, units):
        """Free up to `units` browser desks' worth at once, for a real desk."""
        with self.mu:
            freed = self.ready[:units]
            del self.ready[:units]
            if len(freed) < units and self.starting:
                self.cancel = True
        if freed:
            self.log("%d warm browser(s) gave way to a desk", len(freed))
            self.spawn(lambda: self._end([f[0] for f in freed]))

    def stop_all(self):
        """End every warm browser now (a stop, a change of config): the next tick starts new ones."""
        with self.mu:
            gone, self.ready = self.ready, []
            if self.starting:
                self.cancel = True
        self._end([g[0] for g in gone])

    def tick(self):
        """Called from the plugin's poll: renew old ones, replace dead ones, and start one when one is missing."""
        now, stamp = self.clock(), self.stamp()
        drop, died = [], 0
        with self.mu:
            keep = []
            for item in self.ready:
                b, born, was, _ = item
                if not b.alive():
                    died += 1
                    drop.append(b)
                elif now - born >= RENEW_S or was != stamp or len(keep) >= self.want:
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

    def _run(self, stamp):
        t0 = self.clock()
        try:
            b = self.start()
        except Exception as e:   # noqa: BLE001 - whatever stopped it, the next try waits longer
            with self.mu:
                self.starting = False
                self._failed(self.clock())
                pause = self.not_before - self.clock()
            self.log("a warm browser did not start (%s): the next try in %d s", getattr(e, "message", e), pause)
            return
        took = self.clock() - t0
        with self.mu:
            keep = not self.cancel and len(self.ready) < self.want
            self.starting = self.cancel = False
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
        for b in browsers:
            try:
                (getattr(b, "retire", None) or b.close)()
            except Exception as e:   # noqa: BLE001 - one that will not end must not keep the others
                self.log("a warm browser did not end: %s", getattr(e, "message", e))
