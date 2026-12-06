# openvibe-adeept-adr036

OpenVibe Link plugin for the **Adeept 4WD Smart Car Kit for Raspberry Pi (ADR036)**, ordinary or mecanum wheels,
on Raspberry Pi OS Bookworm. Built on `openvibe_plugin` (deadlines, heartbeat loss, stdin EOF, stop and halt all stop
the wheels). The mapping was checked against Adeept's `Server/Server_*Wheels/Move.py` and `Voltage.py`; none of the
kit's code is imported.

## Keep the kit's stock server disabled

The kit's own server listens on `0.0.0.0:8888` with the fixed login `admin` / `123456` and streams MJPEG on `:5000`.
Anyone on the network could drive the car with it. The installer (`install/install.sh`) now does this automatically:
it stops and disables `Adeept_Robot.service` and comments out the kit's autostart lines in the invoking user's
crontab, root's crontab and `/etc/rc.local`, prefixing each with the marker `#openvibe-link-disabled:` and keeping the
original text, so undoing it is removing the marker and a second run changes nothing. From a root shell, it checks
`pi`'s crontab when that account exists. Verify with `systemctl status Adeept_Robot.service`,
`crontab -l | grep openvibe-link-disabled` (and `sudo crontab -l -u pi | grep openvibe-link-disabled` for a root-shell
install) and `grep openvibe-link-disabled /etc/rc.local`. Do not run it next to the Link. This plugin never starts it.

## Wiring (kit defaults)

| Part | Connection |
|---|---|
| Motors (PCA9685 at I2C `0x5f`, 50 Hz) | M1 front-left ch 15/14, M2 rear-left 12/13, M3 rear-right 11/10, M4 front-right 8/9 |
| Pan / tilt servos | PCA9685 ch 0 / ch 1, 500–2400 µs, 180° |
| Ultrasonic | echo GPIO 24, trigger GPIO 23 |
| Line tracking | left GPIO 22, middle 27, right 17 |
| Battery | ADS7830 at I2C `0x48`, channel 0, 3k/1k divider |
| Buzzer | GPIO 18 (gpiozero `TonalBuzzer`) |
| WS2812 LEDs | SPI 0.0 (MOSI, GPIO 10) |
| Camera | published by the core with `rpicam-vid` |

Enable I2C and SPI (`raspi-config`), then `pip install './plugins/sdk' './plugins/adeept_adr036[pi]'`.

## Config (`hello.config`, deep-merged over the defaults)

| Key | Default | Meaning |
|---|---|---|
| `backend` | `"auto"` | `auto` = real on a Raspberry Pi, a `hardware` fault elsewhere; `real`; `fake` (records writes, moves nothing) |
| `i2c_address` | `0x5f` | PCA9685 address |
| `pwm_frequency` | `50` | PCA9685 frequency (shared by motors and servos) |
| `reassert_frequency` | `true` | re-set the frequency before each drive update, as the kit does |
| `wheels` | `"ordinary"` | `ordinary` (differential) or `mecanum` |
| `max_throttle` | `1.0` | scales every wheel |
| `motors.<front_left\|rear_left\|rear_right\|front_right>` | `{"channels": [in1, in2], "direction": -1}` | see wiring; direction -1 = kit forward is negative throttle |
| `servo_pulse` | `{"min_pulse": 500, "max_pulse": 2400, "actuation_range": 180}` | |
| `servos.pan` | `{"channel": 0, "min_deg": 10, "max_deg": 170, "center_deg": 90, "invert": false}` | |
| `servos.tilt` | `{"channel": 1, "min_deg": 30, "max_deg": 150, "center_deg": 90, "invert": false}` | |
| `servo_speed_dps` | `60` | The head's top speed (degrees a second); `0` moves at once |
| `servo_accel_dps2` | `600` | How fast that speed may change, so moves ease out and in |
| `servo_smooth_hz` | `2.0` | The head follows its target on a smooth, critically damped path: a look-pad drag (a spot every 80 ms) is one motion, not a stop at each spot. `0` is the old fixed-speed glide |
| `servo_stream_s` | `0.3` | A spot within this long of the one before is part of a stream (a look-pad drag): it is queued and reached at the pace the spots arrive, so spots that Wi-Fi delivers bunched still move the head evenly. A spot on its own is the target at once. `0` takes every spot at once |
| `servo_stream_lead` | `0.5` | How much of a stream's own speed leads the smooth follow (0 to 1), so a long drag does not trail far behind the finger |
| `servo_release_s` | `1.0` | After this long still, a servo's pulse is turned off so it stops hunting and squeaking; the next move turns it on where it stopped. `0` keeps the pulse on. A servo's own `release_s` (in `servos.pan` / `servos.tilt`) overrides it: the tilt defaults to `0` (it holds the camera's weight; released, the head sank to its stop and snapped back on the next move) |
| `ultrasonic` | `{"echo": 24, "trigger": 23, "max_distance_m": 2.0}` | |
| `line` | `{"left": 22, "middle": 27, "right": 17, "invert": false}` | |
| `battery` | `{"i2c_bus": 1, "address": 0x48, "channel": 0, "adc_vref": 5.2, "r_top": 3000, "r_bottom": 1000, "full_volts": 8.4, "warning_volts": 6.0, "median_window": 5}` | `low_battery` event once below the warning |
| `buzzer` | `{"pin": 18, "octaves": 1, "max_seconds": 2.0}` | tones A4 ± octaves; auto-off after `max_seconds` |
| `lights` | `{"count": 8, "spi_bus": 0, "spi_device": 0, "order": "GRB", "speed_hz": 6400000}` | |
| `camera` | `{"width": 640, "height": 480, "framerate": 30, "bitrate": 2500000, "intra_s": 2}` | used in the `h264_command` the core runs (`rpicam-vid`); `bitrate` in bit/s and `intra_s` (a keyframe every that many seconds) `0` leave the encoder's own |
| `speaker` | `{"device": "auto", "volume": 1.0, "loudness_lufs": -14, "mixer_percent": 100, "rest": true}` | where speech plays: `auto` = the first USB sound card, an ALSA device name, or `off`; `volume` 0 to 4; each clip evened out to `loudness_lufs` and limited (`0` as made); the card's own volume at `mixer_percent` while it talks and muted between clips (`rest`) |

## Commands

* `drive` (the only motion kind): ordinary `{"throttle", "steer"}` (steer + turns right); mecanum
  `{"x", "y", "rotation"}` (x forward, y left, rotation counter-clockwise) or throttle/steer.
* `ptz` `{"pan": -1..1, "tilt": -1..1}`: absolute position, 0 = center, ±1 = the configured limits.
* `actuator`: `pan`, `tilt` (-1..1), `buzzer` (`{"note": "A4"}`, `{"hz": 440}`, `null`/`0` = off),
  `lights` (`{"r", "g", "b"[, "index"]}`, `null` = off).
* `say` (with a speaker and ffmpeg): `{"text", "audio_b64", "mime"}` plays a clip made on OpenVibe (the channel's
  chat TTS, in the voice each person equipped) on the speaker, after the ones before it; `{"text", "skip": true}`
  stops the clip playing and drops the waiting ones. The robot has no voice of its own, so plain text is refused.
  Without a speaker the plugin advertises no `say`. Between clips the card is muted, and the installer's udev rule
  (`/etc/udev/rules.d/71-openvibe-usb-audio-rest.rules`) lets a USB sound card suspend while nothing plays, so a
  speaker's amplifier does not hum while nobody talks; each clip starts after a quarter second of silence while it
  wakes.
* `stop` / `estop` / `halt`: wheels to 0 and buzzer off; servos hold their position (where they are, mid-move). Speech plays on.

Telemetry (2 Hz): `battery {volts, percent, low}`, `sensors {distance_cm, line {left, middle, right}, look {pan, tilt}}`
(`look`: where the head is going or holds, -1..1 as the commands say it; Bot shows it on every look pad) and `faults`
(sensors that failed to open or read; driving keeps working). A PCA9685 failure is a `hardware` fault at setup.

**OLED / `display`:** not supported (deferred). The plugin advertises no `display` capability and drives no OLED; the
`adeept.adr036` profile has no display widget either, so this waits on a profile change rather than shipping a
capability the panel cannot use. A `display` command is nacked like any other unsupported kind.

## Test

```
python3 -m pytest -q plugins/adeept_adr036/tests
```

The tests use the fake backend (no Pi needed). To try the plugin by hand:
`PYTHONPATH=plugins/sdk:plugins/adeept_adr036 python3 -m openvibe_adeept_adr036` and send
`{"op":"hello","config":{"backend":"fake"}}`. Set `OPENVIBE_FAKE_HW_LOG=/path/file.jsonl` to log every fake write.
