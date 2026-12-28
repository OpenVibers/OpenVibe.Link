"""Plan card 15 AW-03: no screen says that a prompt stays on this machine before a privacy review confirms it.

describe's ai.local says it only for a model this plugin runs itself, with a review recorded for this plugin and
llama.cpp build, and only while a prompt really goes to that model on 127.0.0.1 and no proxy carries it. The fixtures
are disposable loopback Ollama/OpenAI-compatible servers. Each answers with a word only that run's server knows (the
sentinel). The opener refuses anything not on loopback without contacting it and records every address asked, so a
local answer cannot be mistaken for one from somewhere else."""
import http.server
import io
import json
import os
import secrets
import socketserver
import sys
import threading
import time
import unittest
import urllib.error
import urllib.parse
import urllib.request
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
ROOT = os.path.dirname(HERE)
sys.path.insert(0, ROOT)
sys.path.insert(0, os.path.join(os.path.dirname(ROOT), "sdk"))

from openvibe_plugin import Runtime  # noqa: E402
import openvibe_ai  # noqa: E402
from openvibe_ai import VERSION, Ai, privacy  # noqa: E402
from openvibe_ai import serve  # noqa: E402

PROXY_VARS = [k for k in os.environ if k.lower() in ("http_proxy", "https_proxy", "all_proxy", "no_proxy")]


def fixture(models, word):
    """A disposable Ollama-compatible server on 127.0.0.1 that lists models and answers every chat with word."""
    seen = []

    class H(http.server.BaseHTTPRequestHandler):
        def log_message(self, *a):
            pass

        def _send(self, doc):
            body = json.dumps(doc).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            self._send({"object": "list", "data": [{"id": m} for m in models]})

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or b"{}")
            seen.append(body)
            self._send({"model": body.get("model"), "choices": [{"message": {"role": "assistant", "content": word}, "finish_reason": "stop"}],
                        "usage": {"prompt_tokens": 1, "completion_tokens": 1}})

    srv = socketserver.ThreadingTCPServer(("127.0.0.1", 0), H)
    srv.daemon_threads = True
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return srv, "http://127.0.0.1:%d" % srv.server_address[1], seen


class Sentinel:
    """The plugin's opener: loopback only. Anything else is recorded and refused before contact."""
    def __init__(self):
        self.asked, self.refused = [], []

    def __call__(self, req, timeout=None):
        url = req.full_url if isinstance(req, urllib.request.Request) else req
        if urllib.parse.urlsplit(url).hostname not in ("127.0.0.1", "localhost"):
            self.refused.append(url)
            raise urllib.error.URLError("sentinel: not on this machine")
        self.asked.append(url)
        return urllib.request.build_opener(urllib.request.ProxyHandler({})).open(req, timeout=timeout)


class FakeServed:
    """A model this plugin runs itself, standing in for serve.Served: its llama-server is the fixture."""
    def __init__(self, spec, endpoint):
        self.spec, self.endpoint, self.ready, self.problem, self.proc = spec, endpoint, True, None, None

    def stop(self):
        self.ready = False


def current_review(**changes):
    review = {"by": "a privacy reviewer", "on": "2026-12-23", "ref": "https://example.invalid/review", "plugin": VERSION,
              "llama": serve.LLAMA_BUILD, "covers": ["served"]}
    review.update(changes)
    return review


class Out(io.StringIO):
    def wait_for(self, cid, timeout=10):
        end = time.monotonic() + timeout
        while time.monotonic() < end:
            for line in self.getvalue().splitlines():
                m = json.loads(line)
                if m.get("id") == cid and m.get("op") in ("ack", "nack"):
                    return m
            time.sleep(0.02)
        raise AssertionError("no answer for %s" % cid)


class LocalClaimTest(unittest.TestCase):
    def setUp(self):
        env = mock.patch.dict(os.environ)
        env.start()
        self.addCleanup(env.stop)
        for k in PROXY_VARS:
            os.environ.pop(k, None)
        self.word = "sentinel-" + secrets.token_hex(8)
        srv, self.url, self.seen = fixture(["tiny"], self.word)
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        self.spec = serve.spec_of({"alias": "tiny", "url": "https://example.invalid/tiny.gguf", "sha256": "0" * 64})
        self.serve_cfg = {"serve": [{"alias": "tiny", "url": "https://example.invalid/tiny.gguf", "sha256": "0" * 64}],
                          "models_dir": "/nonexistent-ai-models"}
        self.n = 0

    def boot(self, config, served=True):
        self.opener = Sentinel()
        self.out = Out()
        self.p = Ai(opener=self.opener)
        self.p.log = lambda *a: None
        self.addCleanup(self.p.close)
        if served:
            self.p.served["tiny"] = FakeServed(self.spec, self.url)
        self.rt = Runtime(self.p, infile=io.StringIO(""), outfile=self.out)
        self.rt.feed_line(json.dumps({"op": "hello", "config": config}))
        return self.p

    def local(self, config):
        return self.p.describe(config)["ai"]["local"]

    def ask(self, model="tiny"):
        self.n += 1
        cid = "c%d" % self.n
        self.rt.feed_line(json.dumps({"op": "command", "id": cid, "kind": "ai", "value": {"model": model, "messages": [{"role": "user", "content": "hi"}]},
                                      "deadline_ms": 30000}))
        return self.out.wait_for(cid)

    def test_this_release_confirms_nothing_without_a_review(self):
        self.assertIsNone(privacy.REVIEW, "a review is recorded now: name it in this test")
        self.boot(self.serve_cfg)
        local = self.local(self.serve_cfg)
        self.assertEqual(local, {"confirmed": False, "models": [], "not_confirmed": {"tiny": "no_review"}, "review": "none",
                                 "says": privacy.SAYS_NOT_CONFIRMED})
        # The model still answers here: an unconfirmed claim takes nothing away from the owner.
        r = self.ask()
        self.assertEqual(r["data"]["message"]["content"], self.word, r)
        self.assertEqual(self.opener.refused, [])

    def test_a_current_review_confirms_a_served_model_on_loopback_only(self):
        self.boot(self.serve_cfg)
        self.p.review = current_review()
        local = self.local(self.serve_cfg)
        self.assertEqual((local["confirmed"], local["models"], local["not_confirmed"], local["review"]), (True, ["tiny"], {}, "current"))
        self.assertIn("tiny", local["says"])
        r = self.ask()
        self.assertEqual(r["data"]["message"]["content"], self.word, "the answer came from this run's local server")
        self.assertEqual([urllib.parse.urlsplit(u).netloc for u in self.opener.asked], [urllib.parse.urlsplit(self.url).netloc])
        self.assertEqual(self.opener.refused, [])
        # Sharing on or off does not change where the owner's prompt goes, so it does not change the claim.
        shared = dict(self.serve_cfg, offer={"enabled": True})
        self.assertEqual(self.local(shared), local)

    def test_a_review_of_another_build_or_path_confirms_nothing(self):
        self.boot(self.serve_cfg)
        for review in (current_review(plugin="0.0.1"), current_review(llama="b1"), current_review(covers=["server"]),
                       current_review(by=""), current_review(covers="served"), "yes"):
            self.p.review = review
            local = self.local(self.serve_cfg)
            self.assertEqual((local["confirmed"], local["not_confirmed"], local["review"]), (False, {"tiny": "review_not_current"}, "not_current"), review)
            self.assertEqual(local["says"], privacy.SAYS_NOT_CONFIRMED)

    def test_a_proxy_that_would_carry_the_request_is_not_local(self):
        self.boot(self.serve_cfg)
        self.p.review = current_review()
        os.environ["http_proxy"] = "http://203.0.113.9:3128"   # documentation address: nothing is contacted
        self.assertEqual(self.local(self.serve_cfg)["not_confirmed"], {"tiny": "proxy"})
        os.environ["no_proxy"] = "127.0.0.1,localhost"
        self.assertTrue(self.local(self.serve_cfg)["confirmed"])

    def test_the_default_transport_ignores_a_proxy_so_the_claim_follows_it(self):
        # The plugin's own inference transport uses no proxy, so http_proxy neither carries the prompt nor blocks the
        # claim. The "proxy" here is a loopback recorder: whatever happens, nothing leaves this machine.
        proxy, proxy_url, proxy_seen = fixture(["tiny"], "proxied")
        self.addCleanup(proxy.server_close)
        self.addCleanup(proxy.shutdown)
        os.environ["http_proxy"] = proxy_url
        out = Out()
        p = Ai()
        p.log = lambda *a: None
        self.addCleanup(p.close)
        Runtime(p, infile=io.StringIO(""), outfile=out)
        p.served["tiny"] = FakeServed(self.spec, self.url)
        p.review = current_review()
        local = p.describe(self.serve_cfg)["ai"]["local"]
        self.assertEqual((local["confirmed"], local["models"], local["not_confirmed"]), (True, ["tiny"], {}), local)
        p.active += 1
        p._reply("direct", {"model": "tiny", "messages": [{"role": "user", "content": "hi"}], "max_tokens": 5, "stream": False})
        r = out.wait_for("direct")
        self.assertEqual(r["data"]["message"]["content"], self.word, "the answer came straight from the local server")
        self.assertEqual(proxy_seen, [], "the proxy saw nothing")

    def test_a_server_the_person_runs_is_never_confirmed(self):
        # Even on loopback: Ollama may send a cloud model's prompt to ollama.com, and a gateway to a hosted API.
        cfg = {"endpoint": self.url}
        self.boot(cfg, served=False)
        self.p.review = current_review()
        local = self.local(cfg)
        self.assertEqual((local["confirmed"], local["not_confirmed"], local["says"]), (False, {"tiny": "own_server"}, privacy.SAYS_NOT_CONFIRMED))

    def test_own_where_is_the_address_and_the_local_claim_stays_apart(self):
        # Main's ai.uses.own.where reads the server's address alone; the claim that a prompt stays here is ai.local's.
        # Both are in one describe, and a loopback server the person runs is "this machine" there yet never confirmed.
        cfg = {"endpoint": self.url}
        self.boot(cfg, served=False)
        self.p.review = current_review()
        ai = self.p.describe(cfg)["ai"]
        self.assertEqual(ai["uses"]["own"]["where"], "this machine")
        self.assertEqual((ai["local"]["confirmed"], ai["local"]["not_confirmed"]), (False, {"tiny": "own_server"}))
        with open(os.path.join(os.path.dirname(os.path.dirname(ROOT)), "docs", "ai.md")) as f:
            doc = f.read()
        where = doc[doc.index("`own.where` is where the model server is"):]
        self.assertIn("`ai.local` alone", where[:400], "the docs say own.where is not the claim")

    def test_an_unconfirmed_sentence_never_places_the_answer_on_this_machine(self):
        # A hosted API, another machine on the LAN and an Ollama cloud model on loopback are all "a server the person
        # runs": the page shows says, so it must not tell them the model answers on this machine.
        class Listed:
            def __init__(self, models):
                self.asked, self.models = [], models

            def __call__(self, req, timeout=None):
                url = req.full_url if isinstance(req, urllib.request.Request) else req
                self.asked.append(url)
                if not url.endswith("/v1/models"):
                    raise urllib.error.URLError("stub: only the list answers")
                return io.BytesIO(json.dumps({"data": [{"id": m} for m in self.models]}).encode())

        def placed(says):
            says = says.lower()
            return [w for w in ("answer on this machine", "answers on this machine", "answered here", "answer here") if w in says]

        # A hosted API is refused before contact (main's local-only endpoints), so it describes nothing and claims nothing.
        hosted = Listed(["gpt-x"])
        p = Ai(opener=hosted)
        p.log = lambda *a: None
        self.assertEqual(p.describe({"endpoint": "https://api.example.com/openai"}), {})
        self.assertEqual(hosted.asked, [])
        for endpoint, models in (("http://192.168.1.10:11434", ["llama3"]), ("http://127.0.0.1:11434", ["gpt-oss:120b-cloud"])):
            p = Ai(opener=Listed(models))
            p.log = lambda *a: None
            local = p.describe({"endpoint": endpoint})["ai"]["local"]
            self.assertEqual((local["confirmed"], local["not_confirmed"]), (False, {models[0]: "own_server"}), endpoint)
            self.assertEqual(placed(local["says"]), [], (endpoint, local["says"]))
        pool = privacy.local_view(["big"], lambda m: ("pool", "http://localhost"), current_review(), VERSION, serve.LLAMA_BUILD)
        self.assertEqual(placed(pool["says"]), [], pool["says"])

    def test_read_aloud_counts_as_a_server_the_person_runs(self):
        # Main's read-aloud (#321) sends a finished answer's words to the owner's speech server, which it counts in
        # ai.uses.own.where. That server is one the person runs, so ai.local never confirms its model, and the machine as
        # a whole is not confirmed while read-aloud is set up; the served chat model keeps its own confirmation.
        cfg = dict(self.serve_cfg, speech={"endpoint": "http://127.0.0.1:8880", "voices": ["af_heart"]})
        self.boot(cfg)
        self.p.review = current_review()
        ai = self.p.describe(cfg)["ai"]
        self.assertIn("kokoro", ai["models"])
        self.assertEqual((ai["local"]["confirmed"], ai["local"]["models"], ai["local"]["not_confirmed"]),
                         (False, ["tiny"], {"kokoro": "own_server"}), ai["local"])
        self.assertEqual([u for u in self.opener.asked if ":8880" in u], [], "describe asked the speech server nothing")
        # Without the speech block the same machine is confirmed again.
        self.assertTrue(self.local(self.serve_cfg)["confirmed"])

    def test_a_pool_is_never_confirmed(self):
        local = privacy.local_view(["big"], lambda m: ("pool", "http://localhost"), current_review(), VERSION, serve.LLAMA_BUILD)
        self.assertEqual((local["confirmed"], local["not_confirmed"]), (False, {"big": "pool"}))

    def test_offline_says_so_and_sends_nothing_elsewhere(self):
        dead = socketserver.TCPServer(("127.0.0.1", 0), http.server.BaseHTTPRequestHandler)
        url = "http://127.0.0.1:%d" % dead.server_address[1]
        dead.server_close()
        cfg = {"endpoint": url}
        self.boot(cfg, served=False)
        self.p.review = current_review()
        local = self.local(cfg)
        self.assertEqual((local["confirmed"], local["models"], local["says"]), (False, [], privacy.SAYS_NONE))
        r = self.ask()
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"), r)
        self.assertEqual(self.opener.refused, [])
        self.assertTrue(self.opener.asked and all(u.startswith(url) for u in self.opener.asked), self.opener.asked)

    def test_a_served_model_that_stops_while_a_prompt_waits_sends_it_nowhere_else(self):
        # Before: a server the person runs, and a second one that answers "tiny" (it would answer "elsewhere").
        main, main_url, _ = fixture(["big"], "main")
        other, other_url, other_seen = fixture(["tiny"], "elsewhere")
        for srv in (main, other):
            self.addCleanup(srv.server_close)
            self.addCleanup(srv.shutdown)
        self.boot({"endpoint": main_url, "extra_endpoints": [other_url]}, served=False)
        self.assertEqual(self.p._route("tiny"), ("server", other_url))
        # Now the plugin runs "tiny" itself, and a review covers it.
        self.p.served["tiny"] = FakeServed(self.spec, self.url)
        self.p.review = current_review()
        self.assertTrue(self.local(self.serve_cfg)["confirmed"])
        # A prompt was accepted while it was ready, then its llama-server exits before the reply goes out.
        self.p.served["tiny"].ready = False
        self.assertEqual(self.p._route("tiny"), ("none", None))
        self.p.active += 1
        self.p._reply("late", {"model": "tiny", "messages": [{"role": "user", "content": "hi"}], "max_tokens": 5, "stream": False})
        r = self.out.wait_for("late")
        self.assertEqual(r["op"], "nack", r)
        self.assertEqual(other_seen, [], "the prompt never went to the other server")
        self.assertEqual(self.local(self.serve_cfg)["says"], privacy.SAYS_NONE)

    def started(self, review=None):
        """The plugin as Link starts it: hello (describe is made before setup starts any model), then setup, with no
        model ready yet, and a clock that moves on. What Link receives is every line the runtime writes."""
        self.opener = Sentinel()
        self.out = Out()
        self.p = Ai(opener=self.opener)
        self.p.log = lambda *a: None
        if review is not None:
            self.p.review = review
        self.addCleanup(self.p.close)
        self.clock = [100.0]
        self.rt = Runtime(self.p, infile=io.StringIO(""), outfile=self.out, clock=lambda: self.clock[0], heartbeat_timeout_s=10 ** 6)
        self.rt.feed_line(json.dumps({"op": "hello", "config": self.serve_cfg}))

    def received(self):
        return [json.loads(line)["capabilities"]["ai"] for line in self.out.getvalue().splitlines()
                if json.loads(line).get("op") == "describe"]

    def later(self):
        self.clock[0] += 1
        self.rt.tick()

    def test_link_hears_the_claim_again_once_a_served_model_becomes_ready(self):
        self.assertIsNone(privacy.REVIEW, "a review is recorded now: name it in this test")
        self.started()
        first = self.received()
        self.assertEqual(len(first), 1)
        self.assertEqual((first[0]["models"], first[0]["ready"], first[0]["local"]["says"]), ([], False, privacy.SAYS_NONE))
        # Setup fetches and starts the model: it is starting, then its llama-server answers (the fixture).
        self.p.served["tiny"] = FakeServed(self.spec, self.url)
        self.p.served["tiny"].ready = False
        self.later()
        self.assertEqual(self.received()[-1]["local"]["says"], privacy.SAYS_NONE, "still nothing answers")
        self.p.served["tiny"].ready = True
        self.later()
        now = self.received()[-1]
        self.assertEqual((now["models"], now["ready"]), (["tiny"], True))
        self.assertEqual(now["local"], {"confirmed": False, "models": [], "not_confirmed": {"tiny": "no_review"}, "review": "none",
                                        "says": privacy.SAYS_NOT_CONFIRMED})
        self.assertEqual(self.ask()["data"]["message"]["content"], self.word, "what Link was told answers here")
        # Nothing changed: nothing is sent again (status is not flooded).
        sent = len(self.received())
        for _ in range(3):
            self.later()
        self.assertEqual(len(self.received()), sent)

    def test_link_hears_a_confirmation_only_while_the_reviewed_model_is_ready(self):
        self.started(review=current_review())
        self.assertEqual(self.received()[-1]["local"]["confirmed"], False, "nothing is ready at start")
        self.p.served["tiny"] = FakeServed(self.spec, self.url)
        self.later()
        local = self.received()[-1]["local"]
        self.assertEqual((local["confirmed"], local["models"], local["review"]), (True, ["tiny"], "current"))
        # Its llama-server stops: the confirmation Link holds is taken back at the next poll, not left standing.
        self.p.served["tiny"].ready = False
        self.later()
        local = self.received()[-1]["local"]
        self.assertEqual((local["confirmed"], local["models"], local["says"]), (False, [], privacy.SAYS_NONE))
        # It is ready again: confirmed again.
        self.p.served["tiny"] = FakeServed(self.spec, self.url)
        self.later()
        self.assertTrue(self.received()[-1]["local"]["confirmed"])
        # A proxy that would now carry the request (this transport is not the plugin's proxy-free one) takes it back too.
        os.environ["http_proxy"] = "http://203.0.113.9:3128"   # documentation address: nothing is contacted
        self.later()
        self.assertEqual(self.received()[-1]["local"]["not_confirmed"], {"tiny": "proxy"})

    def test_a_model_ready_while_describe_is_made_is_described_again(self):
        # The llama-server answers between the moment describe reads the models and the end of describe (served models
        # are watched on threads of their own): the line sent missed it, so the next poll must still send another.
        self.started()
        self.p.served["tiny"] = FakeServed(self.spec, self.url)
        self.p.served["tiny"].ready = False
        view = self.p._serve_view

        def becomes_ready():
            self.p.served["tiny"].ready = True
            return view()
        self.p._serve_view = becomes_ready
        self.later()
        self.assertEqual(self.received()[-1]["models"], [], "this line was made before it was ready")
        self.p._serve_view = view
        self.later()
        self.assertEqual(self.received()[-1]["models"], ["tiny"], "Link would keep a line that says nothing answers")

    def test_a_readiness_that_cannot_be_read_describes_again(self):
        self.started()
        sent = len(self.received())
        self.p._readiness = mock.Mock(side_effect=RuntimeError("cannot read it"))
        self.later()
        self.assertEqual(len(self.received()), sent + 1, "unknown counts as changed")

    def test_no_page_here_says_prompts_stay_before_a_review(self):
        if privacy.REVIEW is not None:
            self.skipTest("a review is recorded")
        with open(os.path.join(os.path.dirname(os.path.dirname(ROOT)), "docs", "ai.md")) as f:
            doc = f.read().lower()
        for text in (doc, (openvibe_ai.__doc__ or "").lower()):
            for claim in ("never leaves your network", "without the prompt leaving", "prompt stays on", "prompts stay on"):
                self.assertFalse(claim in text, "says %r before a review" % claim)


if __name__ == "__main__":
    unittest.main()
