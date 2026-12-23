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

The tray shows a machine request with **Allow** and **Deny** actions. `openvibe-link approvals` lists it beside computer requests, and `openvibe-link approve <nonce>` or `deny <nonce>` uses the same local approval socket. Network settles an answer once, even if two signed-in surfaces present it at once.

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

`machine_use` accepts `task` for `agent`, `offer` for `send`, `screen` or `screen_stream` for `screen`, `desk` or `desk.stream` for `desk`, `exec`, `fs`, `input`, `browser` or `probe` for `computer`, and `run`, `status` or `cancel` for `worker`. Its `data` is the existing local feature's JSON value, except an `offer` wraps an `envelope`, `run` carries a platform job, and worker `status`/`cancel` take `{ "id": "job_…" }`. The target checks the specific scope before dispatch. Agent tasks are queued; they do not silently start an agent CLI.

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
