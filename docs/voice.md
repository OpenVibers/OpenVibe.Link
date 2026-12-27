# Vibe by voice

Say your machine's call word ("hey vibe" unless you chose another), then ask: Vibe, OpenVibe's assistant, answers out
loud on the machine. The question and the answer are also kept in your "Voice on <machine>" chat on openvibe.chat.

## What leaves the machine

Only what you say **after** the call word. The voice plugin listens on the machine itself and recognises speech
locally. Words before the call word are dropped as they are heard, nothing is recorded, and no audio is sent anywhere.
The text of your question goes to OpenVibe.Bot as a `voice_ask` frame (contracts 0.214.0). Bot asks Vibe as you, the
machine's owner, through OpenVibe.Chat, and sends the answer back as `voice_answer` frames. Answers count against your
daily Vibe allowance like any other.

## Turning it on

1. Add the plugin to the Link's config (`config.json`, `plugins`):

   ```json
   { "name": "voice", "config": { "model": "/home/you/vosk-model-small-en-us-0.15", "lang": "en-US" } }
   ```

2. Install what it uses: `pip install vosk`, a model from https://alphacephei.com/vosk/models (the small one for your
   language is enough), `arecord` (alsa-utils) or `parec` (PulseAudio or PipeWire) for the microphone, and something to
   speak with (`espeak-ng`, or Piper with `piper_model` set).
3. On https://openvibe.link/machines, press **Let Vibe answer my voice here** on the machine and choose its call word.
   The Link hears about it in Bot's config at once. **Stop Vibe answering my voice here** turns listening off again.

## Stopping it

`openvibe-link stop` on the machine (or the owner's stop) closes the microphone at once: nothing is heard or sent, and
an answer that arrives afterwards is not spoken (it is still in your chat), not even after a resume or after voice is
turned on again. `openvibe-link resume` opens it again only while **Let Vibe answer my voice here** is still on. Turning
voice off ends a waiting "call word alone" too: after it is on again, the call word is needed again. The Link checks the
switch and the stop again right before each question leaves, so a question heard just before you turned it off or
stopped never goes.

## What this machine shows

`openvibe-link status`, the tray menu and its tooltip, and the local panel show the same voice setting. With voice on and its plugin ready, **set to listen for “hey vibe”** uses your call word; this is not proof that the microphone hardware is working. A local or remote voice stop says **paused by stop** while voice is on; a switched-off setting says **off**, a missing or unready plugin says **not ready**, and a missing current setting says **unavailable**. This readout does not start listening or send the call word to another service.

## Plugin settings

| Setting | Default | What |
|---|---|---|
| `engine` | `vosk` | `vosk` (a local model, from the microphone) or `file` (each new line of `heard_file` is one thing heard: tests, or another recogniser feeding it) |
| `model` | | the Vosk model's directory |
| `lang` | | the language you speak, BCP 47 (`en-US`) |
| `speak` | `auto` | `auto` (Piper when `piper_model` is set, else espeak-ng, else spd-say), `none`, or an argv that reads the text on stdin |
| `piper_model` | | a Piper voice (`.onnx`), spoken through `aplay` |
| `notify` | `true` | also show answers as desktop notifications (notify-send) |
| `follow_up_s` | `8` | after the call word alone, how long the next thing you say counts as the question |

The call word counts only when said whole ("hey vibration" is not "hey vibe"). Speech-to-text's other spellings of a
greeting count ("okay vibe", "hi vibe"), as does the plural ("hey vibes").

## Local text-to-audio (separate from listening and playback)

A local Python caller can opt in by setting `local_tts: true` alongside the owner-configured
`piper_model` (an installed Piper ONNX voice and its JSON sidecar); no model or dependency is downloaded,
and the default is off. `Voice.list_local_voices()` returns the configured voice ID and sample rate when
available; `Voice.synthesize_local(text, voice_id="piper")` returns complete mono PCM WAV bytes
without playing, recording, transmitting or saving the audio. Unknown voices, empty/malformed text,
text over 4,000 UTF-8 bytes, unavailable or incomplete audio, output over 4 MiB, and synthesis over
30 seconds are refused. One render runs at a time (another is refused as busy). A render belongs to the
stop/config generation it was admitted under: the platform's Stop or a latched stop (even one already resumed), a config refresh,
or a change to `local_tts` or `piper_model`, before the render slot is taken or before the audio is returned, refuses
it and its audio is discarded. The voice plugin does not advertise or accept this as a remote command:
cross-service speech admission and playback are separate work requiring the released contract.
