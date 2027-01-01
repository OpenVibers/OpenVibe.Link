import base64
import hashlib
import io
import json
import os
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), "sdk"))

from openvibe_computer import Computer, _parse_notify_send  # noqa: E402
from openvibe_plugin import Fault, Runtime  # noqa: E402


class Out(io.StringIO):
    """The plugin's stdout, readable while worker threads write to it."""

    def __init__(self):
        super().__init__()
        self.cond = threading.Condition()

    def write(self, s):
        with self.cond:
            n = super().write(s)
            self.cond.notify_all()
            return n

    def msgs(self):
        with self.cond:
            return [json.loads(x) for x in self.getvalue().splitlines() if x]

    def wait_for(self, pred, timeout=10):
        end = time.monotonic() + timeout
        with self.cond:
            while True:
                found = [m for m in (json.loads(x) for x in self.getvalue().splitlines() if x) if pred(m)]
                if found:
                    return found[0]
                left = end - time.monotonic()
                if left <= 0:
                    raise AssertionError("no matching message; got %r" % self.getvalue()[-2000:])
                self.cond.wait(left)


class FakePrompt:
    """A notify-send --wait or osascript dialog process: answer() is the owner pressing a button."""

    def __init__(self, argv):
        self.argv = argv
        self.out = ""
        self.done = threading.Event()
        self.closed = threading.Event()

    def answer(self, out):
        self.out = out
        self.done.set()

    def communicate(self, timeout=None):
        self.done.wait(10)
        return (self.out, None)

    def poll(self):
        return 0 if self.done.is_set() else None

    def send_signal(self, sig):
        self.closed.set()
        self.done.set()


def reply(out, cid):
    return out.wait_for(lambda m: m.get("id") == cid and m.get("op") in ("ack", "nack"))


class ComputerTest(unittest.TestCase):
    def boot(self, level="observe", *, plugin_platform="linux", **config):
        self.dir = tempfile.mkdtemp(prefix="ov-computer-")
        self.addCleanup(lambda: __import__("shutil").rmtree(self.dir, ignore_errors=True))
        with open(os.path.join(self.dir, "notes.txt"), "w", newline="\n") as f:   # the same bytes on Windows
            f.write("hello computer\n")
        os.mkdir(os.path.join(self.dir, "sub"))
        self.out = Out()
        self.plugin = Computer(env={}, platform=plugin_platform)
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        cfg = {"level": level, "roots": [self.dir], **config}
        self.rt.dispatch({"op": "hello", "config": cfg})
        self.n = 0
        return self.out.msgs()

    def cmd(self, kind, value, deadline_ms=30000):
        self.n += 1
        cid = "c%d" % self.n
        self.rt.dispatch({"op": "command", "id": cid, "kind": kind, "value": value, "deadline_ms": deadline_ms})
        return cid

    def test_describe_and_ready(self):
        msgs = self.boot("trusted")
        describe = msgs[0]
        self.assertEqual(describe["driver"], "computer")
        caps = describe["capabilities"]
        self.assertEqual(caps["files"]["roots"], [os.path.realpath(self.dir)])
        self.assertEqual(caps["terminal"]["level"], "trusted")
        self.assertNotIn("screen", caps, "no display in this environment: no screen capability")
        self.assertEqual(msgs[-1]["op"], "ready")

    def test_bad_level_is_a_fault(self):
        out = Out()
        rt = Runtime(Computer(env={}), infile=io.StringIO(""), outfile=out)
        rt.dispatch({"op": "hello", "config": {"level": "god"}})
        self.assertEqual(out.msgs()[-1]["op"], "fault")

    def test_observe_reads_inside_roots_only(self):
        self.boot("observe")
        r = reply(self.out, self.cmd("fs", {"op": "list", "path": self.dir}))
        self.assertEqual(r["op"], "ack")
        self.assertEqual([e["name"] for e in r["data"]["entries"]], ["notes.txt", "sub"])
        r = reply(self.out, self.cmd("fs", {"op": "read", "path": os.path.join(self.dir, "notes.txt")}))
        self.assertEqual(base64.b64decode(r["data"]["content_b64"]), b"hello computer\n")
        r = reply(self.out, self.cmd("fs", {"op": "read", "path": os.path.join(self.dir, "notes.txt"), "offset": 6, "length": 3}))
        self.assertEqual((base64.b64decode(r["data"]["content_b64"]), r["data"]["truncated"]), (b"com", True))
        r = reply(self.out, self.cmd("fs", {"op": "stat", "path": "/etc/hostname"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), "outside the roots")
        link = os.path.join(self.dir, "escape")
        os.symlink("/etc", link)
        r = reply(self.out, self.cmd("fs", {"op": "list", "path": link}))
        self.assertEqual(r["fault_code"], "not_allowed", "a symlink out of the roots is outside them")
        r = reply(self.out, self.cmd("fs", {"op": "list", "path": "relative/path"}))
        self.assertEqual(r["fault_code"], "bad_value")

    def test_observe_refuses_acting(self):
        self.boot("observe")
        r = reply(self.out, self.cmd("exec", {"argv": ["echo", "hi"]}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"))
        r = reply(self.out, self.cmd("fs", {"op": "write", "path": os.path.join(self.dir, "x"), "content_b64": "eA=="}))
        self.assertEqual(r["fault_code"], "not_allowed")
        self.assertFalse(os.path.exists(os.path.join(self.dir, "x")))

    def test_trusted_runs_programs_and_writes(self):
        self.boot("trusted")
        r = reply(self.out, self.cmd("exec", {"argv": [sys.executable, "-c", "import os,sys; print(os.getcwd()); sys.stderr.write('e'); sys.exit(3)"]}))
        self.assertEqual(r["op"], "ack")
        d = r["data"]
        self.assertEqual((d["exit_code"], d["stdout"].strip(), d["stderr"], d["timed_out"]), (3, os.path.realpath(self.dir), "e", False))
        r = reply(self.out, self.cmd("exec", {"argv": ["cat"], "stdin": "piped"}))
        self.assertEqual(r["data"]["stdout"], "piped")
        r = reply(self.out, self.cmd("exec", {"argv": [sys.executable, "-c", "print('x' * 5000)"]}))
        self.assertFalse(r["data"]["truncated"])
        r = reply(self.out, self.cmd("exec", {"argv": ["definitely-not-a-program-ov"]}))
        self.assertEqual(r["fault_code"], "bad_value")
        r = reply(self.out, self.cmd("exec", {"argv": "rm -rf /"}))
        self.assertEqual(r["fault_code"], "bad_value", "a shell line is not argv")
        target = os.path.join(self.dir, "sub", "new.txt")
        r = reply(self.out, self.cmd("fs", {"op": "write", "path": target, "content_b64": base64.b64encode(b"one").decode()}))
        self.assertEqual((r["op"], r["data"]["written"]), ("ack", 3))
        r = reply(self.out, self.cmd("fs", {"op": "write", "path": target, "content_b64": "dHdv"}))
        self.assertEqual(r["fault_code"], "bad_value", "create does not replace")
        reply(self.out, self.cmd("fs", {"op": "write", "path": target, "content_b64": "dHdv", "mode": "append"}))
        with open(target, "rb") as f:
            self.assertEqual(f.read(), b"onetwo")
        r = reply(self.out, self.cmd("fs", {"op": "mkdir", "path": os.path.join(self.dir, "a", "b")}))
        self.assertEqual(r["data"]["created"], True)
        r = reply(self.out, self.cmd("fs", {"op": "write", "path": "/tmp/ov-outside-roots", "content_b64": "eA=="}))
        self.assertEqual(r["fault_code"], "not_allowed", "trusted stays inside the roots")

    def test_output_is_capped_and_timeouts_kill(self):
        self.boot("trusted", max_output_bytes=1024, timeout_s=1)
        r = reply(self.out, self.cmd("exec", {"argv": [sys.executable, "-c", "print('y' * 100000)"]}))
        self.assertEqual((len(r["data"]["stdout"]), r["data"]["truncated"]), (1024, True))
        r = reply(self.out, self.cmd("exec", {"argv": [sys.executable, "-c", "import time; time.sleep(30)"], "timeout_s": 60}))
        self.assertEqual((r["data"]["timed_out"], r["data"]["exit_code"] != 0), (True, True))
        self.assertLess(r["data"]["duration_ms"], 5000, "the owner's timeout_s caps the request's")

    def spy_spawns(self):
        spawned = []
        real_popen = self.plugin.popen
        self.plugin.popen = lambda argv, **kw: spawned.append(argv) or real_popen(argv, **kw)
        return spawned

    def test_exec_takes_exactly_bot_command_fields_as_bot_checks_them(self):
        # Review of #260 (1): exec's fields are bot.command@1's (OpenVibe.Contracts), which OpenVibe.Bot checks with
        # additionalProperties false. "timeout" is not one of them: Bot refuses it, so Link refuses it too rather than
        # documenting an alias no caller through Bot could ever send.
        self.boot("ask")
        spawned = self.spy_spawns()
        for value in ({"argv": ["echo", "hi"], "timeout": 2},
                      {"argv": ["echo", "hi"], "timeout": 5, "timeout_s": 5},
                      {"argv": ["echo", "hi"], "timout_s": 5},
                      {"argv": ["echo", "hi"], "shell": True},
                      {"argv": ["echo", "hi"], "env": {"PATH": "/tmp"}},
                      {"argv": ["echo", ""]}):   # bot.command@1: every argument is a non-empty string
            r = reply(self.out, self.cmd("exec", value))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), value)
        r = reply(self.out, self.cmd("exec", {"argv": ["echo", "hi"], "\x1b[2Jcolumn": 1}))
        self.assertIn("\\x1b[2Jcolumn", r["message"], "the unknown field is named, escaped")
        self.assertEqual(spawned, [], "a refused command never asks the owner and never runs")
        self.assertFalse([m for m in self.out.msgs() if m.get("op") == "event"], "no approval was asked")

        # What OpenVibe.Actor's computer_run sends (and Bot passes) runs: argv alone; argv with cwd and timeout_s, the
        # owner's timeout_s still the cap; a whole number written as 5.0 (JSON Schema's integer).
        self.boot("trusted", timeout_s=30)
        spawned = self.spy_spawns()
        for value in ({"argv": ["echo", "ok"]},
                      {"argv": ["echo", "ok"], "cwd": self.dir, "timeout_s": 600},
                      {"argv": ["echo", "ok"], "timeout_s": 5.0, "stdin": "", "desk": "main", "detach": False}):
            r = reply(self.out, self.cmd("exec", value))
            self.assertEqual((r["op"], r["data"]["stdout"]), ("ack", "ok\n"), value)
        self.assertEqual(len(spawned), 3)
        started = time.monotonic()
        r = reply(self.out, self.cmd("exec", {"argv": [sys.executable, "-c", "import time; time.sleep(30)"], "timeout_s": 1}))
        self.assertEqual((r["op"], r["data"]["timed_out"]), ("ack", True), "the request's timeout_s is kept")
        self.assertLess(time.monotonic() - started, 10)

    def test_exec_checks_every_supplied_field_before_using_any(self):
        # Review of #260 (2): each supplied field is checked on its own, as bot.command@1 does, before it is compared,
        # clamped, defaulted or used: a timeout_s of 0 or 9999 is refused, not clamped; a null is refused, not taken as
        # absent; nothing runs and nobody is asked.
        self.boot("trusted", timeout_s=30)
        spawned = self.spy_spawns()
        bad = [("timeout_s", v) for v in (0, -1, 601, 10 ** 9, 2.5, float("inf"), True, "5", None, [5])] + \
              [("cwd", v) for v in (None, "", 5, ["/"], "/tmp\x00x", "/" + "a" * 4096)] + \
              [("stdin", v) for v in (None, 5, ["x"], "\ud800", "x" * (64 * 1024 + 1))] + \
              [("desk", v) for v in (None, "", "Main", "private\n", "desk-", "desk-" + "a" * 25, 3)] + \
              [("detach", v) for v in (None, "yes", 1, 0)]
        for field, value in bad:
            r = reply(self.out, self.cmd("exec", {"argv": ["echo", "hi"], field: value}))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), (field, value))
            self.assertIn(field, r["message"], (field, value))
        for argv in (None, [], "echo hi", ["echo", 5], ["echo", None], ["a"] * 65, ["echo", "x\x00"], ["echo", "a" * 4097]):
            r = reply(self.out, self.cmd("exec", {"argv": argv}))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), argv)
        # A wrong field is refused even when another field would have refused it later for another reason.
        r = reply(self.out, self.cmd("exec", {"argv": ["echo", "hi"], "cwd": "/nowhere/at/all", "detach": "yes"}))
        self.assertEqual((r["fault_code"], "detach" in r["message"]), ("bad_value", True))
        self.assertEqual(spawned, [], "nothing ran")

    # bot.command@1's exec value, pinned from OpenVibe.Contracts 0.488.0 (contracts/bot/command.v1.json, the exec branch;
    # descriptions left out): the schema OpenVibe.Bot validates every exec against (server/realtime.js).
    EXEC_CONTRACT = {
        "type": "object", "required": ["argv"], "additionalProperties": False,
        "properties": {
            "argv": {"type": "array", "minItems": 1, "maxItems": 64,
                     "items": {"type": "string", "minLength": 1, "maxLength": 4096}},
            "cwd": {"type": "string", "minLength": 1, "maxLength": 4096},
            "timeout_s": {"type": "integer", "minimum": 1, "maximum": 600},
            "stdin": {"type": "string", "maxLength": 65536},
            "desk": {"type": "string", "pattern": "^(main|private|desk-[a-z0-9][a-z0-9-]{0,23})$"},
            "detach": {"type": "boolean"},
        },
    }

    @classmethod
    def contract_accepts(cls, value, schema=None):
        """JSON Schema 2020-12 for the keywords the pinned schema uses: lengths count characters (as Ajv does), an
        integer may be written 5.0, true is no number, and $ ends the string (JavaScript's, not Python's, $)."""
        import math
        import re
        schema = cls.EXEC_CONTRACT if schema is None else schema
        kind = schema.get("type")
        if kind == "object":
            if not isinstance(value, dict) or any(k not in value for k in schema["required"]):
                return False
            props = schema["properties"]
            return all(k in props and cls.contract_accepts(x, props[k]) for k, x in value.items())
        if kind == "array":
            return isinstance(value, list) and schema["minItems"] <= len(value) <= schema["maxItems"] and \
                all(cls.contract_accepts(x, schema["items"]) for x in value)
        if kind == "string":
            return isinstance(value, str) and schema.get("minLength", 0) <= len(value) <= schema.get("maxLength", math.inf) and \
                ("pattern" not in schema or re.search(schema["pattern"][:-1] + r"\Z", value) is not None)
        if kind == "integer":
            whole = isinstance(value, int) or (isinstance(value, float) and math.isfinite(value) and value.is_integer())
            return not isinstance(value, bool) and whole and schema["minimum"] <= value <= schema["maximum"]
        if kind == "boolean":
            return isinstance(value, bool)
        raise AssertionError("the pinned contract uses a keyword this check does not know: %r" % schema)

    def test_exec_fields_keep_parity_with_the_pinned_contract(self):
        # Review of #260 on a8d1a6c5: every optional field's type, path and UTF-8 handling, compared with the pinned
        # bot.command@1 case by case (omitted, null, each range edge, Unicode, each plugin platform). Link accepts what
        # the contract accepts, except the few things no program can take, each named here and in docs/computer.md.
        import openvibe_computer as oc
        props = self.EXEC_CONTRACT["properties"]
        self.assertEqual(oc.EXEC_FIELDS, tuple(props))
        self.assertEqual((oc.MAX_ARGS, oc.MAX_ARG_LEN, oc.EXEC_TIMEOUT_MAX, oc.MAX_STDIN),
                         (props["argv"]["maxItems"], props["argv"]["items"]["maxLength"], props["timeout_s"]["maximum"],
                          props["stdin"]["maxLength"]))
        root = os.path.abspath(os.sep)   # "/" or "D:\\": what this machine's own rules call absolute
        longest = 4096 - len(root)        # the contract's maxLength counts the whole folder, its root too
        argv = ["echo", "hi"]
        extra = [   # the contract takes them; no program can (documented)
            {"argv": ["echo", "x\x00"]}, {"argv": ["echo", "\ud800"]}, {"argv": ["\udc80"]},
            {"argv": argv, "cwd": root + "tmp\x00"}, {"argv": argv, "cwd": root + "tmp\udfff"},
            {"argv": argv, "cwd": "~"}, {"argv": argv, "cwd": "~/work"}, {"argv": argv, "cwd": "work"},
            {"argv": argv, "cwd": "." + os.sep}, {"argv": argv, "stdin": "\ud800"},
            {"argv": argv, "stdin": "é" * (32 * 1024 + 1)}, {"argv": argv, "stdin": "🙂" * (16 * 1024 + 1)},
        ]
        both = [
            # omission: only argv is required
            {"argv": argv}, {"argv": ["a"]}, {"argv": ["a"] * 64}, {"argv": ["a" * 4096]}, {"argv": ["é" * 4096]},
            {"argv": ["🙂" * 4096]}, {"argv": ["echo", "héllo wörld 🙂 日本"]},
            {"argv": argv, "cwd": root}, {"argv": argv, "cwd": root + "a" * longest}, {"argv": argv, "cwd": root + "日本"},
            {"argv": argv, "timeout_s": 1}, {"argv": argv, "timeout_s": 600}, {"argv": argv, "timeout_s": 5.0},
            {"argv": argv, "stdin": ""}, {"argv": argv, "stdin": "x" * 65536}, {"argv": argv, "stdin": "é" * 32768},
            {"argv": argv, "stdin": "🙂" * 16384}, {"argv": argv, "desk": "main"}, {"argv": argv, "desk": "private"},
            {"argv": argv, "desk": "desk-a"}, {"argv": argv, "desk": "desk-" + "a" * 24}, {"argv": argv, "detach": True},
            {"argv": argv, "detach": False},
        ]
        refused = [
            {}, {"argv": None}, {"argv": []}, {"argv": "echo hi"}, {"argv": [""]}, {"argv": ["a"] * 65},
            {"argv": ["a" * 4097]}, {"argv": ["é" * 4097]}, {"argv": ["echo", 5]}, {"argv": ["echo", None]},
            {"argv": argv, "timeout": 5}, {"argv": argv, "\ud800": 1}, {"argv": argv, "metadata": {}},
        ]
        for field, values in (
                ("cwd", (None, "", 5, [root], root + "a" * (longest + 1))),
                ("timeout_s", (None, 0, -1, 601, 10 ** 9, 2.5, float("inf"), float("nan"), True, False, "5", [5])),
                ("stdin", (None, 5, ["x"], "x" * 65537, b"x")),
                ("desk", (None, "", "Main", "main\n", "private\n", "desk-", "desk-A", "desk-é", "desk-" + "a" * 25, 3)),
                ("detach", (None, "yes", "true", 1, 0))):
            refused += [{"argv": argv, field: x} for x in values]
        for value in extra:
            self.assertTrue(self.contract_accepts(value), ascii(value)[:80])
        for value in both:
            self.assertTrue(self.contract_accepts(value), ascii(value)[:80])
        for value in refused:
            self.assertFalse(self.contract_accepts(value), ascii(value)[:80])

        def link_accepts(value):
            try:
                Computer._exec_fields(value)
            except Fault as e:
                self.assertEqual(e.code, "bad_value", ascii(value)[:80])
                return False
            return True

        for value in both:
            self.assertTrue(link_accepts(value), ascii(value)[:80])
        for value in extra + refused:
            self.assertFalse(link_accepts(value), ascii(value)[:80])

        # The folder's edges on each platform's rules, whichever machine runs this: a Windows root is three characters
        # ("D:\\"), so its longest folder has three fewer after it than "/" has. Absolute as written there too.
        import ntpath
        import posixpath
        import types
        for flavour, roots, relative in ((posixpath, ("/",), ("~", "~/work", "work", "./", "C:\\work")),
                                         (ntpath, ("D:\\", "C:\\Users\\", "\\\\server\\share\\"),
                                          ("~", "~\\work", "work", ".\\", "D:work"))):
            with mock.patch.object(oc, "os", types.SimpleNamespace(path=flavour)):
                for base in roots:
                    for value in ({"argv": argv, "cwd": base}, {"argv": argv, "cwd": base + "a" * (4096 - len(base))},
                                  {"argv": argv, "cwd": base + "日本 🙂"}):
                        self.assertTrue(self.contract_accepts(value), (flavour.__name__, ascii(value)[:80]))
                        self.assertTrue(link_accepts(value), (flavour.__name__, ascii(value)[:80]))
                    value = {"argv": argv, "cwd": base + "a" * (4097 - len(base))}
                    self.assertFalse(self.contract_accepts(value), (flavour.__name__, ascii(value)[:80]))
                    self.assertFalse(link_accepts(value), (flavour.__name__, ascii(value)[:80]))
                for folder in relative:   # the contract takes them; Link does not (documented)
                    value = {"argv": argv, "cwd": folder}
                    self.assertTrue(self.contract_accepts(value), (flavour.__name__, folder))
                    self.assertFalse(link_accepts(value), (flavour.__name__, folder))

        # Through the plugin, on each platform it knows: the same answer, bad_value naming the field, before the
        # program is looked up, a folder is opened or the owner is asked; never a hardware fault from an encoder.
        for platform in ("linux", "darwin", "win32"):
            self.boot("ask", plugin_platform=platform)
            spawned = self.spy_spawns()
            for value in extra:
                field = next((k for k in ("cwd", "stdin") if k in value), "argv")
                r = reply(self.out, self.cmd("exec", value))
                self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), (platform, ascii(value)[:80]))
                self.assertIn(field, r["message"], (platform, ascii(value)[:80]))
            self.assertEqual(spawned, [], platform)
            self.assertFalse([m for m in self.out.msgs() if m.get("op") == "event"], "no approval was asked")

        # What both take runs, Unicode included: arguments and stdin reach the program as the UTF-8 that was sent.
        self.boot("trusted")
        echo = [sys.executable, "-c", "import sys; sys.stdout.buffer.write(sys.argv[1].encode() + sys.stdin.buffer.read())"]
        r = reply(self.out, self.cmd("exec", {"argv": echo + ["héllo 🙂|"], "cwd": self.dir, "stdin": "🙂" * 16384}))
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual(r["data"]["stdout"][:9], "héllo 🙂|🙂")

    def test_ask_holds_until_the_owner_answers(self):
        self.boot("ask")
        r = reply(self.out, self.cmd("fs", {"op": "list", "path": self.dir}))
        self.assertEqual(r["op"], "ack", "observing never asks")
        cid = self.cmd("exec", {"argv": ["echo", "approved"]})
        ev = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval")
        self.assertEqual((ev["id"], ev["kind"]), (cid, "exec"))
        self.assertIn("echo approved", ev["summary"])
        self.assertFalse([m for m in self.out.msgs() if m.get("id") == cid and m.get("op") in ("ack", "nack")])
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        self.assertEqual(reply(self.out, cid)["data"]["stdout"], "approved\n")
        cid = self.cmd("fs", {"op": "write", "path": os.path.join(self.dir, "denied.txt"), "content_b64": "eA=="})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        r = reply(self.out, cid)
        self.assertEqual((r["fault_code"], r["message"]), ("not_allowed", "the owner denied it on the machine"))
        self.assertFalse(os.path.exists(os.path.join(self.dir, "denied.txt")))

    def test_shell_lines_are_marked_and_shown_verbatim_at_ask(self):
        self.boot("ask")
        # PowerShell -Command: the script shows verbatim, marked as a shell line.
        cid = self.cmd("exec", {"argv": ["pwsh", "-Command", "Get-ChildItem; Remove-Item x"]})
        ev = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("PowerShell", ev["summary"])
        self.assertIn("Get-ChildItem; Remove-Item x", ev["summary"])
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")
        # POSIX sh -c: marked and verbatim. Denied here like the others: approving would actually launch
        # bash, a WSL shim on Windows CI runners; this test must stay inert on every platform.
        cid = self.cmd("exec", {"argv": ["bash", "-c", "echo hi"]})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("shell", ev["summary"])
        self.assertIn("echo hi", ev["summary"])
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")
        # cmd /c: marked as a shell line too (denied here: no cmd on this machine).
        cid = self.cmd("exec", {"argv": ["cmd", "/c", "dir"]})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("shell", ev["summary"])
        self.assertIn("dir", ev["summary"])
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")

    def test_encoded_powershell_shows_decoded_at_ask_and_refuses_gibberish(self):
        self.boot("ask")
        enc = base64.b64encode("Remove-Item C:\\\\keep".encode("utf-16le")).decode()
        cid = self.cmd("exec", {"argv": ["powershell", "-EncodedCommand", enc]})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("PowerShell", ev["summary"])
        self.assertIn("Remove-Item", ev["summary"], "the approver reads the decoded script, not base64")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")
        self.boot("trusted")
        r = reply(self.out, self.cmd("exec", {"argv": ["powershell", "-EncodedCommand", "!!!not-base64!!!"]}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), "an unreadable encoding never runs unshown")

    def test_shell_line_too_long_to_show_in_full_is_refused(self):
        self.boot("ask")
        # A shell script the approval view cannot show in full is refused, never approved cut — normal,
        # detached and stdin-fed alike (beyond the 400-char shown cap, or 200 chars of stdin script).
        r = reply(self.out, self.cmd("exec", {"argv": ["pwsh", "-Command", "x" * 450]}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), "over-long PowerShell line refused unshown")
        r = reply(self.out, self.cmd("exec", {"argv": ["bash", "-c", "y" * 450]}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), "over-long POSIX line refused unshown")
        # Detached builds its summary through the same place and is asked through the same _act gate (a desk is
        # needed to reach it end to end): the summary carries the refusal and never a cut script.
        summary = self.plugin._exec_summary(["pwsh", "-Command", "x" * 450], self.dir, None, "main", detached=True)
        self.assertTrue(summary.refuse, "detached over-long line is refused at the ask")
        self.assertTrue(summary.private)
        self.assertIn("x" * 450, summary, "whole or refused, never a cut script")
        r = reply(self.out, self.cmd("exec", {"argv": ["pwsh"], "stdin": "z" * 250}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), "over-long stdin script refused unshown")

    def test_private_approval_shows_distinct_safe_dummy_scopes_distinctly(self):
        # The private approval view is the only place a shell line is read before Approve: two requests that would do
        # different things must never read the same there, and nothing material may be left out. Every pair below
        # is two different, harmless requests; none runs (only summaries, and an ask that is denied).
        self.boot("ask")
        enc = lambda text: base64.b64encode(text.encode("utf-16le")).decode()

        def summary(argv, stdin=None, detached=False):
            return self.plugin._exec_summary(argv, self.dir, stdin, "main", detached=detached)

        pairs = [
            # sh -c's positional arguments are what "$1" runs on.
            ((["sh", "-c", 'echo "$1"', "_", "alpha"],), (["sh", "-c", 'echo "$1"', "_", "beta"],)),
            # A newline is a second command; a backslash and an n are not.
            ((["sh", "-c", "echo ok\nid"],), (["sh", "-c", "echo ok\\nid"],)),
            # PowerShell's own switches.
            ((["pwsh", "-NoProfile", "-Command", "Get-Date"],), (["pwsh", "-Command", "Get-Date"],)),
            ((["pwsh", "-Command", "Get-Date", "-Format", "o"],), (["pwsh", "-Command", "Get-Date"],)),
            # Everything around an encoded command, and the encoded command itself.
            ((["powershell", "-ExecutionPolicy", "Bypass", "-EncodedCommand", enc("Get-Date")],),
             (["powershell", "-EncodedCommand", enc("Get-Date")],)),
            ((["powershell", "-EncodedCommand", enc("Get-Date\nGet-Host")],),
             (["powershell", "-EncodedCommand", enc("Get-Date\\nGet-Host")],)),
            # cmd's switches and how its line is split into arguments.
            ((["cmd", "/d", "/c", "echo", "a&b"],), (["cmd", "/c", "echo", "a&b"],)),
            ((["cmd", "/c", "echo", "a&b"],), (["cmd", "/c", "echo a&b"],)),
            # A stdin script is not an argument that reads like one.
            ((["pwsh", "-Command", "-"], "Get-Date"), (["pwsh", "-Command", "(script from stdin) Get-Date"],)),
            ((["bash", "-s"], "echo alpha"), (["bash", "-s"], "echo beta")),
            # A field's value never runs into the next field.
            ((["sh", "-c", "echo a; executable /bin/true"],), (["sh", "-c", "echo a"],)),
            # After the script path every argument is the script's: its own -e is shown as written, never decoded.
            ((["pwsh", "./report.ps1", "-e", "QQA="],), (["pwsh", "./report.ps1", "-e", "Q Q A ="],)),
        ]
        for one, other in pairs:
            a, b = summary(*one), summary(*other)
            self.assertNotEqual(a, b, "two different requests read the same: %r / %r" % (one, other))
            for s in (a, b):
                self.assertTrue(s.private, "a shell line is private: %r" % s)
                self.assertFalse(s.refuse, s)
        for argv in (["sh", "-c", 'echo "$1"', "_", "alpha"], ["pwsh", "-NoProfile", "-Command", "Get-Date"],
                     ["cmd", "/d", "/c", "echo", "a&b"]):
            shown = summary(argv)
            for arg in argv:
                self.assertIn(arg, shown, "every argument of a shell line is shown")
        # Spellings of the same shells are shell lines too, an encoded command decoded however it is spelled.
        for argv in (["bash", "-lc", "echo hi"], ["sh", "-e", "-c", "echo hi"], ["cmd", "/s", "/c", "echo hi"],
                     ["cmd", "/C", "echo hi"], ["pwsh", "-c", "echo hi"], ["dash", "-c", "echo hi"]):
            shown = summary(argv)
            self.assertTrue(getattr(shown, "private", False), "%r is a shell line" % argv)
            self.assertIn("echo hi", shown)
        for spelling in ("-e", "-ec", "/EncodedCommand", "--encodedcommand", "\u2013enc"):
            shown = summary(["pwsh", spelling, enc("Get-Date")])
            self.assertIn("<decoded-command> = Get-Date;", shown, "%s is decoded for the approver" % spelling)
        wrapped = enc("Get-Date")
        self.assertIn("<decoded-command> = Get-Date;", summary(["pwsh", "-EncodedCommand", wrapped[:4] + "\n " + wrapped[4:]]))
        self.assertTrue(summary(["powershell", "-EncodedArguments", "AAAA"]).refuse, "an opaque argument list is refused")
        # The same view goes through the ask: the event carries it whole and marked private.
        cid = self.cmd("exec", {"argv": ["sh", "-c", 'echo "$1"', "_", "DUMMY-SCOPE-ALPHA"]})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("DUMMY-SCOPE-ALPHA", ev["summary"])
        self.assertIs(ev.get("private"), True)
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")

    def test_private_approval_shows_lookalike_characters_distinctly(self):
        # Two strings that differ only by a character a person cannot tell apart on screen read the same to the
        # approver: "rm -rf /<no-break space>tmp" removes one odd name, "rm -rf / tmp" removes /. The private view
        # shows a shell line as printable ASCII only, every other character by its code, so such a pair reads
        # differently. Only summaries are built; nothing runs.
        self.boot("ask")
        enc = lambda text: base64.b64encode(text.encode("utf-16le")).decode()

        def summary(argv, stdin=None, detached=False):
            return self.plugin._exec_summary(argv, self.dir, stdin, "main", detached=detached)

        pairs = [
            ((["sh", "-c", "rm -rf /\u00a0DUMMY"],), (["sh", "-c", "rm -rf / DUMMY"],)),          # no-break space
            ((["sh", "-c", "echo \u0430lpha"],), (["sh", "-c", "echo alpha"],)),                 # Cyrillic а
            ((["sh", "-c", "echo a\u0301"],), (["sh", "-c", "echo \u00e1"],)),                   # combining mark
            ((["cmd", "/c", "echo", "a\u2003b"],), (["cmd", "/c", "echo", "a b"],)),             # em space
            ((["powershell", "-EncodedCommand", enc("Get-Date\u3000-Format o")],),
             (["powershell", "-EncodedCommand", enc("Get-Date -Format o")],)),                  # ideographic space
            ((["bash", "-s"], "echo \u0440"), (["bash", "-s"], "echo p")),                       # stdin, Cyrillic р
            ((["sh", "-c", "echo \U0001d68a"],), (["sh", "-c", "echo a"],)),                     # mathematical a
        ]
        for one, other in pairs:
            a, b = summary(*one), summary(*other)
            self.assertNotEqual(a, b, (one, other))
            for s in (a, b):
                self.assertTrue(s.private, s)
                self.assertFalse(s.refuse, s)
                line = s.split("; executable ", 1)[0]
                self.assertTrue(all(0x20 <= ord(c) <= 0x7e for c in line),
                                "the shell line reads as printable ASCII only: %r" % line)
        self.assertIn("/\\xa0DUMMY", summary(["sh", "-c", "rm -rf /\u00a0DUMMY"]))
        self.assertIn("\\u0430lpha", summary(["sh", "-c", "echo \u0430lpha"]))
        self.assertIn("\\U0001d68a", summary(["sh", "-c", "echo \U0001d68a"]))
        # A backslash is still doubled, so a code never reads like the character it stands for.
        self.assertNotEqual(summary(["sh", "-c", "echo \\xa0"]), summary(["sh", "-c", "echo \u00a0"]))

    def test_display_cap_never_refuses_a_level_that_does_not_ask(self):
        # Trusted never shows an approval, so the approval view's display limit must not refuse it. Inert on every
        # platform: the program does not exist, so it fails to start instead of running anything.
        self.boot("trusted")
        missing = os.path.join(self.dir, "no-such-dir", "sh")
        r = reply(self.out, self.cmd("exec", {"argv": [missing, "-c", "y" * 450]}))
        self.assertNotIn("too long to show", r.get("message", ""), r)
        missing = os.path.join(self.dir, "no-such-dir", "pwsh")
        r = reply(self.out, self.cmd("exec", {"argv": [missing], "stdin": "z" * 250}))
        self.assertNotIn("too long to show", r.get("message", ""), r)

    def test_powershell_switches_after_the_script_path_are_the_scripts(self):
        # pwsh reads its own switches only up to the script path; `-e` after it is report.ps1's argument, which
        # PowerShell passes on as written. The view shows it as written (never a decoded command), two different
        # values read differently, and a value that is not base64 is not refused. Only summaries are built here, and
        # the trusted exec names a program that does not exist: nothing runs.
        self.boot("ask")

        def summary(argv, detached=False):
            return self.plugin._exec_summary(argv, self.dir, None, "main", detached=detached)

        for detached in (False, True):
            one = summary(["pwsh", "./report.ps1", "-e", "QQA="], detached)
            other = summary(["pwsh", "./report.ps1", "-e", "Q Q A ="], detached)
            draft = summary(["pwsh", "./report.ps1", "-e", "draft"], detached)
            self.assertNotEqual(one, other, "two different script arguments never read the same")
            for shown, value in ((one, "QQA="), (other, "'Q Q A ='"), (draft, "draft")):
                self.assertNotIn("<decoded-command>", shown, "a script's own -e is not decoded")
                self.assertIn("./report.ps1 -e %s%s" % (value, " on " if detached else ";"), shown,
                              "the script's arguments are shown as written")
                self.assertTrue(shown.private)
                self.assertFalse(shown.refuse, shown)
        for argv in (["pwsh", "-NoProfile", "./report.ps1", "-e", "draft"],
                     ["pwsh", "-File", "./report.ps1", "-EncodedCommand", "draft"],
                     ["powershell", "-ExecutionPolicy", "Bypass", "-File", "C:\\report.ps1", "-ec", "draft"],
                     ["pwsh", "-Command", "./report.ps1", "-e", "draft"]):
            shown = summary(argv)
            self.assertNotIn("<decoded-command>", shown, argv)
            self.assertIn("draft", shown, argv)
            self.assertFalse(shown.refuse, argv)
        # Host switches before the script are still read: their -e is decoded, a value switch's value skipped.
        enc = base64.b64encode("Get-Date".encode("utf-16le")).decode()
        for argv in (["pwsh", "-NoProfile", "-ExecutionPolicy", "Bypass", "-e", enc],
                     ["powershell", "-NoProfile", "-ExecutionPolicy", "Bypass", "-WindowStyle", "Hidden", "-e", enc],
                     ["pwsh", "-WorkingDirectory", "./report.ps1", "-e", enc], ["pwsh", "", " -en ", enc]):
            self.assertIn("<decoded-command> = Get-Date;", summary(argv), argv)
        # Through the ask the script's arguments reach the approver as written.
        cid = self.cmd("exec", {"argv": ["pwsh", "./report.ps1", "-e", "draft"]})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("./report.ps1 -e draft;", ev["summary"])
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")
        # At trusted a script argument that is not base64 is not refused as an unreadable encoded command.
        self.boot("trusted")
        missing = os.path.join(self.dir, "no-such-dir", "pwsh")
        r = reply(self.out, self.cmd("exec", {"argv": [missing, "./report.ps1", "-e", "draft"]}))
        self.assertNotIn("could not be read", r.get("message", ""), r)

    def test_encoded_arguments_after_an_encoded_command_are_refused_at_ask(self):
        # PowerShell goes on reading its switches after -EncodedCommand, so an -EncodedArguments that follows it is
        # an opaque argument list the owner cannot read: refused at the ask like one that comes first. Where PowerShell
        # hosts would read the switches differently, or an unknown switch comes before an encoded command, the view
        # cannot say what is decoded and the ask is refused too. Nothing runs: refused before any approval.
        self.boot("ask")
        enc = base64.b64encode("Get-Date".encode("utf-16le")).decode()

        def summary(argv):
            return self.plugin._exec_summary(argv, self.dir, None, "main")

        for argv in (["pwsh", "-EncodedCommand", enc, "-EncodedArguments", "AAAA"],
                     ["powershell", "-e", enc, "-NoProfile", "-ea", "AAAA"],
                     ["pwsh", "-ea", "AAAA", "-e", enc],
                     ["powershell", "-i", "Text", "-e", enc],        # -i: -Interactive in pwsh, -InputFormat before
                     ["powershell", "-WorkingDirectory", "C:\\", "-e", enc],  # a switch only pwsh has
                     ["powershell", "-Version", "2.0", "-e", enc],    # a switch neither reader knows
                     ["pwsh", "-\u0131nputformat", "Text", "-e", enc]):  # a dotless i PowerShell folds to I
            shown = summary(argv)
            self.assertTrue(shown.refuse, "%r is refused at the ask" % argv)
        shown = summary(["pwsh", "-EncodedCommand", enc, "-EncodedArguments", "AAAA"])
        self.assertIn("<decoded-command> = Get-Date;", shown, "the command is still decoded")
        cid = self.cmd("exec", {"argv": ["pwsh", "-EncodedCommand", enc, "-EncodedArguments", "AAAA"]})
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), r)
        self.assertIn("encoded argument list", r["message"])

    def test_shell_line_approval_is_private_and_stays_out_of_desktop_notices(self):
        self.boot("ask")
        prompts = self.desktop()
        cid = self.cmd("exec", {"argv": ["pwsh", "-Command", "Remove-Item DECODED-SENTINEL"]})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("DECODED-SENTINEL", ev["summary"], "the private approval view reads the whole script")
        self.assertIs(ev.get("private"), True, "the core keeps it out of the general activity and notices")
        self.assertEqual(len(prompts), 1)
        shown = " ".join(prompts[0].argv)
        self.assertNotIn("DECODED-SENTINEL", shown, "no shell detail in a desktop notice")
        self.assertNotIn("--action=approve=Approve", shown, "no Approve on a notice that does not show the request")
        self.assertIn("openvibe-link approvals", shown)
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")
        prompts.clear()
        cid = self.cmd("exec", {"argv": ["echo", "hi"]})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertNotIn("private", ev, "an ordinary argv is not marked private")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        reply(self.out, cid)

    def test_shell_detail_stays_out_of_plugin_logs(self):
        self.boot("ask")
        logged = []
        def capture(fmt, *a):
            try:
                logged.append(fmt % a if a else fmt)
            except Exception:
                logged.append(fmt + " " + " ".join(repr(x) for x in a))
        original = self.plugin.log
        self.plugin.log = capture
        self.addCleanup(lambda: setattr(self.plugin, "log", original))
        cid = self.cmd("exec", {"argv": ["pwsh", "-Command", "Get-ChildItem; S3CR3T-SCRIPT-TOKEN"]})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("S3CR3T-SCRIPT-TOKEN", ev["summary"], "the private approval view shows the full script")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        reply(self.out, cid)
        self.assertTrue(logged, "the ask was logged")
        self.assertNotIn("S3CR3T-SCRIPT-TOKEN", "\n".join(logged), "plugin logs carry no shell detail")

    def test_plain_argv_summary_stays_a_literal_program_line(self):
        self.boot("ask")
        cid = self.cmd("exec", {"argv": ["echo", "hi"]})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertTrue(ev["summary"].startswith("run echo hi;"), ev["summary"])
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        reply(self.out, cid)

    def test_fs_send_acts_and_hands_over_the_approved_bytes(self):
        # fs send (bot.command@1 1.3.0) acts: the file leaves this machine. The core sends this op with "to" as the
        # machine it found on the owner's own list.
        self.boot("observe")
        notes = os.path.join(self.dir, "notes.txt")
        r = reply(self.out, self.cmd("fs", {"op": "send", "path": notes, "to": "Laptop"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), "observe refuses a send")
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval"])
        r = reply(self.out, self.cmd("fs", {"op": "read", "path": notes, "to": "Laptop"}))
        self.assertEqual(r["fault_code"], "bad_value", "to belongs to send only")

        self.boot("ask", max_read_bytes=1024)
        notes = os.path.join(self.dir, "notes.txt")
        data = b"hello computer\n"
        cid = self.cmd("fs", {"op": "send", "path": notes, "to": "Laptop\x1b[2J"})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        for part in ("send " + os.path.realpath(notes), "%d bytes" % len(data), hashlib.sha256(data).hexdigest()[:16],
                     "to your machine Laptop"):
            self.assertIn(part, ev["summary"])
        self.assertNotIn("\x1b", ev["summary"])
        self.assertFalse([m for m in self.out.msgs() if m.get("id") == cid and m.get("op") in ("ack", "nack")])
        with open(notes, "wb") as f:
            f.write(b"changed while it waited")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        d = reply(self.out, cid)["data"]
        self.assertEqual((base64.b64decode(d["content_b64"]), d["size"], d["truncated"]), (data, len(data), False),
                         "the bytes the approval named, not the file as it is now")
        cid = self.cmd("fs", {"op": "send", "path": notes, "to": "Laptop"})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.rt.dispatch({"op": "approval", "id": cid, "approved": False})
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")

        big = os.path.join(self.dir, "big.bin")
        with open(big, "wb") as f:
            f.write(b"x" * 1025)
        cid = self.cmd("fs", {"op": "send", "path": big, "to": "Laptop"})
        self.assertEqual(reply(self.out, cid)["fault_code"], "bad_value", "part of a file is never sent")
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval" and m.get("id") == cid],
                         "refused before anyone is asked")
        for extra in ({"offset": 0}, {"length": 4}, {"mode": "create"}, {"to": ""}):
            r = reply(self.out, self.cmd("fs", {"op": "send", "path": notes, "to": "Laptop", **extra}))
            self.assertEqual(r["fault_code"], "bad_value", extra)

        self.boot("trusted")
        r = reply(self.out, self.cmd("fs", {"op": "send", "path": os.path.join(self.dir, "notes.txt"), "to": "Laptop"}))
        self.assertEqual(base64.b64decode(r["data"]["content_b64"]), b"hello computer\n", "trusted sends without asking")

    def test_a_waiting_request_notifies_the_desktop(self):
        self.boot("ask")
        calls = []
        real = self.plugin.popen
        self.plugin.popen = lambda argv, **kw: calls.append(argv) if argv[0] in ("notify-send", "osascript") else real(argv, **kw)
        self.plugin.which = lambda name: "/usr/bin/" + name
        self.plugin.env = {"DISPLAY": ":0"}
        self.plugin.notify_actions = False  # an older notify-send: no buttons, the command to answer with
        cid = self.cmd("exec", {"argv": ["echo", "hi"]})
        self.out.wait_for(lambda m: m.get("name") == "approval")
        self.assertEqual(calls[0][:3], ["notify-send", "--app-name=OpenVibe Link", "OpenVibe: your agent asks"])
        self.assertIn("openvibe-link approve %s" % cid, calls[0][3])
        self.plugin.env = {}
        self.cmd("exec", {"argv": ["echo", "again"]})
        self.assertEqual(len(calls), 1, "no graphical session: no notification")
        self.plugin.notify = False
        self.plugin.env = {"DISPLAY": ":0"}
        self.cmd("exec", {"argv": ["echo", "quiet"]})
        self.assertEqual(len(calls), 1, "notify off")

    def desktop(self, platform="linux"):
        """A graphical session whose notification or dialog the test answers: returns the prompts shown."""
        prompts = []
        real = self.plugin.popen

        def popen(argv, **kw):
            if argv[0] in ("notify-send", "osascript"):
                p = FakePrompt(argv)
                prompts.append(p)
                return p
            return real(argv, **kw)
        self.plugin.popen = popen
        self.plugin.which = lambda name: "/usr/bin/" + name
        self.plugin.platform = platform
        self.plugin.env = {"DISPLAY": ":0"}
        self.plugin.notify_actions = True
        return prompts

    def test_the_notification_approves_and_denies(self):
        # The notification offers its buttons only when the whole request fits on the surface, so the folder here is a
        # short one: the request's summary then fits on every machine (a long path makes it too long to show whole).
        short = tempfile.mkdtemp(prefix="ov-c-", dir="/tmp" if os.path.isdir("/tmp") else None)
        self.addCleanup(lambda: __import__("shutil").rmtree(short, ignore_errors=True))
        self.boot("ask", roots=[short])
        prompts = self.desktop()
        cid = self.cmd("exec", {"argv": ["echo", "from the desktop"]})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        argv = prompts[0].argv
        self.assertIn("--action=approve=Approve", argv)
        self.assertIn("--wait", argv)
        self.assertEqual(argv[-3:-1], ["--", "OpenVibe: your agent asks"])
        prompts[0].answer("approve\n")
        self.assertEqual(reply(self.out, cid)["data"]["stdout"], "from the desktop\n")
        cid = self.cmd("fs", {"op": "write", "path": os.path.join(short, "no.txt"), "content_b64": "eA=="})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        prompts[1].answer("deny\n")
        self.assertEqual(reply(self.out, cid)["fault_code"], "not_allowed")
        self.assertFalse(os.path.exists(os.path.join(short, "no.txt")))

    def test_an_answer_elsewhere_takes_the_notification_down(self):
        self.boot("ask")
        prompts = self.desktop()
        cid = self.cmd("exec", {"argv": ["echo", "cli"]})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        reply(self.out, cid)
        self.assertTrue(prompts[0].closed.wait(5), "the notification is closed once the CLI answered")

    def test_a_desktop_approval_while_the_agent_drives_the_mouse_is_not_taken(self):
        self.boot("ask")
        prompts = self.desktop()
        cid = self.cmd("exec", {"argv": ["echo", "maybe"]})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        t = [time.monotonic()]  # the real clock's value: the command's own deadline counts on it
        self.plugin.clock = lambda: t[0]
        self.plugin.input_ended = t[0] - 0.5  # a click ran half a second ago
        prompts[0].answer("approve\n")
        deadline = time.monotonic() + 5
        while len(prompts) < 2 and time.monotonic() < deadline:
            time.sleep(0.01)
        self.assertEqual(len(prompts), 2, "asked again")
        self.assertIn(cid, self.plugin.pending, "still waiting")
        t[0] += 3
        prompts[1].answer("approve\n")
        self.assertEqual(reply(self.out, cid)["data"]["stdout"], "maybe\n")

    def test_the_tray_shows_approvals_instead(self):
        self.boot("ask")
        prompts = self.desktop()
        self.rt.dispatch({"op": "tray", "attached": True, "ttl_s": 15})
        cid = self.cmd("exec", {"argv": ["echo", "tray"]})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertEqual(prompts, [], "the tray notifies; the plugin stays quiet")
        self.rt.dispatch({"op": "tray", "attached": False})
        self.cmd("exec", {"argv": ["echo", "no tray"]})
        self.assertEqual(len(prompts), 1)

    def test_macos_asks_with_a_dialog(self):
        self.boot("ask")
        prompts = self.desktop("darwin")
        cid = self.cmd("exec", {"argv": ["echo", "mac"]})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        script = prompts[0].argv[2]
        self.assertIn('buttons {"Deny", "Approve"} default button "Deny"', script)
        prompts[0].answer("button returned:Approve, gave up:false\n")
        self.assertEqual(reply(self.out, cid)["data"]["stdout"], "mac\n")
        cid = self.cmd("exec", {"argv": ["echo", "ignored"]})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        prompts[1].answer("button returned:, gave up:true\n")
        time.sleep(0.05)
        self.assertIn(cid, self.plugin.pending, "giving up answers nothing: the request waits until it expires")

    def test_unanswered_requests_expire(self):
        self.boot("ask", approval_timeout_s=10)
        t = [1000.0]
        self.plugin.clock = lambda: t[0]
        self.rt.clock = self.plugin.clock   # the command's own deadline is counted on the same clock
        cid = self.cmd("exec", {"argv": ["echo", "late"]})
        self.plugin.pending[cid] = (self.plugin.pending[cid][0], t[0] + 10, "x")
        t[0] += 11
        tele = self.plugin.poll()
        self.assertEqual((tele["sensors"]["computer_waiting"], tele["sensors"]["computer_level"]), (0, "ask"))
        r = reply(self.out, cid)
        self.assertEqual(r["fault_code"], "not_allowed")

    def test_the_kill_switch_drops_to_observe_and_denies_what_waits(self):
        self.boot("ask")
        cid = self.cmd("exec", {"argv": ["echo", "never"]})
        self.out.wait_for(lambda m: m.get("name") == "approval")
        self.rt.dispatch({"op": "estop"})
        self.assertEqual(reply(self.out, cid)["fault_code"], "local_stop")
        self.assertEqual(self.plugin.effective_level(), "observe")
        r = reply(self.out, self.cmd("exec", {"argv": ["echo", "no"]}))
        self.assertEqual(r["fault_code"], "local_stop")
        self.assertEqual(reply(self.out, self.cmd("fs", {"op": "stat", "path": self.dir}))["op"], "ack", "observing still works")
        self.rt.dispatch({"op": "resume"})
        self.assertEqual(self.plugin.effective_level(), "ask")

    def test_halt_kills_running_programs(self):
        self.boot("trusted", timeout_s=60)
        cid = self.cmd("exec", {"argv": [sys.executable, "-c", "import time; time.sleep(60)"]})
        end = time.monotonic() + 5
        while not self.plugin.procs and time.monotonic() < end:
            time.sleep(0.02)
        self.rt.dispatch({"op": "command", "id": "h", "kind": "halt"})
        r = reply(self.out, cid)
        self.assertNotEqual(r["data"]["exit_code"], 0)

    def test_console_exec_needs_approval_and_local_stop_ends_it(self):
        # Exercise the real command, approval, Popen and local-stop entry points without an interactive desktop.
        # The protocol supplies approval below; desktop notifications are not part of this process spy.
        self.boot("ask", timeout_s=30, notify=False, plugin_platform=sys.platform)
        self.addCleanup(self.plugin.stop)
        ready = os.path.join(self.dir, "console-ready")
        argv = [sys.executable, "-c",
                "import pathlib, sys, time; print('console-ready', flush=True);"
                " pathlib.Path(sys.argv[1]).touch(); time.sleep(30)", ready]
        launches = []
        popen = self.plugin.popen

        def record_popen(args, **kwargs):
            child = popen(args, **kwargs)
            launches.append((args, kwargs, child))
            return child

        self.plugin.popen = record_popen
        cid = self.cmd("exec", {"argv": argv}, deadline_ms=40000)
        approval = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("console-ready", approval["summary"])
        self.assertFalse(launches, "an unapproved command must not start")
        self.rt.dispatch({"op": "approval", "id": cid, "approved": True})
        deadline = time.monotonic() + 10
        while not os.path.exists(ready) and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertTrue(os.path.exists(ready), "the approved fixture reached its running state")
        self.assertEqual(len(launches), 1)
        args, options, child = launches[0]
        self.assertEqual(args, argv)
        if os.name == "nt":
            self.assertTrue(options["creationflags"] & subprocess.CREATE_NEW_PROCESS_GROUP)
            self.assertNotIn("preexec_fn", options)
        else:
            self.assertEqual(os.getpgid(child.pid), child.pid)

        self.rt.local_stop("test fixture stop")
        result = reply(self.out, cid)
        self.assertEqual(result["op"], "ack", result)
        self.assertEqual(result["data"]["stdout"].strip(), "console-ready")
        self.assertFalse(result["data"]["timed_out"], "the local stop, not the command timeout, ended it")
        self.assertNotEqual(child.wait(timeout=2), 0)
        self.assertEqual(self.plugin.effective_level(), "observe")

    def test_full_reaches_outside_the_roots(self):
        self.boot("full")
        r = reply(self.out, self.cmd("fs", {"op": "stat", "path": "/"}))
        self.assertEqual((r["op"], r["data"]["type"]), ("ack", "dir"))

    def test_probe_reaches_the_machines_own_network_only(self):
        import http.server
        import socket as socketlib

        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                if self.path == "/moved":
                    self.send_response(302)
                    self.send_header("Location", "http://1.1.1.1/")
                    self.end_headers()
                    return
                body = b'{"up": true}'
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.send_header("ETag", '"v1"')
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *a):
                pass

        server = http.server.HTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.shutdown)
        port = server.server_address[1]
        self.boot("observe")
        r = reply(self.out, self.cmd("probe", {"target": "http://127.0.0.1:%d/status" % port}))
        self.assertEqual(r["op"], "ack", r)
        self.assertEqual((r["data"]["status"], r["data"]["body"], r["data"]["etag"], r["data"]["content_type"]), (200, '{"up": true}', '"v1"', "application/json"))
        r = reply(self.out, self.cmd("probe", {"target": "http://127.0.0.1:%d/moved" % port}))
        self.assertEqual((r["data"]["status"], r["data"]["location"]), (302, "http://1.1.1.1/"), "a redirect is reported, never followed")
        r = reply(self.out, self.cmd("probe", {"target": "tcp://127.0.0.1:%d" % port}))
        self.assertTrue(r["data"]["open"])
        closed = socketlib.socket()
        closed.bind(("127.0.0.1", 0))
        free = closed.getsockname()[1]
        closed.close()
        r = reply(self.out, self.cmd("probe", {"target": "tcp://127.0.0.1:%d" % free, "timeout_s": 2}))
        self.assertFalse(r["data"]["open"])
        for public in ("http://1.1.1.1/", "tcp://8.8.8.8:53", "https://[2606:4700:4700::1111]/"):
            r = reply(self.out, self.cmd("probe", {"target": public}))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), public)
        for bad in ("ftp://127.0.0.1/", "http://user:pw@127.0.0.1/", "tcp://127.0.0.1", "nonsense"):
            r = reply(self.out, self.cmd("probe", {"target": bad}))
            self.assertEqual(r["fault_code"], "bad_value", bad)
        self.rt.dispatch({"op": "estop"})
        r = reply(self.out, self.cmd("probe", {"target": "tcp://127.0.0.1:%d" % port}))
        self.assertTrue(r["data"]["open"], "a probe is read-only: it runs while stopped")

    def test_probe_can_be_turned_off(self):
        self.boot("trusted", probe=False)
        self.assertNotIn("probe", self.out.msgs()[0]["capabilities"])
        r = reply(self.out, self.cmd("probe", {"target": "tcp://127.0.0.1:1"}))
        self.assertEqual(r["fault_code"], "unsupported")

    def test_screen_tool_detection(self):
        which = lambda name: "/usr/bin/" + name if name in ("grim", "scrot") else None
        self.assertEqual(Computer(which=which, env={"WAYLAND_DISPLAY": "wayland-0"}, platform="linux")._screen_tool()[0], "grim")
        self.assertEqual(Computer(which=which, env={"DISPLAY": ":0"}, platform="linux")._screen_tool()[0], "scrot")
        self.assertIsNone(Computer(which=which, env={}, platform="linux")._screen_tool())
        mac = Computer(which=lambda n: "/usr/sbin/screencapture" if n == "screencapture" else None, env={}, platform="darwin")
        self.assertEqual(mac._screen_tool()[1]("/tmp/x.png"), ["screencapture", "-x", "-t", "png", "/tmp/x.png"])

    @unittest.skipIf(sys.platform == "win32", "X11 and a shell-script ov-desk: Linux and macOS only")
    def test_on_x11_ov_desk_takes_the_screen_and_an_older_one_falls_back(self):
        # Link v0.78: `ov-desk shot` (MIT-SHM + libjpeg-turbo, in-process) instead of a forked tool's PNG re-encoded with
        # Pillow; 93% less CPU and 10x quicker in the race. An ov-desk without `shot` (exit 2) is not asked again; Wayland
        # and OPENVIBE_SCREEN_SHOT=0 keep the tool.
        d = tempfile.mkdtemp()
        self.addCleanup(lambda: __import__("shutil").rmtree(d, ignore_errors=True))
        exe = os.path.join(d, "ov-desk")
        seen = os.path.join(d, "argv")
        with open(exe, "w") as f:
            f.write('#!/bin/sh\necho "$@" > "%s"\n[ "$1" = shot ] || exit 2\n'
                    'echo \'{"format":"jpeg","width":640,"height":400,"content_b64":"/9j/AAAA"}\'\n' % seen)
        os.chmod(exe, 0o755)
        which = lambda name: "/usr/bin/" + name if name == "import" else None
        c = Computer(which=which, env={"DISPLAY": ":7"}, platform="linux")
        with mock.patch.object(Computer, "_native_display", return_value=exe):
            shot = c._native_shot(c._screen_tool(), 640)
            self.assertEqual(shot, {"format": "jpeg", "width": 640, "height": 400, "content_b64": "/9j/AAAA"})
            with open(seen) as f:
                self.assertEqual(f.read().split(), ["shot", "-display", ":7", "-max-width", "640", "-max-bytes", str(300 * 1024)])
            self.assertIsNone(c._native_shot(("grim", None), 640), "Wayland keeps grim")
            off = Computer(which=which, env={"DISPLAY": ":7", "OPENVIBE_SCREEN_SHOT": "0"}, platform="linux")
            self.assertIsNone(off._native_shot(off._screen_tool(), 640))
            with open(exe, "w") as f:
                f.write("#!/bin/sh\nexit 2\n")
            older = Computer(which=which, env={"DISPLAY": ":7"}, platform="linux")
            self.assertIsNone(older._native_shot(older._screen_tool(), 640))
            self.assertTrue(older._shot_unsupported, "an ov-desk without shot is not asked again")

    def test_screen_capture_encodes_a_jpeg(self):
        try:
            from PIL import Image
        except ImportError:
            self.skipTest("pillow not installed")
        self.boot("observe")
        src = os.path.join(self.dir, "frame.png")
        Image.new("RGB", (2560, 1440), (30, 90, 200)).save(src)
        tool = ("fake", lambda out: [sys.executable, "-c", "import shutil,sys; shutil.copy(sys.argv[1], sys.argv[2])", src, out])
        self.plugin._screen_tool = lambda: tool
        r = reply(self.out, self.cmd("screen", {"max_width": 1280}))
        d = r["data"]
        self.assertEqual((d["format"], d["width"], d["height"]), ("jpeg", 1280, 720))
        self.assertEqual(base64.b64decode(d["content_b64"])[:2], b"\xff\xd8")


    # ---- the live screen -----------------------------------------------------------------------------------------
    def boot_stream(self, level="observe", **config):
        """A plugin whose screen tool copies one JPEG, so frames come without a display."""
        self.boot(level, notify=False, **config)
        src = os.path.join(self.dir, "screen.jpg")
        with open(src, "wb") as f:
            f.write(b"\xff\xd8\xff\xe0" + b"\x00" * 64 + b"\xff\xd9")
        self.plugin._screen_tool = lambda: ("scrot", lambda out: [sys.executable, "-c", "import shutil,sys; shutil.copy(sys.argv[1], sys.argv[2])", src, out])
        self.plugin._have_pillow = lambda: False
        self.plugin._native_jpeg = lambda tool, path: [sys.executable, "-c", "import shutil,sys; shutil.copy(sys.argv[1], sys.argv[2])", src, path]

    def test_screen_stream_emits_frames_at_every_level_and_stops(self):
        self.boot_stream("observe")
        r = reply(self.out, self.cmd("screen_stream", {"action": "start", "seconds": 60, "fps": 5}))
        self.assertEqual(r["op"], "ack")
        d = r["data"]
        self.assertEqual((d["streaming"], d["seconds"], d["fps"], d["tool"]), (True, 60, 5, "scrot"))
        frame = self.out.wait_for(lambda m: m.get("op") == "video" and m.get("stream") == "screen")
        self.assertEqual(frame["format"], "jpeg")
        self.assertTrue(frame["path"].startswith(tempfile.gettempdir()))
        self.out.wait_for(lambda m: m.get("op") == "video" and m.get("path", "").endswith("frame-1.jpg"))
        self.assertEqual(self.plugin.poll()["sensors"]["computer_screen_stream"], "live")
        stop = reply(self.out, self.cmd("screen_stream", {"action": "stop"}))
        self.assertEqual(stop["data"], {"streaming": False, "stopped": True})
        ended = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "screen_stream_ended")
        self.assertEqual((ended["sid"], ended["reason"]), (d["sid"], "stopped by its owner"))
        self.assertFalse(os.path.exists(os.path.dirname(frame["path"])), "the frames' folder is removed")
        self.assertEqual(self.plugin.poll()["sensors"]["computer_screen_stream"], "off")

    def test_screen_stream_frames_name_their_capture_and_a_stop_by_sid_ends_only_that_one(self):
        # The core publishes a frame only for the capture its start's answer named, and ends a start it did not publish
        # (a newer start or stop came first) by its sid, never the capture that replaced it.
        self.boot_stream()
        a = reply(self.out, self.cmd("screen_stream", {"action": "start", "seconds": 60}))["data"]
        self.assertIs(a.get("sid_scoped"), True, "the core relies on sid-tagged frames and stops only when told so")
        frame = self.out.wait_for(lambda m: m.get("op") == "video" and m.get("stream") == "screen")
        self.assertEqual(frame.get("sid"), a["sid"])
        b = reply(self.out, self.cmd("screen_stream", {"action": "start", "seconds": 60}))["data"]
        self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "screen_stream_ended" and m.get("sid") == a["sid"])
        later = self.out.wait_for(lambda m: m.get("op") == "video" and m.get("sid") == b["sid"])
        self.assertEqual(later["stream"], "screen")
        old = reply(self.out, self.cmd("screen_stream", {"action": "stop", "sid": a["sid"]}))
        self.assertEqual(old["data"], {"streaming": False, "stopped": False})
        self.assertEqual(self.plugin.poll()["sensors"]["computer_screen_stream"], "live")
        bad = reply(self.out, self.cmd("screen_stream", {"action": "stop", "sid": 7}))
        self.assertEqual((bad["op"], bad["fault_code"]), ("nack", "bad_value"))
        stop = reply(self.out, self.cmd("screen_stream", {"action": "stop", "sid": b["sid"]}))
        self.assertEqual(stop["data"], {"streaming": False, "stopped": True})
        self.assertEqual(self.plugin.poll()["sensors"]["computer_screen_stream"], "off")

    def test_screen_stream_ends_on_the_kill_switch_and_is_refused_while_latched(self):
        self.boot_stream("trusted")
        first = reply(self.out, self.cmd("screen_stream", {"action": "start", "seconds": 60}))["data"]
        self.rt.dispatch({"op": "estop"})
        ended = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "screen_stream_ended")
        self.assertEqual((ended["sid"], ended["reason"]), (first["sid"], "stopped on the machine"))
        r = reply(self.out, self.cmd("screen_stream", {"action": "start"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "local_stop"))

    def test_screen_stream_replaces_and_ends_on_its_own(self):
        self.boot_stream()
        a = reply(self.out, self.cmd("screen_stream", {"action": "start", "seconds": 60}))["data"]
        b = reply(self.out, self.cmd("screen_stream", {"action": "start", "seconds": 30}))["data"]
        self.assertNotEqual(a["sid"], b["sid"])
        ended = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "screen_stream_ended")
        self.assertEqual((ended["sid"], ended["reason"]), (a["sid"], "replaced"))
        # Time up: a clock moved past the end stops the frames.
        self.plugin.stream["until"] = 0
        late = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "screen_stream_ended" and m.get("sid") == b["sid"])
        self.assertEqual(late["reason"], "time is up")

    def test_screen_stream_refusals(self):
        self.boot("observe", allow_screen_stream=False)
        self.plugin._screen_tool = lambda: ("scrot", lambda out: ["true"])
        r = reply(self.out, self.cmd("screen_stream", {"action": "start"}))
        self.assertEqual(r["fault_code"], "unsupported")
        self.boot("observe")
        r = reply(self.out, self.cmd("screen_stream", {"action": "start"}))
        self.assertEqual((r["fault_code"], r["message"]), ("unsupported", "no screen capture tool on this machine"))
        self.plugin._screen_tool = lambda: ("gnome-screenshot", lambda out: ["true"])
        self.plugin._have_pillow = lambda: False
        r = reply(self.out, self.cmd("screen_stream", {"action": "start"}))
        self.assertIn("install Pillow", r["message"])
        r = reply(self.out, self.cmd("screen_stream", {"action": "watch"}))
        self.assertEqual(r["fault_code"], "bad_value")

    def test_screen_stream_capability_and_native_jpeg_tools(self):
        c = Computer(env={}, platform="linux")
        self.assertEqual(c._native_jpeg(("grim", None), "/t/f.jpg"), ["grim", "-t", "jpeg", "-q", "70", "/t/f.jpg"])
        self.assertEqual(c._native_jpeg(("screencapture", None), "/t/f.jpg"), ["screencapture", "-x", "-t", "jpg", "/t/f.jpg"])
        self.assertIsNone(c._native_jpeg(("gnome-screenshot", None), "/t/f.jpg"))
        which = lambda name: "/usr/bin/" + name if name == "grim" else None
        w = Computer(which=which, env={"WAYLAND_DISPLAY": "wayland-0"}, platform="linux")
        self.assertTrue(w.describe({"level": "observe"})["screen"]["stream"])
        self.assertFalse(w.describe({"level": "observe", "allow_screen_stream": False})["screen"]["stream"])

    # ---- input ---------------------------------------------------------------------------------------------------
    def boot_input(self, level, platform="linux", tool="xdotool", size=(2560, 1440)):
        self.argvs = []

        class Proc:
            returncode = 0
            pid = 1

            def communicate(self_, timeout=None):
                return b"", b""

        def popen(argv, **kw):
            self.argvs.append(argv)
            return Proc()

        self.dir = tempfile.mkdtemp(prefix="ov-computer-")
        self.addCleanup(lambda: __import__("shutil").rmtree(self.dir, ignore_errors=True))
        self.out = Out()
        env = {"DISPLAY": ":0"} if platform == "linux" else {}
        self.plugin = Computer(which=lambda n: "/usr/bin/" + n if n == tool else None, popen=popen, env=env,
                               platform=platform, screen_size=lambda t: size)
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": level, "roots": [self.dir], "notify": False}})
        self.n = 0
        return self.out.msgs()

    def test_input_tool_detection(self):
        xdo = lambda n: "/usr/bin/xdotool" if n == "xdotool" else None
        self.assertEqual(Computer(which=xdo, env={"DISPLAY": ":0"}, platform="linux")._input_tool(), "xdotool")
        self.assertIsNone(Computer(which=xdo, env={"DISPLAY": ":0", "WAYLAND_DISPLAY": "wayland-0"}, platform="linux")._input_tool(), "not on Wayland")
        self.assertIsNone(Computer(which=xdo, env={}, platform="linux")._input_tool(), "no session")
        self.assertEqual(Computer(which=lambda n: "/opt/homebrew/bin/cliclick" if n == "cliclick" else None, env={}, platform="darwin")._input_tool(), "cliclick")
        caps = self.boot_input("trusted")[0]["capabilities"]
        self.assertEqual(caps["input"], {"level": "trusted", "tool": "xdotool", "scroll": True, "agent_seat": False,
                                         "method": {"rung": 6, "id": "foreground", "name": "Foreground with consent",
                                                    "pointer": True, "focus": True, "clipboard": False,
                                                    "visible": True, "needs_screen": True}})

    def test_input_is_an_acting_command(self):
        self.boot_input("observe")
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 10, "y": 10}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"))
        self.boot_input("ask")
        cid = self.cmd("input", {"action": "click", "x": 640, "y": 360, "width": 1280, "height": 720})
        ev = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval")
        self.assertEqual((ev["kind"], ev["summary"]), ("input", "click at 640, 360 of a 1280\u00d7720 picture of the screen"))
        self.assertEqual(self.argvs, [], "nothing touches the screen before the owner approves")
        self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["op"], "ack")

    def test_unknown_fields_are_refused_for_probe_fs_input_screen_and_browser(self):
        # Plan item 13: a field a kind does not read is refused with bad_value, before the owner is asked or anything
        # runs, never ignored (a misspelled "offest" read the whole file; a "copilot" on fs was dropped silently).
        self.boot_input("ask")
        note = os.path.join(self.dir, "note.txt")
        with open(note, "w") as f:
            f.write("kept\n")
        refused = [
            ("probe", {"target": "tcp://127.0.0.1:9", "timeout": 1}, "timeout"),
            ("fs", {"op": "read", "path": note, "offest": 2}, "offest"),
            ("fs", {"op": "write", "path": note, "content_b64": "eA==", "overwrite": True}, "overwrite"),
            ("fs", {"op": "list", "path": self.dir, "copilot": True}, "copilot"),
            ("screen", {"max_widht": 640}, "max_widht"),
            ("input", {"action": "click", "x": 1, "y": 1, "button": "right"}, "button"),
            ("input", {"action": "type", "text": "hi", "delay_ms": 0}, "delay_ms"),
            ("browser", {"action": "open", "url": "https://example.com/", "new_tab": True}, "new_tab"),
            ("browser", {"action": "screenshot", "full_page": True, "password": "s3cret"}, "full_page"),
        ]
        for kind, value, field in refused:
            r = reply(self.out, self.cmd(kind, value))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), (kind, value))
            self.assertIn("%s does not take %s" % (kind, field), r["message"], (kind, value))
        r = reply(self.out, self.cmd("input", {"action": "key", "keys": "Return", "a": 1, "b": 2, "c": 3, "\x1b[2Jd": 4}))
        self.assertIn("input does not take \\x1b[2Jd, a, b …", r["message"], "named escaped, at most three")
        self.assertNotIn("s3cret", "".join(m.get("message", "") for m in self.out.msgs()), "a value is never repeated")
        self.assertEqual(self.argvs, [], "nothing ran and nobody was asked")
        self.assertFalse([m for m in self.out.msgs() if m.get("op") == "event"], "no approval was asked")
        with open(note) as f:
            self.assertEqual(f.read(), "kept\n")

        # Every field a kind reads still gets through: OpenVibe.Bot's bot.command@1 fields (pinned from
        # OpenVibe.Contracts, contracts/bot/command.v1.json) and this plugin's own.
        contract = {
            "probe": {"target", "timeout_s"},
            "fs": {"op", "path", "offset", "length", "content_b64", "mode"},
            "screen": {"max_width", "desk"},
            "input": {"action", "x", "y", "width", "height", "dy", "text", "keys", "desk"},
            "browser": {"action", "url", "origins", "selector", "text", "key", "max_width", "desk",
                        "routine", "inputs", "resume", "confirm"},   # bot.command@1 1.2.0: a browser routine (plan 310)
        }
        import openvibe_computer as oc
        for kind, fields in contract.items():
            self.assertLessEqual(fields, oc.KNOWN_FIELDS[kind], kind)
            Computer._known_fields(kind, dict.fromkeys(oc.KNOWN_FIELDS[kind]))
        Computer._known_fields("exec", {"anything": 1})   # exec is checked by its own EXEC_FIELDS, not here
        # The tab a browser command is bound to (plan item 22), sent by a caller and by the core's blind fill after it
        # claimed the single-use grant: refusing it would burn that grant.
        Computer._known_fields("browser", {"action": "blind_fill", "request_id": "fr_" + "a" * 16, "origin": "https://a.example",
                                           "username": "u", "password": "p", "submit": False, "tab": "tab-0000abcd-1"})
        # The fields main's features read since: input's seq (the desk picture it was aimed at, plan item 170) and a
        # browser routine's routine, inputs, resume and confirm (plan item 310). A routine's own index ("from") stays
        # refused: it resumes only by the Link's token.
        Computer._known_fields("input", {"action": "click", "x": 1, "y": 1, "width": 2, "height": 2, "seq": 7, "desk": "d"})
        Computer._known_fields("browser", {"action": "routine", "routine": {}, "inputs": {}, "resume": "t", "confirm": []})
        # A browser command may ask for its method-labelled receipt (item 17), as an input does.
        Computer._known_fields("browser", {"action": "click", "selector": "#go", "receipt": True})
        with self.assertRaises(Fault) as refused_from:
            Computer._known_fields("browser", {"action": "routine", "routine": {}, "from": 1})
        self.assertEqual(refused_from.exception.code, "bad_value")
        r = reply(self.out, self.cmd("fs", {"op": "read", "path": note, "offset": 2, "length": 2}))
        self.assertEqual((r["op"], base64.b64decode(r["data"]["content_b64"])), ("ack", b"pt"))
        cid = self.cmd("input", {"action": "click", "x": 640, "y": 360, "width": 1280, "height": 720, "copilot": False,
                                 "receipt": False, "desk": "main"})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.plugin.on_approval(cid, False)
        self.assertEqual(reply(self.out, cid)["op"], "nack")

    def test_input_scales_the_picture_to_the_screen(self):
        self.boot_input("trusted")
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 640, "y": 360, "width": 1280, "height": 720}))
        self.assertEqual(r["data"], {"done": True, "action": "click", "x": 1280, "y": 720})
        self.assertEqual(self.argvs[-1], ["xdotool", "mousemove", "1280", "720", "click", "1"])
        reply(self.out, self.cmd("input", {"action": "double_click", "x": 5, "y": 5}))
        self.assertEqual(self.argvs[-1], ["xdotool", "mousemove", "5", "5", "click", "--repeat", "2", "1"], "no picture: screen pixels")
        reply(self.out, self.cmd("input", {"action": "scroll", "dy": -3}))
        self.assertEqual(self.argvs[-1], ["xdotool", "click", "--repeat", "3", "4"])
        reply(self.out, self.cmd("input", {"action": "type", "text": "-hello"}))
        self.assertEqual(self.argvs[-1], ["xdotool", "type", "--delay", "12", "--", "-hello"], "text is never an option")
        reply(self.out, self.cmd("input", {"action": "key", "keys": "ctrl+s"}))
        self.assertEqual(self.argvs[-1], ["xdotool", "key", "--", "ctrl+s"])

    def test_input_refuses_what_it_should_not_send(self):
        self.boot_input("trusted")
        before = len(self.argvs)
        for value, code in [({"action": "key", "keys": "ctrl+s; rm -rf ~"}, "bad_value"),
                            ({"action": "key", "keys": "--help"}, "bad_value"),
                            ({"action": "drag"}, "bad_value"),
                            ({"action": "click"}, "bad_value"),
                            ({"action": "click", "x": 1, "y": 1, "width": 100}, "bad_value"),
                            ({"action": "type", "text": "x" * 2001}, "bad_value"),
                            ({"action": "scroll", "dy": 0}, "bad_value")]:
            r = reply(self.out, self.cmd("input", value))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", code), value)
        self.assertEqual(len(self.argvs), before)

    def test_method_ladder_names_every_rung(self):
        from openvibe_computer.method import ANSWERS, RUNGS, method_for, rung_dict
        self.assertEqual([r for r, _i, _n, _a in RUNGS], [1, 2, 3, 4, 5, 6])
        for rung in (1, 2, 3, 4, 5, 6):
            m = rung_dict(rung)
            self.assertEqual(m["rung"], rung)
            self.assertEqual([k for k in m if k in ANSWERS], list(ANSWERS))
        six = method_for("xdotool")
        self.assertEqual((six["id"], six["pointer"], six["focus"], six["clipboard"], six["visible"], six["needs_screen"]),
                         ("foreground", True, True, False, True, True))
        self.assertEqual(method_for("cliclick")["rung"], 6)
        self.assertEqual(method_for("page")["rung"], 3)
        self.assertEqual(method_for("xdotool", own_display=True)["rung"], 1)
        self.assertEqual(method_for("xdotool", lent=True)["rung"], 1)
        self.assertFalse(any(rung_dict(1)[a] for a in ANSWERS), "own space never touches the person's desktop")
        six["rung"] = 99
        self.assertEqual(method_for("xdotool")["rung"], 6, "a returned method is a copy, not the table")

    def test_input_receipt_names_the_foreground_method(self):
        self.boot_input("trusted")
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 10, "y": 10, "receipt": True}))
        self.assertEqual(r["op"], "ack", r)
        method = r["data"]["method"]
        self.assertEqual((method["rung"], method["id"], method["pointer"], method["focus"], method["visible"]),
                         (6, "foreground", True, True, True))
        self.assertEqual(r["data"]["receipt"]["method"], method, "the answers travel inside the receipt")

    def test_input_on_its_own_display_receipt_names_rung_one(self):
        argvs = []

        class Proc:
            returncode = 0
            pid = 1

            def communicate(self_, timeout=None):
                return b"", b""

        def popen(argv, **kw):
            argvs.append(argv)
            return Proc()

        p = Computer(which=lambda n: "/usr/bin/xdotool" if n == "xdotool" else None, popen=popen, env={},
                       platform="linux", screen_size=lambda t: (1280, 800))
        run, _summary = p._input_op("xdotool", {"action": "click", "x": 10, "y": 10, "receipt": True},
                                      env={"DISPLAY": ":99"}, desk="private")
        out = run()
        self.assertEqual(out["method"]["rung"], 1, out)
        self.assertEqual(out["method"]["id"], "own_space")
        self.assertFalse(any(out["method"][a] for a in ("pointer", "focus", "clipboard", "visible", "needs_screen")))
        self.assertEqual(out["receipt"]["method"], out["method"])
        self.assertEqual(argvs[-1][:2], ["xdotool", "mousemove"])

    def test_method_labels_browser_and_lent_receipts(self):
        # Real browser.py shapes: click/double_click/right_click/key carry a receipt (implicit, asked or not);
        # move/wheel/type are plain {"done": True} acknowledgements. Every receipt that exists is labelled rung 3,
        # a requested receipt with no capture behind it falls back to available:False + method (no extra capture),
        # and plain acknowledgements stay byte-identical. A lent desktop labels a requested receipt rung 1.
        class FakeBrowser:
            def viewport(self):
                return (1280, 800)

            def mouse(self, action, x, y):
                if action == "move":
                    return {"done": True}
                return {"done": True, "receipt": {"url_changed": False, "appeared": [], "gone": 0}}

            def wheel(self, x, y, dy):
                return {"done": True}

            def insert(self, text):
                return {"done": True}

            def keys(self, keys):
                return {"done": True, "receipt": {"url_changed": False, "appeared": [], "gone": 0}}

        p = Computer(which=lambda n: None, env={}, platform="linux", screen_size=lambda t: (1280, 800))
        p._on_page = lambda desk, act, env=None: act(FakeBrowser())
        for value in ({"action": "click", "x": 10, "y": 10}, {"action": "double_click", "x": 10, "y": 10},
                      {"action": "right_click", "x": 10, "y": 10}, {"action": "key", "keys": "Return"}):
            run, _s = p._input_op("page", value, desk="browser-desk")
            out = run()
            self.assertEqual(out["method"]["rung"], 3, out)
            self.assertEqual(out["receipt"]["method"], out["method"])
        run, _s = p._input_op("page", {"action": "key", "keys": "Return", "receipt": True}, desk="browser-desk")
        self.assertEqual(run()["receipt"]["method"]["rung"], 3)
        run, _s = p._input_op("page", {"action": "move", "x": 10, "y": 10}, desk="browser-desk")
        self.assertEqual(run(), {"done": True, "action": "move", "x": 10, "y": 10}, "a plain move acknowledgement is unchanged")
        run, _s = p._input_op("page", {"action": "scroll", "dy": -2}, desk="browser-desk")
        self.assertEqual(run(), {"done": True, "action": "scroll"}, "a plain wheel acknowledgement is unchanged")
        run, _s = p._input_op("page", {"action": "type", "text": "hi"}, desk="browser-desk")
        self.assertEqual(run(), {"done": True, "action": "type"}, "a plain type acknowledgement is unchanged")
        run, _s = p._input_op("page", {"action": "type", "text": "hi", "receipt": True}, desk="browser-desk")
        out = run()
        self.assertEqual(out["receipt"], {"available": False, "method": out["method"]},
                         "a requested receipt with no capture behind it falls back without taking one")
        self.assertEqual(out["method"]["rung"], 3)

        class FakeLent:
            def xdotool(self, argv):
                return {"ok": True, "err": ""}

        run, _s = Computer(which=lambda n: None, env={}, platform="linux")._input_op(
            "xdotool", {"action": "click", "x": 10, "y": 10, "receipt": True}, lent=FakeLent())
        out = run()
        self.assertEqual(out["method"]["rung"], 1, out)
        self.assertEqual(out["receipt"]["method"], out["method"])
        run, _s = Computer(which=lambda n: None, env={}, platform="linux")._input_op(
            "xdotool", {"action": "click", "x": 10, "y": 10}, lent=FakeLent())
        self.assertNotIn("method", run(), "a plain lent acknowledgement is unchanged")

    def test_method_labels_machine_browser_receipts(self):
        # The browser command kind (machine browser, env=None) labels its acting receipts rung 3 too: fill's
        # input_sent, press/back/click receipts, and a requested receipt falls back without extra capture.
        class FakeMachineBrowser:
            allow_downloads = False
            allowed_origins = ()

            def alive(self):
                return True

            def click(self, selector=None, text=None):
                return {"url": "https://example.org/", "receipt": {"url_changed": False, "appeared": [], "gone": 0}}

            def fill(self, selector, text):
                return {"done": True, "selector": selector, "chars": len(text), "receipt": {"outcome": "input_sent"}}

            def press(self, key):
                return {"url": "https://example.org/", "receipt": {"url_changed": False, "appeared": [], "gone": 0}}

            def back(self):
                return {"url": "https://example.org/", "receipt": {"url_changed": True, "appeared": [], "gone": 0}}

            def read(self):
                return {"url": "https://example.org/", "text": "page"}

        machine = FakeMachineBrowser()
        p = Computer(which=lambda n: "/usr/bin/" + n, env={}, platform="linux",
                       browser_factory=lambda b, pr, h, env=None: machine)
        p._set_task_origins = lambda b, o: None
        p._set_downloads = lambda b: None
        for value in ({"action": "click", "selector": "#go"}, {"action": "fill", "selector": "#f", "text": "hi"},
                      {"action": "press", "key": "Enter"}, {"action": "back"}):
            run, _summary, _acting = p._browser_op(value, "trusted")
            out = run()
            self.assertEqual(out["method"]["rung"], 3, value)
            self.assertEqual(out["receipt"]["method"], out["method"], value)
        run, _summary, _acting = p._browser_op({"action": "read", "receipt": True}, "trusted")
        out = run()
        self.assertEqual(out["receipt"], {"available": False, "method": out["method"]},
                         "a requested browser receipt with none behind it falls back without extra capture")
        run, _summary, _acting = p._browser_op({"action": "read"}, "trusted")
        out = run()
        self.assertNotIn("method", out, "a plain read carries no method label")
        self.assertNotIn("receipt", out, "a plain read gets no receipt it did not ask for")
        # Exactly the page and main's Now-card name for it (watching, #252): nothing else added.
        self.assertEqual(out, {"url": "https://example.org/", "text": "page",
                               "watching": {"surface": "page", "label": "example.org", "detail": "example.org"}},
                         "a plain read acknowledgement is unchanged")

    def test_observe_input_with_receipt_is_refused_without_a_method(self):
        self.boot_input("observe")
        before = len(self.argvs)
        r = reply(self.out, self.cmd("input", {"action": "click", "x": 10, "y": 10, "receipt": True}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), r)
        self.assertNotIn("method", r.get("data") or {})
        self.assertEqual(len(self.argvs), before, "nothing was sent")

    def test_input_keys_on_x11_are_key_names_never_text(self):
        # xdotool skips a name it does not know ("Hello", "enter") and reads "12" as a raw keycode, after the approval.
        # Every such name is refused before the owner is asked; known names go to xdotool as X spells them.
        self.boot_input("ask")
        for keys in ("Hello", "enter_key", "12", "ctrl+Hello", "hyper+s", "ctrl++", "a+b", "ctrl+shift+alt+super+meta+s"):
            r = reply(self.out, self.cmd("input", {"action": "key", "keys": keys}))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "bad_value"), keys)
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval"], "refused before any approval")
        self.assertEqual(self.argvs, [])
        cid = self.cmd("input", {"action": "key", "keys": "cmd+enter"})
        ev = self.out.wait_for(lambda m: m.get("op") == "event" and m.get("name") == "approval")
        self.assertEqual(ev["summary"], "press cmd+enter (super+Return)", "the approval says what is pressed")
        self.plugin.on_approval(cid, True)
        self.assertEqual(reply(self.out, cid)["op"], "ack")
        self.assertEqual(self.argvs[-1], ["xdotool", "key", "--", "super+Return"])
        self.boot_input("trusted")
        for keys, sent in [("Return", "Return"), ("page_up", "Page_Up"), ("ctrl+shift+T", "ctrl+shift+T"), ("ctrl+-", "ctrl+minus"),
                           ("option+F12", "alt+F12"), ("BackSpace", "BackSpace"), ("shift", "shift"), ("XF86AudioMute", "XF86AudioMute")]:
            r = reply(self.out, self.cmd("input", {"action": "key", "keys": keys}))
            self.assertEqual(r["op"], "ack", keys)
            self.assertEqual(self.argvs[-1], ["xdotool", "key", "--", sent], keys)

    def test_input_on_macos_refuses_an_unknown_key_before_approval(self):
        self.boot_input("ask", platform="darwin", tool="cliclick", size=(1440, 900))
        r = reply(self.out, self.cmd("input", {"action": "key", "keys": "Hello"}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "unsupported"))
        self.assertFalse([m for m in self.out.msgs() if m.get("name") == "approval"])

    def test_input_on_macos_uses_cliclick(self):
        self.boot_input("trusted", platform="darwin", tool="cliclick", size=(1440, 900))
        reply(self.out, self.cmd("input", {"action": "right_click", "x": 640, "y": 400, "width": 1280, "height": 800}))
        self.assertEqual(self.argvs[-1], ["cliclick", "rc:720,450"])
        reply(self.out, self.cmd("input", {"action": "key", "keys": "cmd+shift+s"}))
        self.assertEqual(self.argvs[-1], ["cliclick", "kd:cmd", "kd:shift", "t:s", "ku:shift", "ku:cmd"])
        reply(self.out, self.cmd("input", {"action": "key", "keys": "Return"}))
        self.assertEqual(self.argvs[-1], ["cliclick", "kp:return"])
        r = reply(self.out, self.cmd("input", {"action": "scroll", "dy": 2}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "unsupported"))

    # ---- the 2026-11-05 review: approval content, identity, stop and lifetime ---------------------------------------
    def boot_control(self):
        """A plugin whose environment names the Node's own config and state directories, both inside the roots."""
        self.dir = tempfile.mkdtemp(prefix="ov-computer-")
        self.addCleanup(lambda: __import__("shutil").rmtree(self.dir, ignore_errors=True))
        cfg, state = os.path.join(self.dir, "config"), os.path.join(self.dir, "state")
        os.makedirs(cfg)
        os.makedirs(state)
        with open(os.path.join(cfg, "config.json"), "w") as f:
            f.write('{"level": "observe"}')
        with open(os.path.join(cfg, "credential.json"), "w") as f:
            f.write("{}")
        with open(os.path.join(state, "latch.json"), "w") as f:
            f.write("{}")
        open(os.path.join(state, "node.sock"), "w").close()
        self.cfg, self.state = cfg, state
        self.out = Out()
        self.plugin = Computer(env={"OPENVIBE_LINK_CONFIG": cfg, "OPENVIBE_LINK_STATE": state}, platform="linux")
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": "full", "roots": [self.dir]}})
        self.n = 0

    def test_control_files_are_never_reachable_by_the_file_api(self):
        # F2: read, list, stat, mkdir and write all refuse the Node's config/state, even at full, and through aliases.
        self.boot_control()
        for path, op in ((os.path.join(self.cfg, "config.json"), "stat"),
                         (os.path.join(self.cfg, "config.json"), "read"),
                         (os.path.join(self.state, "latch.json"), "read"),
                         (os.path.join(self.state, "node.sock"), "stat"),
                         (self.cfg, "list"),
                         (self.state, "list"),
                         (os.path.join(self.state, "new"), "mkdir")):
            value = {"op": op, "path": path}
            if op == "write":
                value["content_b64"] = "eA=="
            r = reply(self.out, self.cmd("fs", value))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), (op, path))
        alias = os.path.join(self.dir, "alias.json")
        os.symlink(os.path.join(self.cfg, "config.json"), alias)
        self.assertEqual(reply(self.out, self.cmd("fs", {"op": "stat", "path": alias}))["fault_code"], "not_allowed",
                         "a symlink to a control file")
        hard = os.path.join(self.dir, "hard.json")
        os.link(os.path.join(self.cfg, "config.json"), hard)
        self.assertEqual(reply(self.out, self.cmd("fs", {"op": "read", "path": hard}))["fault_code"], "not_allowed",
                         "a hard link to a control file")
        r = reply(self.out, self.cmd("fs", {"op": "write", "path": os.path.join(self.cfg, "config.json"),
                                            "content_b64": "eA==", "mode": "overwrite"}))
        self.assertEqual(r["fault_code"], "not_allowed", "an approved/trusted overwrite of config.json")
        with open(os.path.join(self.cfg, "config.json")) as f:
            self.assertEqual(f.read(), '{"level": "observe"}')

    def test_a_home_layout_still_serves_a_root_inside_it(self):
        # F2: with --home, config and state are one directory; a root below it stays usable while its control entries
        # (and the state's own folders) are not.
        self.dir = tempfile.mkdtemp(prefix="ov-home-")
        self.addCleanup(lambda: __import__("shutil").rmtree(self.dir, ignore_errors=True))
        work = os.path.join(self.dir, "work")
        os.makedirs(work)
        os.makedirs(os.path.join(self.dir, "plugins"))
        with open(os.path.join(self.dir, "config.json"), "w") as f:
            f.write("{}")
        with open(os.path.join(self.dir, "latch.json"), "w") as f:
            f.write("{}")
        with open(os.path.join(work, "notes.txt"), "w") as f:
            f.write("hello\n")
        self.out = Out()
        self.plugin = Computer(env={"OPENVIBE_LINK_CONFIG": self.dir, "OPENVIBE_LINK_STATE": self.dir},
                               platform="linux")
        self.rt = Runtime(self.plugin, infile=io.StringIO(""), outfile=self.out)
        self.rt.dispatch({"op": "hello", "config": {"level": "full", "roots": [work]}})
        self.n = 0
        self.assertEqual(reply(self.out, self.cmd("fs", {"op": "read", "path": os.path.join(work, "notes.txt")}))["op"],
                         "ack", "a root inside the Node home works")
        for path in (self.dir, os.path.join(self.dir, "config.json"), os.path.join(self.dir, "latch.json"),
                     os.path.join(self.dir, "latch.json.tmp"), os.path.join(self.dir, "plugins")):
            r = reply(self.out, self.cmd("fs", {"op": "stat", "path": path}))
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"), path)

    def test_exec_approval_shows_the_whole_request_escaped(self):
        # F5: the full argv, resolved program, cwd, stdin size/digest and the account warning; nothing raw.
        self.boot("ask")
        stdin = "secret input\n"
        long_arg = "A" * 400
        argv = [sys.executable, "-c", "print('x')", long_arg, "tail-UNIQUE-MARK", "line\n\x1b[31mred\u202eevil"]
        cid = self.cmd("exec", {"argv": argv, "stdin": stdin})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        summary = ev["summary"]
        self.assertIn("tail-UNIQUE-MARK", summary, "the whole argv, not only its first 300 characters")
        self.assertIn(os.path.realpath(sys.executable), summary, "the resolved executable")
        self.assertIn("executable", summary)
        self.assertIn("cwd", summary)
        self.assertIn(os.path.realpath(self.dir), summary, "the cwd")
        self.assertIn("%d bytes" % len(stdin.encode()), summary)
        self.assertIn(hashlib.sha256(stdin.encode()).hexdigest()[:16], summary, "a short digest of stdin")
        self.assertIn("everything", summary, "says the program runs with what the account can reach, not only the roots")
        self.assertNotIn("\x1b", summary)
        self.assertNotIn("\u202e", summary)
        self.assertNotIn("\n", summary)
        second = [sys.executable, "-c", "print('x')", long_arg, "other-tail"]
        cid = self.cmd("exec", {"argv": second})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertNotEqual(summary, ev["summary"], "requests that differ after 300 characters look different")
        # A detached program shows its cwd too (it is not started here: no desk runs in this test).
        self.plugin._desk_env = lambda v: {}
        self.plugin.desks.kind = lambda name: "desktop"
        cmd = type("C", (), {"deadline": time.monotonic() + 30})()
        _, detached = self.plugin._exec_op(cmd, {"argv": ["/usr/bin/true"], "cwd": self.dir, "desk": "private",
                                                 "detach": True}, "trusted")
        self.assertIn(os.path.realpath(self.dir), detached)
        self.assertIn("everything", detached)

    def test_write_and_input_approvals_show_their_content(self):
        self.boot("ask")
        data = b"the hidden bytes"
        target = os.path.join(self.dir, "out.bin")
        cid = self.cmd("fs", {"op": "write", "path": target, "content_b64": base64.b64encode(data).decode()})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        summary = ev["summary"]
        for part in (os.path.realpath(target), "create", "%d bytes" % len(data), hashlib.sha256(data).hexdigest()[:16]):
            self.assertIn(part, summary)
        self.assertNotIn("hidden bytes", summary)
        self.boot_input("ask")
        text = "line\n\x1b[2J" + "A" * 300
        cid = self.cmd("input", {"action": "type", "text": text})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("%d characters" % len(text), ev["summary"])
        self.assertIn(hashlib.sha256(text.encode()).hexdigest()[:16], ev["summary"])
        self.assertNotIn("\x1b", ev["summary"])
        cid = self.cmd("input", {"action": "type", "text": "hello\tinput"})
        ev = self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertIn("hello", ev["summary"])
        self.assertIn("\\t", ev["summary"], "a control character is escaped, not run")
        self.assertNotIn("\t", ev["summary"])

    def test_a_too_long_request_is_not_approved_on_a_short_surface(self):
        # F5: notify-send cannot show the whole request, so its buttons are not offered; the full view is approvals.
        self.boot("ask")
        prompts = self.desktop()
        cid = self.cmd("exec", {"argv": [sys.executable, "-c", "L" * 500]})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        argv = prompts[0].argv
        self.assertNotIn("--action=approve=Approve", argv, "no approval button on cut text")
        self.assertIn("openvibe-link approvals", " ".join(argv))

    def test_a_stale_prompt_answer_is_discarded(self):
        # F6: an answer from the prompt instance that is no longer the one shown is not the owner's answer.
        self.boot("ask")
        cid = self.cmd("exec", {"argv": ["echo", "stale"]})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        stale = FakePrompt([])
        stale.answer("approve\n")
        current = FakePrompt([])
        with self.plugin.mu:
            self.plugin.prompts[cid] = current
        self.plugin._await_prompt(cid, stale, _parse_notify_send)
        time.sleep(0.1)
        self.assertIn(cid, self.plugin.pending, "a stale prompt did not approve")
        self.assertIs(self.plugin.prompts.get(cid), current, "and did not take down the current prompt")

    def test_a_duplicate_pending_id_is_rejected(self):
        # F6: a repeated ID must not replace what the owner is looking at.
        self.boot("ask")
        for _ in range(2):
            self.rt.dispatch({"op": "command", "id": "dup", "kind": "exec", "value": {"argv": ["echo", "one"]},
                              "deadline_ms": 30000})
        r = reply(self.out, "dup")
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.assertIn("already", r["message"])
        events = [m for m in self.out.msgs() if m.get("name") == "approval" and m.get("id") == "dup"]
        self.assertEqual(len(events), 1, "the first request still waits")

    def test_an_approved_request_is_refused_while_input_runs(self):
        # F7: every approval path checks the input guard at the execution gate.
        self.boot("ask")
        target = os.path.join(self.dir, "while-typing")
        cid = self.cmd("fs", {"op": "write", "path": target, "content_b64": "eA=="})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.plugin.input_busy = 1
        self.plugin.on_approval(cid, True)
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        self.assertFalse(os.path.exists(target))
        self.plugin.input_busy = 0

    def test_work_authorized_before_stop_never_starts(self):
        # F8: the stop generation is checked atomically before an authorized closure runs.
        self.boot("trusted")
        captured = {}
        self.plugin._thread = lambda cid, run: captured.setdefault("run", run)
        self.cmd("exec", {"argv": [sys.executable, "-c", "print('after stop')"]})
        self.plugin.stop()
        with self.assertRaises(Fault) as e:
            captured["run"]()
        self.assertEqual(e.exception.code, "local_stop")

    def test_a_halt_expires_a_request_waiting_for_approval(self):
        # Plan 13: the controlling turn ended while the request waited on the machine. It is answered expired (its
        # controller is gone), never local_stop, and a late yes from the owner runs nothing for the next controller.
        self.boot("ask")
        target = os.path.join(self.dir, "after-halt")
        cid = self.cmd("exec", {"argv": [sys.executable, "-c", "open(%r, 'w').write('x')" % target]})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.rt.dispatch({"op": "stop", "cause": "halt", "turn_epoch": 7})
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "expired"), r)
        self.assertIn("controller changed", r["message"])
        self.assertIn("halt", r["message"])
        self.plugin.on_approval(cid, True)
        time.sleep(0.2)
        self.assertFalse(os.path.exists(target), "the late approval ran nothing")
        answers = [m for m in self.out.msgs() if m.get("id") == cid and m.get("op") in ("ack", "nack")]
        self.assertEqual(len(answers), 1, "answered once")
        r = reply(self.out, self.cmd("fs", {"op": "stat", "path": self.dir}))
        self.assertEqual(r["op"], "ack", "the next controller's commands are taken: a halt latches nothing")

    def test_work_authorized_before_the_controller_changed_is_expired(self):
        # Plan 13: a halt command and the link dropping or restarting each fence work authorized before them; at
        # delivery it is refused as expired, not as a stop on the machine, and it never starts.
        for stop in ({"op": "command", "id": "h", "kind": "halt", "turn_epoch": 3},
                     {"op": "stop", "cause": "link_lost"}, {"op": "stop", "cause": "link_restart"}):
            with self.subTest(stop=stop):
                self.boot("trusted")
                captured = {}
                self.plugin._thread = lambda cid, run: captured.setdefault("run", run)
                target = os.path.join(self.dir, "late")
                self.cmd("exec", {"argv": [sys.executable, "-c", "open(%r, 'w').write('x')" % target]})
                self.rt.dispatch(stop)
                with self.assertRaises(Fault) as e:
                    captured["run"]()
                self.assertEqual(e.exception.code, "expired", e.exception.message)
                self.assertIn("never ran", e.exception.message)
                self.assertFalse(os.path.exists(target))

    def test_a_stop_on_the_machine_after_the_controller_changed_stays_local_stop(self):
        # Plan 13: expired is only for work every later stop fenced as the controller's; a stop on the machine
        # (the Link stopping, a timeout, an older core's plain stop, an emergency) after it is still local_stop.
        for machine in ({"op": "stop", "cause": "shutdown"}, {"op": "stop", "cause": "timeout"}, {"op": "stop"},
                        {"op": "estop", "cause": "local"}):
            for order in ("halt first", "machine first"):
                with self.subTest(machine=machine, order=order):
                    self.boot("trusted")
                    captured = {}
                    self.plugin._thread = lambda cid, run: captured.setdefault("run", run)
                    self.cmd("exec", {"argv": [sys.executable, "-c", "print('late')"]})
                    stops = [{"op": "stop", "cause": "halt"}, machine]
                    for s in (stops if order == "halt first" else stops[::-1]):
                        self.rt.dispatch(s)
                    with self.assertRaises(Fault) as e:
                        captured["run"]()
                    self.assertEqual(e.exception.code, "local_stop", e.exception.message)

    def test_a_spawn_for_a_generation_a_stop_ended_is_answered_by_that_stop(self):
        # Plan 13 with main's _spawn(generation=...) (the kept screenshot helper): a program started for a generation
        # a halt or a lost link ended is refused as expired, one a stop on the machine ended as local_stop; neither
        # starts.
        for stops, code in (([{"op": "stop", "cause": "halt"}], "expired"),
                            ([{"op": "stop", "cause": "link_lost"}], "expired"),
                            ([{"op": "stop", "cause": "halt"}, {"op": "stop", "cause": "shutdown"}], "local_stop"),
                            ([{"op": "estop", "cause": "local"}], "local_stop")):
            with self.subTest(stops=stops):
                self.boot("trusted")
                started = []
                self.plugin.popen = lambda argv, **kw: started.append(argv)
                gen = self.plugin.generation
                for s in stops:
                    self.rt.dispatch(s)
                with self.assertRaises(Fault) as e:
                    self.plugin._spawn([sys.executable, "-c", "print('late')"], generation=gen)
                self.assertEqual(e.exception.code, code, e.exception.message)
                self.assertEqual(started, [], "nothing started")

    def test_stop_kills_an_input_driver(self):
        # F8: input subprocesses are tracked and killed by stop.
        self.boot_input("trusted")
        started, done, killed = threading.Event(), threading.Event(), []

        class Driver:
            pid = 1234567

            def communicate(self_, timeout=None):
                started.set()
                done.wait(10)
                return b"", b""

            def poll(self_):
                return 0 if done.is_set() else None

            def send_signal(self_, sig):
                pass

        driver = Driver()
        self.plugin.popen = lambda argv, **kw: driver
        self.plugin._kill = lambda proc: (killed.append(proc), proc.done.set() if hasattr(proc, "done") else done.set())
        self.cmd("input", {"action": "type", "text": "x"})
        self.assertTrue(started.wait(5))
        self.assertIn(driver, self.plugin.inputs, "the input driver is tracked")
        self.plugin.stop()
        self.assertIn(driver, killed, "stop kills the input driver")

    def test_stop_kills_a_descendant_that_outlived_its_parent(self):
        # F8: an exec program runs in a kept process group; a child that outlives it is ended by stop.
        if not sys.platform.startswith("linux") or not os.path.isdir("/proc"):
            self.skipTest("process groups and /proc on Linux")
        self.boot("trusted", timeout_s=30)
        code = ("import subprocess,sys,time\n"
                "p = subprocess.Popen([sys.executable, '-c', 'import time; time.sleep(120)'],\n"
                "                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)\n"
                "print(p.pid, flush=True)\n"
                "time.sleep(0.2)\n")
        r = reply(self.out, self.cmd("exec", {"argv": [sys.executable, "-c", code]}))
        self.assertEqual(r["op"], "ack", r)
        pid = int(r["data"]["stdout"].strip())
        self.addCleanup(lambda: _kill_pid(pid))
        end = time.monotonic() + 5
        while time.monotonic() < end and not os.path.exists("/proc/%d" % pid):
            time.sleep(0.02)
        self.assertTrue(os.path.exists("/proc/%d" % pid), "the child outlives its parent")
        self.plugin.stop()
        end = time.monotonic() + 5
        while time.monotonic() < end and os.path.exists("/proc/%d" % pid):
            time.sleep(0.05)
        self.assertFalse(os.path.exists("/proc/%d" % pid), "stop ended the child too")

    def test_stop_kills_a_descendant_that_changed_session(self):
        # F8: a child that leaves the process group is still found (it carries the exec tree marker) and ended.
        if not sys.platform.startswith("linux") or not os.path.isdir("/proc"):
            self.skipTest("process groups and /proc on Linux")
        self.boot("trusted", timeout_s=30)
        code = ("import subprocess,sys,time\n"
                "p = subprocess.Popen([sys.executable, '-c', 'import os,time; os.setsid(); time.sleep(120)'],\n"
                "                     stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)\n"
                "print(p.pid, flush=True)\n"
                "time.sleep(0.2)\n")
        r = reply(self.out, self.cmd("exec", {"argv": [sys.executable, "-c", code]}))
        pid = int(r["data"]["stdout"].strip())
        self.addCleanup(lambda: _kill_pid(pid))
        end = time.monotonic() + 5
        while time.monotonic() < end and not os.path.exists("/proc/%d" % pid):
            time.sleep(0.02)
        self.assertTrue(os.path.exists("/proc/%d" % pid))
        self.plugin.stop()
        end = time.monotonic() + 5
        while time.monotonic() < end and os.path.exists("/proc/%d" % pid):
            time.sleep(0.05)
        self.assertFalse(os.path.exists("/proc/%d" % pid), "stop ended the escaped descendant too")

    def test_stop_joins_the_screen_capture(self):
        # F8: stopping a live screen joins the capture, so no frame is emitted after it.
        self.boot_stream("trusted")
        src = os.path.join(self.dir, "screen.jpg")
        self.plugin._native_jpeg = lambda tool, path: [
            sys.executable, "-c", "import shutil,sys,time; shutil.copy(sys.argv[1], sys.argv[2]); time.sleep(30)",
            src, path]
        reply(self.out, self.cmd("screen_stream", {"action": "start", "seconds": 60, "fps": 5}))
        end = time.monotonic() + 5
        while time.monotonic() < end and not (self.plugin.stream and self.plugin.stream.get("capture")):
            time.sleep(0.02)
        self.assertTrue(self.plugin.stream and self.plugin.stream.get("capture"), "a capture is in flight")
        self.plugin.stop()
        live = [t for t in threading.enumerate() if t.name == "computer-screen-stream"]
        self.assertEqual(live, [], "the capture thread ended before stop returned")
        frames = [m for m in self.out.msgs() if m.get("op") == "video" and m.get("stream") == "screen"]
        time.sleep(0.2)
        self.assertEqual(frames, [m for m in self.out.msgs() if m.get("op") == "video" and m.get("stream") == "screen"],
                         "no frame after stop")

    def test_root_after_setup_is_refused_at_the_execution_gate(self):
        # F9: the effective UID is revalidated at every execution gate, not only at setup.
        if not hasattr(os, "geteuid"):
            self.skipTest("no effective UID on this platform (Windows)")
        self.boot("trusted")
        target = os.path.join(self.dir, "root-write")
        with mock.patch("openvibe_computer.os.geteuid", return_value=0):
            r = reply(self.out, self.cmd("fs", {"op": "write", "path": target, "content_b64": "eA=="}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_allowed"))
        self.assertFalse(os.path.exists(target))

    def test_exec_sets_no_new_privs(self):
        # F9: Linux exec'd programs cannot gain privileges.
        if not sys.platform.startswith("linux") or not os.path.exists("/proc/self/status"):
            self.skipTest("PR_SET_NO_NEW_PRIVS on Linux")
        self.boot("trusted")
        r = reply(self.out, self.cmd("exec", {"argv": [sys.executable, "-c",
                                                       "print(open('/proc/self/status').read())"]}))
        self.assertEqual(r["op"], "ack", r)
        self.assertRegex(r["data"]["stdout"], r"(?m)^NoNewPrivs:\s*1$")

    def test_no_new_privs_unavailable_fails_closed(self):
        # F9: when no_new_privs cannot be set, the program is not run at all.
        self.boot("trusted")
        import openvibe_computer as module
        with mock.patch.object(module, "_no_new_privs_available", return_value=False):
            r = reply(self.out, self.cmd("exec", {"argv": [sys.executable, "-c", "print('ran')"]}))
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "unsupported"))
        self.assertIn("no_new_privs", r["message"])

    def test_a_late_approval_does_not_run(self):
        # F10: the stored expiry is checked when the answer arrives, even if poll has not run.
        self.boot("ask", approval_timeout_s=10)
        t = [1000.0]
        self.plugin.clock = lambda: t[0]
        self.rt.clock = self.plugin.clock
        target = os.path.join(self.dir, "late")
        cid = self.cmd("fs", {"op": "write", "path": target, "content_b64": "eA=="})
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        t[0] += 11
        self.plugin.on_approval(cid, True)
        r = reply(self.out, cid)
        self.assertEqual((r["op"], r["fault_code"]), ("nack", "expired"))
        self.assertFalse(os.path.exists(target))

    def test_approval_expiry_is_the_requests_deadline(self):
        # F10: an approval never outlives the command's own deadline.
        self.boot("ask", approval_timeout_s=60)
        t = [1000.0]
        self.plugin.clock = lambda: t[0]
        self.rt.clock = self.plugin.clock
        target = os.path.join(self.dir, "late-request")
        cid = self.cmd("fs", {"op": "write", "path": target, "content_b64": "eA=="}, deadline_ms=2000)
        self.out.wait_for(lambda m: m.get("name") == "approval" and m.get("id") == cid)
        self.assertLessEqual(self.plugin.pending[cid][1], t[0] + 2.0, "the approval stores min(deadline, expiry)")
        t[0] += 3
        self.plugin.on_approval(cid, True)
        r = reply(self.out, cid)
        self.assertEqual(r["fault_code"], "expired")
        self.assertFalse(os.path.exists(target))

    def test_approved_requests_take_a_running_slot(self):
        # F10: approvals go through the same MAX_RUNNING as _start, not around it.
        self.boot("ask")
        started, release = [], threading.Event()

        def fake_exec(argv, cwd, stdin, timeout, env=None):
            started.append(argv)
            release.wait(10)
            return {"exit_code": 0, "stdout": "", "stderr": "", "truncated": False, "timed_out": False, "duration_ms": 0}
        self.plugin._exec = fake_exec
        cids = [self.cmd("exec", {"argv": ["blocker", str(n)]}) for n in range(3)]
        try:
            for cid in cids[:2]:
                self.plugin.on_approval(cid, True)
            end = time.monotonic() + 5
            while len(started) < 2 and time.monotonic() < end:
                time.sleep(0.02)
            self.plugin.on_approval(cids[2], True)
            time.sleep(0.1)
            self.assertEqual(len(started), 2, "the third approval did not start")
            r = reply(self.out, cids[2])
            self.assertEqual((r["op"], r["fault_code"]), ("nack", "not_ready"))
        finally:
            release.set()


def _kill_pid(pid):
    try:
        os.kill(pid, 9)
    except OSError:
        pass


if __name__ == "__main__":
    unittest.main()
