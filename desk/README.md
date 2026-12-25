# ov-desk: the lent desktop's Rust helper

`ov-desk` runs inside a lent desktop's sandbox (`--desktops`, [docs/computer.md](../docs/computer.md#lending-whole-desktops-too---desktops-link-v0650)).
It starts the desktop's own X display (Xvfb) and its apps, and answers the computer plugin over the sandbox's pipe:
one JSON line each way on fds 3 and 4.

It speaks exactly the protocol of the Go helper (`openvibe-link desk-display`, `internal/deskdisplay`):

| op | what it does |
| --- | --- |
| `shot` | the screen as a JPEG, `max_width` and `max_bytes` honoured |
| `xdotool` | the input, done in-process through XTest: `mousemove`, `click`, `key`, `type`, `getdisplaygeometry`; anything else goes to the real xdotool |
| `logs` | each program's last output and whether it runs |
| `stop` | ends the desktop |

So the plugin can run either helper. It prefers `ov-desk` where the sandbox sees it (under /usr, /bin or /opt), then
the Link's own binary, then the Python helper.

```sh
ov-desk desk-display WIDTH HEIGHT APPS_JSON        # what the plugin runs (fds 3 and 4 are its pipe)
ov-desk stream -display :0 -fps 15                 # the live screen as H.264 on stdout (the core reads it)
ov-desk publish -whip URL -display :0              # the live screen published over WHIP by ov-desk itself (v0.77)
ov-desk publish -whip URL -- rpicam-vid …          # a camera command's H.264, published the same way (v0.77)
ov-desk browser -- <browser argv>                  # the plugin's browser behind a Rust relay: frames taken here (v0.77)
ov-desk bench -display :99 -seconds 10 -fps 30     # the desk loop timed on a display: one JSON line
```

`ov-desk stream` (v0.75) is the live screen. It writes H.264 (Annex B) to stdout, which the Link's core publishes over WHIP:
- the screen is read through MIT-SHM and turned into I420 in one integer pass, since the openh264 crate's own
  conversion cost more than the encoding;
- OpenH264 encodes it in its screen-content mode;
- it runs at 15 a second, at most 1600 px wide, with a keyframe every 2 seconds;
- SIGUSR1 makes the next frame a keyframe: the Link's core sends it when a viewer asks for one (a PLI, a new viewer).

`ov-desk publish` (v0.77) is the same capture, published over WHIP by ov-desk itself, with no pipe and no Go in
between. The owner asked for Rust wherever it gains at all, and the Go media path (frames, RTP, SRTP) lost to Rust on
every input (docs/computer.md).
- **WebRTC** is [str0m](https://github.com/algesten/str0m): sans-IO, so it is one thread and one UDP socket with no
  async runtime. Its crypto is pure Rust (`rust-crypto`); `--features aws-lc` builds the other backend, and the race
  decided between them.
- **Keys:** the publish key comes in the environment (`OPENVIBE_WHIP_KEY`), never in argv.
- **The core's control:** it drives ov-desk over stdin (`{"pause":true}`, `{"mute":true}`, `{"key":"…"}`,
  `{"voice":"<base64 Opus>"}`) and reads its state on stdout (`{"state":"live"}`, `{"frames":N}`).
- **Keyframes:** a viewer's PLI or FIR makes the next frame an IDR directly.
- **Ending:** it reconnects with backoff and sends DELETE to the WHIP resource when it ends.
- **Exit 3** means no UDP path to the server. The core then falls back to the pipe and its own publisher, which can
  relay through TURN. It does the same for an ov-desk older than v0.77.

## macOS (plan 306, not shipped)

`ov-desk stream` (and `publish`) also builds on macOS. There the screen comes from CGDisplayStream, the window server's
own capture (`desk/src/quartz.rs`):
- each new frame comes with the rectangles that changed. Only those rows are copied out of it, and only the rows changed
  since the last tick go on to the encoder. A still screen costs no copy. Without a list of rectangles, every row is read;
- `-display :N` is the N-th active display (`:0`, the first, is the main one). It is read at its full pixel size, then
  shrunk and encoded as on X11;
- Screen Recording must already be allowed. Without it macOS would send the wallpaper alone, so ov-desk refuses to
  start. A stream macOS stops (a display unplugged, the permission taken back) or one whose frames cannot be read ends
  with an error, not a frozen picture;
- when it ends it prints, for example, `ov-desk quartz: 150 frames, 3.2% of the screen's rows read`: X11 reads 100%;
- Apple deprecated CGDisplayStream in macOS 14 for ScreenCaptureKit, so it is looked up when ov-desk starts, and a macOS
  without it gets an error, not a binary that does not load;
- SIGUSR1 asks for a keyframe, as on Linux. `shot`, `bench` and `desk-display` are still X11 there, and `browser` is
  Linux only.

Nothing uses it yet: the release has no macOS ov-desk, and the computer plugin offers `ov-desk stream` only on an X11
session. CI builds it and runs its tests on macOS, then tries two seconds of a live screen, which a hosted runner may
refuse for want of Screen Recording.

## How it makes pictures

- **Capture.** The screen is read through MIT-SHM, where the X server writes into memory it shares with the helper.
  Where that is refused, it is read over the socket.
- **Encoding.** X's own BGRX pixels go to libjpeg-turbo, loaded at run time like the Go helper's purego load. Where
  the library is missing, a pure-Rust encoder runs.
- **Shrinking.** A narrower picture is shrunk by averaging, so text stays legible. It is the Go helper's algorithm,
  line for line.
- **The ready message** says which paths it took: `capture` (`shm` or `socket`), `encoder` (`libjpeg-turbo` or
  `rust`), and `helper: "ov-desk"`.

## Why Rust

The owner asked for Rust on 2026-11-17 ("the most ultimate maximized optimized efficient agent workers"). A
line-for-line race against the Go helper's loop settled it; the results are in docs/computer.md. Where the C library
does the work they tie. Where our own code does the work (the shrink, frames as fast as they go), Rust used about a
quarter to a third less CPU, with a much lower worst case. It used about 10 MB less memory throughout.

The same crate is where native capture and input go next: Windows (Graphics.Capture/DXGI and SendInput), macOS
(ScreenCaptureKit and CGEvent) and Wayland (PipeWire).

## Building

```sh
cargo test --manifest-path desk/Cargo.toml
cargo build --release --manifest-path desk/Cargo.toml
```

`scripts/dist.sh` builds it for Linux amd64 and arm64. The release, the .deb, the .rpm and the Linux tarballs carry it,
and `install/install.sh` installs it beside `openvibe-link`.
