#!/bin/sh
# Link v0.78: a machine keeps itself current. Checks, without touching this machine:
# - the flags the installer saves for the updater never carry a pairing code, a setup key or a pinned version;
# - the updater (extracted from install.sh, as CI does the headless-shell one) installs a newer release only when nothing
#   runs here, only after all release payloads match their SHA256SUMS; and recovers interrupted installs even
#   after automatic updates are turned off.
set -eu
cd "$(dirname "$0")/.."
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT

# The saved flags.
s=$(grep -n '^SAVED_ARGS=""' install/install.sh | cut -d: -f1)
e=$(awk -v s="$s" 'NR>s && /^done$/{print NR; exit}' install/install.sh)
sed -n "${s},${e}p" install/install.sh > "$T/save.sh"
# shellcheck disable=SC2016 # the line is for save.sh, which expands it
printf 'printf "%%s" "$SAVED_ARGS"\n' >> "$T/save.sh"
saved=$(sh "$T/save.sh" --worker --code ABC123 --name "Ada's box" --setup sk_secret --version v0.1.0 --plan-logins --no-auto-update --code=XYZ789 --setup=sk_two --pairing=pair_x)
got=$(printf '%s' "$saved" | python3 -c 'import shlex, sys; print(shlex.split(sys.stdin.read()))')
[ "$got" = "['--worker', '--name', \"Ada's box\", '--plan-logins']" ] || { echo "saved flags: $got"; exit 1; }

# Extract only the embedded updater. The installer is never invoked and neither a live host
# nor the real system manager is used: every outbound read and child is a pure fixture.
awk "/<<'LINK_UPDATE_PY'/{f=1;next} /^LINK_UPDATE_PY$/{if(f){exit}} f" install/install.sh > "$T/update-link.py"
python3 -I - "$T" <<'PY'
import contextlib
import hashlib
import importlib.util
import io
import json
import os
from pathlib import Path
import shutil
import stat
import subprocess
import sys
import tarfile
from types import SimpleNamespace

T = Path(sys.argv[1])
spec = importlib.util.spec_from_file_location("update_link", T / "update-link.py")
m = importlib.util.module_from_spec(spec)
spec.loader.exec_module(m)
OWNER = os.geteuid()
# The Link binds for up to 30 s (main.go bindOnStartWait) before status answers; activation must wait past that.
if "OPENVIBE_LINK_ACTIVATION_WAIT" not in os.environ:
    assert m.ACTIVATION_WAIT >= 45, m.ACTIVATION_WAIT
OLD, NEW = [0, 76, 0], [0, 80, 0]
INSTALL = b"# LINK_MANAGED_RELEASE_V1\nfixture only: not an executable installer\n"
binary, plugins, desk = m.asset_names()
archive = io.BytesIO()
with tarfile.open(fileobj=archive, mode="w:gz") as z:
    item = tarfile.TarInfo("sdk/ordinary.txt")
    item.size = 3
    z.addfile(item, io.BytesIO(b"sdk"))
ASSETS = {"install.sh": INSTALL, binary: b"not an executable binary", plugins: archive.getvalue()}
if desk:
    ASSETS[desk] = b"not an executable desk helper"



def put(path, value, mode=0o600):
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_bytes(value)
    path.chmod(mode)


class Fixture:
    def __init__(self, name, latched=False):
        self.root = T / name
        self.root.mkdir(mode=0o700)
        m.UPDATE = self.root / "update"
        m.UPDATE.mkdir(mode=0o700)
        m.ARGS, m.OFF = m.UPDATE / "install-args", m.UPDATE / "no-auto-update"
        m.BIN = self.root / "bin" / "openvibe-link"
        m.STATE, m.CONF = self.root / "state", self.root / "conf"
        m.UNIT_DIR, m.HELPERS = self.root / "units", self.root / "helpers"
        m.ACTIVATION_WAIT, m.STEP, m.WAIT = 0, 0.01, 0
        self.phase, self.saved = m.UPDATE / "phase.json", m.UPDATE / "backup"
        self.runlog, self.fetches, self.invocations = [], [], []
        self.bin, self.svc = OLD, OLD
        self.active, self.process, self.control, self.tasks = True, 17, 0, 0
        self.stop_fails, self.false_stop, self.start_fails, self.reload_fails = False, False, False, False
        self.which_install, self.corrupt_hash, self.jobs, self.stopped_screen = "ok", False, [], False
        self.stop_fails_after_install = False
        self.payload_changed = False
        self.during_stage = None
        self.unknown_status = False
        self.legacy_stage = False
        self.duplicate = None
        put(m.ARGS, b" '--worker' '--name' 'Ada'\\''s box'\n")
        put(m.BIN, b"original\n", 0o755)
        put(m.BIN.with_name("ov-desk"), b"old helper", 0o755)
        put(m.STATE / "link.db", b"db-v1\n")
        put(m.STATE / "link.db-wal", b"wal-v1\n")
        put(m.STATE / "plugins" / "plugin.py", b"plugin-v1\n")
        put(m.STATE / "venv" / "bin" / "pip", b"environment-v1\n", 0o755)
        put(m.STATE / "venv" / "pyvenv.cfg", b"cfg-v1\n")
        (m.STATE / "venv" / "bin" / "python").symlink_to("python3")
        put(m.CONF / "config.json", b"config-v1\n")
        put(m.UNIT_DIR / m.CTL, b"unit-v1\n", 0o644)
        put(m.UNIT_DIR / (m.CTL + ".d") / "owner.conf", b"override-v1\n", 0o644)
        put(m.HELPERS / "update-link", b"helper-v1\n", 0o755)
        if latched:
            put(m.STATE / "latch.json", b'{"local":true,"remote":true,"computer":true}')
        m.run, m.latest, m.get = self.run, self.latest, self.get

    def latest(self):
        self.fetches.append("latest")
        return NEW

    def get(self, url, path):
        self.fetches.append(path.name)
        assets = {**ASSETS}
        if self.legacy_stage:
            assets["install.sh"] = b"installer without managed transaction support"
        if path.name == "SHA256SUMS":
            hashes = {name: hashlib.sha256(value).hexdigest() for name, value in assets.items()}
            if self.corrupt_hash:
                hashes["install.sh"] = "0" * 64
            lines = [digest + "  " + name for name, digest in hashes.items()]
            if self.duplicate:
                lines.append(hashes[self.duplicate] + "  " + self.duplicate)
            put(path, ("\n".join(lines) + "\n").encode())
            return
        value = assets[path.name]
        if path.name == binary and self.payload_changed:
            value += b"changed in transit"
        put(path, value)
        if path.name == plugins and self.during_stage:
            self.during_stage()

    def run(self, argv, timeout=30, **kwargs):
        del timeout
        def reply(code=0, out=""):
            return SimpleNamespace(returncode=code, stdout=out)
        a = list(map(str, argv))
        if a[0] == str(m.BIN):
            if a[1] == "--version":
                version = NEW if m.BIN.read_bytes() == b"updated\n" else OLD
                # The real format: dist.sh builds with the tag name and main.go adds the platform.
                return reply(out="openvibe-link v%d.%d.%d linux/amd64" % tuple(version))
            assert a[1:] == ["status", "--json"], a  # no Stop, Quit, Resume, or other Link action
            if not self.active or self.unknown_status:
                return reply(out='{"running":false}')
            return reply(out=json.dumps({
                "version": "v%d.%d.%d" % tuple(self.svc), "jobs": self.jobs,
                "screen": {"state": "live" if self.stopped_screen else "off"},
                "latch": {"local": (m.STATE / "latch.json").exists()},
            }))
        if a[0] == "systemctl":
            self.runlog.append(tuple(a[1:]))
            if a[1] == "show":
                assert a[2] == "-p" and a[4:] == ["--value", m.CTL], a
                return reply(out={"User": "", "LoadState": "loaded", "ActiveState": "active" if self.active else "inactive",
                                  "MainPID": str(self.process), "ControlPID": str(self.control),
                                  "TasksCurrent": str(self.tasks)}[a[3]])
            if a[1] == "stop":
                assert a[2:] == [m.CTL]
                if self.stop_fails:
                    return reply(1)
                self.active = False
                if not self.false_stop:
                    self.process = 0
                return reply()
            if a[1] == "daemon-reload":
                return reply(int(self.reload_fails))
            assert a[1:] == ["start", m.CTL], a
            if self.start_fails:
                return reply(1)
            new_payload = m.BIN.read_bytes() == b"updated\n"
            self.svc = NEW if new_payload and self.which_install != "wrong-version" else OLD
            self.active = not (new_payload and self.which_install == "missing-version")
            self.process = 19 if self.active else 0
            return reply()
        assert a[0] == "sh" and Path(a[1]).read_bytes() == INSTALL, a
        assert kwargs["env"]["OPENVIBE_LINK_MANAGED_UPDATE"] == "1"
        assert kwargs["start_new_session"] and len(kwargs["pass_fds"]) == 1
        assert os.fstat(kwargs["pass_fds"][0]).st_ino == (m.UPDATE / "lock").stat().st_ino
        assert not self.active and self.process == self.control == 0
        assert self.saved.is_dir() and self.readphase() == "swap"
        assert a[2:] == ["--version", "v0.80.0", "--local", str(Path(a[1]).parent)]
        assert all(Path(a[1]).with_name(name).read_bytes() == value for name, value in ASSETS.items())
        assert str(kwargs["pass_fds"][0]) == kwargs["env"]["OPENVIBE_LINK_UPDATE_LOCK_FD"]
        self.invocations.append(a)
        put(m.BIN, b"updated\n", 0o755)
        put(m.STATE / "link.db", b"db-v2\n")
        put(m.BIN.with_name("ov-desk"), b"new helper", 0o755)
        self.svc = NEW
        if self.which_install in ("fail", "crash"):
            if self.stop_fails_after_install:
                self.stop_fails = True
            (m.STATE / "link.db-wal").unlink()
            put(m.STATE / "new.sqlite3", b"new database\n")
            shutil.rmtree(m.STATE / "plugins")
            put(m.STATE / "plugins" / "new.py", b"new plugin\n")
            put(m.STATE / "venv" / "bin" / "pip", b"environment-v2\n", 0o700)
            put(m.STATE / "venv" / "new", b"new env file\n")
            put(m.CONF / "config.json", b"config-v2\n")
            put(m.CONF / "new.json", b"new config\n")
            shutil.rmtree(m.UNIT_DIR / (m.CTL + ".d"))
            (m.UNIT_DIR / m.CTL).unlink()
            put(m.UNIT_DIR / (m.CTL + ".d") / "new.conf", b"new override\n")
            put(m.UNIT_DIR / "openvibe-link-headless-shell.timer", b"new timer\n")
            put(m.HELPERS / "update-link", b"helper-v2\n", 0o700)
            put(m.HELPERS / "update-headless-shell", b"new helper\n")
            if self.which_install == "crash":
                raise KeyboardInterrupt  # interrupt while phase is swap, despite status saying the new version
            return reply(3)
        return reply()

    def readphase(self):
        return json.loads(self.phase.read_text())["phase"]

    def invoke(self, argv=()):
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(out):
            code = m.main(argv)
        return code, out.getvalue()

    def expect(self, expected, phrase):
        code, out = self.invoke()
        assert code == expected and phrase in out, (expected, phrase, code, out)

    def old_restored(self):
        assert m.BIN.read_bytes() == b"original\n" and m.STATE.joinpath("link.db").read_bytes() == b"db-v1\n"
        assert m.BIN.with_name("ov-desk").read_bytes() == b"old helper"
        assert m.STATE.joinpath("link.db-wal").read_bytes() == b"wal-v1\n"
        assert m.STATE.joinpath("plugins/plugin.py").read_bytes() == b"plugin-v1\n"
        assert m.STATE.joinpath("venv/bin/pip").read_bytes() == b"environment-v1\n"
        assert m.STATE.joinpath("venv/bin/python").readlink() == Path("python3")
        assert m.STATE.joinpath("venv/pyvenv.cfg").read_bytes() == b"cfg-v1\n"
        assert m.CONF.joinpath("config.json").read_bytes() == b"config-v1\n"
        assert m.UNIT_DIR.joinpath(m.CTL).read_bytes() == b"unit-v1\n"
        assert m.UNIT_DIR.joinpath(m.CTL + ".d/owner.conf").read_bytes() == b"override-v1\n"
        assert m.HELPERS.joinpath("update-link").read_bytes() == b"helper-v1\n"
        assert (m.HELPERS / "update-link").stat().st_uid == OWNER
        assert stat.S_IMODE((m.STATE / "venv/bin/pip").stat().st_mode) == 0o755
        for new in (m.STATE / "new.sqlite3", m.STATE / "venv/new", m.CONF / "new.json",
                    m.UNIT_DIR / (m.CTL + ".d/new.conf"), m.UNIT_DIR / "openvibe-link-headless-shell.timer",
                    m.HELPERS / "update-headless-shell"):
            assert not new.exists(), new
        assert self.runlog.index(("daemon-reload",)) < max(i for i, call in enumerate(self.runlog) if call == ("start", m.CTL))


# What a release really prints (dist.sh builds with the tag; main.go adds the platform) and reports in status.
assert m.version("v0.96.1") == [0, 96, 1] and m.version("0.96.1") == [0, 96, 1]
for bad in ("dev", "vv0.96.1", "v0.96", "v0.96.1-3-gabc", "v0.96.1 linux/amd64", "0.96.1\nv0.97.0"):
    assert m.version(bad) is None, bad
f = Fixture("release-version-format")
for out, want in (("openvibe-link v0.96.1 linux/amd64\n", [0, 96, 1]), ("openvibe-link v0.96.1 windows/arm64", [0, 96, 1]),
                  ("openvibe-link 0.96.1", [0, 96, 1]), ("openvibe-link dev linux/amd64", None),
                  ("openvibe-link v0.96.1 linux/amd64 extra", None), ("other v0.96.1 linux/amd64", None)):
    m.run = lambda argv, timeout=30, out=out, **kw: SimpleNamespace(returncode=0, stdout=out)
    assert m.installed() == want, (out, m.installed())
m.run = lambda argv, timeout=30, **kw: SimpleNamespace(returncode=0, stdout='{"version": "v0.96.1", "jobs": []}')
assert m.status() == {"version": "v0.96.1", "jobs": []}

for stopped in (False, True):
    f = Fixture("healthy-" + str(stopped), stopped)
    f.expect(0, "activation confirmed")
    assert f.readphase() == "done" and not f.saved.exists() and len(f.invocations) == 1
    assert (m.STATE / "latch.json").exists() == stopped
    assert (m.STATE / "link.db").read_bytes() == b"db-v2\n"

f = Fixture("off")
put(m.OFF, b"")
f.expect(0, "updates are off")
assert not f.fetches and not f.invocations and not f.phase.exists()

f = Fixture("busy")
f.jobs = [{"id": "job-1"}]
f.expect(0, "1 job(s) running")
assert not f.invocations and not f.phase.exists()
f.jobs.clear()
f.stopped_screen = True
f.expect(0, "the screen is live")
assert not f.invocations

f = Fixture("current")
put(m.BIN, b"updated\n", 0o755)
f.svc = NEW
f.expect(0, "current")
assert f.fetches == ["latest"] and not f.invocations

f = Fixture("bad-hash")
f.corrupt_hash = True
f.expect(1, "does not match")
assert not f.invocations and not f.phase.exists()

for name, attribute, expected in (
        ("changed-binary", "payload_changed", "does not match"),
        ("legacy-stage", "legacy_stage", "rollback-covered"),
        ("unavailable-idle", "unknown_status", "idle status is unavailable")):
    f = Fixture(name)
    setattr(f, attribute, True)
    f.expect(0 if name == "unavailable-idle" else 1, expected)
    assert not f.invocations and not f.phase.exists() and not any(c[0] == "stop" for c in f.runlog)

f = Fixture("duplicate-binary")
f.duplicate = binary
f.expect(1, "no unique checksum")
assert not f.invocations and not f.phase.exists()

for name, action, text in (
        ("late-opt-out", lambda f: put(m.OFF, b""), "updates are off"),
        ("late-job", lambda f: f.jobs.append({"id": "ordinary-job"}), "1 job(s) running"),
        ("late-unknown", lambda f: setattr(f, "unknown_status", True), "idle status is unavailable")):
    f = Fixture(name)
    f.during_stage = lambda: action(f)
    f.expect(0, text)
    assert not f.invocations and not f.phase.exists() and not any(c[0] == "stop" for c in f.runlog)

f = Fixture("manual-update-while-off", latched=True)
put(m.OFF, b"")
j, out = f.invoke(["--manual", "v0.80.0", "keep"])
assert j == 0 and "activation confirmed" in out and m.OFF.exists() and f.readphase() == "done"
assert (m.STATE / "latch.json").exists() and "latest" not in f.fetches

for reason, value in (("stop_fails", True), ("false_stop", True), ("control", 18), ("tasks", 2)):
    f = Fixture(reason, latched=True)
    setattr(f, reason, value)
    f.expect(1, "no snapshot or swap")
    assert not f.invocations and not f.saved.exists()
    assert (m.STATE / "latch.json").exists() and f.active

for result in ("fail", "wrong-version", "missing-version"):
    f = Fixture(result, latched=True)
    f.which_install = result
    f.expect(1, "rolled back")
    f.old_restored()
    assert json.loads((m.STATE / "latch.json").read_text()) == {"local": True, "remote": True, "computer": True}
    assert f.readphase() == "rolled-back" and not f.saved.exists()

f = Fixture("rollback-stop", latched=True)
f.which_install, f.stop_fails_after_install = "fail", True
f.expect(1, "keeping backup")
assert f.readphase() == "rollback" and f.saved.exists()
assert m.STATE.joinpath("link.db").read_bytes() == b"db-v2\n" and not f.active
f.stop_fails = False
put(m.OFF, b"")
f.fetches.clear()
f.expect(1, "rolled back")
f.old_restored()
assert not f.fetches

f = Fixture("crash", latched=True)
f.which_install = "crash"
try:
    m.main()
    assert False, "simulated interruption did not propagate"
except KeyboardInterrupt:
    pass
assert f.readphase() == "swap" and f.saved.exists() and f.svc == NEW
put(m.OFF, b"")
f.fetches.clear()
f.reload_fails = True
f.expect(1, "keeping backup")
assert f.readphase() == "rollback" and f.saved.exists() and not f.fetches
f.reload_fails = False
f.start_fails = True
f.expect(1, "keeping backup")
assert f.readphase() == "rollback" and f.saved.exists() and not f.fetches
f.start_fails = False
f.expect(1, "rolled back")
f.old_restored()
assert f.readphase() == "rolled-back" and not f.saved.exists() and not f.fetches
assert len(f.invocations) == 1

f = Fixture("verified-then-interrupted")
recover = m.recover
def crash_after_receipt(ph, **kwargs):
    if ph["phase"] == "verifying":
        raise KeyboardInterrupt
    return recover(ph, **kwargs)
m.recover = crash_after_receipt
try:
    m.main()
    assert False, "expected interruption after the installer returned success"
except KeyboardInterrupt:
    pass
finally:
    m.recover = recover
assert f.readphase() == "verifying" and f.saved.exists()
put(m.OFF, b"")
f.fetches.clear()
f.expect(0, "activation confirmed")
assert f.readphase() == "done" and not f.saved.exists() and not f.fetches

f = Fixture("untrusted-args")
m.ARGS.chmod(0o666)
f.expect(1, "unsafe updater input")
assert not f.invocations and not f.phase.exists()

f = Fixture("unexpected-alias")
marker = f.root / "ordinary-file"
put(marker, b"untouched\n")
(m.STATE / "plugins/alias").symlink_to(marker)
f.expect(1, "update not applied")
assert marker.read_bytes() == b"untouched\n" and not f.invocations and f.active

# A service that runs as root whose folders belong to somebody else (an account of a first install, the bundle's own numbers): the
# updater hands over what the service runs, then updates as on any other machine. Owners are kept per inode here: this test is not root.
f = Fixture("folders-of-a-first-install")
real = {n: getattr(os, n) for n in ("stat", "fstat", "chown", "fchown")}
ELSE, theirs, given = OWNER + 1001, set(), []
put(m.STATE / "jobs-note.json", b"not part of the snapshot\n")
for p in (m.STATE, m.STATE / "link.db", m.CONF, m.CONF / "config.json", *(m.STATE / "plugins").rglob("*"), m.STATE / "plugins",
          m.STATE / "venv", *(m.STATE / "venv").rglob("*"), m.STATE / "jobs-note.json"):
    theirs.add(p.lstat().st_ino)


def seen(st):
    if st.st_ino not in theirs:
        return st
    names = ("st_mode", "st_ino", "st_dev", "st_nlink", "st_gid", "st_size")
    return SimpleNamespace(st_uid=ELSE, **{n: getattr(st, n) for n in names})


def hand(st, uid, what):
    assert uid == OWNER and st.st_ino in theirs, what
    theirs.discard(st.st_ino)
    given.append(str(what))


os.stat = lambda p, **kw: seen(real["stat"](p, **kw))
os.fstat = lambda fd: seen(real["fstat"](fd))
os.fchown = lambda fd, uid, gid: hand(real["fstat"](fd), uid, os.readlink("/proc/self/fd/%d" % fd))
os.chown = lambda p, uid, gid, *, dir_fd, follow_symlinks: hand(real["stat"](p, dir_fd=dir_fd, follow_symlinks=follow_symlinks), uid, p) \
    if not follow_symlinks else (_ for _ in ()).throw(AssertionError("a link was followed"))
note = (m.STATE / "jobs-note.json").stat().st_ino
try:
    f.expect(0, "activation confirmed")
finally:
    for n, fn in real.items():
        setattr(os, n, fn)
assert f.readphase() == "done" and len(f.invocations) == 1
assert note in theirs and not any("jobs-note" in x for x in given), "only what the snapshot reads changes hands"
assert "python" in given, "the environment's link is given itself"
order = [x for x in given if "/state/plugins" in x]
assert order and order[0].endswith("/plugins"), ("a folder first, then what is in it", order)

# A folder anybody may write to is refused before anything in it changes hands.
f = Fixture("open-folder")
(m.STATE / "plugins").chmod(0o777)
f.expect(1, "unsafe updater input")
assert not f.invocations and f.active

# A second name for a file is not the service's own: refused.
f = Fixture("second-name")
os.link(m.STATE / "plugins" / "plugin.py", f.root / "elsewhere")
f.expect(1, "unsafe updater input")
assert not f.invocations and f.active

# The machine's own folders for programs may belong to somebody else (Node unpacked into /usr/local) or to a group (an old Debian);
# open to everybody they are refused.
f = Fixture("programs-of-somebody-else")
theirs = {m.BIN.parent.lstat().st_ino, m.HELPERS.parent.lstat().st_ino} - {f.root.lstat().st_ino}
os.stat = lambda p, **kw: seen(real["stat"](p, **kw))
os.fstat = lambda fd: seen(real["fstat"](fd))
try:
    assert theirs and os.stat(m.BIN.parent).st_uid == ELSE
    f.expect(0, "activation confirmed")
finally:
    for n, fn in real.items():
        setattr(os, n, fn)
assert f.readphase() == "done" and len(f.invocations) == 1

f = Fixture("programs-of-a-group")
m.BIN.parent.chmod(0o2775)
f.expect(0, "activation confirmed")
assert f.readphase() == "done"

f = Fixture("programs-of-everybody")
m.BIN.parent.chmod(0o777)
f.expect(1, "unsafe updater directory")
assert not f.invocations and f.active

# The Link's own folder of helpers stays strict.
f = Fixture("helpers-of-a-group")
m.HELPERS.chmod(0o775)
f.expect(1, "unsafe updater")
assert not f.invocations and f.active

# The first run after a move from 0.96.1 or older: the flags and the choice not to update were kept beside the config.
OLD_ARGS = b" '--worker' '--name' 'Bea'\n"
f = Fixture("flags-come-over")
m.ARGS.unlink()
put(m.CONF / "install-args", OLD_ARGS)
f.expect(0, "activation confirmed")
assert f.readphase() == "done" and m.ARGS.read_bytes() == OLD_ARGS and not m.OFF.exists()
assert stat.S_IMODE(m.ARGS.stat().st_mode) == 0o600

f = Fixture("staying-put-comes-over")
m.ARGS.unlink()
put(m.CONF / "install-args", OLD_ARGS)
put(m.CONF / "no-auto-update", b"")
f.expect(0, "updates are off")
assert m.OFF.exists() and m.ARGS.read_bytes() == OLD_ARGS and not f.invocations and not f.fetches
m.OFF.unlink()   # turned on again later: the old file is not asked a second time
f.expect(0, "activation confirmed")

f = Fixture("no-flags-anywhere")
m.ARGS.unlink()
f.expect(0, "activation confirmed")
assert f.readphase() == "done" and m.ARGS.read_bytes() == b"\n"

f = Fixture("flags-that-do-not-read")
m.ARGS.unlink()
put(m.CONF / "install-args", b" '--name' 'Bea\n")
f.expect(0, "activation confirmed")
assert m.ARGS.read_bytes() == b"\n", "a damaged file does not keep a machine on its version"

f = Fixture("untrusted-backup")
f.which_install = "crash"
try:
    m.main()
except KeyboardInterrupt:
    pass
(f.saved / "binary").chmod(0o666)
f.expect(1, "unsafe updater input")
assert f.saved.exists() and f.readphase() == "rollback" and not f.active

f = Fixture("already-running")
import fcntl
with (m.UPDATE / "lock").open("w") as another:
    fcntl.flock(another, fcntl.LOCK_EX)
    f.expect(0, "another update or recovery")
    for argv in (["--manual", "v0.80.0", "keep"], ["--manual", "v0.80.0", "0"], ["--hold-manual"]):
        j, out = f.invoke(argv)
        assert j == 1 and "another update or recovery" in out and "READY" not in out
    assert m.OFF.exists(), "the explicit opt-out must take effect even while the timer holds the update lock"
assert not f.fetches and not f.invocations

f = Fixture("hold-recovers-before-ready")
f.which_install = "crash"
try:
    m.main()
except KeyboardInterrupt:
    pass
assert f.readphase() == "swap" and f.saved.exists()
f.fetches.clear()
previous = sys.stdin
try:
    sys.stdin = io.StringIO("")
    j, out = f.invoke(["--hold-manual"])
finally:
    sys.stdin = previous
assert j == 0 and "READY" in out and "rolled back" in out
assert out.index("rolled back") < out.index("READY")
f.old_restored()
assert not f.fetches and f.readphase() == "rolled-back"

# A real subprocess holds a disposable lock while its parent owns a pipe;
# a timer attempt must do nothing. No phase exists, so there is no host operation.
f = Fixture("manual-lock-handshake")
env = dict(os.environ, OPENVIBE_LINK_UPDATE_DIR=str(m.UPDATE), OPENVIBE_LINK_INSTALL_ARGS=str(m.ARGS),
           OPENVIBE_LINK_NO_AUTO_UPDATE=str(m.OFF), OPENVIBE_LINK_HELPERS=str(m.HELPERS),
           OPENVIBE_LINK_STATE=str(m.STATE), OPENVIBE_LINK_CONF=str(m.CONF),
           OPENVIBE_LINK_UNITS=str(m.UNIT_DIR), OPENVIBE_LINK_BINARY=str(m.BIN))
with subprocess.Popen([sys.executable, "-I", str(T / "update-link.py"), "--hold-manual"],
                      env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                      stderr=subprocess.PIPE, text=True) as holding:
    try:
        import select
        assert select.select([holding.stdout], [], [], 5)[0], "recovery lock handshake timed out"
        assert holding.stdout.readline() == "READY\n"
        f.expect(0, "another update or recovery")
        holding.stdin.write(json.dumps({"args": "'--worker'", "policy": "0"}) + "\n")
        holding.stdin.close()
        assert holding.wait(5) == 0, holding.stderr.read()
    finally:
        if holding.poll() is None:
            holding.kill()
assert m.OFF.exists() and m.ARGS.read_text() == "'--worker'\n"
f.expect(0, "updates are off")
assert not f.fetches and not f.invocations
print("update-link: staged assets before quiescence, manual/timer recovery lock, late opt-out/idle, rollback and owner Stop")

PY
