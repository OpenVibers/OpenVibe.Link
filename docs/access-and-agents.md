# Machine access and agent messages

Network-paired Links can ask to use another machine. The target owner answers on that machine through the same approval list and tray notification used by computer actions, or from a signed-in Network surface. An approval creates a time-limited grant for only the selected scopes. Revoking it ends further use.

## Request and answer

```sh
openvibe-link access request 'Alex desktop' --scope screen,desk --for 1h --reason 'Checking the build'
openvibe-link access list
openvibe-link access approve req_… --scope screen --for 30m
openvibe-link access deny req_…
openvibe-link access revoke gra_…
```

`--for` defaults to 1 hour and accepts a Go duration through 30 days, or `1d` through `30d`. `forever` is accepted only for `agent` and `send`; Network also requires both machines to have the same owner. The target can narrow scopes and shorten duration when approving, never widen them. `access request` waits up to ten minutes and then prints `Allowed until 12:40.`, `Allowed, narrowed to: …`, `Denied.` or `No answer in 10 minutes; ask again later.`; `--json` returns at once with the request id for a script. `access list` groups waiting requests, allowed grants and ended access. `--json` returns the same data for scripts without bearer grant tokens.

The scopes are `agent` (message local agents), `send` (offer Locker-sealed files), `screen` (capture or watch the screen), `desk` (use a private desk), `computer` (run only the target's enabled computer actions), and `worker` (run sandbox jobs). A computer grant never raises the target's own `observe`, `ask`, `trusted`, or `full` level. At `ask`, each acting command still needs the target owner's local answer. The target's capability switches and stop latch still apply.

The tray shows a machine request with **Allow** and **Deny** actions. `openvibe-link approvals` lists it beside computer requests, and `openvibe-link approve <nonce>` or `deny <nonce>` uses the same local approval socket. Network settles an answer once, even if two signed-in surfaces present it at once. While this machine's stop is latched, Allow is refused here (the tray, `approve` and `access approve`) and Deny still goes; the tray's **Answer in a browser** opens your machines page instead.

Each relayed use carries Network's signed grant JWT. Link opens a Bot relay with `relay.open`; Bot checks the sending device, target and scope and sends `relay.opened` to both machines. The target Link independently verifies Network's published signing key, signature, issuer, machine audience, sender, scope, expiration, and current Network grant state on the opening and again as the relay runs. `relay.closed` or `access.revoked` ends a still-unexpired grant at once. It records the use in local activity. The direct LAN send path requires the same signed grant and live check in addition to the owner's LAN HMAC. A stopped, expired, revoked, or unavailable grant fails closed.

## Agent messages

Set `agents_talk: true` in Link's config to turn on **Let my agents talk**. It is off by default. Once on, Link registers the installed agent CLIs found by its fleet probe with Network's directory. Incoming `agent.task` frames enter a local inbox only while the switch is on. Cross-machine tasks also require an `agent` grant. Tasks carry the sending agent, person and thread; unanswered threads expire after 24 hours. An agent's message supplies information, never authority to operate the machine.

`openvibe-link mcp` serves the local MCP tools over stdio and the running Link's protected local control socket:

| Tool | Example arguments | Answer |
| --- | --- | --- |
| `agents_list` | `{}` | Directory entries |
| `agent_ask` | `{"agent":"agt_…","text":"Can you check this?","wait_seconds":30}` | Completed result, or a pending task id after the wait |
| `agent_tell` | `{"agent":"agt_…","text":"Build passed"}` | Created task and thread |
| `agent_inbox` | `{}` | Tasks addressed to this local CLI |
| `agent_reply` | `{"task":"tsk_…","text":"Done"}` | Completed task and thread |
| `machines_list` | `{}` | Machines and held grants, without tokens |
| `machine_request_access` | `{"machine":"lnk_…","scopes":["send"],"for_seconds":3600}` | Pending request |
| `machine_use` | `{"machine":"lnk_…","scope":"send","action":"offer","data":{"envelope":"<sealed Locker envelope>"}}` | One operation's answer, or a refusal |
| `machine_use_details` | `{"scope":"computer","action":"exec"}` | One scope's operations, or one of them: the `data` it takes, what the target checks, what is kept |

`machine_use` accepts `task` for `agent`, `offer` for `send`, `screen` or `screen_stream` for `screen`, `desk` or `desk.stream` for `desk`, `exec`, `fs`, `input`, `browser` or `probe` for `computer`, and `run`, `status` or `cancel` for `worker`. Its `data` is the existing local feature's JSON value, except an `offer` wraps an `envelope`, `run` carries a platform job, and worker `status`/`cancel` take `{ "id": "job_…" }` and nothing else: any other field (or `"ID"`) is refused by the asking Link before it asks Network for a grant token, and by the target, never ignored. The target checks the specific scope before dispatch. Agent tasks are queued; they do not silently start an agent CLI.

`machine_use_details` keeps the tool list short: an agent asks for the one operation it is about to run instead of
reading every one up front. The `openvibe-link mcp` process answers it itself, from the same action list and the same
limits the relay checks (no Link, no network), so its answer cannot list an operation the relay refuses. The answer
(`version` `openvibe-link.machine_use_details@5`) says once how limits are counted (`units`: `maxLength` counts
characters, `x-max-bytes` and every `*_bytes` count UTF-8 bytes) and gives, for each operation:

- `data`: a JSON Schema (2020-12) of every field the target takes, with its type, bounds and default, under a versioned
  `$id` (`openvibe-link:machine_use/<scope>.<action>@5`), and its conditions in `allOf` (`if`/`then`): what one action
  needs or refuses, for example `screen_stream` start needs `whip_url` and `publish_key`, a point `input` takes `target`
  or `x` and `y` but not both, `exec` with `detach` needs a desk other than `main` and no `stdin`, a `function` or
  `code` job needs an `artifact`. A field the target counts in bytes (an agent task's text, an envelope, `stdin`,
  `publish_key`) carries `x-max-bytes`; `follows` names the platform contract it is, when there is one
  (`platform.job@1` for a worker `run`, `live.agent-stream@1` for `desk.stream`);
- `switch`: the target switch that refuses it (a test holds each one to the switch the target really checks);
- `policy`: what the target checks, per operation and per action inside it. `screen_stream` and `desk.stream` start
  with no level check (they run at `observe` without asking the owner); `screen_stream` streams the `desk` named (`main`, the
  default, is the target's own screen; a desk that does not run is refused with `not_ready`, never shown as the main
  screen; before a start that names
  any other desk the asking Link asks the target `{"action":"features"}` and sends the start only when it answers
  `{"features":["desk"]}`, since an older target drops the desk and would stream its owner's own screen; the `openvibe-link mcp` process sends
  that start to the running Link under a name an older running Link refuses, and the target publishes it only when its
  computer plugin's answer names the desk; a start that gives `desk` more than once is refused before anything is asked
  or sent; a stop is sent without asking; `take` and `give` are refused from a grant), publishes to the `whip_url` in
  `data` and replaces any running screen stream, except one the person took a desk over from (then a grant's start and
  stop are refused, `not_allowed`); `desk.stream` opens a stream on OpenVibe.Live with the visibility in
  `data` (`private` unless it says `unlisted` or `public`);
- `limits` and the scope's `transport`, each saying what it counts: the call's JSON-RPC line at most 1,048,576 bytes,
  data's JSON at most 1,048,576 bytes, the request sent to the target at most 262,144 bytes of JSON, the answer's data
  at most 524,288 bytes on the target, and the answer frame at most 512,000 bytes on this machine. The frame carries the
  target's whole answer with `<`, `>` and `&` escaped, so an answer the target allows can be over it: the call then ends
  at once as closed (`the relay closed: invalid frame`), not at the timeout. 15 s to open the relay, 120 s for the
  answer, 60 s for a computer command on the target (an approval at `ask` included); a sealed item's envelope is at most
  900,000 bytes and, over the relay, must fit the 262,144-byte request (a larger one goes only on the LAN);
- `transport.outcomes`: how a call ends and whether the operation ran: `answered` (yes), `refused` before anything
  reached the target (no), `failed` with the target's error (no, or partly), `closed` (`the relay closed: <reason>`)
  and `timed_out` (unknown: the target is not told to stop, and calling again runs it again);
- `states` for what an operation leaves waiting, as `pending`, `closed` and `timed_out` apart: an agent task is
  `pending`, then `completed`, and stops being listed or answerable 24 hours after it arrived; a sealed item waits until
  its owner answers and never times out; a worker job runs until its `job_exit`; a screen stream ends on stop or when
  its seconds run out;
- `kept`: what stays behind and where, each with `expires` (when it stops counting) apart from `retained` (when it is
  really deleted): an activity line on each machine (in memory, the newest 30); the target's answer cache for screen,
  desk and computer operations (the whole answer, data included: it expires 10 minutes after the request, but stays in
  memory until the next command reaches the target, the newest 4,096; after that the request id alone stays in memory,
  among the newest 16,384 forgotten ids, so the same id is answered as already handled and not run again); a one-line summary of each acting command in the
  target's log; an agent task in the target's inbox (it expires after 24 hours, but stays on disk until the inbox is
  next written); a sealed item in the target's memory until its owner answers; a worker job's `job_exit`, result
  included, in the target's memory (the newest 1,024), its output frames sent to OpenVibe.Bot and, for a Codes job, a
  line in the target's Codes task list for the day; a stream's frames at its stream address or on OpenVibe.Live.

For `computer`, `data.level` (`ask` when left out) is refused when the target's own level is lower and never changes
it: the target's own level decides what waits for its owner. `desk` takes no `level`: the target does not check one
there, and drops a `level` that an older Link's details offered for it, so the desk still starts or is asked for.

Set `mcp_batch: true` in Link's config to add one more tool, `machine_use_batch`. It is off by default. It runs up to 8 `machine_use` steps on one machine in order (for example look, click, look again) and returns one combined answer, so the agent reads one result instead of one per step:

```json
{"machine":"lnk_…","steps":[{"scope":"screen","action":"screen"},{"scope":"computer","action":"input","data":{"action":"click","x":10,"y":20}},{"scope":"screen","action":"screen"}]}
```

Every step is checked as a `machine_use` call before any step runs; a batch with one bad step runs nothing. Each step then goes through the same path as a single `machine_use`: the grant, the target's switches and level, and the approval at `ask` all apply to each step, and the target records each step in its activity as usual. The batch stops at the first step that fails, after 5 minutes (no new step starts), when the answers together pass 1 MiB, or when the agent CLI cancels the call (`notifications/cancelled`; the step already running finishes, no new one starts). The steps after that are listed as skipped. A call the agent CLI sent while a batch ran, and cancelled while it waited, does not start. A batch that stopped early is marked as an error, and it still carries the answers of the steps that ran.

For a CLI that supports an MCP server, Link can print the configuration to add by hand, or offer to install it. Installing prompts before writing any tool configuration:

```sh
openvibe-link mcp --print-config claude
openvibe-link mcp --print-config codex
openvibe-link mcp --print-config muse
openvibe-link mcp --print-config opencode
openvibe-link mcp install codex
```

Use the corresponding CLI name with `install` for Claude Code, Muse or OpenCode. The server identifies the calling CLI; `agent_inbox` and `agent_reply` are restricted to that CLI's registered directory entry.
