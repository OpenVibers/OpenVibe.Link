"""Replay the look pad against the real driver on fake hardware, with Wi-Fi-like delivery (the owner, 2026-12-05:
"a quarter of the time you click a spot … it doesn't actually go there, or … kind of goes there and then … wiggles
around in that spot and gets stuck"). Prints, per scenario, where the servo ended, how far past its target it went,
how often it turned back, and how long it took to settle.

    python3 plugins/adeept_adr036/tools/look_sim.py            # the driver as it is
    python3 plugins/adeept_adr036/tools/look_sim.py --seed 7   # other Wi-Fi jitter
"""
import io
import json
import os
import random
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
PLUGIN_DIR = os.path.dirname(HERE)
sys.path.insert(0, PLUGIN_DIR)
sys.path.insert(0, os.path.join(os.path.dirname(PLUGIN_DIR), "sdk"))

from openvibe_adeept_adr036 import ADR036, hardware, servo_angle  # noqa: E402
from openvibe_plugin import Runtime  # noqa: E402

# The owner's robot (ov-mecanum, /etc/openvibe-link/config.json, 12-05).
ROBOT_SERVOS = {"pan": {"channel": 0, "center_deg": 90, "min_deg": 10, "max_deg": 170, "invert": True},
                "tilt": {"channel": 1, "center_deg": 30, "min_deg": 3, "max_deg": 75}}

SEND_MS, MAX_STEP, MIN_STEP, EASE = 0.080, 0.045, 0.012, 0.25   # panel.js glideTick (before 2026-12-05)
DIRECT = True


class Clock:
    t = 100.0

    def __call__(self):
        return self.t


def pad_sends(clicks, until):
    """The pad: clicks = [(time, x)], each a new goal. Returns [(send time, value)] as panel.js sends them. Bot's panel
    since 2026-12-05 sends the spot itself (DIRECT); before it glided there, a capped step every 80 ms."""
    if DIRECT:
        return [(t, round(x * 100) / 100) for t, x in sorted(clicks)]
    at, goal, last, out, t = 0.0, 0.0, None, [], 0.0
    clicks = sorted(clicks)
    while t <= until:
        for ct, x in clicks:
            if abs(ct - t) < 1e-9 or (ct < t and ct > t - SEND_MS):
                goal = x
        d = goal - at
        if abs(d) < 0.004:
            at = goal
        else:
            at += (1 if d > 0 else -1) * min(abs(d), min(MAX_STEP, max(MIN_STEP, abs(d) * EASE)))
        v = round(at * 100) / 100
        if v != last:
            out.append((t, v))
            last = v
        t = round(t + SEND_MS, 6)
    return out


def run(name, axis, clicks, cfg_over=None, seed=1, until=6.0, jitter=True):
    rnd = random.Random(seed)
    clock = Clock()
    p = ADR036()
    p.log = lambda *a: None
    p.hardware_factory = lambda backend: hardware.make_hardware(backend)
    p.which = lambda n: None
    rt = Runtime(p, infile=io.StringIO(""), outfile=io.StringIO(), clock=clock)
    cfg = {"backend": "fake", "servos": ROBOT_SERVOS}
    cfg.update(cfg_over or {})
    rt.feed_line(json.dumps({"op": "hello", "config": cfg}))
    start = clock.t
    sends = pad_sends(clicks, until)
    # Wi-Fi: usually 15-40 ms, sometimes a stall that lets two or three arrive together (in order).
    arrivals, prev = [], 0.0
    for t, v in sends:
        lat = rnd.uniform(0.015, 0.04) + (rnd.uniform(0.1, 0.25) if jitter and rnd.random() < 0.2 else 0.0)
        a = max(prev, t + lat)
        arrivals.append((a, v))
        prev = a
    i, n, trace = 0, 0, []
    servo = p.hw.servos[axis]
    while clock.t - start <= until:
        now = clock.t - start
        while i < len(arrivals) and arrivals[i][0] <= now:
            n += 1
            rt.feed_line(json.dumps({"op": "command", "id": f"{name}-{n}", "kind": "actuator",
                                     "value": {"name": axis, "value": arrivals[i][1]}, "deadline_ms": 300}))
            i += 1
        rt.feed_line(json.dumps({"op": "heartbeat", "t": 1}))
        rt.tick()
        trace.append((now, servo.angle))
        clock.t += 0.01
    spec = p.servos[axis][1]
    final_goal = servo_angle(sorted(clicks)[-1][1], spec)
    last_click = sorted(clicks)[-1][0]
    held = [(t, a if a is not None else trace[k - 1][1]) for k, (t, a) in enumerate(trace) if t >= last_click]
    angles = [a for _, a in held if a is not None]
    direction = 1 if final_goal > angles[0] else -1
    overshoot = max(0.0, max((a - final_goal) * direction for a in angles))
    reversals, prev_d = 0, 0
    for a, b in zip(angles, angles[1:]):
        d = (b > a) - (b < a)
        if d and prev_d and d != prev_d:
            reversals += 1
        if d:
            prev_d = d
    settle = next((t for t, a in held if all(abs(x - final_goal) <= 0.5 for _, x in held if x is not None and _ >= t)), None)
    end = angles[-1]
    print(f"{name:34s} goal {final_goal:6.1f}  end {end:6.1f}  overshoot {overshoot:4.1f} deg  reversals {reversals:2d}  "
          f"settled {('%.2f s' % (settle - last_click)) if settle is not None else 'never'}")
    return {"end": end, "goal": final_goal, "overshoot": overshoot, "reversals": reversals,
            "settle": None if settle is None else settle - last_click}


SCENARIOS = [
    ("click far right (pan 0.8)", "pan", [(0.0, 0.8)]),
    ("click a little (pan 0.15)", "pan", [(0.0, 0.15)]),
    ("click, then click back", "pan", [(0.0, 0.7), (0.6, -0.2)]),
    ("three quick clicks", "pan", [(0.0, 0.5), (0.3, -0.4), (0.7, 0.3)]),
    ("tilt: click down (-0.8)", "tilt", [(0.0, -0.8)]),
    ("tilt: click up then down", "tilt", [(0.0, 0.6), (0.8, -0.5)]),
]


def main(argv):
    global DIRECT
    DIRECT = "--glide" not in argv
    seed = int(argv[argv.index("--seed") + 1]) if "--seed" in argv else 1
    cfg = json.loads(argv[argv.index("--config") + 1]) if "--config" in argv else None
    out = [run(n, ax, c, cfg, seed) for n, ax, c in SCENARIOS]
    return out


if __name__ == "__main__":
    main(sys.argv[1:])
