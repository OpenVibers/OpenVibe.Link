#!/bin/sh
# Link v0.78: a machine keeps itself current. Checks, without touching this machine:
# - the flags the installer saves for the updater never carry a pairing code, a setup key or a pinned version;
# - the updater (extracted from install.sh, as CI does the headless-shell one) installs a newer release only when nothing
#   runs here, only an install.sh that matches its release's SHA256SUMS, with the saved flags; and does nothing when
#   current or turned off.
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

# The updater, against a fake release site and a fake openvibe-link.
awk '/update-link && chmod 0755/{f=1;next} /^PY$/{if(f){exit}} f' install/install.sh > "$T/update-link.py"
python3 - "$T" <<'PY'
import hashlib, http.server, json, os, shutil, subprocess, sys, threading

T = sys.argv[1]
# The fake release's installer: records its flags, swaps the binary (via $OPENVIBE_LINK_BINARY) and migrates the db.
NEW_BIN = (b"printf '#!/bin/sh\\ncase \"$1\" in "
           b"--version) echo \"openvibe-link 0.80.0\";; "
           b"status) cat \"$OPENVIBE_LINK_STATUS\";; "
           b"stop|quit|resume) echo \"$1\" >> \"$OPENVIBE_LINK_LOG\";; esac\\n' > \"$OPENVIBE_LINK_BINARY\"\n")
SUCCESS_INSTALL = (b"#!/bin/sh\necho \"$@\" > \"$MARK\"\n" + NEW_BIN +
                   b"chmod 0755 \"$OPENVIBE_LINK_BINARY\"\n"
                   b"printf '{\"version\":\"0.80.0\",\"jobs\":[]}' > \"$OPENVIBE_LINK_STATUS\"\n"
                   b"echo migrated >> \"$OPENVIBE_LINK_STATE/link.db\"\n")
# Swaps the binary and migrates, but the RUNNING service still reports the old version: activation must refuse it.
NOACT_INSTALL = (b"#!/bin/sh\necho \"$@\" > \"$MARK\"\n" + NEW_BIN +
                 b"chmod 0755 \"$OPENVIBE_LINK_BINARY\"\n"
                 b"echo migrated >> \"$OPENVIBE_LINK_STATE/link.db\"\n"
                 b"echo conf-v2 > \"$OPENVIBE_LINK_CONF/config.json\"\n")
# Destroys every piece of state the rollback owns, then fails.
MUTATING_INSTALL = (b"#!/bin/sh\necho \"$@\" > \"$MARK\"\n"
                    b"rm -f \"$OPENVIBE_LINK_BINARY\"\n"
                    b"echo corrupt >> \"$OPENVIBE_LINK_STATE/link.db\"\n"
                    b"rm -rf \"$OPENVIBE_LINK_STATE/plugins\"\n"
                    b"mkdir -p \"$OPENVIBE_LINK_STATE/plugins\"\n"
                    b"echo plug-v2 > \"$OPENVIBE_LINK_STATE/plugins/p1.txt\"\n"
                    b"echo conf-v2 > \"$OPENVIBE_LINK_CONF/config.json\"\n"
                    b"echo unit-v2 > \"$OPENVIBE_LINK_UNITS/openvibe-link.service\"\n"
                    b"exit 3\n")
FAIL_INSTALL = (b"#!/bin/sh\necho \"$@\" > \"$MARK\"\n"
                b"printf 'broken-binary\\n' > \"$OPENVIBE_LINK_BINARY\"\n"
                b"echo corrupt >> \"$OPENVIBE_LINK_STATE/link.db\"\n"
                b"exit 3\n")
# Starts the service (as cmdInstall does), keeps writing through it, then fails activation (status still old):
# rollback must stop that running service BEFORE putting the snapshot back, never copy over a live writer.
RUNNING_INSTALL = (b"#!/bin/sh\necho \"$@\" > \"$MARK\"\n" + NEW_BIN +
                   b"chmod 0755 \"$OPENVIBE_LINK_BINARY\"\n"
                   b"echo migrated >> \"$OPENVIBE_LINK_STATE/link.db\"\n"
                   b"systemctl restart openvibe-link\n"
                   b"echo live-write >> \"$OPENVIBE_LINK_STATE/link.db\"\n")
state = {"install": SUCCESS_INSTALL}
state["sums"] = hashlib.sha256(state["install"]).hexdigest()


class Site(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a):
        pass

    def do_GET(self):
        if self.path == "/releases/latest":
            self.send_response(302)
            self.send_header("Location", "/releases/tag/v0.80.0")
            self.end_headers()
        elif self.path == "/releases/tag/v0.80.0":
            self.send_response(200)
            self.end_headers()
        elif self.path == "/releases/download/v0.80.0/install.sh":
            self.send_response(200)
            self.end_headers()
            self.wfile.write(state["install"])
        elif self.path == "/releases/download/v0.80.0/SHA256SUMS":
            self.send_response(200)
            self.end_headers()
            self.wfile.write(("%s  openvibe-link-linux-amd64\n%s  install.sh\n" % ("0" * 64, state["sums"])).encode())
        else:
            self.send_response(404)
            self.end_headers()


srv = http.server.HTTPServer(("127.0.0.1", 0), Site)
threading.Thread(target=srv.serve_forever, daemon=True).start()
bin_dir = os.path.join(T, "bin")
os.makedirs(bin_dir)
status = os.path.join(T, "status.json")
BIN = os.path.join(bin_dir, "openvibe-link")
ORIGINAL_BIN = (b'#!/bin/sh\ncase "$1" in\n'
                b'--version) echo "openvibe-link $HAVE";;\n'
                b'status) cat "$OPENVIBE_LINK_STATUS";;\n'
                b'stop|quit|resume) echo "$1" >> "$OPENVIBE_LINK_LOG"; if [ "$1" = quit ] && [ -n "$FAKE_QUIT_FAIL" ]; then exit 1; fi;;\n'
                b'esac\n')
state_dir = os.path.join(T, "state")
CONF = os.path.join(T, "conf")
UNITS = os.path.join(T, "units")
LOG = os.path.join(T, "argv.log")
open(os.path.join(bin_dir, "systemctl"), "w").write('#!/bin/sh\necho "systemctl $@" >> "$OPENVIBE_LINK_LOG"\nif [ "$1" = stop ]; then cp "$OPENVIBE_LINK_STATE/link.db" "$OPENVIBE_LINK_LOG.db-at-stop" 2>/dev/null || true; fi\nexit 0\n')
os.chmod(os.path.join(bin_dir, "systemctl"), 0o755)
os.makedirs(state_dir)
DB = os.path.join(state_dir, "link.db")
ORIGINAL_DB = b"db-v0.76\n"
UPDATE_DIR = os.path.join(T, "update")
PHASE = os.path.join(UPDATE_DIR, "phase.json")
def reset_fixtures():
    open(BIN, "wb").write(ORIGINAL_BIN)
    os.chmod(BIN, 0o755)
    open(DB, "wb").write(ORIGINAL_DB)
    os.makedirs(os.path.join(state_dir, "plugins"), exist_ok=True)
    open(os.path.join(state_dir, "plugins", "p1.txt"), "wb").write(b"plug-v1\n")
    os.makedirs(CONF, exist_ok=True)
    open(os.path.join(CONF, "config.json"), "wb").write(b"conf-v1\n")
    os.makedirs(UNITS, exist_ok=True)
    open(os.path.join(UNITS, "openvibe-link.service"), "wb").write(b"unit-v1\n")
    open(LOG, "w").close()
reset_fixtures()
args = os.path.join(T, "install-args")
open(args, "w").write(" '--worker' '--name' 'Ada'\\''s box'\n")
mark = os.path.join(T, "ran")


def run(have, st, off=False, wait="0", step="0.1", idle_after=None, preset=False, extra=None):
    if not preset:
        reset_fixtures()
    open(status, "w").write(json.dumps(st))
    flip = None
    if idle_after is not None:
        flip = threading.Timer(idle_after, lambda: open(status, "w").write(json.dumps({"version": "0.76.0", "jobs": [], "screen": {"state": "off"}})))
        flip.start()
    if os.path.exists(mark):
        os.remove(mark)
    env = dict(os.environ, PATH=bin_dir + os.pathsep + os.environ["PATH"], HAVE=have, MARK=mark,
               OPENVIBE_LINK_REPO="http://127.0.0.1:%d" % srv.server_address[1], OPENVIBE_LINK_INSTALL_ARGS=args,
               OPENVIBE_LINK_NO_AUTO_UPDATE=os.path.join(T, "off" if off else "absent"),
               OPENVIBE_LINK_UPDATE_WAIT=wait, OPENVIBE_LINK_UPDATE_STEP=step,
               OPENVIBE_LINK_UPDATE_DIR=UPDATE_DIR, OPENVIBE_LINK_STATE=state_dir, OPENVIBE_LINK_BINARY=BIN,
               OPENVIBE_LINK_CONF=CONF, OPENVIBE_LINK_UNITS=UNITS, OPENVIBE_LINK_STATUS=status,
               OPENVIBE_LINK_LOG=LOG, OPENVIBE_LINK_ACTIVATION_WAIT="2", **(extra or {}))
    if off:
        open(os.path.join(T, "off"), "w").close()
    r = subprocess.run([sys.executable, "-I", os.path.join(T, "update-link.py")], env=env, capture_output=True, text=True, timeout=60)
    if flip:
        flip.cancel()
    ran = open(mark).read().strip() if os.path.exists(mark) else None
    return r.returncode, (r.stdout + r.stderr).strip(), ran


idle = {"version": "0.76.0", "jobs": [], "screen": {"state": "off"}}
code, out, ran = run("0.76.0", idle)
assert code == 0 and ran == "--version v0.80.0 --worker --name Ada's box", (code, out, ran)
code, out, ran = run("0.76.0", {"version": "0.76.0", "jobs": [{"id": "job_1"}], "screen": {"state": "off"}})
assert ran is None and "waiting: 1 job(s) running" in out, (out, ran)
# A busy machine is watched for an idle moment (12-10, ov-node-01): busy, then idle half a second later: installed.
code, out, ran = run("0.76.0", {"version": "0.76.0", "jobs": [{"id": "job_1"}], "screen": {"state": "off"}}, wait="10", step="0.1", idle_after=0.5)
assert ran == "--version v0.80.0 --worker --name Ada's box", (code, out, ran)
# Busy for the whole wait: it gives up and says why.
code, out, ran = run("0.76.0", {"version": "0.76.0", "jobs": [{"id": "job_1"}], "screen": {"state": "off"}}, wait="0.4", step="0.1")
assert ran is None and "waiting: 1 job(s) running" in out, (out, ran)
code, out, ran = run("0.76.0", {"version": "0.76.0", "jobs": [], "screen": {"state": "live"}})
assert ran is None and "the screen is live" in out, (out, ran)
code, out, ran = run("0.80.0", idle)
assert ran is None and out.startswith("current"), (out, ran)
code, out, ran = run("0.76.0", idle, off=True)
assert ran is None and "off" in out, (out, ran)
os.remove(os.path.join(T, "off"))
state["sums"] = "f" * 64
code, out, ran = run("0.76.0", idle)
assert code == 1 and ran is None and "does not match" in out, (code, out, ran)
# Staged swap: a successful install keeps its migrated db, records phase done and clears the stage+backup.
state["sums"] = hashlib.sha256(SUCCESS_INSTALL).hexdigest()
code, out, ran = run("0.76.0", idle)
assert code == 0 and ran == "--version v0.80.0 --worker --name Ada's box", (code, out, ran)
assert open(DB, "rb").read() == b"db-v0.76\nmigrated\n", "the migrated db survives a successful swap"
phase = json.load(open(PHASE))
assert phase["phase"] == "done" and phase["tag"] == "v0.80.0", phase
assert not os.path.exists(os.path.join(UPDATE_DIR, "stage-v0.80.0")), "staging is cleared on success"
assert not os.path.exists(os.path.join(UPDATE_DIR, "backup")), "the backup is cleared on success"
# A failing installer rolls the binary and the db back to their pre-swap bytes.
state["install"] = FAIL_INSTALL
state["sums"] = hashlib.sha256(FAIL_INSTALL).hexdigest()
code, out, ran = run("0.76.0", idle)
assert code == 1 and "rolled back" in out, (code, out, ran)
assert open(BIN, "rb").read() == ORIGINAL_BIN, "the binary is restored byte for byte"
assert open(DB, "rb").read() == ORIGINAL_DB, "the db is restored byte for byte"
assert json.load(open(PHASE))["phase"] == "rolled-back"
state["install"] = SUCCESS_INSTALL
state["sums"] = hashlib.sha256(SUCCESS_INSTALL).hexdigest()
# A crash mid-swap (phase staged, backup present, live files damaged) recovers on the next run without installing.
backup_dir = os.path.join(UPDATE_DIR, "backup")
os.makedirs(os.path.join(backup_dir, "db"), exist_ok=True)
open(os.path.join(backup_dir, "openvibe-link"), "wb").write(ORIGINAL_BIN)
open(os.path.join(backup_dir, "db", "link.db"), "wb").write(ORIGINAL_DB)
json.dump({"phase": "staged", "tag": "v0.80.0", "version": [0, 80, 0]}, open(PHASE, "w"))
open(BIN, "wb").write(b"broken-binary\n")
open(DB, "wb").write(b"corrupt\n")
code, out, ran = run("0.76.0", idle, preset=True)
assert code == 1 and "rolled back" in out and ran is None, (code, out, ran)
assert open(BIN, "rb").read() == ORIGINAL_BIN, "recovery restores the binary"
assert open(DB, "rb").read() == ORIGINAL_DB, "recovery restores the db"
assert json.load(open(PHASE))["phase"] == "rolled-back"
# The fence: stop and quit run before the installer, resume after it.
code, out, ran = run("0.76.0", idle)
assert code == 0 and ran is not None, (code, out, ran)
argv_log = open(LOG).read().split()
assert argv_log.index("stop") < argv_log.index("quit") < argv_log.index("resume"), argv_log
# A fence that cannot quiesce the node aborts before the snapshot: nothing is touched.
code, out, ran = run("0.76.0", idle, extra={"FAKE_QUIT_FAIL": "1"})
assert code == 1 and ran is None and "would not stop" in out, (code, out, ran)
assert open(BIN, "rb").read() == ORIGINAL_BIN and open(DB, "rb").read() == ORIGINAL_DB
# False activation: the binary reports the new version but the running service still reports the old one.
state["install"] = NOACT_INSTALL
state["sums"] = hashlib.sha256(NOACT_INSTALL).hexdigest()
code, out, ran = run("0.76.0", idle)
assert code == 1 and "rolled back" in out, (code, out, ran)
assert open(BIN, "rb").read() == ORIGINAL_BIN, "a false activation rolls the binary back"
assert open(DB, "rb").read() == ORIGINAL_DB, "and the migrated db"
assert open(os.path.join(CONF, "config.json"), "rb").read() == b"conf-v1\n", "and the config it changed"
# The mutating installer deletes the binary and replaces plugins, config and unit: rollback restores every piece.
state["install"] = MUTATING_INSTALL
state["sums"] = hashlib.sha256(MUTATING_INSTALL).hexdigest()
code, out, ran = run("0.76.0", idle)
assert code == 1 and "rolled back" in out, (code, out, ran)
assert open(BIN, "rb").read() == ORIGINAL_BIN, "a deleted binary is restored"
assert open(os.path.join(state_dir, "plugins", "p1.txt"), "rb").read() == b"plug-v1\n", "plugins are restored"
assert open(os.path.join(CONF, "config.json"), "rb").read() == b"conf-v1\n", "config is restored"
assert open(os.path.join(UNITS, "openvibe-link.service"), "rb").read() == b"unit-v1\n", "the service unit is restored"
state["install"] = SUCCESS_INSTALL
state["sums"] = hashlib.sha256(SUCCESS_INSTALL).hexdigest()
# Recovery runs even when automatic updates are off.
os.makedirs(os.path.join(backup_dir, "db"), exist_ok=True)
open(os.path.join(backup_dir, "openvibe-link"), "wb").write(ORIGINAL_BIN)
open(os.path.join(backup_dir, "db", "link.db"), "wb").write(ORIGINAL_DB)
json.dump({"phase": "staged", "tag": "v0.80.0", "version": [0, 80, 0], "from": [0, 76, 0]}, open(PHASE, "w"))
open(BIN, "wb").write(b"broken-binary\n")
open(DB, "wb").write(b"corrupt\n")
code, out, ran = run("0.76.0", idle, off=True, preset=True)
assert code == 1 and "rolled back" in out and ran is None, (code, out, ran)
assert open(BIN, "rb").read() == ORIGINAL_BIN and open(DB, "rb").read() == ORIGINAL_DB
assert json.load(open(PHASE))["phase"] == "rolled-back"
if os.path.exists(os.path.join(T, "off")):
    os.remove(os.path.join(T, "off"))
# An incomplete restoration keeps the backup and the phase for the next look.
shutil.rmtree(os.path.join(state_dir, "plugins"), ignore_errors=True)
open(os.path.join(state_dir, "plugins"), "w").write("a file blocks the plugins restore\n")
os.makedirs(os.path.join(backup_dir, "plugins"), exist_ok=True)
open(os.path.join(backup_dir, "plugins", "p1.txt"), "wb").write(b"plug-v1\n")
json.dump({"phase": "staged", "tag": "v0.80.0", "version": [0, 80, 0], "from": [0, 76, 0]}, open(PHASE, "w"))
open(BIN, "wb").write(b"broken-binary\n")
code, out, ran = run("0.76.0", idle, preset=True)
assert code == 1 and "incomplete" in out and ran is None, (code, out, ran)
assert os.path.isdir(backup_dir), "the backup is kept when restoration is incomplete"
assert json.load(open(PHASE))["phase"] == "staged", "the phase is kept for the next look"
if os.path.isfile(os.path.join(state_dir, "plugins")):
    os.remove(os.path.join(state_dir, "plugins"))
for stale in (PHASE, os.path.join(UPDATE_DIR, "backup"), os.path.join(UPDATE_DIR, "stage-v0.80.0")):
    if os.path.isdir(stale):
        shutil.rmtree(stale, ignore_errors=True)
    elif os.path.exists(stale):
        os.remove(stale)
# Failed activation with the service still running (the installer started it): rollback stops it BEFORE
# restoring, so the snapshot never lands under a live writer. The fake systemctl records the db at stop time:
# it must still hold the installer's live write, and the final db is the snapshot again.
state["install"] = RUNNING_INSTALL
state["sums"] = hashlib.sha256(RUNNING_INSTALL).hexdigest()
code, out, ran = run("0.76.0", idle)
assert code == 1 and "rolled back" in out, (code, out, ran)
at_stop = open(LOG + ".db-at-stop", "rb").read()
assert b"live-write" in at_stop, "the service was stopped before the restore: db at stop still has the live write: %r" % at_stop
assert open(DB, "rb").read() == ORIGINAL_DB, "the db is the snapshot again after the stopped rollback"
assert "systemctl stop openvibe-link" in open(LOG).read(), "rollback stops the service the installer started"
state["install"] = SUCCESS_INSTALL
state["sums"] = hashlib.sha256(SUCCESS_INSTALL).hexdigest()
# Recovery of an interrupted swap whose service is running: same fence before the restore.
os.makedirs(os.path.join(backup_dir, "db"), exist_ok=True)
open(os.path.join(backup_dir, "openvibe-link"), "wb").write(ORIGINAL_BIN)
open(os.path.join(backup_dir, "db", "link.db"), "wb").write(ORIGINAL_DB)
json.dump({"phase": "swap", "tag": "v0.80.0", "version": [0, 80, 0], "from": [0, 76, 0]}, open(PHASE, "w"))
open(BIN, "wb").write(b"broken-binary\n")
open(DB, "wb").write(b"db-v0.76\nmigrated\nlive-write\n")
if os.path.exists(LOG + ".db-at-stop"):
    os.remove(LOG + ".db-at-stop")
code, out, ran = run("0.76.0", idle, preset=True)
assert code == 1 and "rolled back" in out and ran is None, (code, out, ran)
at_stop = open(LOG + ".db-at-stop", "rb").read()
assert b"live-write" in at_stop, "recovery stops the running service before restoring: %r" % at_stop
assert open(DB, "rb").read() == ORIGINAL_DB
print("update-link: installs a newer release only when idle and checked, with the saved flags; current and off do nothing; staged swaps roll back")
PY
# The stage and rollback data live in root-only storage, never under the service account's state dir.
grep -q 'OPENVIBE_LINK_UPDATE_DIR", "/var/lib/openvibe-link-update"' install/install.sh || { echo "updater stage is not in protected storage"; exit 1; }
grep -q 'chmod 700 /var/lib/openvibe-link-update' install/install.sh || { echo "protected storage is not created 0700"; exit 1; }
if grep -q 'OPENVIBE_LINK_UPDATE_DIR", "/var/lib/openvibe-link/update"' install/install.sh; then echo "updater stage still under the service state dir"; exit 1; fi
echo "test-install-update: ok"
