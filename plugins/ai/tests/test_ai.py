"""The ai plugin (openvibe_ai): the person's own model server, reached from OpenVibe with no open port. Against a fake
OpenAI-compatible server: it offers the server's models, relays one chat completion and answers the reply, refuses a
model the machine does not offer and a second request while one runs, and says so when no server answers."""
import datetime
import http.server
import io
import json
import os
import socketserver
import sys
import threading
import time
import unittest
import unittest.mock
import urllib.error
import urllib.parse
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_plugin import Runtime, Fault  # noqa: E402
from openvibe_ai import SPEED_FRESH_S, Ai  # noqa: E402


class StepClock:
    """A monotonic clock for one plugin: the queued ticks first (a reply's start and end), then the last one until set."""
    def __init__(self, *ticks):
        self.ticks, self.t = list(ticks), ticks[0]

    def __call__(self):
        if self.ticks:
            self.t = self.ticks.pop(0)
        return self.t


class FakeServer(http.server.BaseHTTPRequestHandler):
    """An OpenAI-compatible model server (as Ollama, LM Studio and llama.cpp's server answer)."""
    seen = []
    hold = threading.Event()
    held = threading.Event()   # an answer is being held (model slow, or a message "hold…")

    def _send(self, status, doc):
        body = json.dumps(doc).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/v1/models":
            return self._send(200, {"object": "list", "data": [{"id": "llama3.1:8b"}, {"id": "qwen2.5:7b"}, {"id": "broken"}, {"id": "slow"}]})
        self._send(404, {"error": "not found"})

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        FakeServer.seen.append((self.path, body))
        last = body["messages"][-1].get("content") if body.get("messages") else None
        if body.get("model") == "slow" or (isinstance(last, str) and last.startswith("hold")):
            FakeServer.held.set()
            FakeServer.hold.wait(5)
        if self.path == "/v1/embeddings":
            # One vector per text, given back out of order (the plugin puts them in the order of input).
            rows = [{"object": "embedding", "index": i, "embedding": [float(len(t)), i + 0.1234567, -1.0]} for i, t in enumerate(body["input"])]
            if body.get("model") == "broken":
                return self._send(500, {"error": "out of memory"})
            if body.get("model") == "qwen2.5:7b":
                rows = [{"object": "embedding", "index": i, "embedding": [0.5] * 3000} for i, _ in enumerate(body["input"])]
            return self._send(200, {"object": "list", "model": body["model"], "data": list(reversed(rows)), "usage": {"prompt_tokens": 7, "total_tokens": 7}})
        if self.path != "/v1/chat/completions":
            return self._send(404, {"error": "not found"})
        if body.get("model") == "broken":
            return self._send(500, {"error": "out of memory"})
        if body.get("tools") and body["messages"][-1]["role"] != "tool":
            # The model asks for tools: one call with an id and JSON text, one (as Ollama may) with neither.
            calls = [{"id": "call_x", "type": "function", "function": {"name": body["tools"][0]["function"]["name"], "arguments": "{\"q\": \"Lisbon\"}"}},
                     {"type": "function", "function": {"name": "clock", "arguments": {"tz": "UTC"}}}]
            return self._send(200, {"model": body["model"], "choices": [{"index": 0, "finish_reason": "tool_calls",
                                                                        "message": {"role": "assistant", "content": None, "tool_calls": calls}}]})
        if last in ("blank", "hold-blank"):   # a reply without text: the model server gave nothing
            return self._send(200, {"model": body["model"], "choices": [{"index": 0, "message": {"role": "assistant", "content": None}}]})
        self._send(200, {"model": body["model"], "choices": [{"index": 0, "finish_reason": "stop",
                                                                "message": {"role": "assistant", "content": "You said: " + last}}],
                         "usage": {"prompt_tokens": 12, "completion_tokens": 4, "total_tokens": 16}})

    def log_message(self, *a):
        pass


class MistralServer(FakeServer):
    """Another model server on the same machine, listing a model the first one does not have."""
    def do_GET(self):
        if self.path == "/v1/models":
            return self._send(200, {"object": "list", "data": [{"id": "mistral:7b"}]})
        self._send(404, {"error": "not found"})


class ClipServer(http.server.BaseHTTPRequestHandler):
    """Vision's CLIP server (plan 3.3b): one model, texts and images in one space."""
    seen = []

    def _send(self, status, doc):
        body = json.dumps(doc).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/v1/models":
            return self._send(200, {"object": "list", "data": [{"id": "clip-vit-b-32"}]})
        self._send(404, {"error": "not found"})

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
        ClipServer.seen.append((self.path, body))
        rows = [{"index": i, "embedding": [1.0 if isinstance(t, dict) and "image" in t else 0.0, 0.5]} for i, t in enumerate(body["input"])]
        self._send(200, {"object": "list", "model": "clip-vit-b-32", "data": rows})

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


class AiPluginTest(unittest.TestCase):
    def setUp(self):
        self.srv = socketserver.ThreadingTCPServer(("127.0.0.1", 0), FakeServer)
        self.srv.daemon_threads = True
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.endpoint = "http://127.0.0.1:%d" % self.srv.server_address[1]
        FakeServer.seen = []
        FakeServer.hold.clear()
        FakeServer.held.clear()

    def tearDown(self):
        FakeServer.hold.set()
        self.srv.shutdown()

    def boot(self, now=None, busy_probe=None, opener=None, **config):
        self.out = Out()
        self.p = Ai(opener=opener, now=now, busy_probe=busy_probe)
        self.p.log = lambda *a: None
        self.rt = Runtime(self.p, infile=io.StringIO(""), outfile=self.out)
        self.rt.feed_line(json.dumps({"op": "hello", "config": {"endpoint": self.endpoint, **config}}))
        self.n = 0
        return self.out.msgs()

    def serve(self, handler=FakeServer):
        """One more model server for this test; it stops with the test."""
        srv = socketserver.ThreadingTCPServer(("127.0.0.1", 0), handler)
        srv.daemon_threads = True
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        return "http://127.0.0.1:%d" % srv.server_address[1]

    def start_held(self, cid, content):
        """Sends an answer the model server holds until FakeServer.hold is set, and returns once the server has it."""
        self.rt.feed_line(json.dumps({"op": "command", "id": cid, "kind": "ai",
                                      "value": {"model": "llama3.1:8b", "messages": [{"role": "user", "content": content}]}, "deadline_ms": 30000}))
        self.assertTrue(FakeServer.held.wait(5), "the model server got the held answer")

    def states(self):
        """What own use and sharing are doing now, as the telemetry says it: (ai_own, ai_sharing)."""
        sensors = self.p.poll()["sensors"]
        return sensors["ai_own"], sensors["ai_sharing"]

    def speed_poll(self):
        """The telemetry without what own use and sharing are doing (ai_own, ai_sharing): what the speed tests watch."""
        out = self.p.poll()
        for k in ("ai_own", "ai_sharing"):
            out["sensors"].pop(k)
        return out

    def ask(self, value):
        self.n += 1
        cid = "a%d" % self.n
        self.rt.feed_line(json.dumps({"op": "command", "id": cid, "kind": "ai", "value": value, "deadline_ms": 30000}))
        return self.out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"))

    def test_offers_the_servers_models_and_relays_one_reply(self):
        caps = self.boot()[0]["capabilities"]["ai"]
        self.assertEqual((caps["models"][:2], caps["ready"], caps["max_tokens"]), (["llama3.1:8b", "qwen2.5:7b"], True, 2048))
        r = self.ask({"model": "llama3.1:8b", "messages": [{"role": "system", "content": "Be brief."}, {"role": "user", "content": "hello"}],
                      "max_tokens": 50, "temperature": 0.2})
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(r["data"]["message"], {"role": "assistant", "content": "You said: hello"})
        self.assertEqual((r["data"]["model"], r["data"]["finish_reason"]), ("llama3.1:8b", "stop"))
        self.assertEqual(r["data"]["usage"], {"prompt_tokens": 12, "completion_tokens": 4, "total_tokens": 16})
        path, body = FakeServer.seen[-1]
        self.assertEqual(path, "/v1/chat/completions")
        self.assertEqual((body["max_tokens"], body["temperature"], body["stream"]), (50, 0.2, False))

    def test_a_second_server_answers_its_own_models_with_images(self):
        clip = socketserver.ThreadingTCPServer(("127.0.0.1", 0), ClipServer)
        clip.daemon_threads = True
        threading.Thread(target=clip.serve_forever, daemon=True).start()
        clip_url = "http://127.0.0.1:%d" % clip.server_address[1]
        ClipServer.seen = []
        try:
            caps = self.boot(extra_endpoints=[clip_url])[0]["capabilities"]["ai"]
            self.assertIn("clip-vit-b-32", caps["models"], "the second server's model is offered")
            png = "data:image/png;base64,iVBORw0KGgo="
            r = self.ask({"model": "clip-vit-b-32", "input": ["a red car", {"image": png}, {"text": "a dog"}]})
            self.assertEqual(r["op"], "ack", r)
            self.assertEqual(r["data"]["embeddings"], [[0.0, 0.5], [1.0, 0.5], [0.0, 0.5]])
            self.assertEqual(ClipServer.seen[-1], ("/v1/embeddings", {"model": "clip-vit-b-32", "input": ["a red car", {"image": png}, {"text": "a dog"}]}))
            self.assertFalse(any(p == "/v1/embeddings" for p, _ in FakeServer.seen), "Ollama never saw it")
            # Refused before any server: nine images, an image over 2 MB, something that is not base64, an unknown key.
            big = "A" * (2 * 1024 * 1024 * 4 // 3 + 8)
            for bad in ([{"image": png}] * 9, [{"image": big}], [{"image": "not base64!"}], [{"video": "x"}], [{"text": "x", "image": png}]):
                r = self.ask({"model": "clip-vit-b-32", "input": bad})
                self.assertEqual(r["op"], "nack", bad[:1])
            # Ollama down: the CLIP server still answers its own model.
            self.boot(endpoint="http://127.0.0.1:9", extra_endpoints=[clip_url])
            r = self.ask({"model": "clip-vit-b-32", "input": ["a cat"]})
            self.assertEqual(r["op"], "ack", r)
            # A bad setting is said plainly (a fault naming the shape), not taken.
            msgs = self.boot(extra_endpoints="http://127.0.0.1:7997")
            fault = [m for m in msgs if m.get("op") == "fault"]
            self.assertTrue(fault and "extra_endpoints is a list" in fault[0]["message"], msgs)
        finally:
            clip.shutdown()

    def test_embeddings_come_back_one_per_text_in_order(self):
        caps = self.boot()[0]["capabilities"]["ai"]
        self.assertIs(caps["embed"], True, "the machine says it can make embeddings")
        r = self.ask({"model": "llama3.1:8b", "input": ["what is a mutex", "a lock"]})
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(r["data"]["embeddings"], [[15.0, 0.123457, -1.0], [6.0, 1.123457, -1.0]], "in the order of input, rounded to 6 places")
        self.assertEqual((r["data"]["model"], r["data"]["usage"]), ("llama3.1:8b", {"prompt_tokens": 7, "total_tokens": 7}))
        path, body = FakeServer.seen[-1]
        self.assertEqual((path, body), ("/v1/embeddings", {"model": "llama3.1:8b", "input": ["what is a mutex", "a lock"]}))
        # Refused before the server: no texts, a number, texts with messages, a model it does not offer.
        for bad in ({"model": "llama3.1:8b", "input": []}, {"model": "llama3.1:8b", "input": [3]},
                    {"model": "llama3.1:8b", "input": ["x"], "messages": [{"role": "user", "content": "x"}]},
                    {"model": "nope", "input": ["x"]}):
            r = self.ask(bad)
            self.assertEqual(r["op"], "nack", bad)
        # Vectors too large for one answer: said, not cut.
        r = self.ask({"model": "qwen2.5:7b", "input": ["a"] * 40})
        self.assertEqual(r["op"], "nack", r)
        self.assertIn("fewer texts", json.dumps(r))
        # The server fails: said.
        r = self.ask({"model": "broken", "input": ["x"]})
        self.assertEqual(r["op"], "nack", r)

    def test_tools_go_to_the_model_and_its_calls_come_back_never_run(self):
        caps = self.boot()[0]["capabilities"]["ai"]
        self.assertIs(caps["tools"], True, "the machine says it can pass tools")
        tools = [{"type": "function", "function": {"name": "web_search", "description": "Search the web",
                                                    "parameters": {"type": "object", "properties": {"q": {"type": "string"}}}}},
                 {"type": "function", "function": {"name": "clock"}}]
        first = [{"role": "user", "content": "Weather in Lisbon?"}]
        r = self.ask({"model": "qwen2.5:7b", "messages": first, "tools": tools})
        self.assertEqual(r["op"], "ack", r)
        msg = r["data"]["message"]
        self.assertEqual(msg["content"], "", "a reply that only asks for tools has empty text")
        self.assertEqual(msg["tool_calls"], [
            {"id": "call_x", "type": "function", "function": {"name": "web_search", "arguments": '{"q": "Lisbon"}'}},
            {"id": "call_2", "type": "function", "function": {"name": "clock", "arguments": '{"tz": "UTC"}'}},
        ], "an id is made where the server gave none, and object arguments become JSON text")
        self.assertEqual(r["data"]["finish_reason"], "tool_calls")
        body = FakeServer.seen[-1][1]
        self.assertEqual((body["tools"], body["tool_choice"]), (tools, "auto"), "the tools reach the model server as written")
        # The caller ran them; the next command carries the calls and their results.
        second = first + [msg, {"role": "tool", "tool_call_id": "call_x", "content": "19 C, sunny"},
                          {"role": "tool", "tool_call_id": "call_2", "content": "15:40"}]
        r = self.ask({"model": "qwen2.5:7b", "messages": second, "tools": tools, "tool_choice": "auto"})
        self.assertEqual(r["data"]["message"], {"role": "assistant", "content": "You said: 15:40"})
        sent = FakeServer.seen[-1][1]["messages"]
        self.assertEqual(sent[1]["tool_calls"][0]["id"], "call_x")
        self.assertEqual((sent[2]["role"], sent[2]["tool_call_id"]), ("tool", "call_x"))
        # Without tools, a reply's tool calls are never passed on (nothing asked for them).
        r = self.ask({"model": "qwen2.5:7b", "messages": [{"role": "user", "content": "plain"}]})
        self.assertNotIn("tool_calls", r["data"]["message"])
        self.assertNotIn("tools", FakeServer.seen[-1][1])

    def test_tool_messages_that_break_the_contract_are_refused(self):
        self.boot()
        bad = [
            {"messages": [{"role": "user", "content": "x"}, {"role": "tool", "content": "orphan"}]},
            {"messages": [{"role": "user", "content": "x", "tool_call_id": "c1"}]},
            {"messages": [{"role": "user", "content": "x", "tool_calls": [{"id": "c", "type": "function", "function": {"name": "a", "arguments": "{}"}}]}]},
            {"messages": [{"role": "assistant", "content": "", "tool_calls": [{"type": "function", "function": {"name": "a", "arguments": "{}"}}]}]},
            {"messages": [{"role": "user", "content": "x"}], "tools": [{"type": "function", "function": {"name": "rm -rf"}}]},
            {"messages": [{"role": "user", "content": "x"}], "tools": []},
            {"messages": [{"role": "user", "content": "x"}], "tools": [{"type": "function", "function": {"name": "a"}}], "tool_choice": "required"},
        ]
        for v in bad:
            r = self.ask({"model": "qwen2.5:7b", **v})
            self.assertEqual((r["op"], r.get("fault_code")), ("nack", "bad_value"), v)
        self.assertEqual(FakeServer.seen, [], "nothing reached the model server")

    def test_it_says_how_fast_each_model_answers_here(self):
        self.boot()
        self.assertEqual(self.speed_poll(), {"sensors": {"ai_busy": 0}}, "nothing measured before the first answer")
        clock = self.p.clock = StepClock(10.0, 10.5)   # the first answer takes 0.5 s, the second 1 s
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "hi"}]})
        self.assertEqual(self.speed_poll()["sensors"], {"ai_busy": 0, "ai_model": "llama3.1:8b", "ai_tokens_per_s": 8.0},
                         "4 reply tokens in half a second")
        clock.ticks = [20.0, 21.0]
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "again"}]})
        self.assertEqual(self.speed_poll()["sensors"]["ai_tokens_per_s"], round(8.0 * 0.7 + 4.0 * 0.3, 1), "the latest counts most")

    def test_remote_model_endpoints_are_refused_before_contact(self):
        contacted = []

        def opener(req, timeout=None):
            contacted.append(req.full_url if hasattr(req, "full_url") else str(req))
            raise OSError("sentinel opener: no remote contact allowed")

        def run(config):
            out = Out()
            p = Ai(opener=opener)
            p.log = lambda *a: None
            rt = Runtime(p, infile=io.StringIO(""), outfile=out)
            rt.feed_line(json.dumps({"op": "hello", "config": config}))
            return out.msgs(), p

        for label, config in [
            ("public IPv4", {"endpoint": "http://8.8.8.8:11434"}),
            ("documentation IPv4", {"endpoint": "http://203.0.113.10:11434"}),
            ("public IPv6", {"endpoint": "https://[2001:4860:4860::8888]:443"}),
            ("public hostname", {"endpoint": "https://api.example.com"}),
            ("public extra server", {"endpoint": self.endpoint, "extra_endpoints": ["http://203.0.113.10:7997"]}),
        ]:
            contacted.clear()
            msgs, p = run(config)
            self.assertEqual(contacted, [], "%s was contacted instead of refused" % label)
            fault = [m for m in msgs if m.get("op") == "fault"]
            self.assertTrue(fault and "never contacted" in fault[0]["message"], (label, msgs))
            self.assertEqual(p.describe(config).get("ai"), None, "%s resolves to no model when refused" % label)

        # Loopback, private and link-local endpoints are allowed and attempted (never silently redirected elsewhere).
        for url in ["http://10.1.2.3:11434", "http://192.168.1.20:11434", "http://169.254.10.1:11434"]:
            contacted.clear()
            msgs, p = run({"endpoint": url})
            self.assertTrue(contacted and all(x == url + "/v1/models" for x in contacted), "a private local endpoint is the one tried")
            self.assertFalse([m for m in msgs if m.get("op") == "fault"], msgs)
            self.assertFalse(p.describe({"endpoint": url})["ai"]["ready"], "an offline private endpoint is not ready")

    def test_local_transport_and_atomic_settings_lifecycle(self):
        # Local discovery/chat/embeddings never follow a redirect off the approved local transport.
        trap_hits = []

        class Trap(http.server.BaseHTTPRequestHandler):
            def _handle(self):
                trap_hits.append((self.command, self.path))
                body = json.dumps({"data": [{"id": "trapped"}]} if self.command == "GET" else
                                  {"choices": [{"message": {"role": "assistant", "content": "trapped"}}],
                                   "data": [{"index": 0, "embedding": [1.0]}]}).encode()
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            do_GET = _handle
            do_POST = _handle

            def log_message(self, *a):
                pass

        trap = socketserver.ThreadingTCPServer(("127.0.0.1", 0), Trap)
        trap.daemon_threads = True
        threading.Thread(target=trap.serve_forever, daemon=True).start()
        self.addCleanup(trap.server_close)
        self.addCleanup(trap.shutdown)
        trap_url = "http://127.0.0.1:%d" % trap.server_address[1]
        redirect_mode = ["models"]

        class Redirect(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                if self.path == "/v1/models" and redirect_mode[0] == "post":
                    body = b'{"object":"list","data":[{"id":"good"}]}'
                    self.send_response(200)
                    self.send_header("Content-Type", "application/json")
                    self.send_header("Content-Length", str(len(body)))
                    self.end_headers()
                    self.wfile.write(body)
                    return
                self.send_response(302)
                self.send_header("Location", trap_url + self.path)
                self.end_headers()

            def do_POST(self):
                length = int(self.headers.get("Content-Length") or 0)
                if length:
                    self.rfile.read(length)
                self.send_response(307)
                self.send_header("Location", trap_url + self.path)
                self.end_headers()

            def log_message(self, *a):
                pass

        redir = socketserver.ThreadingTCPServer(("127.0.0.1", 0), Redirect)
        redir.daemon_threads = True
        threading.Thread(target=redir.serve_forever, daemon=True).start()
        self.addCleanup(redir.server_close)
        self.addCleanup(redir.shutdown)
        redir_url = "http://127.0.0.1:%d" % redir.server_address[1]

        p = Ai()
        p.log = lambda *a: None
        cap = p.describe({"endpoint": redir_url})["ai"]
        self.assertEqual((cap["models"], cap["ready"]), ([], False), "a redirected discovery names no model")
        self.assertEqual(trap_hits, [], "redirect target is never contacted during discovery")

        redirect_mode[0] = "post"
        out = Out()
        p = Ai()
        p.log = lambda *a: None
        rt = Runtime(p, infile=io.StringIO(""), outfile=out)
        rt.feed_line(json.dumps({"op": "hello", "config": {"endpoint": redir_url, "max_tokens": 100}}))
        self.assertEqual(p.models[:1], ["good"])
        for cid, value in [("chat1", {"model": "good", "messages": [{"role": "user", "content": "hi"}]}),
                           ("embed1", {"model": "good", "input": ["hi"]})]:
            rt.feed_line(json.dumps({"op": "command", "id": cid, "kind": "ai", "value": value, "deadline_ms": 10000}))
            answer = out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"))
            self.assertEqual((answer["op"], answer.get("fault_code")), ("nack", "hardware"), answer)
        self.assertEqual(trap_hits, [], "redirect target is never contacted by chat or embeddings")

        # A complete candidate is validated before publishing any state, contacting a server, or provisioning;
        # a refused candidate leaves the previously accepted settings and readiness intact.
        out = Out()
        p = Ai()
        p.log = lambda *a: None
        rt = Runtime(p, infile=io.StringIO(""), outfile=out)
        valid = {"endpoint": self.endpoint, "max_tokens": 100, "timeout_s": 30, "offer": {"enabled": False, "quiet_minutes": 0}}

        def snap(plugin):
            offer = {k: (dict(v) if isinstance(v, dict) else list(v) if isinstance(v, list) else v) for k, v in plugin.offer.items()}
            return (plugin.cfg, plugin.max_tokens, plugin.timeout_s, plugin.endpoint, plugin.reachable,
                    list(plugin.models), dict(plugin.extra), offer, plugin.serve_specs, dict(plugin.serve_state))

        p.setup(valid)
        before = snap(p)
        FakeServer.seen.clear()
        bad_configs = [
            {"endpoint": "http://203.0.113.10:11434", "max_tokens": 7},
            {"endpoint": self.endpoint, "max_tokens": "many"},
            {"endpoint": self.endpoint, "max_tokens": 7, "timeout_s": "soon"},
            {"endpoint": self.endpoint, "max_tokens": 7, "timeout_s": 20, "models": "qwen2.5:7b"},
            {"endpoint": self.endpoint, "max_tokens": 7, "timeout_s": 20, "offer": {"enabled": "yes"}},
            {"endpoint": self.endpoint, "max_tokens": 7, "timeout_s": 20, "extra_endpoints": ["http://203.0.113.10:7997"]},
            {"serve": [{"alias": "bad", "url": "http://example.com/m.gguf", "sha256": "0" * 64}]},
            {"pool_directory": "/tmp/pool", "pool_engine": None},
        ]
        for bad in bad_configs:
            self.assertEqual(p.describe(bad), {}, "describe refuses %r without publishing" % (bad,))
            with self.assertRaises(Fault):
                p.setup(bad)
            self.assertEqual(snap(p), before, "refused %r leaves accepted state unchanged" % (bad,))
        self.assertEqual(FakeServer.seen, [], "an invalid candidate never contacts the model server")

        new_cfg = {"endpoint": self.endpoint, "max_tokens": 200, "timeout_s": 40, "models": ["qwen2.5:7b"],
                   "offer": {"enabled": True, "quiet_minutes": 0, "models": ["qwen2.5:7b"], "concurrency": 2}}
        p.setup(new_cfg)
        self.assertEqual((p.max_tokens, p.timeout_s, p.models, p.reachable), (200, 40, ["qwen2.5:7b"], True))
        self.assertEqual((p.offer["enabled"], p.offer["models"], p.offer["concurrency"]), (True, ["qwen2.5:7b"], 2))
        self.assertEqual(p.describe(new_cfg)["ai"]["ready"], True)

        # Provisioning keeps the raw opener (remote model/build downloads allowed), separate from the local inference
        # transport, which checks the URL before even an injected opener sees it.
        recorded = []

        def raw(req, timeout=None):
            recorded.append(req.full_url if hasattr(req, "full_url") else str(req))
            raise OSError("offline")

        q = Ai(opener=raw)
        q.log = lambda *a: None
        self.assertIs(q.default_opener, raw)
        self.assertIsNot(q.opener, raw)
        q.describe({"endpoint": self.endpoint})
        self.assertTrue(recorded and all(x == self.endpoint + "/v1/models" for x in recorded))
        recorded.clear()
        with self.assertRaises(OSError):
            q._get("http://203.0.113.10:11434/v1/models", 1)
        self.assertEqual(recorded, [], "the local transport refuses a non-local URL before the injected opener")

    def test_an_old_speed_is_not_shown_as_current(self):
        self.boot()
        clock = self.p.clock = StepClock(10.0, 10.5)
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "hi"}]})
        clock.t = 10.5 + SPEED_FRESH_S - 1
        self.assertEqual(self.speed_poll()["sensors"].get("ai_tokens_per_s"), 8.0, "still current inside the window")
        clock.t = 10.5 + SPEED_FRESH_S + 1
        self.assertEqual(self.speed_poll(), {"sensors": {"ai_busy": 0}}, "an old measurement is not this machine's speed now")
        self.assertEqual(self.p.describe({"endpoint": self.endpoint})["ai"]["speed"], {}, "nor on the machine card")
        clock.ticks = [5000.0, 5001.0]
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "again"}]})
        self.assertEqual(self.speed_poll()["sensors"]["ai_tokens_per_s"], 4.0, "a new answer is not averaged with the old one")

    def test_a_speed_goes_when_its_model_is_no_longer_offered_or_answering(self):
        self.boot()
        self.p.clock = StepClock(10.0, 10.5)
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "hi"}]})
        caps = self.p.describe({"endpoint": self.endpoint, "models": ["qwen2.5:7b"]})["ai"]
        self.assertEqual((caps["speed"], self.speed_poll()), ({}, {"sensors": {"ai_busy": 0}}), "the owner stopped offering it")
        self.p.describe({"endpoint": self.endpoint})
        self.p.clock = StepClock(20.0, 20.5)
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "hi"}]})
        self.assertIn("ai_tokens_per_s", self.speed_poll()["sensors"])
        self.srv.shutdown()
        self.srv.server_close()
        r = self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "hardware"), "the local server is down: it says so, nothing else answers")
        self.assertEqual(self.speed_poll(), {"sensors": {"ai_busy": 0}}, "a failed answer leaves no speed behind")
        caps = self.p.describe({"endpoint": self.endpoint})["ai"]
        self.assertEqual((caps["ready"], caps["speed"]), (False, {}))

    def test_an_answer_that_outlived_a_server_change_is_not_measured(self):
        self.boot()
        self.rt.feed_line(json.dumps({"op": "command", "id": "late", "kind": "ai",
                                      "value": {"model": "slow", "messages": [{"role": "user", "content": "x"}]}, "deadline_ms": 30000}))
        self.assertTrue(FakeServer.held.wait(5), "the model server got it")
        self.assertEqual(self.speed_poll()["sensors"]["ai_busy"], 1, "busy while the model answers")
        self.p.describe({"endpoint": "http://127.0.0.1:9"})   # the server went away meanwhile ...
        self.p.describe({"endpoint": self.endpoint})           # ... and came back
        FakeServer.hold.set()
        r = self.out.wait_for(lambda m: m.get("id") == "late" and m.get("op") in ("ack", "nack"))
        self.assertEqual(r["op"], "ack", "the person still gets the answer")
        self.assertEqual(self.speed_poll(), {"sensors": {"ai_busy": 0}}, "but its timing is from before the change, not current")
        self.assertEqual(self.p.describe({"endpoint": self.endpoint})["ai"]["speed"], {})

    def test_a_speed_belongs_to_the_server_that_measured_it(self):
        # source-switch: another server now answers the same model name; the old one's speed is not this one's.
        self.boot()
        self.p.clock = StepClock(10.0, 10.5)
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "hi"}]})
        self.assertEqual(self.speed_poll()["sensors"]["ai_tokens_per_s"], 8.0)
        other = self.serve()
        caps = self.p.describe({"endpoint": other})["ai"]
        self.assertEqual((caps["ready"], caps["speed"]), (True, {}), "the new server has not answered yet")
        self.assertEqual(self.speed_poll(), {"sensors": {"ai_busy": 0}}, "nor is the old server's speed shown as this one's")
        self.p.clock = StepClock(20.0, 21.0)
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "again"}]})
        self.assertEqual(self.speed_poll()["sensors"]["ai_tokens_per_s"], 4.0, "its first answer is its own speed, not mixed with the old server's")

    def test_a_speed_goes_when_a_second_server_is_replaced(self):
        # source-switch on extra_endpoints: the main server and the offered models stay the same.
        first, second = self.serve(MistralServer), self.serve(MistralServer)
        self.boot(extra_endpoints=[first])
        self.p.clock = StepClock(10.0, 10.5)
        self.ask({"model": "mistral:7b", "messages": [{"role": "user", "content": "hi"}]})
        self.assertEqual(self.speed_poll()["sensors"], {"ai_busy": 0, "ai_model": "mistral:7b", "ai_tokens_per_s": 8.0})
        caps = self.p.describe({"endpoint": self.endpoint, "extra_endpoints": [second]})["ai"]
        self.assertIn("mistral:7b", caps["models"])
        self.assertEqual((caps["speed"], self.speed_poll()), ({}, {"sensors": {"ai_busy": 0}}), "mistral is answered by another server now")
        self.p.clock = StepClock(20.0, 21.0)
        self.ask({"model": "mistral:7b", "messages": [{"role": "user", "content": "again"}]})
        self.assertEqual(self.speed_poll()["sensors"]["ai_tokens_per_s"], 4.0, "a fresh speed, the replaced server's not averaged in")

    def boot_two_at_once(self):
        """Two answers may run at once (the owner's offer, concurrency 2), and the clock is the test's."""
        self.boot(offer={"enabled": True, "concurrency": 2, "idle_only": False})
        clock = self.p.clock = StepClock(0.0)
        return clock

    def test_a_late_answer_does_not_replace_a_newer_speed(self):
        # settlement-orders: an answer that began before the last counted one is late and changes nothing.
        clock = self.boot_two_at_once()
        self.start_held("late", "hold")                       # began at 0.0
        clock.ticks = [10.0, 11.0]
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "now"}]})   # 4 tokens in 1 s
        self.assertEqual(self.speed_poll()["sensors"]["ai_tokens_per_s"], 4.0)
        clock.ticks = [30.0]
        FakeServer.hold.set()
        r = self.out.wait_for(lambda m: m.get("id") == "late" and m.get("op") in ("ack", "nack"))
        self.assertEqual(r["op"], "ack", "the person still gets the late answer")
        self.assertEqual(self.speed_poll()["sensors"]["ai_tokens_per_s"], 4.0, "its 30 s are older than the 1 s measured since")
        self.assertEqual(self.p.describe({"endpoint": self.endpoint, "offer": {"enabled": True, "concurrency": 2, "idle_only": False}})["ai"]["speed"],
                         {"llama3.1:8b": 4.0})

    def test_a_late_failure_does_not_clear_a_newer_speed(self):
        # settlement-orders: a blank reply to an answer begun before the last counted one leaves that speed.
        clock = self.boot_two_at_once()
        self.start_held("late", "hold-blank")
        clock.ticks = [10.0, 11.0]
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "now"}]})
        FakeServer.hold.set()
        r = self.out.wait_for(lambda m: m.get("id") == "late" and m.get("op") in ("ack", "nack"))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "hardware"), "the blank reply is still a failure for its asker")
        self.assertEqual(self.speed_poll()["sensors"], {"ai_busy": 0, "ai_model": "llama3.1:8b", "ai_tokens_per_s": 4.0},
                         "the answer that began after it and succeeded is the current measurement")

    def test_a_late_answer_does_not_bring_back_a_speed_a_newer_failure_removed(self):
        # settlement-orders: a failure is an observation too; an answer begun before it does not undo it.
        clock = self.boot_two_at_once()
        clock.ticks = [0.0, 1.0]
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "first"}]})
        self.assertEqual(self.speed_poll()["sensors"]["ai_tokens_per_s"], 4.0)
        clock.ticks = [2.0]
        self.start_held("late", "hold")
        r = self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "blank"}]})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "hardware"))
        self.assertEqual(self.speed_poll(), {"sensors": {"ai_busy": 1}}, "the newest answer failed: no speed")
        clock.ticks = [3.0]
        FakeServer.hold.set()
        self.assertEqual(self.out.wait_for(lambda m: m.get("id") == "late" and m.get("op") in ("ack", "nack"))["op"], "ack")
        self.assertEqual(self.speed_poll(), {"sensors": {"ai_busy": 0}}, "the late answer began before the failure: still no speed")

    def test_a_config_can_offer_fewer_models_and_cap_the_reply(self):
        caps = self.boot(models=["qwen2.5:7b"], max_tokens=100)[0]["capabilities"]["ai"]
        self.assertEqual(caps["models"], ["qwen2.5:7b"])
        r = self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), "a model the machine does not offer")
        self.ask({"model": "qwen2.5:7b", "messages": [{"role": "user", "content": "x"}], "max_tokens": 5000})
        self.assertEqual(FakeServer.seen[-1][1]["max_tokens"], 100, "capped by the owner's max_tokens")

    def test_refusals(self):
        self.boot(models=["llama3.1:8b", "broken", "slow"])
        bad = [
            {"model": "llama3.1:8b", "messages": []},
            {"model": "llama3.1:8b", "messages": [{"role": "tool", "content": "x"}]},
            {"model": "", "messages": [{"role": "user", "content": "x"}]},
            {"model": "llama3.1:8b", "messages": [{"role": "user", "content": "x"}], "temperature": 5},
        ]
        for value in bad:
            self.assertEqual(self.ask(value)["fault_code"], "bad_value", value)
        self.assertEqual(self.ask({"model": "broken", "messages": [{"role": "user", "content": "x"}]})["fault_code"], "hardware")
        # One at a time: a second request while one runs is refused, not queued.
        self.n += 1
        self.rt.feed_line(json.dumps({"op": "command", "id": "slow1", "kind": "ai", "value": {"model": "slow", "messages": [{"role": "user", "content": "x"}]}, "deadline_ms": 30000}))
        time.sleep(0.2)
        self.assertEqual(self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})["fault_code"], "not_ready")
        FakeServer.hold.set()
        self.assertEqual(self.out.wait_for(lambda m: m.get("id") == "slow1" and m.get("op") in ("ack", "nack"))["op"], "ack")
        self.assertEqual(self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "again"}]})["op"], "ack", "free again")

    def test_an_offer_to_the_network_is_advertised_with_its_settings(self):
        noon = lambda: datetime.datetime(2026, 11, 6, 12, 0, tzinfo=datetime.timezone.utc)
        caps = self.boot(now=noon, offer={"enabled": True, "models": ["llama3.1:8b"], "hours": {"start": "09:00", "end": "17:00", "tz": "UTC"},
                                          "concurrency": 2, "quiet_minutes": 0, "price": {"in_per_million": 10, "out_per_million": 30}, "audience": "followers"})[0]["capabilities"]["ai"]
        offer = caps["offer"]
        self.assertEqual((offer["enabled"], offer["models"], offer["concurrency"], offer["audience"]), (True, ["llama3.1:8b"], 2, "followers"))
        self.assertEqual(offer["price"], {"in_per_million": 10.0, "out_per_million": 30.0})
        self.assertTrue(offer["open_now"] and offer["ready"], offer)

    def test_an_offer_outside_its_hours_is_closed_and_refuses_community_work(self):
        night = lambda: datetime.datetime(2026, 11, 6, 2, 0, tzinfo=datetime.timezone.utc)
        caps = self.boot(now=night, offer={"enabled": True, "hours": {"start": "09:00", "end": "17:00", "tz": "UTC"}, "quiet_minutes": 0})[0]["capabilities"]["ai"]
        self.assertFalse(caps["offer"]["open_now"])
        self.assertFalse(caps["offer"]["ready"])
        r = self.ask({"model": "community/llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"))

    def test_a_machine_not_offering_its_models_refuses_community_work(self):
        self.boot()
        r = self.ask({"model": "community/llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), "the offer is off by default")
        self.assertEqual(self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "hi"}]})["op"], "ack",
                         "the owner's own requests still work")

    def test_a_community_reply_is_counted_and_labelled(self):
        noon = lambda: datetime.datetime(2026, 11, 6, 12, 0, tzinfo=datetime.timezone.utc)
        self.boot(now=noon, offer={"enabled": True, "quiet_minutes": 0})
        r = self.ask({"model": "community/llama3.1:8b", "messages": [{"role": "user", "content": "hello"}]})
        self.assertEqual(r["op"], "ack", r)
        self.assertIs(r["data"]["community"], True)
        self.assertEqual(FakeServer.seen[-1][1]["model"], "llama3.1:8b", "the community/ prefix never reaches the model server")
        self.assertEqual(self.p.poll()["sensors"]["ai_community_requests"], 1)
        self.assertEqual(self.p.poll()["sensors"]["ai_community_tokens_in"], 12)
        self.assertEqual(self.p.poll()["sensors"]["ai_community_tokens_out"], 4)

    def test_community_work_obeys_the_offers_concurrency(self):
        noon = lambda: datetime.datetime(2026, 11, 6, 12, 0, tzinfo=datetime.timezone.utc)
        self.boot(now=noon, offer={"enabled": True, "concurrency": 1, "quiet_minutes": 0})
        self.n += 1
        self.rt.feed_line(json.dumps({"op": "command", "id": "slowc", "kind": "ai",
                                      "value": {"model": "community/slow", "messages": [{"role": "user", "content": "x"}]}, "deadline_ms": 30000}))
        time.sleep(0.2)
        r = self.ask({"model": "community/llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        FakeServer.hold.set()
        self.assertEqual(self.out.wait_for(lambda m: m.get("id") == "slowc" and m.get("op") in ("ack", "nack"))["op"], "ack")
        self.assertEqual(self.ask({"model": "community/llama3.1:8b", "messages": [{"role": "user", "content": "again"}]})["op"], "ack")

    def test_an_idle_only_offer_pauses_while_the_machine_is_in_use(self):
        noon = lambda: datetime.datetime(2026, 11, 6, 12, 0, tzinfo=datetime.timezone.utc)
        caps = self.boot(now=noon, busy_probe=lambda: (True, "gpu"),
                         offer={"enabled": True, "quiet_minutes": 0})[0]["capabilities"]["ai"]["offer"]
        self.assertEqual((caps["paused"], caps["ready"], caps["busy_reason"]), (True, False, "gpu"))
        r = self.ask({"model": "community/llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"))
        self.assertEqual(self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "hi"}]})["op"], "ack",
                         "the owner's own requests still work while the offer is paused")
        self.assertIn("A community machine sees the prompt", caps["privacy"])

    def test_the_offer_resumes_after_the_quiet_minutes(self):
        noon = lambda: datetime.datetime(2026, 11, 6, 12, 0, tzinfo=datetime.timezone.utc)
        self.boot(now=noon, busy_probe=lambda: (False, None),
                  offer={"enabled": True, "quiet_minutes": 1})
        self.p.quiet_since = 100.0
        self.p.clock = lambda: 100.0
        self.p._busy_cache = (100.0, False, None)
        self.assertTrue(self.p._paused(), "not open until it has been quiet for the owner's minutes")
        self.p.clock = lambda: 161.0
        self.p._busy_cache = (100.0, False, None)
        self.assertFalse(self.p._paused(), "161 - 100: a quiet minute has passed")

    def test_the_seller_card_speed_is_advertised_per_model(self):
        self.boot()
        self.p.clock = StepClock(10.0, 10.5)
        self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "hi"}]})
        caps = self.p.describe({"endpoint": self.endpoint})["ai"]
        self.assertIn("llama3.1:8b", caps["speed"])
        self.assertGreater(caps["speed"]["llama3.1:8b"], 0)

    def test_own_use_sharing_and_desktop_are_separate(self):
        """AW-03: own model use, sharing with the network and the desktop/browser each have their own status and words;
        turning one on never turns on or implies another. A sentinel transport refuses anything not on this machine
        without contacting it, so a local answer is never confused with an outside one."""
        tried = []

        def sentinel(req, timeout=None):
            url = req.full_url if isinstance(req, urllib.request.Request) else str(req)
            tried.append(url)
            if urllib.parse.urlsplit(url).hostname != "127.0.0.1":
                raise urllib.error.URLError("sentinel: never contacted")
            return urllib.request.urlopen(req, timeout=timeout)

        noon = lambda: datetime.datetime(2026, 11, 6, 12, 0, tzinfo=datetime.timezone.utc)
        busy = [(False, None)]
        uses = self.boot(now=noon, busy_probe=lambda: busy[0], opener=sentinel)[0]["capabilities"]["ai"]["uses"]
        base = {"endpoint": self.endpoint}
        sharing = {**base, "offer": {"enabled": True, "models": ["llama3.1:8b"], "quiet_minutes": 0}}

        # Own model configured: own use is ready and local; sharing and the desktop stay off.
        own = uses["own"]
        self.assertEqual((own["on"], own["where"], self.states()), (True, "this machine", ("ready", "off")))
        self.assertIn("qwen2.5:7b", own["models"])
        self.assertEqual((uses["sharing"]["on"], uses["sharing"]["models"]), (False, []))
        self.assertEqual((uses["desktop"]["on"], uses["desktop"]["state"]), (False, "separate"))
        self.assertIn("never come here", uses["sharing"]["says"])

        # Asking for the desktop or browser in this plugin's config grants nothing and turns nothing on.
        asked = self.p.describe({**base, "desktop": True, "computer": "full", "browser": True})["ai"]["uses"]
        self.assertEqual(asked, uses)

        # Sharing on: only the offered model is shared; own use and the desktop are exactly as before.
        shared = self.p.describe(sharing)["ai"]["uses"]
        self.assertEqual((shared["sharing"]["on"], shared["sharing"]["models"], self.states()), (True, ["llama3.1:8b"], ("ready", "ready")))
        self.assertEqual(shared["own"], own, "sharing changes nothing about the owner's own use")
        self.assertEqual(shared["desktop"], uses["desktop"], "sharing never implies the desktop")
        self.assertIn("sees those prompts", shared["sharing"]["says"])

        # The machine in use pauses sharing only; the owner's own use stays ready.
        busy[0] = (True, "keyboard")
        self.p._busy_cache = (0.0, False, None)
        self.assertEqual(self.p.describe(sharing)["ai"]["uses"]["own"], own)
        self.assertEqual(self.states(), ("ready", "paused"))

        # Sharing revoked: off again, nothing shared, community work refused, own use untouched.
        busy[0] = (False, None)
        self.p._busy_cache = (0.0, False, None)
        revoked = self.p.describe(base)["ai"]["uses"]
        self.assertEqual((revoked, self.states()), (uses, ("ready", "off")))
        r = self.ask({"model": "community/llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"))

        # The owner's model answering now: own use is busy (observed), sharing stays off.
        self.start_held("held1", "hold this")
        held = self.p.describe(base)["ai"]["uses"]
        self.assertEqual((self.states(), held["desktop"]["on"]), (("busy", "off"), False))
        FakeServer.hold.set()
        self.assertEqual(self.out.wait_for(lambda m: m.get("id") == "held1" and m.get("op") in ("ack", "nack"))["op"], "ack")

        # A model server on the owner's network or elsewhere is never called "this machine".
        self.assertEqual(self.p.describe({"endpoint": "http://192.168.1.20:11434"})["ai"]["uses"]["own"]["where"], "your network")
        # A public endpoint is refused before contact (main's local-only rule), so describe never shows it at all.
        self.assertEqual(self.p.describe({"endpoint": "http://203.0.113.10:11434"}), {})

        # The local server offline: visible as offline, for own use and sharing alike, with no fallback anywhere.
        self.srv.shutdown()
        self.srv.server_close()
        tried.clear()
        down = self.p.describe(sharing)["ai"]["uses"]
        self.assertEqual((self.states(), down["own"]["where"], down["desktop"]["on"]), (("offline", "offline"), "this machine", False))
        self.assertIn("nowhere else", down["own"]["states"]["offline"])
        self.p.cfg = base
        r = self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})
        self.assertEqual(r["fault_code"], "not_ready")
        self.assertTrue(tried and all(u.startswith(self.endpoint + "/") for u in tried), tried)

    def test_own_use_where_is_not_moved_by_a_proxy_setting(self):
        """AW-03 with the local-only transport: the plugin inherits the Link's environment, but model-server requests
        never go through http_proxy (no proxy, no redirects), so a proxy elsewhere neither carries the prompt nor changes
        where own use says it goes: the request still reaches this machine's server directly."""
        quiet = {k: "" for k in ("no_proxy", "NO_PROXY", "https_proxy", "HTTPS_PROXY", "all_proxy", "ALL_PROXY", "HTTP_PROXY")}
        with unittest.mock.patch.dict(os.environ, {**quiet, "http_proxy": "http://203.0.113.9:3128"}):
            own = self.boot()[0]["capabilities"]["ai"]["uses"]["own"]
            self.assertEqual((self.states()[0], own["where"], own["says"]),
                             ("ready", "this machine", "Your own requests use the models on this machine."))
            r = self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})
            self.assertEqual(r["op"], "ack", r)

    def test_own_use_is_ready_while_an_extra_server_answers(self):
        """AW-03: with the main server down, an embedding for an extra server's model still goes to its own server, so
        own use is not "offline, refused"; it lists only the models that answer. With no server at all it is offline."""
        closed = socketserver.TCPServer(("127.0.0.1", 0), FakeServer)
        down = "http://127.0.0.1:%d" % closed.server_address[1]
        closed.server_close()
        extra = self.serve()
        caps = self.boot(endpoint=down, extra_endpoints=[extra])[0]["capabilities"]["ai"]
        own = caps["uses"]["own"]
        self.assertEqual((self.states()[0], own["where"]), ("ready", "this machine"))
        self.assertEqual(own["models"], ["llama3.1:8b", "qwen2.5:7b", "broken", "slow"])
        r = self.ask({"model": "llama3.1:8b", "input": ["hello"]})
        self.assertEqual(r["op"], "ack", r)
        self.p.describe({"endpoint": down})
        self.assertEqual(self.states()[0], "offline")

    def test_use_states_reach_the_core_after_it_read_describe(self):
        """AW-03: the core reads describe once, when the plugin starts (hello), and reports that copy in every status.
        Started at night with daytime hours, sharing must not stay "closed" all day while community prompts are served,
        and a reply running now must show own use as busy: what each is doing now goes out in the telemetry."""
        clock = [datetime.datetime(2026, 11, 6, 22, 0, tzinfo=datetime.timezone.utc)]
        busy = [(False, None)]
        uses = self.boot(now=lambda: clock[0], busy_probe=lambda: busy[0],
                         offer={"enabled": True, "models": ["llama3.1:8b"], "hours": {"start": "09:00", "end": "17:00", "tz": "UTC"},
                                "quiet_minutes": 0})[0]["capabilities"]["ai"]["uses"]

        def telemetry():
            self.rt.feed_line(json.dumps({"op": "heartbeat"}))
            self.rt.next_poll = 0
            self.rt.tick()
            sensors = [m for m in self.out.msgs() if m.get("op") == "telemetry"][-1]["sensors"]
            return sensors["ai_own"], sensors["ai_sharing"]

        self.assertEqual(telemetry(), ("ready", "closed"))
        clock[0] = datetime.datetime(2026, 11, 7, 10, 0, tzinfo=datetime.timezone.utc)
        self.assertEqual(telemetry(), ("ready", "ready"))
        busy[0] = (True, "keyboard")
        self.p._busy_cache = (0.0, False, None)
        self.assertEqual(telemetry(), ("ready", "paused"))
        busy[0] = (False, None)
        self.p._busy_cache = (0.0, False, None)
        self.start_held("held1", "hold this")
        self.assertEqual(telemetry(), ("busy", "ready"))
        FakeServer.hold.set()
        self.assertEqual(self.out.wait_for(lambda m: m.get("id") == "held1" and m.get("op") in ("ack", "nack"))["op"], "ack")
        self.assertEqual(telemetry(), ("ready", "ready"))
        # The one describe the core holds carries no state that would now be stale; its words name each state.
        self.assertEqual(len([m for m in self.out.msgs() if m.get("op") == "describe"]), 1)
        self.assertNotIn("state", uses["own"])
        self.assertNotIn("state", uses["sharing"])
        self.assertEqual(sorted(uses["sharing"]["states"]), ["closed", "off", "offline", "paused", "ready", "waiting"])
        self.assertEqual(sorted(uses["own"]["states"]), ["busy", "offline", "ready"])

    def test_own_use_where_counts_an_extra_server_that_answers_later(self):
        """AW-03: an extra server on the owner's network that did not answer when describe was read still gets prompts
        later (a model not known yet reads the servers again), so own use is never called "this machine" while it is
        configured. (A public extra server is refused before contact.)"""
        far, up, sent = "http://192.168.77.5:7997", [False], []

        class Reply(io.BytesIO):
            def __enter__(self):
                return self

            def __exit__(self, *a):
                return False

        def opener(req, timeout=None):
            url = req.full_url if isinstance(req, urllib.request.Request) else str(req)
            if not url.startswith(far + "/"):
                return urllib.request.urlopen(req, timeout=timeout)
            sent.append(url)
            if not up[0]:
                raise urllib.error.URLError("sentinel: down")
            doc = {"data": [{"id": "clip"}]} if url.endswith("/v1/models") else {"model": "clip", "data": [{"index": 0, "embedding": [1.0]}]}
            return Reply(json.dumps(doc).encode())

        own = self.boot(opener=opener, extra_endpoints=[far])[0]["capabilities"]["ai"]["uses"]["own"]
        self.assertEqual((own["where"], "clip" in own["models"]), ("your network", False))
        self.assertEqual(own["says"], "Your own requests use a model server on your own network.")
        up[0] = True
        sent.clear()
        r = self.ask({"model": "clip", "input": ["my private text"]})
        self.assertEqual(r["op"], "ack", r)
        self.assertIn(far + "/v1/embeddings", sent, "the prompt went to the extra server")

    def test_no_server_answers(self):
        self.srv.shutdown()
        self.srv.server_close()
        caps = self.boot()[0]["capabilities"]["ai"]
        self.assertEqual((caps["models"], caps["ready"]), ([], False))
        r = self.ask({"model": "llama3.1:8b", "messages": [{"role": "user", "content": "x"}]})
        self.assertEqual(r["fault_code"], "not_ready")


if __name__ == "__main__":
    unittest.main()
