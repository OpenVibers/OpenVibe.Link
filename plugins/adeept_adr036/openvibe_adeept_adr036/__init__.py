"""Driver for the Adeept 4WD Smart Car Kit for Raspberry Pi (ADR036), ordinary or mecanum wheels.

Hardware (from Adeept's own Move.py / Voltage.py, reimplemented here; none of the kit's code is imported):

* four DC motors on a PCA9685 at I2C 0x5f, 50 Hz, driven as adafruit_motor DCMotors (slow decay);
* pan/tilt servos on the same PCA9685, channels 0 and 1;
* HC-SR04 ultrasonic sensor (echo 24, trigger 23), three line-tracking inputs (22, 27, 17);
* ADS7830 ADC at I2C 0x48 reading the 2x18650 pack through a 3k/1k divider;
* a tonal buzzer on GPIO 18 and WS2812 LEDs driven over SPI 0.0;
* optionally, a USB speaker that plays the speech OpenVibe makes (``speaker.py``).

The camera is published by the core (``rpicam-vid``); this plugin only describes the command. The kit's stock server
(0.0.0.0:8888 with admin/123456, MJPEG on :5000) must stay disabled: it is never started or exposed from here.

All hardware access goes through ``hardware.py`` so the driver runs against a fake in tests (config backend "fake").
"""

import copy
import math
import collections
import shutil
import statistics
import time

from openvibe_plugin import Fault, Plugin, clamp

from . import hardware, speaker

__version__ = "0.8.1"

MOTOR_NAMES = ("front_left", "rear_left", "rear_right", "front_right")
# A servo this near its target, this slowly, has arrived: the last step goes straight there. One PWM step at 50 Hz is
# about 0.46 degrees and a hobby servo ignores less than that, so creeping the last half degree in tiny steps only made
# the head settle late and unevenly (2026-12-05).
SERVO_SNAP_DEG = 0.6
SERVO_SNAP_DPS = 8.0

DEFAULT_CONFIG = {
    "backend": "auto",  # auto (real on a Raspberry Pi, fault elsewhere) | real | fake
    "i2c_address": 0x5F,  # PCA9685
    "pwm_frequency": 50,
    # Adeept's own code re-sets the PCA9685 frequency before each motor update. Setting it puts the chip to sleep for a
    # moment, and the pan/tilt servos on the same chip lose their pulse: the camera twitched whenever someone steered,
    # even with the wheels locked (the owner, 2026-12-01). The frequency never drifts, so it is set once at setup.
    "reassert_frequency": False,
    # The most a servo turns in a second. A command for a far position (a viewer whose pad still showed the centre, an
    # agent, the crowd) swung the camera across at the servo's full speed (the owner, 2026-12-01: "can make the motor
    # move extremely fast"); the head now glides there at this rate. 0 moves at once.
    "servo_speed_dps": 60,
    # How the head gets there (the owner, 2026-12-03: "movements still jaggedy with the camera tilt/pan"). The look pad
    # sends a new spot every 80 ms; gliding at a fixed speed to each one and stopping there moved the head in starts and
    # stops, and a late packet made a longer stop. The head now follows its target on a smooth path: a critically damped
    # follow (servo_smooth_hz: how quickly it closes in), its speed never over servo_speed_dps and never changing faster
    # than servo_accel_dps2, so it eases out, glides through a stream of spots, and eases in. 0 smooth_hz: the fixed-speed
    # glide as before.
    "servo_accel_dps2": 600,
    "servo_smooth_hz": 2.0,
    # A drag on the look pad is a stream of spots, one every 80 ms, and Wi-Fi delivers them unevenly: two together, then
    # a gap. Taken one by one, the head lurched toward each bunch and paused in each gap (the owner, 2026-12-03:
    # "improve camera movement more"). A spot that comes within servo_stream_s of the one before is queued and reached
    # at the pace the spots have been arriving, so the path between them is even whatever the network does; the head
    # follows that path a little ahead of the smoothing (servo_stream_lead, 0..1, of the path's own speed), so a long
    # drag does not trail behind the finger. A spot on its own (a slider, a chat command) is the target at once, as
    # before. 0 servo_stream_s takes every spot at once.
    "servo_stream_s": 0.3,
    "servo_stream_lead": 0.5,
    # A servo holding still with its pulse on hunts around the spot and squeaks (the owner, 2026-12-03: "the motors
    # squeak alot even when idle"). After this many seconds at rest its pulse is turned off and the next move turns it
    # on where it stopped. 0 keeps the pulse on. A servo's own "release_s" (servos below) overrides this for it: the
    # tilt carries the camera's weight, so it holds (2026-12-06, the owner: "the camera still jerks around and makes
    # weird noises and its stuck looking up": released, the head sank to its stop, and the next move snapped it back).
    "servo_release_s": 1.0,
    "wheels": "ordinary",  # ordinary (differential) | mecanum
    # Mecanum wheels on the wrong corners (the kit's A and B swapped) slide the wrong way while forward and turning are
    # right (2026-12-01: a driver said strafing felt reversed). true flips the sideways axis only.
    "strafe_reversed": False,
    # How driving feels (2026-12-01, the owner: "improve the driving … nicer and smoother … make the rotation better").
    # Each is off at its default; a robot's config turns them on.
    # accel_per_s / decel_per_s: how fast a wheel's speed may rise / fall (full speed is 1.0 a second), so starts, stops
    # and reversals ramp instead of jerking. 0 changes at once. A stop (the owner's, a deadline, a lost link) is always
    # at once.
    "accel_per_s": 0.0,
    "decel_per_s": 0.0,
    # motor_min: the least power that turns a wheel under the robot's weight; any non-zero speed starts there, so a
    # gentle push moves slowly instead of humming in place. 0 leaves speeds as they are.
    "motor_min": 0.0,
    # turn_curve: turning is |r| ** turn_curve, so a small push turns gently (aiming the camera) and a full one is
    # still full speed. 1 is straight.
    "turn_curve": 1.0,
    "max_throttle": 1.0,
    # Kit M1..M4. direction -1: the kit drives forward with throttle = -speed on every motor.
    "motors": {
        "front_left": {"channels": [15, 14], "direction": -1},  # M1
        "rear_left": {"channels": [12, 13], "direction": -1},  # M2
        "rear_right": {"channels": [11, 10], "direction": -1},  # M3
        "front_right": {"channels": [8, 9], "direction": -1},  # M4
    },
    "servo_pulse": {"min_pulse": 500, "max_pulse": 2400, "actuation_range": 180},
    "servos": {
        "pan": {"channel": 0, "min_deg": 10, "max_deg": 170, "center_deg": 90, "invert": False},
        "tilt": {"channel": 1, "min_deg": 30, "max_deg": 150, "center_deg": 90, "invert": False, "release_s": 0},
    },
    "ultrasonic": {"echo": 24, "trigger": 23, "max_distance_m": 2.0},
    # The front guard (the owner, 2026-11-30: drivers should not be able to "mash into the wall over and over", but "don't
    # make it too overzealous"): while the head looks ahead, the ultrasonic distance slows forward motion from slow_cm
    # (down to min_scale) and stops it at stop_cm. Back, turning and sliding are never limited. The sensor is on the head,
    # so a head turned past head_pan_deg or tilted past head_tilt_deg from its centre, or a reading that fails, leaves
    # the drive alone.
    "front_guard": {"enabled": True, "stop_cm": 12, "slow_cm": 30, "min_scale": 0.3, "head_pan_deg": 25, "head_tilt_deg": 12},
    "line": {"left": 22, "middle": 27, "right": 17, "invert": False},
    "battery": {"i2c_bus": 1, "address": 0x48, "channel": 0, "adc_vref": 5.2, "r_top": 3000, "r_bottom": 1000,
                "full_volts": 8.4, "warning_volts": 6.0, "median_window": 5},
    "buzzer": {"pin": 18, "octaves": 1, "max_seconds": 2.0},
    "lights": {"count": 8, "spi_bus": 0, "spi_device": 0, "order": "GRB", "speed_hz": 6400000},
    # The camera (the owner, 2026-12-03: "improve camera movement more"). At 20 frames a second every pan looked
    # steppy; the camera and the Pi's encoder do 30 at this size with room to spare. The encoder's own bitrate ran at
    # about 4.4 Mbit/s for 640x480 over the robot's Wi-Fi, and it dropped a frame now and then; 2.5 Mbit/s is plenty
    # for this picture. A keyframe every two seconds: rpicam-vid cannot be asked for one, so a new viewer (and the
    # picture after a lost packet) waits at most that long. 0 bitrate or intra_s leaves the encoder's own.
    "camera": {"width": 640, "height": 480, "framerate": 30, "bitrate": 2500000, "intra_s": 2},
    # A speaker for the channel's chat TTS (the owner, 2026-12-02: "i also plugged in a usb speaker. make it so tts gets
    # read outloud off that … the speech should come from openvibe.live site since users equip their voices"). A say
    # command carries the clip OpenVibe made; the robot plays it (speaker.py). device: "auto" (the first USB sound
    # card), an ALSA device name, or "off". volume: 1.0 as made, up to 4.0.
    # Loud and quiet (the owner, 2026-12-03: "the tts speaker is kinda quiet … it also makes a buzzing noise tho so
    # maybe when no one is talking dont make it on … i can hardly hear fools"). The card's own volume sat at 40 %:
    # mixer_percent is what it is set to while a clip plays, and between clips it is muted (rest) and the USB card is
    # left to suspend (the installer's udev rule), so the speaker's amplifier is not buzzing while nobody talks. Each
    # clip is evened out to loudness_lufs (EBU R128; -14 is loud, as music services play) with a limiter so the
    # loudest word never distorts; 0 plays it as made.
    "speaker": {"device": "auto", "volume": 1.0, "loudness_lufs": -14, "mixer_percent": 100, "rest": True},
}


def deep_merge(base, override):
    """Return base with override merged in; nested dicts merge, everything else replaces."""
    out = copy.deepcopy(base)
    for k, v in (override or {}).items():
        if isinstance(v, dict) and isinstance(out.get(k), dict):
            out[k] = deep_merge(out[k], v)
        else:
            out[k] = copy.deepcopy(v)
    return out


# Pure helpers (tested directly).

def normalise(*ws):
    """Scale wheel speeds down together so that max |w| <= 1."""
    m = max(1.0, max(abs(w) for w in ws))
    return tuple(w / m for w in ws)


def mix_differential(throttle, steer):
    """throttle forward +, steer + turns right. Returns speeds by wheel name (+ = forward)."""
    left, right = normalise(throttle + steer, throttle - steer)
    return {"front_left": left, "rear_left": left, "rear_right": right, "front_right": right}


def mix_mecanum(x, y, r):
    """x forward +, y left +, r counter-clockwise +. Returns speeds by wheel name (+ = forward)."""
    fl, fr, rl, rr = normalise(x - y - r, x + y + r, x + y - r, x - y + r)
    return {"front_left": fl, "rear_left": rl, "rear_right": rr, "front_right": fr}


def camera_command(cam):
    """The rpicam-vid command line for the camera settings (DEFAULT_CONFIG camera)."""
    argv = ["rpicam-vid", "-t", "0", "-n", "--codec", "h264", "--inline",
            "--width", str(int(cam["width"])), "--height", str(int(cam["height"])),
            "--framerate", str(int(cam["framerate"]))]
    if int(cam.get("bitrate") or 0) > 0:
        argv += ["--bitrate", str(int(cam["bitrate"]))]
    if float(cam.get("intra_s") or 0) > 0:
        argv += ["--intra", str(max(1, int(round(float(cam["intra_s"]) * float(cam["framerate"])))))]
    return argv + ["-o", "-"]


def servo_angle(v, spec):
    """Map a normalised position -1..1 onto min..center..max degrees (0 is the center)."""
    v = clamp(v, -1.0, 1.0)
    if spec.get("invert"):
        v = -v
    lo, c, hi = float(spec["min_deg"]), float(spec["center_deg"]), float(spec["max_deg"])
    return c + v * (hi - c) if v >= 0 else c + v * (c - lo)


def servo_value(angle, spec):
    """The normalised position -1..1 an angle stands for (servo_angle's inverse), rounded to 0.001."""
    lo, c, hi = float(spec["min_deg"]), float(spec["center_deg"]), float(spec["max_deg"])
    a = float(angle)
    v = ((a - c) / (hi - c) if hi != c else 0.0) if a >= c else ((a - c) / (c - lo) if c != lo else 0.0)
    if spec.get("invert"):
        v = -v
    return round(clamp(v, -1.0, 1.0), 3)


def ads7830_command(chn):
    """ADS7830 single-ended command byte for a channel (as in the kit's ADS7830 code)."""
    return 0x84 | (((chn << 2 | chn >> 1) & 0x07) << 4)


def adc_to_volts(adc, cfg):
    ratio = float(cfg["r_bottom"]) / (float(cfg["r_top"]) + float(cfg["r_bottom"]))
    return adc / 255.0 * float(cfg["adc_vref"]) / ratio


def battery_percent(volts, cfg):
    lo, hi = float(cfg["warning_volts"]), float(cfg["full_volts"])
    return max(0.0, min(100.0, (volts - lo) / (hi - lo) * 100.0))


def ws2812_encode(colors, order="GRB"):
    """SPI bytes for WS2812 LEDs: 8 SPI bits per LED bit at 6.4 MHz, MSB first; a 1 is 0xF8, a 0 is 0x80.
    ``colors`` is a list of (r, g, b)."""
    tx = []
    for r, g, b in colors:
        c = {"R": r, "G": g, "B": b}
        for ch in order:
            d = int(c[ch]) & 0xFF
            byte = [0] * 8
            for ibit in range(8):
                byte[7 - ibit] = ((d >> ibit) & 1) * 0x78 + 0x80
            tx.extend(byte)
    return tx


_NOTE_SEMITONES = {"C": 0, "D": 2, "E": 4, "F": 5, "G": 7, "A": 9, "B": 11}


def note_to_hz(note):
    """'A4' -> 440.0; accepts sharps (#) and flats (b)."""
    if not isinstance(note, str) or len(note) < 2 or note[0].upper() not in _NOTE_SEMITONES:
        raise Fault("bad_value", "bad note %r" % (note,))
    s = _NOTE_SEMITONES[note[0].upper()]
    rest = note[1:]
    if rest[:1] == "#":
        s, rest = s + 1, rest[1:]
    elif rest[:1] == "b":
        s, rest = s - 1, rest[1:]
    try:
        octave = int(rest)
    except ValueError:
        raise Fault("bad_value", "bad note %r" % (note,))
    midi = 12 * (octave + 1) + s
    return 440.0 * 2 ** ((midi - 69) / 12.0)


class ADR036(Plugin):
    driver = "adeept_adr036"
    version = __version__
    motion_kinds = frozenset({"drive"})
    # The loop polls often: a gliding servo steps every 20 ms, and the buzzer's max duration is enforced within that;
    # telemetry itself goes out at 2 Hz.
    telemetry_interval_s = 0.02
    telemetry_period_s = 0.5

    def __init__(self):
        self.hardware_factory = hardware.make_hardware  # tests replace this
        self.which = shutil.which  # tests replace this
        self.speaker_run = None  # tests replace how a clip is played
        self.speaker_mixer_run = None  # and how the card's volume is set
        self.speaker = None
        self.cfg = copy.deepcopy(DEFAULT_CONFIG)
        self.hw = None
        self.motors = {}  # name -> (motor, direction)
        self.wheel_at = {}  # name -> the speed (-1..1, + forward) a wheel runs at now
        self.wheel_to = {}  # name -> the speed it is ramping to
        self.wheel_step_at = None
        self.servos = {}  # name -> (servo, spec)
        self.head_deg = {}  # name -> the angle last set (the front guard reads where the head looks)
        self.servo_target = {}  # name -> the angle the head is gliding to
        self.servo_step_at = {}  # name -> when its glide last stepped
        self.servo_vel = {}  # name -> how fast it is turning now (degrees a second, + toward higher angles)
        self.servo_rest_since = {}  # name -> since when it has been still at its target
        self.servo_off = set()
        # name -> a look-pad stream (servo_stream_s): when its spots arrived, the spot it left last (time, degrees), and
        # the spots still to reach, each with the time it is due.
        self.look_stream = {}  # names whose pulse is off (at rest, servo_release_s)
        self.guard_state = "clear"
        self.distance = None
        self.line = {}
        self.adc = None
        self.buzzer = None
        self.buzzer_until = None
        self.spi = None
        self.leds = []
        self.faults = {}  # component -> error text
        self.volts_window = collections.deque(maxlen=5)
        self.low_battery_sent = False
        self.next_telemetry = 0.0

    def now(self):
        return self.runtime.clock() if self.runtime is not None else time.monotonic()

    # Capabilities.
    def describe(self, config):
        cfg = deep_merge(DEFAULT_CONFIG, config)
        cam = cfg["camera"]
        ptz = {}
        for name in ("pan", "tilt"):
            s = cfg["servos"][name]
            ptz[name] = {"min": -1, "max": 1, "min_deg": s["min_deg"], "max_deg": s["max_deg"],
                         "center_deg": s["center_deg"]}
        return {
            "drive": {"type": "mecanum" if cfg["wheels"] == "mecanum" else "differential"},
            "ptz": ptz,
            "actuator": {"names": ["pan", "tilt", "buzzer", "lights"]},
            "sensors": ["distance_cm", "line"],
            "battery": {"full_volts": cfg["battery"]["full_volts"],
                        "warning_volts": cfg["battery"]["warning_volts"]},
            "lights": {"count": cfg["lights"]["count"]},
            "camera": {
                "h264_command": camera_command(cam),
                "jpeg": False,
            },
            # Speech only with a speaker and ffmpeg to play on it: clips made on OpenVibe, never text of its own.
            **({"say": {"audio": sorted(speaker.MIMES), "max_chars": 1000}} if self._speaker_device(cfg) else {}),
        }

    def _speaker_device(self, cfg):
        """(ALSA device, ffmpeg) for the speaker, or None."""
        dev = speaker.find_device((cfg.get("speaker") or {}).get("device"))
        ffmpeg = self.which("ffmpeg") if dev else None
        return (dev, ffmpeg) if dev and ffmpeg else None

    # Setup.
    def setup(self, config):
        cfg = self.cfg = deep_merge(DEFAULT_CONFIG, config)
        if cfg["wheels"] not in ("ordinary", "mecanum"):
            raise Fault("bad_config", "wheels must be ordinary or mecanum")
        for name in MOTOR_NAMES:
            if name not in cfg["motors"]:
                raise Fault("bad_config", "motors.%s missing" % name)
        try:
            self.hw = self.hardware_factory(cfg["backend"])
        except hardware.HardwareError as e:
            raise Fault("hardware", str(e))
        if self.hw.name == "fake":
            self.log("adeept_adr036: FAKE hardware backend, nothing will move")

        # PCA9685, motors and servos: without them there is no robot, so any failure is fatal.
        try:
            self.hw.open_pwm(int(cfg["i2c_address"]), int(cfg["pwm_frequency"]))
            for name in MOTOR_NAMES:
                m = cfg["motors"][name]
                in1, in2 = m["channels"]
                self.motors[name] = (self.hw.motor(name, int(in1), int(in2)), float(m.get("direction", -1)))
            self.stop_motion()
            sp = cfg["servo_pulse"]
            for name in ("pan", "tilt"):
                s = cfg["servos"][name]
                self.servos[name] = (self.hw.servo(name, int(s["channel"]), int(sp["min_pulse"]),
                                                   int(sp["max_pulse"]), int(sp["actuation_range"])), s)
                self.servos[name][0].angle = float(s["center_deg"])
                self.head_deg[name] = float(s["center_deg"])
                self.servo_target[name] = float(s["center_deg"])
                self.servo_vel[name] = 0.0
        except Exception as e:
            self.motors, self.servos = {}, {}
            self._release()
            if isinstance(e, ImportError):
                raise Fault("hardware", "missing library: %s (pip install 'openvibe-adeept-adr036[pi]')" % e)
            raise Fault("hardware", "PCA9685 at 0x%02x: %s" % (int(cfg["i2c_address"]), e))

        # Sensors and extras: a failure is reported in telemetry and driving keeps working.
        us = cfg["ultrasonic"]
        self._optional("ultrasonic", lambda: setattr(self, "distance", self.hw.distance_sensor(
            echo=int(us["echo"]), trigger=int(us["trigger"]), max_distance=float(us["max_distance_m"]))))

        def open_line():
            self.line = {k: self.hw.input_pin(int(cfg["line"][k])) for k in ("left", "middle", "right")}
        self._optional("line", open_line)
        b = cfg["battery"]
        self.volts_window = collections.deque(maxlen=max(1, int(b["median_window"])))
        self._optional("battery", lambda: setattr(self, "adc", self.hw.adc(int(b["i2c_bus"]), int(b["address"]))))
        self._optional("buzzer", lambda: setattr(self, "buzzer", self.hw.buzzer(
            int(cfg["buzzer"]["pin"]), int(cfg["buzzer"]["octaves"]))))
        lc = cfg["lights"]
        self.leds = [(0, 0, 0)] * int(lc["count"])

        def open_lights():
            self.spi = self.hw.spi(int(lc["spi_bus"]), int(lc["spi_device"]), 0)
            self._show_leds()
        self._optional("lights", open_lights)
        found = self._speaker_device(cfg)
        if found:
            sc = cfg["speaker"]
            self._optional("speaker", lambda: setattr(self, "speaker", speaker.Speaker(
                found[0], found[1], sc.get("volume", 1.0), log=self.log, run=self.speaker_run,
                loudness=sc.get("loudness_lufs", -14), mixer_percent=sc.get("mixer_percent", 100),
                rest=sc.get("rest", True), mixer_run=self.speaker_mixer_run)))
        self.log("adeept_adr036: ready (%s wheels, %s backend, faults: %s)", cfg["wheels"], self.hw.name,
                 ", ".join(sorted(self.faults)) or "none")

    def _optional(self, component, fn):
        try:
            fn()
        except Exception as e:
            self.faults[component] = "init failed: %s" % e
            self.log("adeept_adr036: %s unavailable: %s", component, e)

    # Commands.
    def handle(self, cmd):
        v = cmd.value if isinstance(cmd.value, dict) else {}
        if cmd.kind == "drive":
            self._drive(v)
        elif cmd.kind == "ptz":
            if "pan" not in v and "tilt" not in v:
                raise Fault("bad_value", "ptz needs pan and/or tilt")
            for name in ("pan", "tilt"):
                if name in v:
                    self._servo(name, v[name])
        elif cmd.kind == "actuator":
            name = v.get("name")
            if name in ("pan", "tilt"):
                self._servo(name, v.get("value"))
            elif name == "buzzer":
                self._buzz(v.get("value"))
            elif name == "lights":
                self._lights(v.get("value"))
            else:
                raise Fault("unsupported", "no actuator %r" % (name,))
        elif cmd.kind == "say":
            self._say(v)
        else:
            raise Fault("unsupported", "kind %s not supported" % cmd.kind)

    def _say(self, v):
        if self.speaker is None:
            raise Fault("unsupported", "no speaker: plug a USB speaker into the robot (or set speaker.device)")
        if v.get("skip") is True:
            self.speaker.skip()
            return
        if "audio_b64" not in v:
            raise Fault("unsupported", "this robot plays speech made on OpenVibe (audio_b64), not plain text")
        self.speaker.play(v)

    def _drive(self, v):
        mt = clamp(self.cfg["max_throttle"], 0.0, 1.0)
        if self.cfg["wheels"] == "mecanum":
            if any(k in v for k in ("x", "y", "rotation")):
                x, y, r = (clamp(v.get(k, 0), -1, 1) for k in ("x", "y", "rotation"))
            else:  # throttle/steer: steer + is a right (clockwise) turn, rotation + is counter-clockwise
                x, y, r = clamp(v.get("throttle", 0), -1, 1), 0.0, -clamp(v.get("steer", 0), -1, 1)
            if self.cfg.get("strafe_reversed"):
                y = -y
            r = self._curve(r)
            if x > 0:
                x *= self._front_scale()
            speeds = mix_mecanum(x, y, r)
        else:
            if "throttle" in v or "steer" in v:
                t, s = clamp(v.get("throttle", 0), -1, 1), clamp(v.get("steer", 0), -1, 1)
            else:  # x/rotation on a differential base; y (strafe) cannot be done and is ignored
                t, s = clamp(v.get("x", 0), -1, 1), -clamp(v.get("rotation", 0), -1, 1)
            s = self._curve(s)
            if t > 0:
                t *= self._front_scale()
            speeds = mix_differential(t, s)
        if self.cfg["reassert_frequency"]:
            self.hw.set_pwm_frequency(int(self.cfg["pwm_frequency"]))
        for name in self.motors:
            self.wheel_to[name] = max(-1.0, min(1.0, speeds[name] * mt))
        self._ramp(self.now(), first=True)

    def _curve(self, r):
        k = float(self.cfg.get("turn_curve") or 1.0)
        return r if k == 1.0 or r == 0 else math.copysign(abs(r) ** k, r)

    def _power(self, s):
        """The power a wheel gets for speed s: a non-zero speed starts at motor_min."""
        lo = clamp(float(self.cfg.get("motor_min") or 0.0), 0.0, 0.9)
        if abs(s) < 1e-3:
            return 0.0
        return math.copysign(lo + (1.0 - lo) * abs(s), s)

    def _ramping(self):
        return any(abs(self.wheel_to.get(n, 0.0) - self.wheel_at.get(n, 0.0)) > 1e-6 for n in self.motors)

    def _ramp(self, now, first=False):
        """Each wheel one step nearer its target speed (accel_per_s up, decel_per_s down or across zero)."""
        up, down = float(self.cfg.get("accel_per_s") or 0), float(self.cfg.get("decel_per_s") or 0)
        last = self.wheel_step_at
        dt = 0.02 if first or last is None else clamp(now - last, 0.0, 0.1)
        if first and last is not None and now - last < 0.02:
            dt = max(0.0, now - last)
        self.wheel_step_at = now
        for name, (m, direction) in self.motors.items():
            at, to = self.wheel_at.get(name, 0.0), self.wheel_to.get(name, 0.0)
            if abs(to - at) > 1e-6:
                slowing = abs(to) < abs(at) or (to * at < 0)
                rate = down if slowing else up
                if rate <= 0:
                    at = to
                else:
                    step = rate * dt
                    # Across zero: slow to a stop first, then speed up the other way.
                    goal = 0.0 if to * at < 0 else to
                    at = goal if abs(goal - at) <= step + 1e-9 else at + math.copysign(step, goal - at)
                self.wheel_at[name] = at
            m.throttle = max(-1.0, min(1.0, direction * self._power(self.wheel_at.get(name, 0.0))))

    def _servo(self, name, value):
        _, spec = self.servos[name]
        angle = servo_angle(value, spec)
        now = self.now()
        if not self._gliding(name):
            self.servo_step_at[name] = None  # a head at rest starts with one loop's step, not the time it sat still
        if not self._stream_to(name, angle, now):
            self.servo_target[name] = angle
        self._glide(now, only=name)

    def _stream_to(self, name, angle, now):
        """Queue a spot that is part of a stream (DEFAULT_CONFIG servo_stream_s), due one stream interval after the
        last queued spot. False for a spot on its own, which the caller makes the target at once."""
        window = float(self.cfg.get("servo_stream_s") or 0)
        # Only with the smooth follow: at once (servo_speed_dps 0) and the fixed-speed glide take each spot as it comes.
        if float(self.cfg.get("servo_speed_dps") or 0) <= 0 or float(self.cfg.get("servo_smooth_hz") or 0) <= 0:
            window = 0.0
        st = self.look_stream.setdefault(name, {"arrivals": collections.deque(maxlen=8), "anchor": None,
                                                "points": collections.deque()})
        arrivals, points = st["arrivals"], st["points"]
        self._stream_step(name, now)
        # A stream is a drag: at least two spots just before this one. Two clicks that happen to arrive close together
        # are two places, not a path: following a path through the first made the head swing toward a spot already left
        # and come back past the second (the owner, 2026-12-05: "kind of goes there and then … wiggles around").
        if window <= 0 or not arrivals or now - arrivals[-1] > window:
            arrivals.clear()
            arrivals.append(now)
            points.clear()
            st["anchor"] = None
            return False
        dragging = len(arrivals) >= 2 and now - arrivals[-2] <= 2 * window
        arrivals.append(now)
        if not dragging and not points:
            st["anchor"] = None
            return False
        # The pace the spots come at, over the last few: a bunch and the gap after it average out to the real pace.
        period = clamp((arrivals[-1] - arrivals[0]) / (len(arrivals) - 1), 0.02, window)
        if not points:
            st["anchor"] = (now, self.servo_target.get(name, self.head_deg.get(name, angle)))
        start = max(now, points[-1][0]) if points else now
        # Never more than servo_stream_s behind the newest spot.
        points.append((min(start + period, now + window), angle))
        return True

    def _stream_step(self, name, now):
        """Move a stream's target to where its path is now. Returns how fast the path moves (degrees a second), or
        None when the servo has no stream."""
        st = self.look_stream.get(name)
        if not st or st["anchor"] is None:
            return None
        points = st["points"]
        t0, a0 = st["anchor"]
        while points and points[0][0] <= now:
            t0, a0 = points.popleft()
        st["anchor"] = (t0, a0)
        if not points:
            st["anchor"] = None
            self.servo_target[name] = a0
            return 0.0
        t1, a1 = points[0]
        if t1 - t0 <= 1e-6:
            self.servo_target[name] = a1
            return 0.0
        rate = (a1 - a0) / (t1 - t0)
        self.servo_target[name] = a0 + rate * (now - t0)
        return rate

    def _look_goal(self, name, spec):
        """Where the head is going: the last queued spot of a stream, else its target."""
        st = self.look_stream.get(name)
        if st and st["points"]:
            return st["points"][-1][1]
        return self.servo_target.get(name, self.head_deg.get(name, spec["center_deg"]))

    def _gliding(self, name=None):
        names = [name] if name else list(self.head_deg)
        return any(abs(self.servo_target.get(n, self.head_deg[n]) - self.head_deg[n]) > 1e-6
                   or abs(self.servo_vel.get(n, 0.0)) > 1e-6
                   or bool((self.look_stream.get(n) or {}).get("points")) for n in names if n in self.head_deg)

    def _glide(self, now, only=None):
        """Each servo one step along a smooth path to its target (DEFAULT_CONFIG: servo_smooth_hz, servo_speed_dps,
        servo_accel_dps2), or at most servo_speed_dps straight there when servo_smooth_hz is 0."""
        speed = float(self.cfg.get("servo_speed_dps") or 0)
        accel = float(self.cfg.get("servo_accel_dps2") or 0)
        w = 2.0 * math.pi * float(self.cfg.get("servo_smooth_hz") or 0)
        lead = clamp(float(self.cfg.get("servo_stream_lead") or 0), 0.0, 1.0)
        for name in list(self.servo_target):
            if only is not None and name != only:
                continue
            # Along a stream the target moves; its speed leads the follow (servo_stream_lead).
            path = self._stream_step(name, now) or 0.0
            target = self.servo_target[name]
            at = self.head_deg.get(name, target)
            v = self.servo_vel.get(name, 0.0)
            last = self.servo_step_at.get(name)
            # One loop's worth when it starts; a late loop moves at most 0.1 s worth.
            dt = 0.02 if last is None else clamp(now - last, 0.0, 0.1)
            self.servo_step_at[name] = now
            if abs(target - at) <= 1e-6 and abs(v) <= 1e-6:
                continue
            if speed <= 0:
                nxt, v = target, 0.0
            elif w <= 0:
                step = speed * dt
                nxt = target if abs(target - at) <= step + 1e-6 else at + (step if target > at else -step)
                v = 0.0 if nxt == target else math.copysign(speed, target - at)
            else:
                a = w * w * (target - at) + 2.0 * w * (lead * path - v)
                if accel > 0:
                    a = clamp(a, -accel, accel)
                v = clamp(v + a * dt, -speed, speed)
                nxt = at + v * dt
                # Arrived, or this step would pass it: there, and still. A target still moving along a stream is
                # followed through, never snapped to.
                if not path and ((abs(target - nxt) <= SERVO_SNAP_DEG and abs(v) <= SERVO_SNAP_DPS)
                                 or (target - at) * (target - nxt) < 0):
                    nxt, v = target, 0.0
            if nxt == at and v == 0.0 and name not in self.servo_off:
                self.servo_vel[name] = 0.0
                continue
            self._set_servo(name, nxt)
            self.servo_vel[name] = v

    def _set_servo(self, name, angle):
        """Point a servo (its pulse on again if it was resting)."""
        self.servos[name][0].angle = angle
        self.head_deg[name] = angle
        self.servo_off.discard(name)
        self.servo_rest_since.pop(name, None)

    def _rest_servos(self, now):
        """A servo still at its target for servo_release_s: its pulse off, so it stops hunting (and squeaking)."""
        for name, (servo, spec) in self.servos.items():
            own = spec.get("release_s")
            hold = float((self.cfg.get("servo_release_s") if own is None else own) or 0)
            if hold <= 0 or name in self.servo_off:
                continue
            if self._gliding(name):
                self.servo_rest_since.pop(name, None)
                continue
            since = self.servo_rest_since.setdefault(name, now)
            if now - since >= hold:
                servo.angle = None
                self.servo_off.add(name)

    def hold_head(self):
        """The head stops where it is now, not where it was going."""
        for name, at in self.head_deg.items():
            self.servo_target[name] = at
            self.servo_vel[name] = 0.0
        self.look_stream.clear()

    def _front_scale(self):
        """1.0, or less while the head looks ahead at something close: the front guard (DEFAULT_CONFIG)."""
        g = self.cfg.get("front_guard") or {}
        if not g.get("enabled") or self.distance is None:
            return 1.0
        for name, key in (("pan", "head_pan_deg"), ("tilt", "head_tilt_deg")):
            if name in self.servos:
                centre = float(self.servos[name][1]["center_deg"])
                if abs(self.head_deg.get(name, centre) - centre) > float(g.get(key, 0)):
                    return 1.0
        try:
            d = self.distance.distance
            if d is None:  # no echo yet: no guard, never a wall that is not there
                return 1.0
            cm = float(d) * 100.0
        except Exception:
            return 1.0
        stop, slow = float(g.get("stop_cm", 12)), float(g.get("slow_cm", 30))
        if cm <= stop:
            scale, state = 0.0, "stop"
        elif cm >= slow:
            scale, state = 1.0, "clear"
        else:
            lo = clamp(float(g.get("min_scale", 0.3)), 0.0, 1.0)
            scale, state = lo + (1.0 - lo) * (cm - stop) / (slow - stop), "slow"
        if state != self.guard_state:
            self.guard_state = state
            self.log("adeept_adr036: front guard %s at %.0f cm", state, cm)
        return scale

    def _buzz(self, value):
        if self.buzzer is None:
            raise Fault("hardware", "buzzer unavailable: %s" % self.faults.get("buzzer", "not set up"))
        if not value:  # None, 0, {} -> off
            self._buzzer_off()
            return
        if not isinstance(value, dict):
            raise Fault("bad_value", "buzzer value is {note} or {hz} or null")
        if "note" in value:
            hz = note_to_hz(value["note"])
        elif "hz" in value:
            hz = clamp(value["hz"], 0, 1e6)
        else:
            raise Fault("bad_value", "buzzer value is {note} or {hz} or null")
        if hz == 0:
            self._buzzer_off()
            return
        # gpiozero's TonalBuzzer plays mid_tone (A4) +/- octaves only.
        octaves = int(self.cfg["buzzer"]["octaves"])
        lo, hi = 440.0 / 2 ** octaves, 440.0 * 2 ** octaves
        if not lo - 0.01 <= hz <= hi + 0.01:
            raise Fault("bad_value", "tone %.1f Hz outside %.0f..%.0f Hz" % (hz, lo, hi))
        self.buzzer.play_hz(round(max(lo, min(hi, hz)), 2))
        self.buzzer_until = self.now() + float(self.cfg["buzzer"]["max_seconds"])

    def _buzzer_off(self):
        self.buzzer_until = None
        if self.buzzer is not None:
            self.buzzer.stop()

    def _lights(self, value):
        if self.spi is None:
            raise Fault("hardware", "lights unavailable: %s" % self.faults.get("lights", "not set up"))
        if not value:
            rgb, index = (0, 0, 0), None
        elif isinstance(value, dict):
            rgb = tuple(int(clamp(value.get(k, 0), 0, 255)) for k in ("r", "g", "b"))
            index = value.get("index")
        else:
            raise Fault("bad_value", "lights value is {r,g,b[,index]} or null")
        if index is None:
            self.leds = [rgb] * len(self.leds)
        else:
            if isinstance(index, bool) or not isinstance(index, int) or not 0 <= index < len(self.leds):
                raise Fault("bad_value", "index must be 0..%d" % (len(self.leds) - 1))
            self.leds[index] = rgb
        self._show_leds()

    def _show_leds(self):
        lc = self.cfg["lights"]
        self.spi.xfer(ws2812_encode(self.leds, lc["order"]), int(lc["speed_hz"]))

    # Stopping.
    def stop_motion(self):
        """Wheels to throttle 0 (brake), at once: a stop never ramps. Every motor is tried even if one write fails."""
        self.wheel_at, self.wheel_to = {}, {}
        errors = []
        for name, (m, _) in self.motors.items():
            try:
                m.throttle = 0
            except Exception as e:
                errors.append("%s: %s" % (name, e))
        if errors:
            raise RuntimeError("motor stop failed: " + "; ".join(errors))

    def stop(self):
        """Wheels stop, buzzer off. Servos hold where they are (a glide stops there). Safe before setup and when repeated."""
        err = None
        self.hold_head()
        try:
            self.stop_motion()
        except Exception as e:
            err = e
        try:
            self._buzzer_off()
        except Exception as e:
            err = err or e
        if err is not None:
            raise err

    # Telemetry.
    def poll(self):
        now = self.now()
        if self.motors and self._ramping():
            try:
                self._ramp(now)
            except Exception as e:
                self.log("adeept_adr036: wheel step failed: %r", e)
        if self._gliding():
            try:
                self._glide(now)
            except Exception as e:
                self.hold_head()
                self.log("adeept_adr036: servo step failed: %r", e)
        if self.servos:
            try:
                self._rest_servos(now)
            except Exception as e:
                self.log("adeept_adr036: servo rest failed: %r", e)
        if self.buzzer_until is not None and now >= self.buzzer_until:
            try:
                self._buzzer_off()
            except Exception as e:
                self.log("adeept_adr036: buzzer off failed: %r", e)
        if now < self.next_telemetry:
            return None
        self.next_telemetry = now + self.telemetry_period_s
        out = {}
        sensors = {}
        # Where the head is going (or holds), in the commands' -1..1: Bot shows it on every viewer's look pad, so a pad
        # never starts from the centre while the camera points elsewhere (2026-12-01).
        if self.servos:
            sensors["look"] = {name: servo_value(self._look_goal(name, spec), spec)
                               for name, (_, spec) in self.servos.items()}
        if self.distance is not None:
            # None before the sensor's first echo: no distance yet, which is not a fault.
            cm = self._read("ultrasonic", self._distance_cm)
            if cm is not None:
                sensors["distance_cm"] = cm
        if self.line:
            inv = bool(self.cfg["line"].get("invert"))
            sensors["line"] = self._read("line", lambda: {k: bool(d.value) != inv for k, d in self.line.items()})
        if sensors:
            out["sensors"] = sensors
        if self.adc is not None:
            battery = self._read("battery", self._battery)
            if battery is not None:
                out["battery"] = battery
        out["faults"] = [{"component": k, "error": v} for k, v in sorted(self.faults.items())]
        return out

    def _read(self, component, fn):
        try:
            value = fn()
        except Exception as e:
            self.faults[component] = "read failed: %s" % e
            return None
        if self.faults.get(component, "").startswith("read failed"):
            del self.faults[component]
        return value

    def _distance_cm(self):
        d = self.distance.distance
        return None if d is None else round(d * 100.0, 1)

    def _battery(self):
        b = self.cfg["battery"]
        adc = self.adc.read(ads7830_command(int(b["channel"])))
        self.volts_window.append(adc_to_volts(adc, b))
        volts = statistics.median(self.volts_window)
        warn = float(b["warning_volts"])
        low = volts < warn
        if low and not self.low_battery_sent:
            self.low_battery_sent = True
            self.emit_event("low_battery", volts=round(volts, 2), warning_volts=warn)
        elif volts > warn + 0.3:  # re-arm after a charge
            self.low_battery_sent = False
        return {"volts": round(volts, 2), "percent": int(round(battery_percent(volts, b))), "low": low}

    def close(self):
        if self.speaker is not None:
            self.speaker.close()
            self.speaker = None
        try:
            if self.spi is not None:
                self.leds = [(0, 0, 0)] * len(self.leds)
                self._show_leds()
        except Exception as e:
            self.log("adeept_adr036: lights off failed: %r", e)
        self._release()

    def _release(self):
        if self.hw is not None:
            try:
                self.hw.close()
            except Exception as e:
                self.log("adeept_adr036: close failed: %r", e)
