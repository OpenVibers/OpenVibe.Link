# The job worker (`function`, `code` and `linux` jobs)

The Link can run **function, code and linux jobs** (OpenVibe.Contracts `platform.job@1`, class `function`, `code` or
`linux`) sent over the control link ([protocol.md](protocol.md#jobs)). A job is untrusted input: it names an artifact,
and the Link runs it only if the owner declared that artifact, at that exact version and for that class, in the local
config. Nothing is downloaded and no path comes from the server. The worker is **off by default**; off, the Link refuses
every job `class not available`, as before. A `linux` entry is an arbitrary declared Linux command, not a language
runtime: it runs through the same isolate path as a `code` entry, with the same sandbox, limits and net policy.
It is single-shot like a `code` job: the Link does not offer the persistent Linux environment that lives across
commands, which `platform.runtime-class@1` also lets `linux` describe.

## A machine that runs your coding tasks (`--worker`)

The simplest way to turn the worker on is the installer's `--worker` (Linux), which openvibe.link/machines prints with a
one-time code: `curl -fsSL https://openvibe.link/install | sh -s -- --network … --pairing pair_… --code … --worker`. It:

- pairs the machine for its owner's own jobs (a Network pairing with ref `worker:<owner>`; OpenVibe.Bot reports it to
  the network as a `user-owned` offer naming the owner, OpenVibe.Run places only that person's jobs on it, and Bot
  refuses anyone else's);
- runs the service as root and every job as the unprivileged system user `openvibe-job` (`run_as`), with public egress
  (it installs `nftables`, `iproute2` and `util-linux` with apt when they are missing and turns IPv4 forwarding on);
- installs the OpenVibe.Codes job runner (`openvibe-codes job`, artifact `openvibe-codes@1.0.0`) into
  `/opt/openvibe-codes` when Node.js 20 or newer is installed system-wide, and declares it as a `code` entry. Since
  v0.63.0 that is Codes v0.8.0, which also runs `kind: 'check'` jobs (one GitHub Actions workflow job with act in host
  mode, placed by OpenVibe.Run's checks scheduler), and the installer fetches the pinned act release beside it, checks
  its sha256 and names it in `OPENVIBE_CODES_ACT_BIN`, so a check job does not download it again. Since v0.76.0 the
  Link keeps that runner current by itself: every six hours it asks openvibe.codes which runner is current
  (`GET /api/v1/runner`), installs a newer release from OpenVibe.Codes' own tag beside the old one, checks that it
  starts and says that version, carries `act` over, and swaps it in when no job is starting or running (each job reads
  its own copy of the folder). A failure leaves the runner as it was. `OPENVIBE_CODES_AUTO_UPDATE=0` turns it off;
- with `--plan-logins` (which turns the worker on too), names the coding tools' own login files that are already signed
  in on this computer as the worker's `plan_logins`, and sets the service's HOME to your home so they sit under the
  Link user's home. A tool whose login file is missing or empty is skipped with a line giving its own login command; a
  login file whose CLI is not on this PATH is still named, with a line to install the CLI system-wide. The installer
  only looks at whether a login file is there; it never reads, copies or prints its content;
- sizes the caps for a coding task (an hour, 4 GiB of memory, 3 GiB of scratch, one job at a time). Your own values win
  on a second run, and so do the keys you added.

Then add your agent keys to the runner's `env` in `config.json` (`DEEPSEEK_API_KEY`, `ANTHROPIC_API_KEY`,
`OPENAI_API_KEY`, and `GITHUB_TOKEN` to clone private GitHub repositories, push branches and open pull requests;
`GITLAB_TOKEN` for gitlab.com, and `OPENVIBE_GIT_CREDENTIALS` for any other host, one `https://user:token@host` per
line, as git's credential store writes them), install any agent CLIs system-wide
(`sudo npm install -g @anthropic-ai/claude-code @openai/codex`), and restart the service. A task started on
openvibe.codes/run then clones the repository inside the job's sandbox, runs the agents there, and hands back the
summary, the changed files and the patch; it never pushes to the branch it started from.

Muse Code runs in the same sandbox, on the person's own Muse sign-in: install it
(`curl -fsSL https://dev.meta.ai/install.sh | sh`, then `muse login` with the person's own plan), and name its login
file (`~/.config/muse/auth.json`) with the installer's `--plan-logins`, so a job sees it read-only while it runs.
A job runs Muse with contributor mode off: Meta does not train on the run. (A `META_API_KEY` in the runner's `env`
would bill the run to that key ahead of the plan: leave it unset for plan billing.) Link's window (the Codes section)
shows whether Muse Code is installed and signed in on this computer, with the command that sets it up.

Inside the sandbox nothing of yours is reachable (no home folder, no git sign-in), so a private repository clones only
with a token from this `env`. Codes CLI 0.6.1 and later sends it to git as an `Authorization` header for that host
alone, through `GIT_CONFIG_*` variables: it is never on a command line, in the clone's remote URL or in its
`.git/config`, and it never passes through OpenVibe.

## Skills that run code (`openvibe-skill-runner@1.2.0`)

A skill that declares `runs: "sandbox"` has tools whose code runs as a **function job** on a Link that declared the
skill runner. The runner is a declared function like the Codes runner, and it is **off until the owner turns it on**:

```sh
sudo openvibe-link skills on        # write the runner and declare it in worker.functions
openvibe-link skills status [--json]
sudo openvibe-link skills off
```

`skills on` finds a system Node.js (`/usr/bin/node`, `/usr/local/bin/node`, then `node` on PATH; `--node PATH` overrides),
requires one whose permission model is stable behind `--permission` (Node.js 22.13 or newer; it runs the exact flags
once before writing anything), writes the runner script into `--dir` (default `/opt/openvibe-skill-runner`) and adds
this entry to `worker.functions`:

```json
{"name": "openvibe-skill-runner", "version": "1.2.0", "class": "function",
 "command": ["/usr/bin/node", "/opt/openvibe-skill-runner/openvibe-skill-runner.js", "job"],
 "artifact_dir": "/opt/openvibe-skill-runner"}
```

It does not turn `worker.enabled` on: the installer's `--worker` does. Restart the Link to load the entry. `skills off`
removes the entry and keeps the script, so `on` is instant again.

**Versions (v0.81).** A declared function serves jobs that ask for its own version, or an earlier minor or patch of the
same major, as semantic versioning promises: the runner at 1.2.0 takes jobs naming 1.0.0, 1.1.0 or 1.2.0. It never
serves a later version than it declares, another major, or anything at 0.x. When the Link updates, it brings the runner
to its own version (no `skills on` again), so a requester that still names an earlier version keeps working.

**Packages (1.2.0).** Inline code may come with `modules`, the name of a job input that holds a gzipped ustar of a
`node_modules` folder. OpenVibe.Actor's `script_run` builds it with `npm install --ignore-scripts`, and the worker
checks its sha256 before staging it. The runner unpacks it beside the code. It refuses the whole bundle on any link,
absolute path, `..`, other entry type, more than 50,000 entries, or more than 256 MiB unpacked. The job still has no
network, and native addons do not load.

### What a job of the runner runs

**On macOS** (v0.70.0) the job worker runs this runner and nothing else: macOS has no namespaces, so the whole job runs
under `sandbox-exec` with a profile that denies the network and every file write outside the job's folder, on top of
Node's permission model below; `worker.egress` must be none, and the job is bounded by its wall time. `skills on`
finds Homebrew's Node (`/opt/homebrew/bin/node`, `/usr/local/bin/node`).

**On Windows** (v0.71.0) the job worker runs this runner and nothing else too, in two layers. The whole job (the runner
and everything it starts) is one Job Object: the job's memory limit (job memory) and CPU limit (per-job user time), at
most 16 processes, and kill-on-close, so a kill or the end of the job leaves nothing running. The tool itself runs in an
AppContainer (`OpenVibe.Link.Job`, Windows' app sandbox) with no capabilities: no network at all, loopback included,
and no file it may read or write but its job folder and what every app may read (the system, Program Files), on top of
Node's permission model below. The runner starts the tool through `openvibe-link job-sandbox -- node …`, the command the
worker names in `OPENVIBE_CONFINE`, and writes its result to `OPENVIBE_RESULT_FILE` (Windows passes no fd 3), a file
outside the job folder. A runner from before this (no `OPENVIBE_CONFINE`) is refused until `skills on` or the Link's
refresh writes the current one; the probe runs a confined process that must write in its folder and fail to write or
read outside it and to reach a loopback listener, or the class is not offered. `worker.egress` must be none.

**1.1.0: a tool's code in the job itself.** OpenVibe.Tools runs the code tools people make on any machine that offers
the runner (the person's own Link, a machine someone shares, or OpenVibe's own): the job's args are then
`{"tool", "source", "sha256", "input"}`, with at most 64 KiB of JavaScript and its lowercase hex SHA-256. The runner
checks the digest before anything is written, writes the code once, read-only, into a new folder of its own under the
job's scratch `/tmp` (the only place a job may write), and runs it from there with read access to that folder alone,
under the same flags and limits as below. A Link updated to a version with a newer runner refreshes the script and the
declared version when it starts (`skills on` is not needed again; a runner turned on with sudo needs the Link to be
able to write its folder, else it says so in the log and keeps the old version).

The job's `args` are `{"tool": "<tool name>", "entry": "<input name>", "input": <JSON>}`. `entry` must be the name of
one of the job's `inputs` (the contract's file-name pattern), which the worker staged in the job directory before the
job started; a missing, non-regular or symlinked entry fails before anything runs. A digest mismatch on an input ends
the job `failed` before the runner starts (the worker's rule), so nothing runs.

The runner runs the entry with **this Link's own node binary** (`process.execPath`, the one in the entry's command), cwd
the job's directory, `input` as one JSON value on the tool's stdin, and an **environment with nothing in it** (not the
Link's, not the function's):

```sh
node --permission --allow-fs-read=<the job directory> --disallow-code-generation-from-strings <entry>
```

It passes **none** of `--allow-child-process`, `--allow-worker`, `--allow-addons`, `--allow-wasi`,
`--allow-fs-write` or `--allow-fs-read=*`: the tool cannot spawn a process, start a worker thread, load a native addon,
write any file (in the job directory included), read anything outside the job directory, or use `eval`/`new Function`.
The runner adds no network of its own: the tool has the job sandbox's network namespace, so under `net: deny` (the
default) there is no network at all, and under `public` or `openvibe-only` only what the job's `net` and the owner's
egress allow. The tool also has the job's uid/gid, private root, seccomp filter, cgroups and rlimits; it sees no Link
credential, no owner home and no state. The worker does not stage `worker.plan_logins` for skill runner jobs, even when
the owner enabled plan logins for other functions.

The tool writes **one JSON value to stdout, at most 64 KiB**. More is stopped and the result says `limit`; stderr is
kept for the person, cut at 16 KiB. The runner writes the job's result to fd 3:

```json
{"ok": true, "output": <the tool's JSON>, "exit": 0, "stderr": "…", "stderr_truncated": false}
{"ok": false, "error": "…", "exit": 7, "stderr": "…"}
```

`exit` is the tool's status, `null` when it never ran or was killed. A failed tool is still a result: the runner exits
0 whenever it wrote one (the worker keeps a result only from a function that exits 0), so the person sees what
happened instead of a bare job failure. The job's own wall, CPU, memory and output limits are the worker's (`limits`,
`worker.caps`).

### What it never does

It never fetches code, installs a dependency, runs `npm`, writes a file back to the person, keeps state between jobs,
or calls another tool or the network on the skill's behalf: the only bytes it runs are the input files the worker
fetched and checked against their pinned sha256. It never runs on an OpenVibe server; the job runs on the Link that
declared the runner, in the same sandbox as every function job. Link's permission model is a seat belt against a
tool's accidents, not a boundary against deliberately malicious code; the kernel sandbox (namespaces, seccomp,
cgroups, no network) is that boundary.

## Config

`config.json`, section `worker` (defaults shown; a zero cap means the default):

```json
"worker": {
  "enabled": false,
  "functions": [
    {"name": "thumbnail", "version": "1.2.0", "command": ["/opt/fn/thumbnail/bin/run"], "env": {"MODE": "fast"},
     "artifact_dir": "/opt/fn/thumbnail"},
    {"name": "py-script", "version": "3.12.0", "class": "code", "command": ["/opt/code/py/bin/run"]}
  ],
  "run_as": {"uid": 2001, "gid": 2001},
  "allow_same_user": false,
  "egress": "none",
  "dns": [],
  "plan_logins": [],
  "media": {
    "enabled": false,
    "endpoint": "",
    "app": "",
    "token_env": "OPENVIBE_MEDIA_TOKEN",
    "max_bytes": 67108864
  },
  "caps": {
    "max_ttl_ms": 600000,
    "max_wall_ms": 300000,
    "max_cpu_ms": 300000,
    "max_mem_bytes": 536870912,
    "max_output_bytes": 1048576,
    "max_jobs": 1,
    "max_cpu_millis": 1000,
    "max_pids": 64,
    "max_disk_bytes": 67108864,
    "max_io_bps": 67108864,
    "max_io_iops": 1000,
    "max_vm_bytes": 8589934592
  }
}
```

- `functions`: `name` and `version` match a job's `artifact` exactly (the contract's patterns; listed once per class);
  `command[0]` is an absolute path. `env` is added to the job's environment. `class` is the runtime class the entry
  implements: `function` (the default), `code` or `linux`; `browser`, `desktop` and `gpu` are refused at load. A job
  runs only an entry of its own class: a `code` or `linux` job naming a `function` entry is an `unknown artifact`, and
  the reverse. A `code` or `linux` entry is a local declared command like a function (nothing is fetched), and a `linux`
  one is an arbitrary Linux command, not a language runtime; its job gets exactly the same sandbox, limits and checks as
  a function job, never weaker. `artifact_dir` (default: the directory
  of `command[0]`) is the one host directory a job gets besides the system paths, as a **copy** made as the job
  starts, read-only, at the same path: nothing the host adds to it or changes in it later reaches the job (a Unix
  socket or a FIFO that appears there, say, through which a job could reach a host process). The Link opens the
  directory and checks where it leads at that moment; the job's sandbox opens it again by its path, as the job's user
  (who must be able to search every directory above it and list it, or the job fails), checks that it is the
  directory the Link checked (or the job fails), and copies it from there, as the job's user, into a tmpfs of at most `max_disk_bytes` (it counts towards the job's memory, and its reads towards its
  `io.max`; it must be done within the 10 s the sandbox has to stand). The copy holds directories, regular files and
  symlinks (copied as symlinks, never followed) with their permission bits and modification times, without owner,
  set-id or sticky bits; what the job's user may not read is left out; a socket, FIFO or device in the tree, or a
  mount nested in it (a bind mount of the same filesystem included), fails the job. `artifact_dir` must not be `/`;
  nor be, hold or lie in the Link's config or state directory, `/proc`, `/sys`, `/dev`, `/run`, `/var/run`,
  `/var/lock`, `/etc`, `/boot` or `/root`; nor be or hold `/tmp`, `/var/tmp` or `/home`; nor hold a socket, FIFO or
  device at boot (the tree is walked then, so the probe says so before any job). The probe refuses the whole worker
  otherwise, and a job of such a function ends `failed`. A directory in `/usr` (or another system path; the default
  for a command in `/usr/local/bin`, say) is copied too, over what the bind of `/usr` shows there, at the path it leads
  to in the job's root, and the job fails unless its own path to it leads to the copy: point `artifact_dir` at the
  function's own directory, since a copy of all of `/usr/bin` does not fit `max_disk_bytes`. Every directory of a
  system path that its path crosses (as the job follows it: through `/lib` to `/usr/lib` or a symlink in `/usr`, say)
  must belong to root (or the Link's own user) and be writable by no other user, nor by a group with any other member
  (listed in `/etc/group` or by primary group in `/etc/passwd`; a group not in `/etc/group` counts as untrusted), or the probe and
  each job refuse it: there a host user could switch a symlink or rename a directory on the path while the job runs,
  and lead the job to a live host directory instead of its copy. A missing `artifact_dir` does not fail the probe; its
  jobs end `failed`.
- `run_as`: the unprivileged uid and gid jobs run as (not 0; no supplementary groups). It needs the Link to run as
  root, which the system install does. Create a dedicated user for it with no login and no groups.
- `allow_same_user`: run jobs as the Link's own (non-root) user instead, with its groups (`gpio`, `dialout`,
  `video`), on what the job's private root holds: **for development only**. With neither `run_as` nor
  `allow_same_user` the worker stays off.
- `caps`: the owner's local caps. A job's `ttl_ms`, `limits.wall_ms`, `limits.cpu_ms` and `limits.mem_bytes` are
  each clamped to them (the stricter value wins, as with `max_command_ms`). `max_output_bytes` caps the stdout bytes
  one job sends (counted on the wire, after invalid UTF-8 became U+FFFD); `max_jobs` how many run at once. The
  kernel enforces the rest on every job: `max_cpu_millis` (thousandths of a core, cgroup `cpu.max`), `max_pids`
  (processes and threads: `pids.max` and `RLIMIT_NPROC`), `max_disk_bytes` (the size of its `/tmp` and of
  its copy of `artifact_dir`, and `RLIMIT_FSIZE`), `max_io_bps` and `max_io_iops` (`io.max` read and write, on
  every whole block device with a medium (a disk whose `dev` or `size` cannot be read in `/sys/block` fails the job
  and the probe) but the hidden paths of an NVMe multipath disk, which only the limited disk
  over them reaches: read back from the kernel when the job's cgroup is made and again once its sandbox stands; a device that
  cannot be limited, or whose `io.max` is not the job's, fails the job and the probe), `max_vm_bytes`
  (`RLIMIT_AS`, always set: there is no "none"; a runtime that reserves a large address space up front, such as
  Node.js, the JVM or race-instrumented Go, needs a large value, e.g. 64 TiB for the last). `mem_bytes` is the job cgroup's `memory.max` (swap off: `memory.swap.max` is set to 0 and read back; without swap accounting, which makes that
  control, the probe and each job are refused unless the host has no swap at all; an OOM kills the whole job).
- `egress`: the most a job may reach on the network; all three policies are enforced (see "Egress" below). `none`
  (the default): a network namespace with nothing but a loopback that is down. `public`: IPv4 to public addresses
  only, through a veth the Link NATs, and the job's own loopback up (since v0.64.0); private (`10/8`, `172.16/12`, `192.168/16`), shared (`100.64/10`, most
  WireGuard meshes), loopback, link-local (`169.254/16`, cloud metadata included), multicast, documentation and
  reserved ranges, `egress_deny`, the host itself (every address it holds) and anything not routed through the
  host's default route (a WireGuard peer, a container bridge) are refused; there is no IPv6 (`fe80::/10` included).
  `openvibe-only`: `public`, further restricted to `egress_allow`. A job runs under the **stricter** of the `net` the
  contract's job names and this. `net` absent means `deny` (`platform.job@1`'s declared default), so **a job that names
  no `net` runs with no network at all** however open this is set: the Link never widens the contract's default. A job
  naming `deny` or `none` gets the same. One naming `public` runs under `egress` when that is `public` or
  `openvibe-only` (so under `openvibe-only` it is restricted to `egress_allow`); one naming `openvibe-only` needs
  `egress` `openvibe-only` (a `public` host has no `egress_allow` to hold it to). Otherwise, `egress` `none` (or unset)
  included, the job is **refused** with `net policy not supported`: it is never run with no network, nor with a wider
  one, in place of what it asked. A policy the host cannot enforce fails the
  probe and keeps the worker off: never a silent `none` nor an open network.
- `egress_allow` (with `openvibe-only` only, and required by it): the IPv4 CIDRs a job may reach, the OpenVibe
  network's own ranges. They are configured, not guessed nor resolved from names: the Link trusts no DNS answer for
  them. The refused ranges above still win over an entry that overlaps them.
- `egress_deny` (with `public` or `openvibe-only`): more IPv4 CIDRs to refuse, on top of those always refused: the
  Link's own cell or WireGuard peers when they hold public addresses.
- `media` (off by default): the OpenVibe.Media objects API (`/api/v2/<app>/objects`) a job's `inputs` are fetched
  from and a result over 256 KiB is uploaded to. `enabled` needs `endpoint` (https only, no credentials, query or
  fragment) and `app`. Which app and token a Link uses is deployment configuration, chosen by the operator who enables
  it: OpenVibe.Run's own app (a token holding `media.object.read` and `media.object.upload`), never Link's. The token
  is read from the environment variable `token_env` names (default `OPENVIBE_MEDIA_TOKEN`) when a job needs it: it is
  never written in `config.json` (a `token` key fails the load), and it appears in no job's environment, no log line
  and no error; it is sent only to `endpoint`'s own host. `max_bytes` caps each input and each uploaded result.
  Off, a job naming `inputs` is refused and a result over 256 KiB ends the job `limit`, as before.

The classes `function`, `code` and `linux` — advertised as the reserved Fabric capabilities `worker:function`,
`worker:code` and `worker:linux` in `status.capabilities.worker` (the `platform.resource-offer@1` namespace OpenVibe.Run
routes on) — are each offered only when `enabled` is true, the OS is Linux
(amd64 or arm64: the architectures with a seccomp allowlist), at least one `functions` entry of that class is declared and a **boot-time probe** passes: it starts `/bin/sh`
the way a job is started and checks every control from the host: the sandbox was set up; the process has user,
mount, network, PID, IPC, UTS and cgroup namespaces of its own, `NoNewPrivs` and a seccomp filter; nothing in its
root but `/tmp`, `/proc` and the device nodes is mounted writable; it is in its own cgroup with every controller
(cpu, memory, pids, io) and every block device holds its `io.max`; its rlimits (`RLIMIT_AS` included) are set; its
root holds none of `/var`, `/etc/shadow`, `/etc/ssl/private`, `/etc/pki/tls/private` and the Link's directories; its CPU limit can be set and its usage read; no function's `artifact_dir`
is refused (above). It does so under `none` and, when `egress` is `public` or `openvibe-only`, again under that
policy, whose veth must then stand as the process's only interface up, with the default route through it and the
Link's nftables table written (and first: the Link runs as root, `ip`, `nsenter` and `nft` are installed, IPv4
forwarding is on). If any check fails the Link logs why (`worker off: …`) and refuses every job,
exactly as with the worker off: there is no weaker mode. A job whose sandbox fails at run time ends `failed` without
its function having run.

Requirements: Linux 5.14 or later with cgroup v2; the Link's cgroup **delegated** to it (`Delegate=yes` on its
systemd unit, which the service `openvibe-link install` writes sets; running `install.sh` again rewrites an older
install's service, or add it by hand: `sudo systemctl edit openvibe-link`, add `[Service]` and `Delegate=yes`,
restart). The Link moves itself into an `openvibe-link` leaf of that cgroup and makes one `openvibe-job-*` cgroup per
job beside it; a cgroup that holds any process other than the Link and its children (a login session's, say) is not
rearranged, and the worker stays off. On Ubuntu 24.04 and later, unprivileged user namespaces are restricted by
AppArmor; a Link running as root with `run_as` is not affected.

## How a job runs

1. **Admit** (before the `ack`): refused unless the stop latch is clear, the artifact is declared and fewer than
   `max_jobs` jobs run. An id the worker already holds is answered from it (`ack` while it runs, its `job_exit` once
   it ended) and never starts a second process. A job carrying `inputs` is refused (`job inputs not supported`) only
   when `media` is off and `media.no_public_inputs` is set: it never runs one with the requested files and the digest
   check silently dropped. So is a job naming a `net` this host cannot enforce.
2. **Inputs** (before anything of the job runs): with `media` on, each input is fetched by the Link from
   `GET <endpoint>/api/v2/<app>/objects/<media_id>/download?redirect=1` with its token; one that app may not read
   (401, 403, 404: another app's object) and, with `media` off, every input, is fetched with no credential at all from
   `GET <public_endpoint>/o/<media_id>` (v0.83; default `https://openvibe.media`), which serves only a public or
   unlisted object: a package bundle for Actor's `script_run` is one (public npm code, stored unlisted), and a private
   object answers 404 there, which fails the job. Either way it lands in the job's directory under its `name`
   (the contract's file-name pattern, unique, checked before the `ack`, so it cannot leave that directory). Every
   redirect hop must stay https (at most 3; the token is dropped on a hop to another host), the body is cut off at
   `max_bytes` (and at what is left of `max_disk_bytes` for all inputs together) while it streams, and the bytes that
   arrive, from whatever host served them, must match the pinned `sha256` (and `size_bytes` when given). The requests
   are bounded by the job's `ttl_ms` from receipt and cancelled when it is killed. Any failure (Media unreachable, a
   status other than 2xx, a redirect off https, too many bytes, another digest, `token_env` unset) ends the job
   `failed`, with no `job_started`: no sandbox is made and nothing runs. Under `egress` `openvibe-only` an unreachable
   Media therefore fails closed. The Link fetches, not the job: inputs give a job no network of its own.
3. **Start**: the Link makes the job's cgroup and starts itself again (`/proc/self/exe`) as the **sandbox init**,
   with its name as its only argument and its spec (the function's command and environment included) in a memfd, so
   that no host user reads the environment in its `/proc/<pid>/cmdline` (the Link checks that it shows the name
   alone), straight into that cgroup (`clone3` `CLONE_INTO_CGROUP`), in its own process group and in new user, mount,
   network, PID, IPC, UTS and cgroup namespaces, with `PR_SET_PDEATHSIG` SIGKILL. The init builds a private root (see
   below) and `pivot_root`s into it, detaching the host's; sets `RLIMIT_CPU` (at `cpu_ms`, rounded up to a second),
   `RLIMIT_CORE` 0, `RLIMIT_NOFILE` 1024, `RLIMIT_NPROC`, `RLIMIT_FSIZE` and `RLIMIT_AS`; drops every capability; sets
   `no_new_privs` and the seccomp filter; reports that it is ready and waits for the Link's go; and only then
   executes the function, with only fds 0-3 open. The function
   works in a fresh directory `/tmp/openvibe-job-*` of its own `/tmp`, where the init copied its inputs (regular files
   only, opened without following a symlink) before the private root covered the Link's copies: they count towards
   `max_disk_bytes` and its memory, and are removed with the job's directory when it ends; its environment is built from scratch
   (`PATH=/usr/local/bin:/usr/bin:/bin`, `HOME` and `TMPDIR` that directory, `LANG=C.UTF-8`, `OPENVIBE_JOB_ID`, and
   the function's `env`; nothing inherited from the Link); `args` come as one line of JSON on stdin; stderr is
   discarded. While the init waits (so it is sure to be alive), the Link checks `NoNewPrivs`, the seccomp filter and
   that nothing but `/tmp`, `/proc` and the device nodes is mounted writable, and sets `RLIMIT_CPU` again from
   outside; only then does it let the init execute the function. `job_started` follows once that `execve`
   succeeded: otherwise the process is killed and the job ends `failed` with no `job_started`.
4. **Run**: stdout streams as `job_stdout` chunks of at most 16 KiB each as sent (invalid UTF-8 becomes U+FFFD before
   it is cut, and a UTF-8 sequence is never split); a watchdog samples CPU time and resident memory of every process in the
   job's PID namespace every 200 ms and sends `job_usage` for every second once it fully elapsed.
5. **End**: the function's result is what it writes to **fd 3** (JSON, at most 256 KiB), reported only when it exits
   0. With `media` on a result may be up to `max_bytes`: one over 256 KiB is uploaded as a private Media object
   (`POST …/objects`, `PUT …/objects/<id>/content`, `POST …/objects/<id>/complete`, each to `endpoint`, never
   redirected, the stored sha256 checked) and `job_exit.result` is `{"media_id": "med_…"}`; the bytes never ride the
   control link. An upload that fails ends the job `failed` (its `code` kept). `job_exit` carries the reason, the exit code (null when it was killed) and the usage, and is resent until
   `job_exit_ack`. The job's cgroup is then killed (`cgroup.kill`) and removed.

Every kill is SIGKILL to the whole process group and to the leader, which is PID 1 of the job's PID namespace, so its
death also kills every process the job left behind. The watchdog kills at `ttl_ms` (from receipt), `wall_ms` (from
start), `cpu_ms`, `mem_bytes`, at `max_output_bytes` of stdout, on `job_cancel`, and the moment the stop or the local
stop latches (`openvibe-link stop`); while the latch is set every job is refused, and `openvibe-link resume` admits
them again. A Link shutting down kills its jobs (`stopped`); a job acked but not started yet never starts and gets its
`job_exit` (`stopped`) all the same.

**Across a restart of the Link.** From its admission until Bot acks its `job_exit`, each job from Bot has a record in
`<state>/worker-jobs/<job id>.json` (0600; no job can see the state directory): held, or ended with its `job_exit` as
sent. So a restart, a crash or a kill of the Link never leaves a job "running" at Bot with nothing to end it. The next
run takes the records up: an ended job's `job_exit` is resent exactly as it was (its exit code and result too); a job
the Link still held when it died died with it (a job's sandbox is killed with its Link), so it is reported `stopped`,
with no code and a null result, never as exited or as a result, and its usage adds nothing to the seconds its
`job_usage` frames already reported. Either way a resent `job` frame for that id gets that `job_exit` and the job never
runs a second time. The reports go out after the reconnect and on `job_cancel`, until `job_exit_ack` removes the
record; a record Bot never acks is removed after 7 days. A record that cannot be read still names its job, which is
reported `stopped`. A relayed job (an access grant) has no record: its answer went to the machine that asked, through a
session that ends with the Link. Jobs running when a Link older than this one restarts have no record yet.

`openvibe-link status` lists the jobs not ended yet under `jobs` (`--json`: `id`, `function` as `name@version`,
`state` `admitted`, `running` or `stopping`, and `started_ms` once running); the list is empty when the worker is off.

## Isolation model and its limits

In six lines:

1. Only owner-declared executables run, matched by exact name and version; the server chooses which and with what JSON.
2. Each job is a separate unprivileged process (`run_as`), with no capability, `no_new_privs` and a seccomp
   allowlist, in its own process group and user, mount, network, PID, IPC, UTS and cgroup namespaces.
3. Its filesystem is a private, read-only root holding only the system paths, a copy of the function's
   `artifact_dir` made as it starts and a size-capped `/tmp` of its own: none of the Link's files, its credential or
   its control socket, nor the host's private keys.
4. The network namespace has only a loopback that is down: no IP network, not even to the Link or `localhost`
   (`net` absent, `deny` or `none`, whatever `egress` says). Under `public` or `openvibe-only` it also holds one veth to
   the host, through which only what that policy allows leaves (see "Egress"), and its own loopback is up (v0.64.0:
   a test server or database on 127.0.0.1, act's cache server; nothing outside the namespace is on it).
5. Nothing of the Link's environment reaches it.
6. CPU, memory, processes and disk I/O are enforced by its cgroup v2 and rlimits; ttl, wall, CPU and output also by a
   per-job watchdog that SIGKILLs the whole group; `RLIMIT_CPU` backs the CPU cap per process.

**The private root.** A 16 MiB tmpfs, read-only once built, holding: `/usr`, `/bin`, `/sbin`, `/lib*` (recursive
binds made read-only, `nosuid` and `nodev` with every mount nested in them, by `mount_setattr` `AT_RECURSIVE`;
or the same symlinks on merged-`/usr` systems); from `/etc` only `passwd`, `group`, `hosts`, `nsswitch.conf`,
`localtime`, `mime.types`, `ld.so.*` and `alternatives` (a bind that is, holds or leads by a symlink to
`/etc/ssl/private`, `/etc/pki/tls/private`, `/etc/shadow` or `/var` keeps the worker off); a copy of the public CA
certificates of `/etc/ssl/certs`, `/etc/ssl/cert.pem`, `/etc/ssl/ca-bundle.pem`, `/etc/pki/tls/certs`,
`/etc/pki/tls/cacert.pem`, `/etc/pki/ca-trust/extracted` and `/etc/ca-certificates/extracted` (those that exist),
made for each job as its user and never bound: of each file only the PEM `CERTIFICATE` blocks that parse as X.509
certificates, written again without anything else (a private key filed among them, in a subdirectory or a mount
there included, never reaches a job); a file with none (a binary keystore, a `TRUSTED CERTIFICATE` bundle), one the
job's user may not read, or one over 4 MiB is left out, and symlinks are kept as they are (they lead only to what the
root holds); the copy of the
function's `artifact_dir` (read-only); `/dev/null`, `zero`, `full`, `random`, `urandom` and the `fd`/`stdin`/`stdout`/`stderr` links; a fresh
`/proc` of its own PID namespace; and `/tmp` (also `/dev/shm`), a tmpfs of `max_disk_bytes`, the only writable place.
There is no `/home`, `/root`, `/var`, `/run`, `/srv`, `/mnt`, `/media`, `/sys`, rest of `/etc`, nor the Link's
config or state directory (the Link passes both to the worker and the probe checks them).

**The seccomp filter.** A system call of another architecture (or the x32 ABI) kills or fails; `clone` with a
namespace flag fails, `clone3` fails `ENOSYS` (libc falls back to `clone`); `socket` is limited to Unix, IPv4, IPv6
and netlink (all scoped by the job's network namespace); the calls on the allowlist (files, memory, signals, threads,
time, sockets, polling, `execve`) pass; anything else fails `EPERM`: among them `mount`, `umount`, `pivot_root`,
`chroot`, `unshare`, `setns`, `ptrace`, `process_vm_*`, `bpf`, `perf_event_open`, `keyctl`, `add_key`, `io_uring_*`,
`userfaultfd`, `open_by_handle_at`, the kernel module and `kexec` calls, `reboot`, `swapon`, `quotactl`, the new mount
API, `mbind`/`set_mempolicy` and the `pkey_*` calls.

What it does **not** protect against:

- **`allow_same_user`** (development only): the job keeps the Link user's supplementary groups. It still sees only
  the private root, read-only, and none of the Link's directories.
- **The kernel**: the seccomp allowlist still leaves the common surface (files, memory, sockets, `ioctl`,
  `prctl`) and what an unprivileged user namespace allows; keep the kernel patched.
- **`mem_bytes` and CPU time are also sampled** for the usage report and the `limit` reason; the cgroup enforces
  memory in the kernel (an OOM kills the whole job and it ends `limit`).
- **Sockets and FIFOs under the system paths**: the system paths are bound live, not copied; a standard system keeps
  none under `/usr` or `/lib*` (they live in `/run`, `/tmp` and `/var`, which a job never sees).
- **Every certificate in the CA directories is seen by every job**, CA or not (a host's own public certificate filed
  in `/etc/ssl/certs`, say); its key is not. A certificate Go's X.509 parser refuses is left out of the copy.
- **`io.max` limits block devices only**: I/O to a network filesystem mounted under the system paths is not limited.
- **Zombies**: the function is PID 1 of its namespace; orphans it does not reap count towards `max_pids` until it
  exits.
- **The `args` and the result are trusted to the function**: the worker passes the server's JSON unchanged; validating
  it is the function's job.

### Egress

How `public` and `openvibe-only` are enforced (`internal/worker/egress_linux.go`):

- **A veth per job.** Before the job starts, the Link makes a veth pair `ovw<n>`/`ovw<n>j` and gives the two ends a
  `/30` of `169.254.240.0/20` (link-local: an address no job may reach, so no job reaches another's). Once the
  sandbox stands, and before the function executes, it moves `ovw<n>j` into the job's network namespace, addresses it
  with a default route through `ovw<n>`, brings the namespace's own loopback up, and reads the namespace back: the
  loopback and that interface alone up, that route and its `/30` alone. The job cannot change any of it: it holds no capability. Deleted when the
  job ends.
- **NAT and filtering in the host's namespace**, in the Link's own nftables table `inet openvibe_worker`, written whole
  in one transaction each time a job's veth is made (a firewall reload that dropped it is undone by the next job;
  other tables are left alone, and a firewall that drops forwarded traffic still does). What a job sends is
  masqueraded out of the host's default route. Refused, with a TCP reset (otherwise ICMP administratively prohibited),
  so a job sees "connection refused" at once: anything addressed to the host itself; IPv6; anything not leaving by an
  interface of the host's IPv4 default route; the refused ranges listed under `egress`; `egress_deny`; and, under
  `openvibe-only`, anything outside `egress_allow`. Nothing new reaches a job; only replies do.
- **Needs**: the Link running as root (`run_as`), `ip` and `nsenter` (iproute2, util-linux) and `nft` (nftables) in
  `/usr/sbin`, `/sbin`, `/usr/bin` or `/bin`, IPv4 forwarding on (`sysctl net.ipv4.ip_forward=1`: the Link does not
  turn it on, which would make the host a router for every interface; the owner does) and an IPv4 default route.
  Without one of them the probe fails and so does every job.
- **DNS.** The Link runs no resolver for jobs, and the host's (`127.0.0.53` on most systems) is out of a job's
  reach. `worker.dns` (up to three IPv4 addresses, empty by default) becomes the `/etc/resolv.conf` of a job that runs
  with a network: public addresses only, and under `openvibe-only` only inside `egress_allow`, so it names nothing a
  job could not reach anyway. Without it a job resolves nothing and connects by address. `install.sh --worker` sets
  `["1.1.1.1", "9.9.9.9"]` (Cloudflare and Quad9) unless the config already names others.
- **`openvibe-only` is configured, not guessed.** No authoritative list of the OpenVibe network's ranges exists in
  this repository or OpenVibe.Contracts, so `egress_allow` must name them; without it the config does not load.

### Plan logins (`worker.plan_logins`)

A coding CLI signs in with a file in the owner's home: `~/.claude/.credentials.json`, `~/.codex/auth.json`,
`~/.local/share/opencode/auth.json` and the like. A job that runs on the owner's machine wants the plan the owner
signed in for, but a job is code from a task, so it may not read the owner's files, and the Link may not send a
credential anywhere.

So the owner names the files (`worker.plan_logins`, **off by default**: a job sees no credential of any kind until they
do), and the Link copies each one into that one job's private home, **read-only** (mode `0400`: the job may read it,
never change it), at the same path it has under the owner's home. The copy goes with the job: it is made in the job's
own directory and disappears when the job ends. Its content is never logged, never uploaded and never part of a result.

The installer's `--plan-logins` does this on Linux: it names the files that are already there
(`~/.claude/.credentials.json`, `~/.codex/auth.json`, `~/.local/share/opencode/auth.json`,
`~/.commandcode/auth.json` and `~/.config/muse/auth.json`), skips a tool whose login file is missing or empty with a line giving that tool's own login
command, and sets the service's `HOME` to your home. It only looks at whether each file is there: its content is
never read, copied or printed. Sign a tool in with its own login, then run the installer again with `--plan-logins` to
name the new file.

- **What may be named.** An absolute path under the Link user's home, and a plain file. A path outside the home, a
  directory or a symlink is refused when the config loads.
- **Which home.** The service's `HOME`, which `install.sh --plan-logins` sets to the owner's home. A
  `sudo openvibe-link …` command uses the sudo user's home for the same check, so the CLI and the service see the same
  folder rather than root's.
- **A file that is not there is skipped**, not an error: the CLI it belongs to is simply not signed in. A file that is
  there but cannot be read, or is not a plain file, ends the job: a half-copied credential is worse than none.
- **What the job sees.** `openvibe-codes logins` (the Codes job runner) reports each CLI as installed, signed in, and
  with the limit windows its login file carries, and nothing else: no key, no token, no account name.
- **Whose job.** Only the owner's own (Link v0.65.0): never another person's job, nor one relayed from another
  machine (see "Other people's jobs").
### Other people's jobs (`worker.serve_others`, Link v0.65.0)

A machine may run jobs for people other than its owner (OpenVibe's community machines): coding tasks and agents that
OpenVibe.Run places there. Both switches must be on: `worker.serve_others` here (the installer's `--serve-others`), and
"Run other people's coding tasks and agents" on openvibe.link/machines, which Bot checks before it sends such a job.
Bot marks the job frame `"for": "other"` and sends it only to a Link that reports `serve_others` (an older Link never
sees one).

- **The same sandbox, caps and egress** as the owner's own jobs: nothing is widened for another person.
- **Never the owner's sign-ins.** The plan logins are not staged, and of the function's own `env` only settings reach
  the job (`HOME`, `PATH`, `LANG`, `LC_ALL`, `TZ`, `TMPDIR`, `GOMAXPROCS`, `OPENVIBE_CODES_HOME`,
  `OPENVIBE_CODES_ACT_BIN`): never the API keys or the GitHub token the installer writes for the Codes runner. Such a
  job brings its own credentials in its arguments.
- **Off, it is refused** (`not_allowed`, `this machine does not run other people's jobs`), never run as the owner's.
- **A job another machine sends through an access grant** (scope `worker`) also never gets the plan logins or the keys,
  whoever owns that machine: its prompt could read them.

### Desks in the sandbox (`openvibe-link desk-sandbox`, Link v0.32.0)

A desk host for other people (docs/computer.md, "Desk hosts for other people") runs each desk's browser in this same
sandbox: `openvibe-link desk-sandbox [--memory-mb N] [--cpu-millis N] [--disk-mb N] [--pids N] [--egress public]
[--bind PATH]... [--setenv NAME=VALUE]... -- PROGRAM [ARG]...`, which the computer plugin runs. What differs from a job:

- **It lives for hours and talks both ways.** Fds 3 and 4 pass through to the program (a browser's
  `--remote-debugging-pipe`; desk-sandbox takes them only when they are pipes or sockets), and there is no wall-clock or
  CPU-time limit: `cpu.max`, `memory.max` (swap off), `pids.max` and the size of its private `/tmp` are. No `RLIMIT_AS`
  either: a browser maps far more address space than it uses.
- **Its binds.** Besides the system paths, only read-only `--bind`s under `/opt`, `/usr/local` or `/etc/fonts` (its
  install directory, the fonts' configuration), never one that shows a Link directory or a hidden host path.
- **Its config.** It reads the worker config of the Link that started its plugin (`OPENVIBE_LINK_CONFIG`,
  `OPENVIBE_LINK_STATE`): `run_as`, `egress` (`--egress public` needs `public` there) and `dns`. Its cgroup is made
  beside the Link's leaf, which the Link sets up when its worker is on, so a desk host keeps `worker.enabled` (with no
  functions, no jobs are offered).
- **Its end.** SIGTERM (the plugin's close) kills everything in its cgroup and removes the cgroup, its network and its
  root; it exits with the program's code, or 125 when the sandbox could not be set up (the program never ran).

### A person's own sandbox (`function.sandbox`, Link v0.72.0)

The owner, 2026-11-16: "that shit should install when the user goes to use openvibe.computer or openvibe.link … why
would it be on there before they have their shit set up, their sandbox". A machine has nothing installed for anyone
but Link itself.

- **What a sandbox is.** An entry with `"sandbox": true` gives each job its person's own persistent sandbox,
  read-write at `/sandbox` (`OPENVIBE_SANDBOX`). What the job installs there (a coding agent, on its first use) and the
  sign-ins it keeps stay for that person's next job, and for nobody else's.
- **Whose sandbox a job gets:**
  - Another person's job names its sandbox with the id the dispatcher derives from the person and the machine
    (`"sandbox": "sbx_…"` in platform.job@1), so the machine keeps their things without learning who they are.
  - The machine owner's own job, which names none, uses the owner's (`owner`).
  - A relayed job, or another person's job without an id, gets none and keeps nothing.
- **Where they live.** Sandboxes are directories under `worker.sandboxes_dir`, by default `<state>-sandboxes` beside
  the Link's state directory, never in it. That directory can be passed through but not listed (0711). Each sandbox is
  0700, its person's jobs' user's.
- **What the job is allowed to write.** The bind is nosuid and nodev. It is the one writable path a job has besides
  its own `/tmp`, and the isolation check allows exactly that one.
- Linux only for now; on macOS and Windows a job keeps nothing between runs.

### Interactive jobs (`function.interactive`, `job_stdin`, Link v0.72.0)

An entry with `"interactive": true` keeps the job's stdin open after its args. The server's `job_stdin` frames
(`{ id, data, eof }`, at most 4096 bytes each) write to it while the job runs. An agent's own sign-in uses this: its
sign-in page shows a code, the person pastes it on the page, and the page sends it here. Input for a job that is not
running, or not interactive, is dropped.

## Refusals and exit reasons

Refused with `nack` (keyed by the job id; the first matching row wins, after the checks every Link does, in
[protocol.md](protocol.md#jobs)):

| `message`                             | `fault_code`               | when                                                    |
|---------------------------------------|----------------------------|---------------------------------------------------------|
| `class not available`                 | `unsupported`              | the worker is off (disabled, not Linux, probe failed), or no declared entry has the job's class (`function`, `code` or `linux`) |
| `job inputs not supported`            | `unsupported`              | the job carries `inputs` and `media` is off: this Link never runs a job with them silently dropped |
| `net policy not supported`            | `unsupported`              | the job names a `net` this host cannot enforce (`public` or `openvibe-only` while `egress` is `none`) |
| `the stop or local stop is latched` | `estopped` or `local_stop` | the stop latch is set                                   |
| `class not available`                 | `shutting_down`            | the Link is stopping                                    |
| `unknown artifact`                    | `unsupported`              | no declared entry of the job's class has that name and exact version |
| `worker busy`                         | `not_ready`                | `max_jobs` jobs are running                             |

Accepted jobs end with `job_exit.reason`:

| `reason`    | when                                                                                                      |
|-------------|-----------------------------------------------------------------------------------------------------------|
| `exited`    | the process ended by itself; `code` is its status (null if a signal the worker did not send ended it)      |
| `cancelled` | `job_cancel`; a job cancelled before it started never starts                                               |
| `ttl`       | `ttl_ms` (clamped) ran out, before or while it ran                                                         |
| `limit`     | `wall_ms`, `cpu_ms` (sampled, or `RLIMIT_CPU`'s SIGXCPU) or `mem_bytes` (sampled, or the cgroup's OOM kill) exceeded, stdout past `max_output_bytes`, or a result over 256 KiB (over `media.max_bytes` with `media` on) |
| `stopped`   | the stop or local stop latched, or the Link shut down                                                    |
| `failed`    | the job could not run isolated: sandbox, cgroup or namespaces not set up, spawn error, working directory not made, CPU limit not set; never run with less isolation. Also: an input not fetched or not matching its digest (nothing ran), or a large result not uploaded |

### Optional desk host measurements (disposable Linux fixture)

The real shared-browser and lent-desktop smoke tests can also record a small
baseline. On the existing delegated Ubuntu 24.04 fixture runner in
[Link CI](../.github/workflows/ci.yml), with the same sandbox, test binary,
Chrome and desktop dependencies, pass `OPENVIBE_DESK_HOST_BENCHMARK=1` into
the fixture process alongside its existing `OPENVIBE_DESK_SANDBOX_TESTS=require`.
Run the same named fixtures; do not run this on a live host or with a real
profile. They run with desk egress off and do not enroll or rent anything.

```sh
python3 plugins/computer/tests/test_shared_desks.py -v RealSharedDeskTest
python3 plugins/computer/tests/test_lent_desktops.py -v RealLentDesktopTest
```

Each fixture emits one `link.desk-host-benchmark@1` JSON line for one resident
desk and one for two resident desks, three rounds per line. Starts and first
screens are serial. The first screen starts a browser that is lazy; in the
two-desk rounds both sandboxes are then resident during the fixture reads or
input. The record splits start acknowledgment, first-screen request time, and
elapsed time from the start request to the first frame. It measures stop
through fixture command completion, checking process exit, sandbox-root cleanup
and release of the fixture desk slots. It reports every sample plus median and slowest, not a percentile or
a performance gate. Measurements start after dependencies are installed;
each desk gets a fresh sandbox, but the host's disk cache is not flushed.

Memory is cgroup-charged bytes (not browser RSS), CPU is cumulative microseconds
through the workload, and PID peak depends on kernel support. The batch memory
figure sums consecutive current readings while desks remain resident, not
per-desk peaks or an exact simultaneous host peak. Unavailable counters or
cleanup observations are `null`, never zero or inferred from configured caps.
Keep the Link commit, runner class, browser version and kernel version with the
numeric result. Use these as a fixture baseline only, not as a production
packing limit, vendor startup measurement, or statement about funding/payout.
