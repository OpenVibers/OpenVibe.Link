import base64
import io
import json
import os
import subprocess
import sys
import tempfile
import threading
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
PLUGIN_DIR = os.path.dirname(HERE)
SDK_DIR = os.path.join(os.path.dirname(PLUGIN_DIR), "sdk")
sys.path.insert(0, PLUGIN_DIR)
sys.path.insert(0, SDK_DIR)

from openvibe_adeept_adr036 import (ADR036, adc_to_volts, ads7830_command, DEFAULT_CONFIG, mix_mecanum,  # noqa: E402
                                    note_to_hz, servo_angle, servo_value, ws2812_encode)
from openvibe_adeept_adr036 import hardware, speaker  # noqa: E402
from openvibe_plugin import Fault, Runtime  # noqa: E402

FORWARD = {"front_left": 1, "rear_left": 1, "rear_right": 1, "front_right": 1}


class Clock:
    t = 10.0

    def __call__(self):
        return self.t


class Base(unittest.TestCase):
    config = {"backend": "fake"}
    fail = ()

    def setUp(self):
        self.out = io.StringIO()
        self.clock = Clock()
        self.p = ADR036()
        self.p.log = lambda *a: None
        fail = set(self.fail)

        def factory(backend):
            hw = hardware.make_hardware(backend)
            hw.fail = fail
            return hw
        self.p.hardware_factory = factory
        self.p.which = lambda name: None  # no ffmpeg unless a test says so: no speaker
        self.prepare()
        self.rt = Runtime(self.p, infile=io.StringIO(""), outfile=self.out, clock=self.clock)
        self.send({"op": "hello", "config": self.config})
        self.hw = self.p.hw

    def prepare(self):
        pass

    def tearDown(self):
        if self.p.speaker is not None:
            self.p.speaker.close()

    def send(self, m):
        self.rt.feed_line(json.dumps(m))

    def msgs(self):
        return [json.loads(line) for line in self.out.getvalue().splitlines()]

    def last(self):
        return self.msgs()[-1]

    def cmd(self, kind, value, id="c", deadline_ms=300):
        self.send({"op": "command", "id": id, "kind": kind, "value": value, "deadline_ms": deadline_ms})
        return self.last()

    def advance(self, dt, heartbeat=True):
        self.clock.t += dt
        if heartbeat:
            self.send({"op": "heartbeat", "t": 1})
        self.rt.tick()

    def speeds(self):
        """Wheel speeds in the kit's sense (+ = forward): throttle * direction(-1)."""
        return {k: -v for k, v in self.hw.throttles().items()}

    def assertStopped(self):
        self.assertEqual(self.hw.throttles(), {"front_left": 0, "rear_left": 0, "rear_right": 0, "front_right": 0})


class WiringTest(Base):
    def test_ready(self):
        self.assertEqual(self.last(), {"op": "ready"})

    def test_pca9685_and_motor_channels(self):
        self.assertEqual(self.hw.pwm["address"], 0x5F)
        self.assertEqual(self.hw.writes[0], {"dev": "pwm", "address": 0x5F, "frequency": 50})
        ch = {name: m.channels for name, m in self.hw.motors.items()}
        self.assertEqual(ch, {"front_left": (15, 14),  # M1
                              "rear_left": (12, 13),  # M2
                              "rear_right": (11, 10),  # M3
                              "front_right": (8, 9)})  # M4
        self.assertStopped()

    def test_servos(self):
        for name, channel in (("pan", 0), ("tilt", 1)):
            s = self.hw.servos[name]
            self.assertEqual((s.channel, s.min_pulse, s.max_pulse, s.actuation_range), (channel, 500, 2400, 180))
            self.assertEqual(s.angle, 90)  # centred at setup

    def test_sensors_buzzer_spi(self):
        d = self.hw.distance
        self.assertEqual((d.echo, d.trigger, d.max_distance), (24, 23, 2.0))
        self.assertEqual(self.hw.inputs_opened, [22, 27, 17])
        self.assertEqual(self.hw.buzzer_dev.pin, 18)
        s = self.hw.spi_dev
        self.assertEqual((s.bus, s.device, s.mode), (0, 0, 0))
        self.assertEqual(self.hw.adc_dev.address, 0x48)
        self.assertEqual(self.hw.adc_dev.bus, 1)
        self.assertEqual(ads7830_command(0), 0x84)
        self.advance(0.1)
        self.assertEqual(self.hw.adc_reads[-1], (0x48, 0x84))

    def test_describe(self):
        d = self.msgs()[0]
        self.assertEqual(d["op"], "describe")
        self.assertEqual(d["driver"], "adeept_adr036")
        self.assertEqual(d["motion_kinds"], ["drive"])
        caps = d["capabilities"]
        self.assertEqual(caps["drive"]["type"], "differential")
        self.assertEqual(caps["sensors"], ["distance_cm", "line"])
        self.assertEqual(caps["lights"]["count"], 8)
        self.assertEqual(caps["camera"]["h264_command"][:3], ["rpicam-vid", "-t", "0"])
        self.assertIn("640", caps["camera"]["h264_command"])
        self.assertFalse(caps["camera"]["jpeg"])

    def test_the_camera_runs_at_30_with_a_set_bitrate_and_keyframes(self):
        argv = self.p.describe({"backend": "fake"})["camera"]["h264_command"]
        opt = lambda name: argv[argv.index(name) + 1]  # noqa: E731
        self.assertEqual((opt("--framerate"), opt("--bitrate"), opt("--intra")), ("30", "2500000", "60"))
        self.assertEqual(argv[-2:], ["-o", "-"])
        own = self.p.describe({"camera": {"framerate": 25, "bitrate": 0, "intra_s": 0}})["camera"]["h264_command"]
        self.assertEqual(own[own.index("--framerate") + 1], "25")
        self.assertNotIn("--bitrate", own)
        self.assertNotIn("--intra", own)


class DifferentialTest(Base):
    def test_forward_is_negative_throttle(self):
        self.assertEqual(self.cmd("drive", {"throttle": 0.5, "steer": 0})["op"], "ack")
        for name, t in self.hw.throttles().items():
            self.assertLess(t, 0, name)
            self.assertAlmostEqual(t, -0.5)
        # The PCA9685's frequency is set once, at setup: re-setting it before each motor update (the kit's habit) put the
        # chip to sleep and the camera servos twitched whenever someone steered (2026-12-01).
        self.assertEqual([w for w in self.hw.writes if w.get("dev") == "pwm"], [{"dev": "pwm", "address": 0x5F, "frequency": 50}])

    def test_rotate_left_matches_kit(self):
        # Kit 'rotate-left': M1, M2 backward; M3, M4 forward.
        self.cmd("drive", {"throttle": 0, "steer": -1})
        self.assertEqual(self.speeds(), {"front_left": -1, "rear_left": -1, "rear_right": 1, "front_right": 1})

    def test_steer_right_normalised(self):
        self.cmd("drive", {"throttle": 1, "steer": 1})
        self.assertEqual(self.speeds(), {"front_left": 1, "rear_left": 1, "rear_right": 0, "front_right": 0})

    def test_bad_value_and_clamp(self):
        self.assertEqual(self.cmd("drive", {"throttle": "fast"})["fault_code"], "bad_value")
        self.cmd("drive", {"throttle": 5})
        self.assertEqual(self.speeds(), FORWARD)

    def test_unsupported(self):
        for kind, value in (("say", {"text": "hi"}), ("display", {"text": "hi"}),
                            ("actuator", {"name": "lift", "value": 1})):
            self.assertEqual(self.cmd(kind, value)["fault_code"], "unsupported", kind)


class MaxThrottleTest(Base):
    config = {"backend": "fake", "max_throttle": 0.5}

    def test_scaled(self):
        self.cmd("drive", {"throttle": 1})
        self.assertEqual(set(self.speeds().values()), {0.5})


class MecanumTest(Base):
    config = {"backend": "fake", "wheels": "mecanum"}

    def test_kit_cases(self):
        # (value, kit M1 front_left, M2 rear_left, M3 rear_right, M4 front_right) from Server_MecanumWheels/Move.py.
        cases = [
            ({"x": 1}, (1, 1, 1, 1)),  # forward
            ({"y": 1}, (-1, 1, -1, 1)),  # strafe left: M1 back, M2 fwd, M3 back, M4 fwd
            ({"y": -1}, (1, -1, 1, -1)),  # strafe right
            ({"x": 1, "y": 1}, (0, 1, 0, 1)),  # forward-left: M1 0, M2 fwd, M3 0, M4 fwd
            ({"x": 1, "y": -1}, (1, 0, 1, 0)),  # forward-right
            ({"rotation": 1}, (-1, -1, 1, 1)),  # rotate-left: M1, M2 back, M3, M4 fwd
        ]
        for value, want in cases:
            self.assertEqual(self.cmd("drive", value)["op"], "ack")
            got = self.speeds()
            self.assertEqual((got["front_left"], got["rear_left"], got["rear_right"], got["front_right"]),
                             want, value)
        self.assertEqual(self.msgs()[0]["capabilities"]["drive"]["type"], "mecanum")

    def test_pure_mix_normalised(self):
        w = mix_mecanum(1, 1, 1)
        self.assertEqual(max(abs(x) for x in w.values()), 1.0)

    def test_throttle_steer_on_mecanum(self):
        self.cmd("drive", {"throttle": 0, "steer": -1})  # left turn == counter-clockwise rotation
        self.assertEqual(self.speeds(), {"front_left": -1, "rear_left": -1, "rear_right": 1, "front_right": 1})


class SmoothDriveTest(Base):
    """accel/decel ramps, motor_min and turn_curve (2026-12-01: driving should feel smoother)."""
    config = {"backend": "fake", "wheels": "mecanum", "accel_per_s": 4.0, "decel_per_s": 8.0, "motor_min": 0.25, "turn_curve": 2.0,
              "front_guard": {"enabled": False}}

    def test_start_ramps_up(self):
        self.cmd("drive", {"x": 1}, deadline_ms=2000)
        first = self.speeds()["front_left"]
        self.assertGreater(first, 0)
        self.assertLess(first, 0.4)  # one 20 ms step: 0.08 of speed, starting at motor_min
        for _ in range(15):
            self.advance(0.02)
        self.assertEqual(self.speeds(), FORWARD)  # full in a quarter second

    def test_motor_min_moves_a_gentle_push(self):
        p = self.p
        self.assertAlmostEqual(p._power(0.1), 0.25 + 0.75 * 0.1)
        self.assertEqual(p._power(0.0), 0.0)
        self.assertAlmostEqual(p._power(-1.0), -1.0)

    def test_turn_curve(self):
        self.assertAlmostEqual(self.p._curve(0.5), 0.25)
        self.assertAlmostEqual(self.p._curve(-1.0), -1.0)

    def test_reversal_slows_through_zero(self):
        self.cmd("drive", {"x": 1}, deadline_ms=2000)
        for _ in range(20):
            self.advance(0.02)
        self.cmd("drive", {"x": -1}, deadline_ms=2000)
        seen = []
        for _ in range(30):
            self.advance(0.02)
            seen.append(self.p.wheel_at["front_left"])
        self.assertTrue(any(abs(s) < 0.2 for s in seen), "passes near zero")
        self.assertAlmostEqual(seen[-1], -1.0)

    def test_stop_is_at_once(self):
        self.cmd("drive", {"x": 1}, deadline_ms=2000)
        for _ in range(20):
            self.advance(0.02)
        self.send({"op": "stop"})
        self.assertStopped()
        for _ in range(5):
            self.advance(0.02)
        self.assertStopped()

    def test_deadline_stop_is_at_once(self):
        self.cmd("drive", {"x": 1}, deadline_ms=100)
        for _ in range(4):
            self.advance(0.02)
        self.advance(0.2)
        self.assertStopped()


class StrafeReversedTest(Base):
    """Wheels on the wrong corners: strafe_reversed flips sliding only; forward and turning are as before."""
    config = {"backend": "fake", "wheels": "mecanum", "strafe_reversed": True}

    def test_slide_flips_only(self):
        self.cmd("drive", {"y": 1})
        self.assertEqual(self.speeds(), {"front_left": 1, "rear_left": -1, "rear_right": 1, "front_right": -1})  # was the kit's strafe right
        self.cmd("drive", {"x": 1})
        self.assertEqual(self.speeds(), FORWARD)
        self.cmd("drive", {"rotation": 1})
        self.assertEqual(self.speeds(), {"front_left": -1, "rear_left": -1, "rear_right": 1, "front_right": 1})


class GlideTest(Base):
    """The head goes to a far target on a smooth path: never over servo_speed_dps (60), its speed never changing faster
    than servo_accel_dps2 (600), easing in at the end, never a jump (the owner, 2026-12-01 and 2026-12-03)."""
    config = {"backend": "fake", "servo_release_s": 0}  # the pulse stays on: these watch the path

    def test_far_target_glides(self):
        self.assertEqual(self.cmd("actuator", {"name": "pan", "value": 1})["op"], "ack")
        first = self.hw.servos["pan"].angle
        self.assertGreater(first, 90)
        self.assertLessEqual(first - 90, 600 * 0.02 * 0.02 + 1e-9)  # it starts gently, not at full speed
        for _ in range(25):  # half a second of 20 ms loops
            self.advance(0.02)
        self.assertGreater(self.hw.servos["pan"].angle, 110)
        self.assertLess(self.hw.servos["pan"].angle, 90 + 60 * 0.52)
        for _ in range(100):
            self.advance(0.02)
        self.assertEqual(self.hw.servos["pan"].angle, 170)  # arrives and stays

    def test_every_step_is_small_and_the_speed_changes_gently(self):
        self.cmd("ptz", {"pan": -1, "tilt": 1})
        before = {name: self.hw.servos[name].angle for name in ("pan", "tilt")}
        step = {name: before[name] - 90.0 for name in ("pan", "tilt")}  # the command's own first step
        for _ in range(200):
            self.advance(0.02)
            for name in ("pan", "tilt"):
                now = self.hw.servos[name].angle
                moved = now - before[name]
                self.assertLessEqual(abs(moved), 60 * 0.02 + 1e-9)
                # The last step onto the target may stop it (SERVO_SNAP_*); every other change of speed is gentle.
                if now not in (10, 150):
                    self.assertLessEqual(abs(moved - step[name]), 600 * 0.02 * 0.02 + 1e-9)
                step[name] = moved
                before[name] = now
        self.assertEqual((self.hw.servos["pan"].angle, self.hw.servos["tilt"].angle), (10, 150))

    def test_it_never_passes_the_target(self):
        self.cmd("actuator", {"name": "pan", "value": 0.3})  # 90 -> 114
        seen = []
        for _ in range(150):
            self.advance(0.02)
            seen.append(self.hw.servos["pan"].angle)
        self.assertEqual(seen, sorted(seen))
        self.assertEqual(max(seen), 90 + 80 * 0.3)

    def test_a_late_loop_moves_at_most_a_tenth_of_a_second(self):
        self.cmd("actuator", {"name": "tilt", "value": 1})
        start = self.hw.servos["tilt"].angle
        self.advance(2.0)
        moved = self.hw.servos["tilt"].angle - start
        self.assertGreater(moved, 0)
        self.assertLessEqual(moved, 60 * 0.1 + 1e-9)

    def test_stop_holds_where_it_is(self):
        self.cmd("actuator", {"name": "pan", "value": 1})
        for _ in range(10):
            self.advance(0.02)
        here = self.hw.servos["pan"].angle
        self.send({"op": "stop"})
        for _ in range(50):
            self.advance(0.02)
        self.assertEqual(self.hw.servos["pan"].angle, here)

    def test_telemetry_says_where_the_head_is_going(self):
        self.advance(0.6)
        self.assertEqual(self.last()["sensors"]["look"], {"pan": 0.0, "tilt": 0.0})
        self.cmd("ptz", {"pan": 0.5, "tilt": -1})
        self.advance(0.6)
        self.assertEqual(self.last()["sensors"]["look"], {"pan": 0.5, "tilt": -1.0})  # the target, not the glide
        self.send({"op": "stop"})
        self.advance(0.6)
        held = self.last()["sensors"]["look"]
        self.assertLess(held["pan"], 0.5)  # stopped on the way: where it holds
        self.assertEqual(held, {"pan": servo_value(self.hw.servos["pan"].angle, DEFAULT_CONFIG["servos"]["pan"]),
                                "tilt": servo_value(self.hw.servos["tilt"].angle, DEFAULT_CONFIG["servos"]["tilt"])})

    def test_steering_never_resets_the_pwm_chip(self):
        writes = len([w for w in self.hw.writes if w.get("dev") == "pwm"])
        for _ in range(5):
            self.cmd("drive", {"throttle": 0.5, "steer": 0.2})
        self.assertEqual(len([w for w in self.hw.writes if w.get("dev") == "pwm"]), writes)


def follow_the_pad(test, seconds=1.6):
    """The panel's look pad dragged steadily right: a new pan spot every 80 ms, each 0.045 of the pad further (its
    LOOK_SEND_MS and LOOK_MAX_STEP), the loop every 20 ms. The pan servo's step at each loop, once it is under way."""
    steps, value, before = [], 0.0, test.hw.servos["pan"].angle
    for i in range(int(seconds / 0.02)):
        if i % 4 == 0:
            value = min(1.0, value + 0.045)
            test.cmd("actuator", {"name": "pan", "value": round(value, 3)})
        test.advance(0.02)
        now = test.hw.servos["pan"].angle
        if i >= 20:  # after the first 0.4 s
            steps.append(now - before)
        before = now
    return steps


class SmoothFollowTest(Base):
    """A drag on the look pad moves the head in one smooth motion, not a stop at every spot the pad sends (the owner,
    2026-12-03: "movements still jaggedy with the camera tilt/pan")."""
    config = {"backend": "fake", "servo_release_s": 0}

    def test_a_stream_of_spots_moves_without_stopping(self):
        steps = follow_the_pad(self)
        self.assertGreater(min(steps), 0)  # never stands still while the finger moves
        self.assertLess(max(steps) / min(steps), 1.5)  # and its speed hardly varies


def bunched_drag(test, seconds=1.6):
    """The same drag as follow_the_pad, delivered the way Wi-Fi often does: nothing, then three spots at once, every
    240 ms. The pan servo's step at each loop once it is under way, and its angle after the drag has settled."""
    steps, value, before, pending = [], 0.0, test.hw.servos["pan"].angle, []
    for i in range(int(seconds / 0.02)):
        if i % 4 == 0:
            value = min(1.0, value + 0.045)
            pending.append(round(value, 3))
        if i % 12 == 11:
            for v in pending:
                test.cmd("actuator", {"name": "pan", "value": v})
            pending = []
        test.advance(0.02)
        now = test.hw.servos["pan"].angle
        if i >= 30:
            steps.append(now - before)
        before = now
    for v in pending:
        test.cmd("actuator", {"name": "pan", "value": v})
    return steps, value


def unevenness(steps):
    """How much the head's speed varies: the spread of its steps over their mean."""
    mean = sum(steps) / len(steps)
    return (sum((x - mean) ** 2 for x in steps) / len(steps)) ** 0.5 / mean


class LookStreamTest(Base):
    """A drag's spots are played back at the pace they arrive, so spots that come bunched move the head as evenly as
    spots that come steadily (the owner, 2026-12-03: "improve camera movement more")."""
    config = {"backend": "fake", "servo_release_s": 0}

    def test_bunched_spots_move_the_head_evenly(self):
        steps, _ = bunched_drag(self)
        self.assertGreater(min(steps), 0)  # it never stands still in a gap
        self.assertLess(unevenness(steps), 0.25)

    def test_it_is_more_even_than_taking_each_spot_as_it_comes(self):
        steps, _ = bunched_drag(self)
        other = type("Other", (Base,), {"config": dict(self.config, servo_stream_s=0), "runTest": lambda s: None})()
        other.setUp()
        before, _ = bunched_drag(other)
        self.assertLess(unevenness(steps), unevenness(before) * 0.8)

    def test_it_ends_on_the_last_spot_and_never_passes_it(self):
        _, value = bunched_drag(self)
        goal = servo_angle(value, DEFAULT_CONFIG["servos"]["pan"])
        most = 0.0
        for _ in range(150):
            self.advance(0.02)
            most = max(most, self.hw.servos["pan"].angle)
        self.assertAlmostEqual(self.hw.servos["pan"].angle, goal)
        self.assertLessEqual(most, goal + 1e-9)

    def test_a_spot_on_its_own_is_the_target_at_once(self):
        self.cmd("actuator", {"name": "pan", "value": 0.5})
        self.assertEqual(self.p.servo_target["pan"], servo_angle(0.5, DEFAULT_CONFIG["servos"]["pan"]))
        self.assertFalse(self.p.look_stream["pan"]["points"])

    def test_the_pads_are_told_the_last_spot(self):
        _, value = bunched_drag(self, seconds=0.8)
        self.assertAlmostEqual(value, 0.45)
        spec = DEFAULT_CONFIG["servos"]["pan"]
        self.assertTrue(self.p.look_stream["pan"]["points"])  # still on its way there
        self.assertEqual(servo_value(self.p._look_goal("pan", spec), spec), round(0.045 * 10, 3))
        self.advance(1.0)
        self.assertEqual(self.last()["sensors"]["look"]["pan"], round(0.045 * 10, 3))

    def test_stop_drops_the_spots_still_to_come(self):
        bunched_drag(self, seconds=0.5)
        self.send({"op": "stop"})
        here = self.hw.servos["pan"].angle
        for _ in range(50):
            self.advance(0.02)
        self.assertEqual(self.hw.servos["pan"].angle, here)


class FixedSpeedGlideTest(Base):
    """servo_smooth_hz 0 is the old fixed-speed glide: it arrives at each spot and waits for the next (what was jaggedy)."""
    config = {"backend": "fake", "servo_release_s": 0, "servo_smooth_hz": 0}

    def test_it_stops_at_every_spot(self):
        steps = follow_the_pad(self)
        self.assertEqual(min(steps), 0)


class RestTest(Base):
    """A servo still for servo_release_s (1 s) has its pulse turned off, so it stops hunting and squeaking (the owner,
    2026-12-03: "the motors squeak alot even when idle"); the next move turns it on where it stopped."""

    def test_the_pulse_rests_after_a_second_still(self):
        for _ in range(45):
            self.advance(0.02)
        self.assertEqual((self.hw.servos["pan"].angle, self.hw.servos["tilt"].angle), (90, 90))  # 0.9 s: still on
        for _ in range(10):
            self.advance(0.02)
        # the pan rests; the tilt holds the camera's weight (2026-12-06: released, the head sank and snapped back)
        self.assertEqual((self.hw.servos["pan"].angle, self.hw.servos["tilt"].angle), (None, 90))

    def test_a_move_turns_it_on_where_it_stopped(self):
        for _ in range(60):
            self.advance(0.02)
        self.assertIsNone(self.hw.servos["pan"].angle)
        self.cmd("actuator", {"name": "pan", "value": 0.5})
        first = self.hw.servos["pan"].angle
        self.assertIsNotNone(first)
        self.assertLessEqual(abs(first - 90), 60 * 0.02)  # from where it was, no jump
        self.assertEqual(self.hw.servos["tilt"].angle, 90)  # the tilt holds where it is
        for _ in range(40):
            self.advance(0.02)
        self.assertIsNotNone(self.hw.servos["pan"].angle)  # moving: on

    def test_the_same_spot_again_does_not_wake_it(self):
        for _ in range(60):
            self.advance(0.02)
        self.cmd("actuator", {"name": "pan", "value": 0})
        self.advance(0.02)
        self.assertIsNone(self.hw.servos["pan"].angle)

    def test_telemetry_still_says_where_it_points(self):
        self.cmd("ptz", {"pan": 0.5, "tilt": 0})
        for _ in range(150):
            self.advance(0.02)
        self.assertIsNone(self.hw.servos["pan"].angle)
        self.advance(0.6)
        self.assertEqual(self.last()["sensors"]["look"]["pan"], 0.5)


class TiltReleaseTest(Base):
    """A servo's own release_s overrides servo_release_s: a tilt set to rest does rest, a pan set to hold does hold."""
    config = {"backend": "fake", "servos": {"tilt": {"release_s": 1.0}, "pan": {"release_s": 0}}}

    def test_each_servo_its_own(self):
        for _ in range(60):
            self.advance(0.02)
        self.assertEqual((self.hw.servos["pan"].angle, self.hw.servos["tilt"].angle), (90, None))


class HoldPulseTest(Base):
    """servo_release_s 0 keeps the pulse on (a head whose gears do not hold it)."""
    config = {"backend": "fake", "servo_release_s": 0}

    def test_never_rests(self):
        for _ in range(200):
            self.advance(0.02)
        self.assertEqual((self.hw.servos["pan"].angle, self.hw.servos["tilt"].angle), (90, 90))


class FrontGuardTest(Base):
    """The front guard (the owner, 2026-11-30): a wall ahead slows, then stops, forward motion; nothing else."""
    config = {"backend": "fake", "wheels": "mecanum", "servo_speed_dps": 0}  # the head where it is told, at once

    def fwd(self):
        return self.speeds()["front_left"]

    def test_far_wall_full_speed(self):
        self.hw.distance_m = 2.0
        self.cmd("drive", {"x": 1})
        self.assertEqual(self.speeds(), FORWARD)

    def test_close_wall_stops_forward_only(self):
        self.hw.distance_m = 0.10
        self.cmd("drive", {"x": 1})
        self.assertStopped()
        self.cmd("drive", {"x": -1})
        self.assertEqual(self.fwd(), -1, "backing away is never limited")
        self.cmd("drive", {"rotation": 1})
        self.assertEqual(self.speeds(), {"front_left": -1, "rear_left": -1, "rear_right": 1, "front_right": 1}, "turning is not")
        self.cmd("drive", {"y": -1})
        self.assertEqual(self.speeds(), {"front_left": 1, "rear_left": -1, "rear_right": 1, "front_right": -1}, "sliding is not")

    def test_slows_between(self):
        self.hw.distance_m = 0.21  # half way from 12 to 30 cm: 0.3 + 0.7 * 0.5
        self.cmd("drive", {"x": 1})
        self.assertAlmostEqual(self.fwd(), 0.65, places=2)

    def test_head_turned_away_leaves_it_alone(self):
        self.hw.distance_m = 0.10
        self.cmd("actuator", {"name": "pan", "value": 1})
        self.cmd("drive", {"x": 1})
        self.assertEqual(self.speeds(), FORWARD)
        self.cmd("actuator", {"name": "pan", "value": 0})
        self.cmd("drive", {"x": 1})
        self.assertStopped()


    def test_no_echo_yet_is_no_wall(self):
        """A sensor that has heard nothing (facing open space) neither stops a forward drive nor reports 0 cm."""
        self.hw.distance_m = None
        self.cmd("drive", {"x": 1})
        self.assertEqual(self.speeds(), FORWARD)
        self.advance(0.6)
        t = self.last()
        self.assertNotIn("distance_cm", t.get("sensors", {}))
        self.assertEqual(t["faults"], [], "no echo yet is not a fault")


class NeverWaitingDistanceTest(unittest.TestCase):
    """The real sensor never blocks the plugin (12-03: a robot facing open space at start-up froze every command)."""

    def test_partial_and_none_before_the_first_echo(self):
        import sys
        import types
        made = {}

        class _Queue:
            def __init__(self):
                self.queue = []

        class _Sensor:
            def __init__(self, **kw):
                made.update(kw)
                self._queue = _Queue()

            @property
            def distance(self):
                return 0.42

            def close(self):
                made["closed"] = True

        fake = types.ModuleType("gpiozero")
        fake.DistanceSensor = _Sensor
        had = sys.modules.get("gpiozero")
        sys.modules["gpiozero"] = fake
        try:
            hw = hardware.RealHardware.__new__(hardware.RealHardware)
            hw._closables = []
            d = hw.distance_sensor(echo=24, trigger=23, max_distance=2.0)
        finally:
            if had is None:
                del sys.modules["gpiozero"]
            else:
                sys.modules["gpiozero"] = had
        self.assertIs(made["partial"], True, "the readings so far count: it never waits for a full set")
        self.assertIsNone(d.distance, "no echo yet: unknown, never 0 m")
        d._sensor._queue.queue.append(0.42)
        self.assertEqual(d.distance, 0.42)
        hw._closables[0]()
        self.assertTrue(made["closed"])


class FrontGuardOffTest(Base):
    config = {"backend": "fake", "wheels": "mecanum", "front_guard": {"enabled": False}}

    def test_off(self):
        self.hw.distance_m = 0.05
        self.cmd("drive", {"x": 1})
        self.assertEqual(self.speeds(), FORWARD)


class SafetyTest(Base):
    def test_deadline_stop(self):
        self.cmd("drive", {"throttle": 1}, deadline_ms=300)
        self.assertEqual(self.speeds(), FORWARD)
        self.advance(0.29)
        self.assertEqual(self.speeds(), FORWARD)
        self.advance(0.02)
        self.assertStopped()
        self.assertIn("deadline", self.rt.stop_reasons)

    def test_heartbeat_loss(self):
        self.cmd("drive", {"throttle": 1}, deadline_ms=5000)
        self.advance(1.05, heartbeat=False)
        self.assertStopped()
        self.assertTrue(any(m.get("name") == "heartbeat_lost" for m in self.msgs()))
        self.assertEqual(self.cmd("drive", {"throttle": 1})["fault_code"], "no_heartbeat")
        self.assertStopped()

    def test_estop_until_resume(self):
        self.cmd("drive", {"throttle": 1}, deadline_ms=5000)
        self.send({"op": "estop"})
        self.assertStopped()
        self.assertEqual(self.cmd("drive", {"throttle": 1})["fault_code"], "estopped")
        self.assertEqual(self.cmd("actuator", {"name": "buzzer", "value": {"hz": 440}})["fault_code"], "estopped")
        self.assertStopped()
        self.send({"op": "resume"})
        self.assertEqual(self.cmd("drive", {"throttle": 1})["op"], "ack")
        self.assertEqual(self.speeds(), FORWARD)

    def test_halt_and_stop_kill_buzzer(self):
        self.cmd("drive", {"throttle": 1}, deadline_ms=5000)
        self.cmd("actuator", {"name": "buzzer", "value": {"note": "A4"}})
        self.assertEqual(self.hw.last("buzzer")["hz"], 440.0)
        self.assertEqual(self.cmd("halt", {}), {"op": "ack", "id": "c"})
        self.assertStopped()
        self.assertIsNone(self.hw.last("buzzer")["hz"])

    def test_deadline_keeps_buzzer(self):
        self.cmd("actuator", {"name": "buzzer", "value": {"hz": 523.25}})
        self.cmd("drive", {"throttle": 1})
        self.advance(0.4)
        self.assertStopped()
        self.assertEqual(self.hw.last("buzzer")["hz"], 523.25)

    def test_buzzer_max_duration(self):
        self.cmd("actuator", {"name": "buzzer", "value": {"hz": 440}})
        self.advance(1.9)
        self.assertEqual(self.hw.last("buzzer")["hz"], 440)
        self.advance(0.15)
        self.assertIsNone(self.hw.last("buzzer")["hz"])

    def test_buzzer_values(self):
        self.cmd("actuator", {"name": "buzzer", "value": {"hz": 440}})
        self.cmd("actuator", {"name": "buzzer", "value": None})
        self.assertIsNone(self.hw.last("buzzer")["hz"])
        self.assertEqual(self.cmd("actuator", {"name": "buzzer", "value": {"hz": 5000}})["fault_code"], "bad_value")
        self.assertEqual(self.cmd("actuator", {"name": "buzzer", "value": {"note": "H2"}})["fault_code"],
                         "bad_value")
        self.assertAlmostEqual(note_to_hz("C5"), 523.25, places=2)
        self.assertAlmostEqual(note_to_hz("Bb4"), note_to_hz("A#4"))

    def test_stop_before_setup_and_idempotent(self):
        p = ADR036()
        p.stop()
        p.stop()
        p.close()
        self.p.stop()
        self.p.stop()
        self.assertStopped()


class ServoTest(Base):
    config = {"backend": "fake", "servo_speed_dps": 0}  # at once: these check where a value points the head

    def test_mapping(self):
        pan, tilt = DEFAULT_CONFIG["servos"]["pan"], DEFAULT_CONFIG["servos"]["tilt"]
        self.assertEqual(servo_angle(0, pan), 90)
        self.assertEqual(servo_angle(1, pan), 170)
        self.assertEqual(servo_angle(-1, pan), 10)
        self.assertEqual(servo_angle(5, pan), 170)
        self.assertEqual(servo_angle(-5, tilt), 30)
        self.assertEqual(servo_angle(0.5, tilt), 120)
        self.assertRaises(Fault, servo_angle, "up", pan)

    def test_ptz_and_actuator(self):
        self.assertEqual(self.cmd("ptz", {"pan": 1, "tilt": -1})["op"], "ack")
        self.assertEqual((self.hw.servos["pan"].angle, self.hw.servos["tilt"].angle), (170, 30))
        self.cmd("actuator", {"name": "pan", "value": -1})
        self.assertEqual(self.hw.servos["pan"].angle, 10)
        self.cmd("actuator", {"name": "tilt", "value": 0})
        self.assertEqual(self.hw.servos["tilt"].angle, 90)
        self.assertEqual(self.cmd("ptz", {})["fault_code"], "bad_value")

    def test_servos_hold_on_stop(self):
        self.cmd("ptz", {"pan": 1})
        self.send({"op": "stop"})
        self.assertEqual(self.hw.servos["pan"].angle, 170)


class BatteryTest(Base):
    def test_conversion(self):
        b = DEFAULT_CONFIG["battery"]
        self.assertAlmostEqual(adc_to_volts(200, b), 200 / 255 * 5.2 / 0.25)
        self.assertAlmostEqual(adc_to_volts(255, b), 20.8)
        self.hw.adc_values[0x84] = 91  # 91/255*5.2*4 = 7.42 V
        self.advance(0.1)
        t = self.last()
        self.assertEqual(t["op"], "telemetry")
        self.assertEqual(t["battery"], {"volts": 7.42, "percent": 59, "low": False})

    def test_low_battery_once_with_median(self):
        self.hw.adc_values[0x84] = 91
        self.advance(0.1)
        self.hw.adc_values[0x84] = 70  # 5.71 V
        for _ in range(8):
            self.advance(0.5)
        events = [m for m in self.msgs() if m.get("op") == "event" and m["name"] == "low_battery"]
        self.assertEqual(len(events), 1)
        self.assertEqual(events[0]["volts"], 5.71)
        tel = [m for m in self.msgs() if m.get("op") == "telemetry"]
        self.assertEqual(tel[1]["battery"]["volts"], 6.57)  # median of 7.42 and 5.71: one bad reading is smoothed
        self.assertEqual(tel[-1]["battery"]["percent"], 0)

    def test_sensors_telemetry(self):
        self.hw.distance_m = 0.345
        self.hw.inputs[27] = 1
        self.advance(0.1)
        t = self.last()
        self.assertEqual(t["sensors"], {"distance_cm": 34.5, "line": {"left": False, "middle": True, "right": False},
                                        "look": {"pan": 0.0, "tilt": 0.0}})
        self.assertEqual(t["faults"], [])


class SensorFailureTest(Base):
    fail = ("distance", "adc", "spi")

    def test_drive_still_works(self):
        self.assertEqual(self.msgs()[1], {"op": "ready"})
        self.assertEqual(self.cmd("drive", {"throttle": 1})["op"], "ack")
        self.assertEqual(self.speeds(), FORWARD)
        self.assertEqual(self.cmd("actuator", {"name": "lights", "value": {"r": 1}})["fault_code"], "hardware")
        self.advance(0.1)
        t = self.last()
        self.assertEqual([f["component"] for f in t["faults"]], ["battery", "lights", "ultrasonic"])
        self.assertIn("line", t["sensors"])


class PcaFailureTest(Base):
    fail = ("pwm",)

    def test_fault(self):
        m = self.last()
        self.assertEqual((m["op"], m["fault_code"]), ("fault", "hardware"))
        self.assertIn("0x5f", m["message"])
        self.assertEqual(self.cmd("drive", {"throttle": 1})["fault_code"], "not_ready")


class LightsTest(Base):
    def test_encoding(self):
        # Pure red: GRB order -> G=0x00, R=0xFF, B=0x00; bit 1 = 0xF8, bit 0 = 0x80, MSB first.
        self.assertEqual(ws2812_encode([(255, 0, 0)]), [0x80] * 8 + [0xF8] * 8 + [0x80] * 8)
        # 0xA5 in green: 1010 0101.
        self.assertEqual(ws2812_encode([(0, 0xA5, 0)])[:8], [0xF8, 0x80, 0xF8, 0x80, 0x80, 0xF8, 0x80, 0xF8])

    def test_command(self):
        self.assertEqual(self.hw.last("spi")["data"], [0x80] * 8 * 24)  # all off at setup
        self.cmd("actuator", {"name": "lights", "value": {"r": 0, "g": 0, "b": 255, "index": 2}})
        w = self.hw.last("spi")
        self.assertEqual(w["speed_hz"], 6400000)
        self.assertEqual(len(w["data"]), 8 * 24)
        self.assertEqual(w["data"][2 * 24:3 * 24], [0x80] * 16 + [0xF8] * 8)
        self.assertEqual(w["data"][:24], [0x80] * 24)
        self.assertEqual(self.cmd("actuator", {"name": "lights", "value": {"r": 1, "index": 8}})["fault_code"],
                         "bad_value")


class ProbeTest(unittest.TestCase):
    def test_probe_touches_no_hardware(self):
        p = ADR036()
        p.log = lambda *a: None

        def boom(backend):
            raise AssertionError("hardware opened in probe mode")
        p.hardware_factory = boom
        out = io.StringIO()
        rt = Runtime(p, infile=io.StringIO(""), outfile=out, clock=Clock())
        rt.feed_line(json.dumps({"op": "hello", "probe": True, "config": {"backend": "real", "wheels": "mecanum"}}))
        msgs = [json.loads(line) for line in out.getvalue().splitlines()]
        self.assertEqual([m["op"] for m in msgs], ["describe"])
        self.assertEqual(msgs[0]["capabilities"]["drive"]["type"], "mecanum")
        rt.shutdown()
        self.assertIsNone(p.hw)


class AutoBackendTest(unittest.TestCase):
    def test_auto_off_pi_faults(self):
        with tempfile.NamedTemporaryFile("wb", delete=False) as f:
            f.write(b"Generic x86 PC\0")
        try:
            with self.assertRaises(hardware.HardwareError) as e:
                hardware.make_hardware("auto", model_path=f.name)
            self.assertIn("backend=fake", str(e.exception))
            self.assertFalse(hardware.is_raspberry_pi("/nonexistent"))
            with open(f.name, "wb") as g:
                g.write(b"Raspberry Pi 5 Model B Rev 1.0\0")
            self.assertTrue(hardware.is_raspberry_pi(f.name))
        finally:
            os.unlink(f.name)

    def test_auto_setup_fault_on_this_machine(self):
        if hardware.is_raspberry_pi():
            self.skipTest("running on a Raspberry Pi")
        p = ADR036()
        p.log = lambda *a: None
        out = io.StringIO()
        rt = Runtime(p, infile=io.StringIO(""), outfile=out, clock=Clock())
        rt.feed_line(json.dumps({"op": "hello", "config": {}}))
        m = json.loads(out.getvalue().splitlines()[-1])
        self.assertEqual((m["op"], m["fault_code"]), ("fault", "hardware"))
        self.assertIn("not a Raspberry Pi", m["message"])


CARDS = """ 0 [vc4hdmi0       ]: vc4-hdmi - vc4-hdmi-0
                      vc4-hdmi-0
 2 [Headphones     ]: bcm2835_headpho - bcm2835 Headphones
                      bcm2835 Headphones
 3 [Device         ]: USB-Audio - USB2.0 Device
                      Generic USB2.0 Device at usb-0000:01:00.0-1.4, full speed
"""
MP3 = base64.b64encode(b"ID3\x04\x00fake-mp3").decode()
# `amixer -c Device scontents` on the owner's robot (a GEMBIRD USB speaker), 2026-12-03.
SCONTENTS = """Simple mixer control 'PCM',0
  Capabilities: pvolume pvolume-joined pswitch pswitch-joined
  Playback channels: Mono
  Limits: Playback 0 - 255
  Mono: Playback 102 [40%] [on]
"""


class SpeakerTest(Base):
    """The owner, 12-02: a USB speaker on the robot reads the channel's chat TTS aloud, made on openvibe.live in the
    voice each person equipped. The robot plays the clip it is sent; it has no voice of its own."""

    def prepare(self):
        self.cards = speaker.read_cards
        speaker.read_cards = lambda: CARDS
        self.p.which = lambda name: "/usr/bin/" + name
        self.played = []
        self.gate = threading.Event()
        self.gate.set()
        self.done = threading.Semaphore(0)

        def run(argv):
            self.gate.wait(5)
            with open(argv[argv.index("-i") + 1], "rb") as f:
                self.played.append((argv, f.read()))
            self.done.release()
        self.p.speaker_run = run
        self.mixer = []
        self.scontents = SCONTENTS

        def mixer(argv):
            self.mixer.append(" ".join(argv))
            return self.scontents if "scontents" in argv else ""
        self.p.speaker_mixer_run = mixer

    def until(self, check):
        for _ in range(200):
            if check():
                return True
            time.sleep(0.01)
        return False

    def tearDown(self):
        speaker.read_cards = self.cards
        self.gate.set()
        super().tearDown()

    def wait_played(self, n):
        for _ in range(n):
            self.assertTrue(self.done.acquire(timeout=5), "a clip was not played")

    def test_find_device(self):
        self.assertEqual(speaker.find_device("auto", CARDS), "plughw:CARD=Device")
        self.assertIsNone(speaker.find_device("auto", " 0 [vc4hdmi0       ]: vc4-hdmi - vc4-hdmi-0\n"))
        self.assertEqual(speaker.find_device("plughw:CARD=Headphones", ""), "plughw:CARD=Headphones")
        for off in ("off", None, False, ""):
            self.assertIsNone(speaker.find_device(off, CARDS))

    def test_describes_say_only_with_a_speaker_and_ffmpeg(self):
        say = self.p.describe({"backend": "fake"})["say"]
        self.assertIn("audio/mpeg", say["audio"])
        self.assertNotIn("say", self.p.describe({"backend": "fake", "speaker": {"device": "off"}}))
        self.p.which = lambda name: None
        self.assertNotIn("say", self.p.describe({"backend": "fake"}))

    def test_plays_clips_in_order_on_the_usb_card(self):
        self.assertEqual(self.cmd("say", {"text": "hello", "audio_b64": MP3, "mime": "audio/mpeg"}, id="s1"),
                         {"op": "ack", "id": "s1"})
        self.assertEqual(self.cmd("say", {"text": "again", "audio_b64": MP3, "mime": "audio/wav"}, id="s2")["op"], "ack")
        self.wait_played(2)
        (argv, data), (argv2, _) = self.played
        self.assertEqual(data, b"ID3\x04\x00fake-mp3")
        self.assertEqual(argv[0], "/usr/bin/ffmpeg")
        self.assertEqual(argv[-3:], ["-f", "alsa", "plughw:CARD=Device"])
        self.assertTrue(argv[argv.index("-i") + 1].endswith(".mp3"))
        self.assertTrue(argv2[argv2.index("-i") + 1].endswith(".wav"))
        af = argv[argv.index("-af") + 1].split(",")
        self.assertIn("volume=1.00", af)
        self.assertIn("loudnorm=I=-14:TP=-1.5:LRA=9", af)  # evened out, loud
        self.assertIn("alimiter=limit=0.9:level=disabled", af)  # and never over the top
        self.assertEqual(af[-2:], ["adelay=250:all=1", "apad=pad_dur=0.3"])  # room for a waking card, and the last word

    def test_the_card_is_loud_while_it_talks_and_muted_after(self):
        """The owner, 12-03: "kinda quiet … it also makes a buzzing noise … when no one is talking dont make it on"."""
        self.assertTrue(self.until(lambda: self.mixer[-1:] == ["amixer -q -c Device sset PCM,0 mute"]))  # from the start
        self.cmd("say", {"text": "one", "audio_b64": MP3}, id="s1")
        self.cmd("say", {"text": "two", "audio_b64": MP3}, id="s2")
        self.wait_played(2)
        self.assertTrue(self.until(lambda: self.mixer[-1] == "amixer -q -c Device sset PCM,0 mute"))
        sets = [m for m in self.mixer if " sset " in m]
        self.assertEqual(sets[0], "amixer -q -c Device sset PCM,0 mute")
        self.assertIn("amixer -q -c Device sset PCM,0 100% unmute", sets)
        self.assertLessEqual(sets.count("amixer -q -c Device sset PCM,0 mute"), 3)  # once at the start, after each run
        self.assertEqual(len([m for m in self.mixer if "scontents" in m]), 1)  # the control is looked up once

    def test_a_card_without_a_volume_is_left_alone(self):
        self.scontents = "Simple mixer control 'Mic',0\n  Capabilities: cvolume cswitch\n"
        self.p.close()
        self.p.speaker = None
        self.mixer.clear()
        quiet = speaker.Speaker("plughw:CARD=Device", "/usr/bin/ffmpeg", run=lambda argv: None,
                                mixer_run=self.p.speaker_mixer_run)
        try:
            quiet.play({"audio_b64": MP3})
            self.assertTrue(self.until(lambda: quiet.played == 1))
            self.assertEqual([m for m in self.mixer if " sset " in m], [])
        finally:
            quiet.close()

    def test_card_names_and_settings(self):
        self.assertEqual(speaker.card_of("plughw:CARD=Device"), "Device")
        self.assertEqual(speaker.card_of("plughw:CARD=Device,DEV=0"), "Device")
        self.assertEqual(speaker.card_of("hw:3,0"), "3")
        self.assertIsNone(speaker.card_of("default"))
        plain = speaker.Speaker("default", "/usr/bin/ffmpeg", loudness=0, run=lambda argv: None)
        try:
            self.assertIsNone(plain.mixer)  # no card to turn up
            self.assertNotIn("loudnorm", plain.filters())  # 0: as made
        finally:
            plain.close()

    def test_refusals(self):
        self.assertEqual(self.cmd("say", {"text": "hi"})["fault_code"], "unsupported")
        self.assertEqual(self.cmd("say", {"text": "hi", "audio_b64": "not base64!"})["fault_code"], "bad_value")
        self.assertEqual(self.cmd("say", {"text": "hi", "audio_b64": MP3, "mime": "video/mp4"})["fault_code"], "bad_value")
        self.assertEqual(self.cmd("say", {"text": "hi", "audio_b64": "A" * (speaker.MAX_BYTES * 2)})["fault_code"],
                         "bad_value")

    def test_a_full_queue_is_busy_and_skip_empties_it(self):
        self.gate.clear()  # the first clip holds the speaker
        codes = [self.cmd("say", {"text": "x", "audio_b64": MP3}, id="q%d" % i).get("fault_code") for i in range(12)]
        self.assertIn("busy", codes)
        self.assertEqual(codes[0], None)
        self.assertEqual(self.cmd("say", {"text": "skip", "skip": True}, id="k")["op"], "ack")
        self.assertEqual(self.p.speaker.q.qsize(), 0)
        self.gate.set()
        self.wait_played(1)

    def test_close_stops_the_speaker_and_cleans_up(self):
        self.assertEqual(self.cmd("say", {"text": "x", "audio_b64": MP3})["op"], "ack")
        self.wait_played(1)
        folder = self.p.speaker._dir
        self.p.close()
        self.assertIsNone(self.p.speaker)
        self.assertFalse(os.path.exists(folder))


class NoSpeakerTest(Base):
    def test_no_say_without_a_speaker(self):
        self.assertNotIn("say", self.p.describe({"backend": "fake"}))
        self.assertIsNone(self.p.speaker)
        self.assertEqual(self.cmd("say", {"text": "hi", "audio_b64": MP3})["fault_code"], "unsupported")


class ChildProcessTest(unittest.TestCase):
    def test_stdin_eof_stops_motors(self):
        with tempfile.TemporaryDirectory() as d:
            log = os.path.join(d, "hw.jsonl")
            env = dict(os.environ, PYTHONPATH=os.pathsep.join([SDK_DIR, PLUGIN_DIR]))
            env[hardware.FAKE_LOG_ENV] = log
            inp = "\n".join(json.dumps(m) for m in [
                {"op": "hello", "config": {"backend": "fake"}},
                {"op": "command", "id": "d1", "kind": "drive", "value": {"throttle": 0.8}, "deadline_ms": 5000},
            ]) + "\n"
            p = subprocess.run([sys.executable, "-m", "openvibe_adeept_adr036"], input=inp, env=env, cwd=d,
                               capture_output=True, text=True, timeout=20)
            self.assertEqual(p.returncode, 0, p.stderr)
            out = [json.loads(line) for line in p.stdout.splitlines()]
            self.assertIn({"op": "ack", "id": "d1"}, out)
            with open(log) as f:
                writes = [json.loads(line) for line in f]
            motor = [w for w in writes if w["dev"] == "motor"]
            self.assertIn(-0.8, [w["throttle"] for w in motor])
            last = {}
            for w in motor:
                last[tuple(w["channels"])] = w["throttle"]
            self.assertEqual(last, {(15, 14): 0, (12, 13): 0, (11, 10): 0, (8, 9): 0})
            self.assertEqual(writes[-1]["dev"], "close")


if __name__ == "__main__":
    unittest.main()
