"""Read-aloud on the owner's own machine (bot.command@1 1.2.0, plan 141): the ai plugin answers a speech request from
the machine's own OpenAI-compatible /v1/audio/speech server, says so in its capabilities (ai.speech, ai.voices), and
does nothing of the kind until the owner sets it up. Against a fake Kokoro-style speech server and a fake chat server."""
import base64
import http.server
import io
import json
import os
import socketserver
import sys
import threading
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_plugin import Runtime  # noqa: E402
from openvibe_ai import Ai  # noqa: E402

SOUND = b"ID3\x04fake mp3 frames \x00\xff"
# More sound than fits in the core's 512 KB answer once it is base64.
HUGE = 400 * 1024
OWNER = {"subject": "usr_owner", "role": "owner"}


class ChatServer(http.server.BaseHTTPRequestHandler):
    """The machine's chat model server (Ollama-like), with one model."""
    def do_GET(self):
        body = json.dumps({"data": [{"id": "llama3.1:8b"}]}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *a):
        pass


class SpeechServer(http.server.BaseHTTPRequestHandler):
    """Kokoro-FastAPI's shape: POST /v1/audio/speech → the audio bytes. A word in the text picks a misbehaviour."""
    seen = []
    hold = threading.Event()
    held = threading.Event()

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        SpeechServer.seen.append((self.path, body))
        text = body.get("input", "")
        if text.startswith("hold"):
            SpeechServer.held.set()
            SpeechServer.hold.wait(5)
        status, kind, audio = 200, "audio/mpeg", SOUND
        if text == "broken":
            status, kind, audio = 500, "application/json", b'{"error": "no such voice"}'
        elif text == "json":
            kind, audio = "application/json", b'{"detail": "queued"}'
        elif text == "silent":
            audio = b""
        elif text == "huge":
            audio = b"\x00" * HUGE
        elif text == "cut":
            # The server promises more sound than it sends, then closes the connection.
            self.send_response(200)
            self.send_header("Content-Type", kind)
            self.send_header("Content-Length", str(len(SOUND) * 2))
            self.end_headers()
            self.wfile.write(SOUND)
            return
        elif text == "cut chunked":
            # A chunked reply that breaks off inside its first chunk.
            self.send_response(200)
            self.send_header("Content-Type", kind)
            self.send_header("Transfer-Encoding", "chunked")
            self.end_headers()
            self.wfile.write(b"%x\r\n" % (len(SOUND) * 2) + SOUND)
            return
        self.send_response(status)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(audio)))
        self.end_headers()
        self.wfile.write(audio)

    def log_message(self, *a):
        pass


class Out(io.StringIO):
    def msgs(self):
        return [json.loads(x) for x in self.getvalue().splitlines() if x]

    def wait_for(self, pred, timeout=10):
        end = time.monotonic() + timeout
        while time.monotonic() < end:
            found = [m for m in self.msgs() if pred(m)]
            if found:
                return found[0]
            time.sleep(0.02)
        raise AssertionError("no such message: %s" % self.getvalue()[-500:])


class SpeechTest(unittest.TestCase):
    def setUp(self):
        self.chat = self.serve(ChatServer)
        self.voice = self.serve(SpeechServer)
        SpeechServer.seen = []
        SpeechServer.hold.clear()
        SpeechServer.held.clear()
        self.addCleanup(SpeechServer.hold.set)

    def serve(self, handler):
        srv = socketserver.ThreadingTCPServer(("127.0.0.1", 0), handler)
        srv.daemon_threads = True
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        return "http://127.0.0.1:%d" % srv.server_address[1]

    def config(self, **speech):
        return {"endpoint": self.chat, "speech": {"endpoint": self.voice, "voices": ["af_heart", "bm_george"], **speech}}

    def boot(self, config):
        self.out = Out()
        self.p = Ai()
        self.p.log = lambda *a: None
        self.rt = Runtime(self.p, infile=io.StringIO(""), outfile=self.out)
        self.rt.feed_line(json.dumps({"op": "hello", "config": config}))
        self.n = 0
        return self.out.msgs()

    def send(self, value, operator=OWNER):
        self.n += 1
        cid = "s%d" % self.n
        line = {"op": "command", "id": cid, "kind": "ai", "value": value, "deadline_ms": 30000}
        if operator is not None:
            line["operator"] = operator
        self.rt.feed_line(json.dumps(line))
        return cid

    def ask(self, value, operator=OWNER):
        cid = self.send(value, operator)
        return self.out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"))

    def read(self, text="The build passed.", **more):
        return {"model": "kokoro", "input": text, "voice": "af_heart", **more}

    def test_off_until_the_owner_sets_it_up(self):
        caps = self.boot({"endpoint": self.chat})[0]["capabilities"]["ai"]
        self.assertNotIn("speech", caps)
        self.assertNotIn("voices", caps)
        self.assertEqual(caps["models"], ["llama3.1:8b"])
        r = self.ask(self.read())
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "unsupported"), r)
        self.assertEqual(SpeechServer.seen, [], "no speech server is ever tried")

    def test_reads_one_answer_aloud_for_the_owner(self):
        caps = self.boot(self.config())[0]["capabilities"]["ai"]
        self.assertIs(caps["speech"], True)
        self.assertEqual(caps["voices"], ["af_heart", "bm_george"])
        self.assertEqual(caps["models"], ["llama3.1:8b", "kokoro"])
        self.assertNotIn("kokoro", caps["offer"]["models"], "a voice is never offered to the network")
        r = self.ask(self.read(speed=1.25))
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(set(r["data"]), {"model", "voice", "mime_type", "audio"})
        self.assertEqual((r["data"]["model"], r["data"]["voice"], r["data"]["mime_type"]), ("kokoro", "af_heart", "audio/mpeg"))
        self.assertEqual(base64.b64decode(r["data"]["audio"]), SOUND)
        self.assertEqual(SpeechServer.seen, [("/v1/audio/speech", {"model": "kokoro", "input": "The build passed.", "voice": "af_heart",
                                                                   "speed": 1.25, "response_format": "mp3"})])
        r = self.ask({"model": "kokoro", "input": "Done.", "voice": "bm_george"})
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(SpeechServer.seen[-1][1]["speed"], 1, "the person's speed is 1 when it is not sent")

    def test_own_use_where_counts_the_speech_server(self):
        # ai.uses.own.where (AW-03) counts every server the owner's own words go to: a finished answer read aloud goes
        # to the speech server, so one elsewhere on the owner's network must not leave it saying "this machine".
        caps = self.boot({"endpoint": self.chat})[0]["capabilities"]["ai"]
        self.assertEqual(caps["uses"]["own"]["where"], "this machine")
        caps = self.boot(self.config())[0]["capabilities"]["ai"]
        self.assertEqual(caps["uses"]["own"]["where"], "this machine", "a speech server on loopback stays this machine")
        caps = self.boot({"endpoint": self.chat, "speech": {"endpoint": "http://192.168.7.20:8880", "voices": ["af_heart"]}})[0]["capabilities"]["ai"]
        self.assertIs(caps["speech"], True)
        self.assertEqual(caps["uses"]["own"]["where"], "your network")
        self.assertIn("your own network", caps["uses"]["own"]["says"])
        self.assertNotIn("kokoro", caps["uses"]["own"]["models"], "the speech model answers no chat")
        self.assertFalse(caps["uses"]["sharing"]["on"], "read-aloud never turns sharing on")
        self.assertEqual(SpeechServer.seen, [])

    def test_refused_before_the_speech_server_is_contacted(self):
        self.boot(self.config())
        for value, operator, code in (
                (self.read(), {"subject": "usr_friend", "role": "operator"}, "not_allowed"),
                (self.read(), None, "not_allowed"),
                ({**self.read(), "model": "community/kokoro"}, OWNER, "not_allowed"),
                (self.read(community=True), OWNER, "not_allowed"),
                (self.read(volume=0.5), OWNER, "bad_value"),
                (self.read(speed=4), OWNER, "bad_value"),
                (self.read(speed=True), OWNER, "bad_value"),
                (self.read("x" * 1001), OWNER, "bad_value"),
                (self.read("   "), OWNER, "bad_value"),
                (self.read(voice="nl_someone"), OWNER, "bad_value"),
                ({**self.read(), "model": "llama3.1:8b"}, OWNER, "bad_value"),
                ({**self.read(), "input": ["a", "list"]}, OWNER, "bad_value"),
                ({**self.read(), "messages": [{"role": "user", "content": "hi"}]}, OWNER, "bad_value")):
            r = self.ask(value, operator)
            self.assertEqual((r["op"], r.get("fault_code")), ("nack", code), (value, operator, r))
        self.assertEqual(SpeechServer.seen, [])
        r = self.ask({"model": "kokoro", "messages": [{"role": "user", "content": "hi"}]})
        self.assertEqual(r["op"], "nack", "the speech model is not a chat model")

    def test_a_second_reading_while_one_runs_is_busy_and_a_change_meanwhile_is_not_sent(self):
        self.boot(self.config())
        first = self.send(self.read("hold this one"))
        self.assertTrue(SpeechServer.held.wait(5))
        r = self.ask(self.read())
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), "another reading is refused, never queued")
        # The owner turns read-aloud off while the first is read: its sound is not sent.
        self.p._configure({"endpoint": self.chat})
        SpeechServer.hold.set()
        r = self.out.wait_for(lambda m: m.get("id") == first and m.get("op") in ("ack", "nack"))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), r)
        self.assertNotIn("audio", json.dumps(r))
        r = self.ask(self.read())
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "unsupported"), "and it stays off")

    def test_off_then_on_discards_old_reading(self):
        self.boot(self.config())
        first = self.send(self.read("hold this one"))
        self.assertTrue(SpeechServer.held.wait(5))
        # The owner turns read-aloud off and on again with the very same settings while the first is read: the
        # reading from before Off stays cancelled, its sound is never sent.
        self.p._configure({"endpoint": self.chat})
        self.p._configure(self.config())
        SpeechServer.hold.set()
        r = self.out.wait_for(lambda m: m.get("id") == first and m.get("op") in ("ack", "nack"))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), r)
        self.assertNotIn("audio", json.dumps(r))
        # A reading asked for after it is on again is read.
        self.assertEqual(self.ask(self.read())["op"], "ack")

    def test_the_same_setup_applied_again_keeps_a_reading(self):
        self.boot(self.config())
        first = self.send(self.read("hold this one"))
        self.assertTrue(SpeechServer.held.wait(5))
        # The config checked again unchanged (as the plugin does on its own), read-aloud never off: the reading goes on.
        self.p._configure(self.config())
        self.p._configure_again()
        SpeechServer.hold.set()
        r = self.out.wait_for(lambda m: m.get("id") == first and m.get("op") in ("ack", "nack"))
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(base64.b64decode(r["data"]["audio"]), SOUND)

    def test_a_server_that_fails_is_said_never_an_empty_reading(self):
        self.boot(self.config())
        for text, code in (("broken", "hardware"), ("json", "hardware"), ("silent", "hardware"), ("huge", "bad_value")):
            r = self.ask(self.read(text))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", code), (text, r))
        # Sound that was cut off is not a reading: it fails at once, and the slot is free for the next one.
        for text in ("cut", "cut chunked"):
            r = self.ask(self.read(text))
            self.assertEqual((r["op"], r.get("fault_code")), ("nack", "hardware"), (text, r))
            self.assertNotIn("audio", json.dumps(r))
        self.assertEqual(self.ask(self.read())["op"], "ack")
        msgs = self.boot({"endpoint": self.chat, "speech": {"endpoint": "http://127.0.0.1:9", "voices": ["af_heart"]}})
        r = self.ask(self.read())
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "hardware"), (msgs, r))

    def test_a_bad_setup_is_refused_whole(self):
        for speech, words in (({"endpoint": "http://8.8.8.8:8880", "voices": ["af_heart"]}, "own network"),
                              ({"endpoint": self.voice}, "speech.voices"),
                              ({"endpoint": self.voice, "voices": ["af heart!"]}, "speech.voices"),
                              ({"endpoint": self.voice, "voices": ["af_heart"], "format": "flac"}, "speech.format"),
                              ({"endpoint": self.voice, "voices": ["af_heart"], "volume": 2}, "no setting volume")):
            msgs = self.boot({"endpoint": self.chat, "speech": speech})
            fault = [m for m in msgs if m.get("op") == "fault"]
            self.assertTrue(fault and words in fault[0]["message"], (speech, msgs))
        self.assertEqual(SpeechServer.seen, [])


if __name__ == "__main__":
    unittest.main()
