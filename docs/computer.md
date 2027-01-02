# The computer plugin: your machine for your agents

The `computer` plugin gives the machine's terminal, files and screen to its owner's agents (OpenVibe.Actor, plan
T14/T17), through OpenVibe.Bot and the Link's one outbound link. It is **off** unless you turn it on, it runs as your
own account (never root: the one exception is a shared desk host for other people, where the Link runs as root and
every desk sits in its own sandbox, see "Desk hosts for other people"), and **you set what it may do on the machine
itself**: nothing in the cloud can raise that level.

## Turn it on

On Linux, from your own account (the installer uses sudo itself):

```sh
curl -fsSL https://openvibe.link/install | sh -s -- --network <URL> --pairing pair_… --code ABCD-1234 --computer ask
```

`--computer LEVEL` runs the Link's service as **your** account (never root, never the `openvibe-link` system account)
and adds the plugin with your home folder as its only folder. It cannot share a machine with `--worker` yet (the job
worker's service runs as root).

By hand, or on another system, add it to `plugins` in the Link's `config.json` and run the Link as your own account
(`openvibe-link run` in your session, or `openvibe-link install --user <you>`):

```json
{"name": "computer", "config": {"level": "ask", "roots": ["/home/you/projects"]}}
```

## Control levels

| level     | screen, list, stat, read (inside the folders) | run programs, write files (inside the folders), mouse and keyboard | outside the folders |
|-----------|----------------------------------------------|--------------------------------------------------------------------|---------------------|
| `observe` | yes                                          | no (`nack not_allowed`)                                            | no                  |
| `ask`     | yes                                          | after you approve each one on the machine                          | no                  |
| `trusted` | yes                                          | yes                                                                | no                  |
| `full`    | yes                                          | yes                                                                | yes                 |

`observe` is the default. Folders are `roots` (default: the home folder of the account running the Link); a path is
checked after symlinks are resolved, so a link out of a folder is outside it.

**The folders limit the plugin's own actions**: its reads, its writes, its screen and its browser. They do **not**
limit a program. At `trusted` a program runs without asking, and at `ask` one runs when you approve it; either way it
runs as your account, with everything that account can reach, not only the folders. An approved program can read and
write anywhere your account can.

**How a folder is kept.** On Linux the plugin opens every folder once and resolves each name under that handle
(`openat2` with `RESOLVE_BENEATH`, or one component at a time where the kernel is older), so a name that is swapped
for a link after it was checked cannot move the work outside the folder. A link out of the folder is refused, and so is
a file with more than one name (a hard link to a file outside the folder), below `full`. On macOS and Windows the
plugin compares path names only: there a name that changes under it is still a name.

**Approvals** (level `ask`): a request waits on the machine until you answer it, for at most `approval_timeout_s`
(default 120 s) and never longer than the request's own deadline (copilot proposals wait the same way at every level
that acts: see "Copilot" below):

```sh
openvibe-link approvals          # what waits: id, kind, what it would do
openvibe-link approve <ID>       # let it run
openvibe-link deny <ID>          # refuse it
```

A request shows what it would do in full: every argument of a program, the program it resolves to, the folder, and
whether stdin is given with its size and digest; a write's path, mode, size and content digest; the whole text to type,
or its length and digest. Control, ANSI and bidi characters are escaped. A notification or dialog that cannot show all
of it offers no **Approve** button: answer that request from `openvibe-link approvals`.

A **shell line** (any `powershell`/`pwsh`, `cmd` or `sh`/`bash`/`zsh`/`dash`/`ksh`/`fish` argv: `-Command`, `cmd /c`,
`bash -lc`, `sh -c '…' _ <argument>`) is marked as one and shown exactly, only where you read and answer it: the tray's
menu and `openvibe-link approvals`. Every argument is shown, one quoted value each, in printable ASCII only: backslashes
are doubled so a newline (`\n`) never reads like a backslash and an n (`\\n`), and every other character is shown by its
code (a no-break space as `\xa0`, a Cyrillic а as `\u0430`), so a lookalike never reads like a space or a letter; an
`-EncodedCommand` (however it is spelled) is shown decoded in place of its base64, and stdin given to a shell is shown
in full; an encoded argument list (`-EncodedArguments`, before or after the command) is refused at `ask`. PowerShell's
own switches are read as its host reads them, up to the script: in `pwsh ./report.ps1 -e draft` the `-e draft` is the
script's and is shown as written, never decoded. Where that reading is not certain (a switch the host may not know
before an encoded command, or `powershell`, which may be Windows PowerShell or pwsh, read differently by the two) the
request is refused at `ask`. In the tray's menu each line of the request
sits between two `│` marks, so a space where a line is cut stays visible, and underscores (Linux) and ampersands
(Windows) show as themselves. Desktop notifications and the Link window's activity and running list say only that a
shell line waits, with no **Approve** button. A shell line too long to show whole (over 400 characters, or stdin over
200) is refused at `ask`, never approved from a cut view; at `trusted` and `full`, which never ask, the display limit
does not apply.

**What an approval does not limit.** Approving a program lets it run as your account, with everything that account can
reach: the folders are the plugin's own limit, not a sandbox around the program. Read what it would do before you
approve it.

**The tray** (Linux and Windows): `openvibe-link tray` puts the Link in your notification area. The installer's
`--computer` starts it when you sign in (`openvibe-link tray --autostart on|off` does it by hand). It runs in your
desktop session, not in the service, and talks to the Link over the same local socket as the commands above:

- the icon is blue when all is well, amber while a request waits, red while a stop is latched, grey when the Link does
  not answer;
- the menu lists what waits (kind and what it would do); each request opens to its whole text, line by line, above
  **Approve** and **Deny** (one too long for the menu offers only **Deny**: read it with `openvibe-link approvals`),
  then **Stop everything** (the kill switch), **Resume** and your machines page on openvibe.bot;
- a new request raises a notification with **Approve** and **Deny** buttons (Linux, any desktop with
  org.freedesktop.Notifications; without buttons it names the command to answer with). One longer than 300 characters,
  or a shell line, shows no detail and only **Deny**: read and answer it in the menu or with `openvibe-link approvals`.
- while a stop is latched, **Approve** (and **Allow**, **Accept**) is greyed out and says "(after Resume)": only
  **Deny** answers. A notification already up when the stop latches is raised again without **Approve**, and gets it
  back at **Resume**. A machine's access request also gets **Answer in a
  browser** while stopped or offline: it opens your machines page on the Bot this Link is paired with, never an address
  the request carried. Link's window shows the same: "Stopped: you can only deny it until you resume".

**On macOS** there is no menu: `openvibe-link tray` asks with a dialog for each machine's access request while it runs
(no `--autostart` yet). **Deny** is the default button; while a stop is latched there is no **Allow**, and while stopped
or offline there is **Answer in a browser**, the same machines page. A stop pressed while a dialog is up replaces it
with one without **Allow**. The computer plugin keeps its own dialog for its requests (below).

KDE, XFCE, Cinnamon and MATE show tray icons; GNOME needs the AppIndicator extension, and its notifications still ask.
While the tray runs, the plugin's own prompts below stay quiet.

**Without the tray**, when the Link runs in your graphical session, the plugin asks itself (config `notify: false` turns
it off): on Linux a notification with Approve and Deny buttons (`notify-send` from libnotify 0.7.10 on; older ones show
the command to answer with); on macOS a dialog with **Deny** as its default button, which gives up when the request
expires. A prompt goes away once the request is answered anywhere else, expires or is stopped.

**An approval is not taken while the agent drives the mouse or keyboard**, nor for 2 seconds after: an approved click
must not be able to press another request's Approve button. `openvibe-link approve` then answers "answer again in a
moment", and the tray and the plugin ask again. Deny always goes through.

At most 8 requests wait at once. The panel on openvibe.bot sees `approval` and `approval_done` events, so it can say
that a request is waiting on the machine.

**Kill switch:** `openvibe-link stop` (and an owner's stop) drops the plugin to `observe`: what runs is killed, what
waits is denied, the agent's browser is closed, and the core also refuses `exec`, file writes, `input` and the browser's
acting actions until `openvibe-link resume`. The stop also holds every answer on this machine: `approve`, `edit`, the
tray's Approve and `openvibe-link access approve` are refused (nothing reaches Network) and `deny` still goes, across a
restart until the local resume, like the phone's **Stop agents on this phone**. `halt` kills what runs. An stop on
this computer always needs that local resume: the owner's remote clear (`estop` `latched:false`, or a config without `estop_latched`) releases the robot's remote
latch, never this computer.

**When the controller changes:** a `halt` (the turn ended: a release, a handoff, a timeout, an unbind) or the link to Bot
dropping or restarting also kills what runs and denies what waits. A request it caught waiting for approval, or approved
but not yet started, is answered `nack expired` ("its controller changed before it ran (halt): it never ran"). It never
runs for the next controller, and it is not reported as a stop on the machine. When a stop on the machine came after the
request was authorized, the answer stays `nack local_stop`.

## What it does

| kind     | value                                                                                         | answer (`ack.data`) |
|----------|-----------------------------------------------------------------------------------------------|---------------------|
| `exec`   | `argv` (a program and its arguments, 1 to 64 non-empty strings of at most 4096 characters: never a shell line), `cwd` (an absolute folder as written: no `~`, no relative name), `timeout_s` (a whole number, 1 to 600), `stdin` (at most 64 KB: 65,536 bytes once encoded as UTF-8), `desk` (`main`, `private` or `desk-<name>`), `detach` (true or false) (Link v0.26.0: see "Programs on a desk"). These are `bot.command@1`'s fields, checked as OpenVibe.Bot checks them, each one before an approval is asked; a wrong one, a null, or any other field (`timeout` too) is refused with `bad_value`, never ignored. Link refuses beyond the contract only what no program can take: a NUL byte or a lone surrogate (a JSON `\ud800`, not UTF-8 text) in `argv` or `cwd`, a `cwd` not absolute as written, and `stdin` over 65,536 bytes (the contract counts characters, so accented text or emoji reaches the limit sooner) | `exit_code`, `stdout`, `stderr` (each cut at `max_output_bytes`), `truncated`, `timed_out`, `duration_ms`; detached: `started`, `pid`, `desk` |
| `fs`     | `op` `list` / `stat` / `read` (`offset`, `length`) / `write` (`content_b64`, `mode` `create`, `overwrite` or `append`) / `mkdir`, and an absolute `path`; `send` (`path`, `to`: see "Sending a file to your other machine") | `entries` (≤ 1000), the stat, `content_b64` (≤ `max_read_bytes`), `written`, `created`; `send`: `item`, `to`, `name`, `bytes` |
| `probe`  | `target`: `http(s)://…` (one GET, no redirect followed) or `tcp://host:port`; `timeout_s` | `status`, `content_type`, `etag`, `last_modified`, `body` (≤ 64 KB), `ms`; or `open`, `ms` |
| `screen` | `max_width` (default 1280)                                                                    | `format` (`jpeg` with Pillow, else `png` ≤ 300 KB), `width`, `height`, `content_b64`; on a desk also `frame` (`seq`, `changed`, `blank`) |
| `input`  | `action`: `move`, `click`, `double_click`, `right_click` (`x`, `y`), `scroll` (`dy` clicks, ±20), `type` (`text`, ≤ 2000), `key` (`keys`: one key or chord, `ctrl+s`, `Return`); `width`, `height`: the picture `x`, `y` are measured in; `seq` (on a desk): the picture's own `frame.seq`, see "What a desk's picture shows"; `copilot`: propose it first (see "Copilot") | `done`, `action`, and the real `x`, `y` it used |
| `browser` | `action`: `open` (`url`, http or https), `click` (`selector`, or the `text` a button or link shows), `fill` (`selector`, `text` ≤ 2000), `press` (`key`: Enter, Tab, Escape, Backspace, Delete, arrows, PageUp, PageDown, Home, End, Space), `back`, `read`, `screenshot` (`max_width`), `close`; optional `tab` (run only on that tab) | a page: `url`, `title`, `text` (visible text, capped at 20,000 serialized bytes), `truncated`, `links` (up to 60); `screenshot`: `format`, `width`, `height`, `content_b64`; `fill`: `done`, `chars`; each names its `tab` and `front` |

`probe`, `fs`, `input`, `screen` and `browser` take only the fields they read: those in the table, `desk` on `screen`,
`input` and `browser`, plus `find` (`screen`), `target`, `receipt`, `copilot` and `seq` (`input`), and `receipt`, `copilot`,
`page_check`'s, a routine's (`routine`, `inputs`, `resume`, `confirm`), a guide's (`why`, `expect`), the saved sign-ins'
and the blind fill's fields (`browser`). Any other field, a misspelled one too, is refused with
`bad_value` naming it, before the owner is asked or anything runs; it is never ignored.
A computer action used from another machine (`machine_use`, scope `computer`) may still carry `level` in its data: the
sending Link moves it beside the data, where the target checks it against its own level, and never passes it to the
plugin.

A program runs in its own process group with the Link account's rights, at most 2 at a time, and is killed at
`timeout_s` (the owner's `timeout_s` is the cap). A write with `overwrite` replaces the file atomically. Screens come
from `screencapture` (macOS), `grim` (Wayland) or `import`, `scrot` or `gnome-screenshot` (X11), so the Link must run in
your graphical session for `screen`; without one the plugin simply does not offer it.

`screen_stream`, `desk` and `desk.stream` take only the fields they read. The core checks `screen_stream` (`action`,
`whip_url`, `publish_key`, `seconds`, `fps`, `desk`) and `desk.stream` (`action`, `title`, `task`, `visibility`,
`allow_sites`, `desk`, `up`, `reason`) as the caller sent them, before it rebuilds them for the plugin; the plugin
checks `desk` (`action`, `desk`, `kind`, `width`, `height`, `profile`) and again what the core passes on. Any other
field, a misspelled one too, is refused with `bad_value` naming it, before Live or the owner is asked or anything
starts. A `screen_stream` with `app` (one app's live screen) is refused with `unsupported` by the core and the plugin
alike: it is not here yet, and the whole screen is never streamed in its place. A `screen_stream` start's `desk` reaches the plugin: a desk's live screen shows that desk (refused while it
does not run), never the person's own screen; `{"action":"features"}` answers `{"features":["desk"]}` so a caller
can tell this from an older Link, which drops the desk (machine_use asks before every relayed start that names a
desk, and refuses it without that answer; a stop is never held back for the question). The `openvibe-link mcp`
process sends such a start to the running Link as `machine_use_desk`, a name a running Link from before this refuses,
so a Link updated on disk but not yet restarted never relays it unasked. A start that gives `desk` more than once (`"desk":"private","desk":null`, or the key in two letter cases) is
refused by the `mcp` process, by the asking Link and by the target before anything is asked or sent: decoders disagree
on which one counts, and an older target would stream the person's own screen. The target publishes a desk's stream only
when the computer plugin's answer names that desk: an older plugin installed on its own drops the desk and captures
the person's own screen, so its start is refused with `unsupported` and the plugin told to stop. Only the newest
`screen_stream` start or stop that took effect counts: a start whose answer is read after a newer start or stop
took effect (starts that overlap, a private desk and then the person's own screen) is refused with `expired`
(with `local_stop` or `estopped` when a stop latched while its answer was awaited),
nothing of it is published, and the plugin is told to stop that capture by its `sid`, never the newer one. The
person's own start or stop takes effect as it is handed on; a start or stop from another machine's grant only once the
plugin agreed: refused (a desk is held from the live screen), it supersedes nothing, so the person's start is still
published and the capture they hold a desk from is never ended. The core marks a grant's start and stop for the
plugin with `"by": "machine"`, and the stop that ends a superseded capture too when it or what superseded it was a
grant's; a caller's own `by` is an unknown field and refused by the core's check, so only the core can set it. The
computer plugin answers a start with `"sid_scoped": true`: each frame names the capture it belongs to (`sid`) and
feeds only the stream whose start's answer named it, and a stop with a `sid` ends only that capture. A plugin from
before this (the core updated on its own) says no `sid_scoped`: its untagged frames feed the stream its start
published (a desk's too), and it is never sent a stop by `sid`, which it would read as "stop whatever runs": a capture
a newer start was handed on after is left to that start. The `desk` action, relayed, still has the `level` that machine_use_details@4
offered taken out; `desk.stream` never took one, and a `level` in it is refused relayed as it is sent directly. Like every computer command, a `screen_stream` or `desk.stream` that
arrives after its `deadline_ms` is refused with `expired` before the plugin or OpenVibe.Live sees it; only a stop and a
`desk.stream` curtain raised (`up: true`), which end or hide a stream, still run late.

### Sending a file to your other machine

`{"op": "send", "path", "to"}` hands one file to another of your own machines through Link Send. It is off until you
set `"file_send": true` in Link's config on this computer. `to` is the machine's Link id (`lnk_…`), the only form
OpenVibe.Bot carries (`bot.command@1` 1.3.0); any other machine, this one, or a list that could not be read is refused
and nothing is sent. It acts, because the file leaves this computer: at `observe` it is refused, at `ask` you approve
each one (the request names the file, its size and sha256, and the machine it goes to), and the bytes sent are the bytes
you approved. Your folders apply and only whole files of at most `max_read_bytes` are sent. The machine list is read
again right before sending (the same machine, by its id), and the item is sealed for that machine's key, as the
window's Send does: it arrives in that machine's Send inbox (or Downloads, when it saves your own machines' items by
itself). A stop refuses it and a stop during the upload ends it. A machine using an access grant cannot send your files
on. The answer names the `item`, the machine it went `to`, the file's `name` and its `bytes`.

### The person always wins (Link automations step 2)

Input on the person's own screen (not a desk) waits until their keyboard and mouse have been still for
`person_quiet_ms` (default 1500; 0 turns it off) and gives up after `person_wait_s` (default 8) with `not_ready`
("the person is using the computer right now"), rather than fight them for the mouse. Link's own last input does not
count as theirs. X11 reads the XScreenSaver idle time, macOS the HID system's; a machine that cannot tell is guarded by
the approval and the tray as before. Desks and lent desktops are not gated (nobody types there).

### Taking over the agent's browser (plan item 22)

Link's window lists the agent's browser on this machine under Running now, with how many tabs it works in. **Take
over** makes those tabs the person's:

- every new `browser` step on this machine's own browser is refused with `not_ready` ("the person took over this
  browser"), `close` too, and the idle close waits, so the browser is never closed under them (its idle time counts
  again from the hand back);
- a step already running stops at its next message to the browser, so it cannot click or type again, and one waiting
  to replace the browser for another task's origins leaves it alone. When it had already sent something (a click, a
  key, a navigation) it answers `local_stop` "it may have acted", never "send it again": the agent reads the page
  after the hand back before it repeats anything;
- a step sent before the takeover or during it (waiting for its approval, or for the browser) is refused even after
  the hand back, a copilot proposal accepted with an edit too: the agent sends it again, against the page as the
  person left it;
- a `routine` (many effects under one command) holds before its next effect with `hold: "taken_over"` and still answers
  its receipt and resume token, without reading the tabs again; the resume is refused while the person has the
  browser, and after the hand back it runs from the step it held at (a step that may have happened is only looked at,
  as for every hold);
- a browser without a window (`browser_headless`, the default) opens again in one on this screen, so the person has
  the agent's tabs to use: the same profile (asked to quit first, so the sites' storage is on disk), its cookies (session
  ones too), the task's origins, and its pages in the same order, the last one in front. It waits for a step still
  running to reach its fence, and does nothing when the person gave the browser back meanwhile; a stop while it starts
  closes it. Where no window can open (no display) the same pages come back without one. After the hand back the agent
  goes on in that window; a browser with a window is the person's as it is;
- a step that changed how its tab draws (a page check's phone width, theme and touch) sets it back even when the
  takeover stopped it, and an open that staged saved storage still takes its script away: the person never gets a tab
  left drawn as a phone, nor a browser closed for it. A page check whose tab could not be set back says so.

**Give back** lets new steps run. Like an approval, it is refused while the agent drives the mouse or keyboard and for
two seconds after (`InputGuard`), so the agent's own click on the open window cannot take the person's tabs back; Take
over is never held off. The window sends the takeover to the plugin as the Node's own `takeover` message,
never as a command, so nothing from the network can take the browser over or give it back without the person's yes
on this machine (see From Actor below). The plugin's sensors carry only the tab count and who has it
(`computer_browser_tabs`, `computer_browser_held`). Desks are not affected: a person takes a desk over through its live
screen.

**From Actor.** Actor's Take over and Give it back send a `browser` command, `{"action": "take"}` or
`{"action": "give"}`. It is the same takeover as the window's, but the network cannot make it happen on its own:

- it always waits for the person's yes on this machine (the tray, the notification, Link's window or
  `openvibe-link approve`), at every level, `trusted` and `full` too; a no answers `not_allowed`, and a yes after the
  request's time is up answers `expired`;
- at the yes it is checked again: if the browser already has that owner the answer is `changed: false`, and a take
  whose browser closed while it waited is refused with `not_ready`;
- a request that would change nothing answers at once with `changed: false` and asks nothing; a take with no browser
  open is refused with `not_ready`; only one take or give waits at a time;
- it is refused at `observe`, from another machine's grant (`not_allowed`), for a desk and with `copilot`
  (`bad_value`), and while the stop is on.

The answer is `{held, tabs, changed}`: who has the browser now, how many tabs, and whether this request changed it.

### Copilot: the agent proposes each step, you accept, edit or skip it (Link automations step 2)

In copilot mode a mouse, keyboard or browser step does not run when the agent sends it: it waits on the machine as a
**proposal**, with where it will act outlined on the screen and what it will do said in plain words ("Click 'Save'",
"Type 'hello' into the focused field", "Press ctrl+s"). You **accept** it, **edit** its text, or **skip** it.

**Who turns it on: both.** Set `copilot: true` in the plugin's config and every step is a proposal. Without it, a
command can ask for one: `"copilot": true` on an `input`, or on the browser's `open`, `page_check`, `click`, `fill`,
`press` and `back`. A command cannot turn your `copilot: true` off (`"copilot": false` changes nothing then).

**It never acts above your level.** A proposal is one more yes in front of a step, never one less:

| level     | a proposal                                                                  |
|-----------|-----------------------------------------------------------------------------|
| `observe` | refused like any acting command (`nack not_allowed`; `local_stop` while stopped) |
| `ask`     | your Accept is the step's approval                                          |
| `trusted`, `full` | the step waits for your Accept too                                  |

Everything the step would be checked for is checked before it is proposed (a bad key, an address on your own network
below `full`), and the edited step is checked again. Running programs and writing files keep following the level:
copilot covers the mouse, the keyboard and the browser's steps. A blind sign-in (`blind_fill`) and saved sign-ins
(`profile_*`) keep their own approval, and asking copilot for them is `bad_value`. A desk host for other people refuses
copilot: nobody is at that machine to accept a step.

**The outline.** Four thin amber bars around the place: a 36 px square around a point, or the box of the words a
`target` found. It is scaled to your real screen the way `input` scales `x` and `y`, so it is exactly where the click
will land. The bars are override-redirect X11 windows drawn through Xlib (ctypes, nothing to install): no window
manager frames or focuses them and the plugin never gives them focus; where the X server has the Shape extension
(every current one) their input region is empty, so a click on a bar falls through to what is under it. They sit just
outside the place, never on it, and they are on the plugin's own connection to the display, so they also vanish if the
plugin ends. They go away when you answer, when the proposal expires and on every stop, before anything runs. A
`target` is read from the screen once, for the proposal, and the accepted click lands where the outline was, not
wherever the screen says later. On a desk the outline is drawn on the desk's own display (the viewer shows it).

Where nothing can be drawn (no X11 display, macOS, a display that does not open, a browser desk's page, the browser's
`click` and `fill`, whose page is not outlined yet) the proposal is in words only, and both the `approval` event and the
answer say why: `"outline": "not drawn: no X11 display"`. A step with no place on the screen (typing, a key, a scroll
without a point, `open`, `press`, `back`) is in words only and carries no such note.

**Answering** uses the surfaces approvals already have: a notification's **Accept** and **Skip** buttons (Linux; on
macOS a dialog whose default button is Skip), the tray's **Accept** and **Skip**, and

```sh
openvibe-link approvals                   # a proposal shows as "proposed input" ("(text editable)" for typing)
openvibe-link approve <ID>                # accept it
openvibe-link deny <ID>                   # skip it
openvibe-link edit <ID> 'your own text'   # a typing step (input type, browser fill): type this instead
```

`edit` takes up to 2000 characters (quote it; put `--` before a text that starts with `-`) and only for a proposal
whose event says `editable: true`; for anything else it is refused and nothing runs. The edit reaches the plugin as
`{"op": "approval", "id", "approved": false, "edit": {"text"}}`, so a plugin runtime that does not know edits refuses
it rather than type the agent's text.

**What the agent is told:**

| the person | the answer |
|------------|------------|
| accepts    | the step's normal answer, exactly as without copilot |
| skips      | `ack` with `{"done": false, "skipped": true, "reason": "the person skipped this step"}`: not an error, the agent may go on |
| edits      | the edited step's normal answer, plus `"edited": true` |
| does not answer | as any approval: `nack not_allowed` "nobody answered on the machine in time", after `approval_timeout_s` (or the command's own deadline) |
| stops (kill switch, remote stop) | `nack local_stop` |
| the turn ends or the link drops (halt, link lost) | `nack expired`: it never ran |

Each of the first three also carries `"outline": "not drawn: …"` when the place could not be outlined.

**Unchanged:** the person always wins (after Accept the step still waits for you to be still on your own screen), an
answer is not taken while the agent drives the mouse or keyboard or for 2 seconds after (a skipped step drove nothing),
at most 8 requests and proposals wait at once, and the kill switch and a remote stop deny what waits and take the
outline down. The `approval` event carries `copilot: true` and `editable`, and `approval_done` carries
`reason: "skipped"` or `edited: true`.

### Text on the screen, clicks by words, receipts (Link automations step 1)

- **`screen` with `find`** (`{"kind": "screen", "find": "Save changes"}`): where that text is written on the screen,
  read with tesseract (`apt install tesseract-ocr`, `brew install tesseract`). The answer is the screenshot's `width`
  and `height` and `matches`, best first: `{text, x, y, w, h, cx, cy, score}` in that screenshot's pixels. Case and
  punctuation are ignored and a small misread is forgiven; light words on a dark theme or a coloured button are read
  too. Same level as `screen` (observe).
- **`input` with `target`** (`{"kind": "input", "action": "click", "target": "Save"}`): clicks the middle of the best
  match, read from the screen when the action runs (after any approval). No match: refused (`bad_value`), never a
  guessed pixel. For move, click, double_click and right_click, on this machine's screen and its desks.
- **`receipt: true`** on any input: after the action, `receipt` says whether the screen changed (`changed`), where
  (`box`, in a 960-wide picture's pixels) and a JPEG `crop` of that part. Nothing changed usually means the input
  missed. Needs Pillow.

### An app you have open (`attach_apps`, plan 129)

An agent can be let into one app you already have open (the `attach` placement), and nothing else on your screen.
You say yes for each app, on the machine: `attach_apps` lists them by their X11 class name (`xprop WM_CLASS` shows it:
the second name, like `firefox` or `code`; up to 10). The list is empty by default, so nothing can be attached, and
nothing in the cloud can add to it. It needs X11 with `xdotool`, `xprop`, `xwininfo` and ImageMagick's `import`; a
desk host for other people refuses the setting.

- **`{"kind": "screen", "apps": true}`** lists the apps you named, each `open` and `front` or not. It never names
  another app and never reads a window's title.
- **`{"kind": "screen", "app": "firefox"}`** is a picture of that app's window alone (`max_width` as for `screen`),
  with `app` and `watching` (`{"surface": "app"}`) for the Now card. It is taken only while that app is the front
  window and no other window lies over it (a window kept above others, a panel, a popup, or another of its own
  windows), because X11 puts whatever lies over a window in its picture: otherwise `not_ready` ("open but not in
  front", "another window lies over it", or "not open"). The front window, its app and what lies over it are read
  again after the picture; if any changed, or you took the app off the list meanwhile, nothing is sent. A lookup that
  fails (no display, a window manager that does not say which window is active, a window's app that cannot be read)
  is an error (`hardware`), never "not open" or "not in front", and after the picture nothing is sent.
- **`{"kind": "input", "app": "firefox", "action": …}`** is the mouse and keyboard inside that app's window and
  nowhere else on your screen. It is an acting command like any input: `observe` refuses it before the screen is looked
  at, `ask` waits for your approval of each step (the approval says what it would do and in which app: "click at 100,
  75 of a 200×150 picture of its window in firefox"), `trusted` and `full` act at once, and `allow_input: false` turns
  it off. Your yes is read again when the step runs: taking the app off `attach_apps` while it waited stops it.
  - **It stays inside the window.** A point is measured in the picture of that window (`screen` with `app`, so
    `width` and `height` are needed) and lands inside the window's own box, which is read again when the step runs: a
    window that moved takes the point with it. A point outside that picture is refused (`bad_value`) before you are
    asked, never clamped onto the window's edge and never read as a place on the screen; so is a point in a part of the
    window that hangs off the screen (`not_ready`), where X would hold the pointer at the screen's edge.
  - **Nothing else can take it.** The app's window must be the front one with nothing lying over it, or the step is
    `not_ready` ("open but not in front", "another window lies over it", "not open"), and it still waits for you to be
    still, as input on your own screen always does. A step with no point (typing, a key, a scroll without one) acts where
    the pointer is, so it needs the pointer inside the window too ("the mouse pointer is outside firefox's window").
    A lookup that fails is an error (`hardware`), never a click somewhere.
  - **No typing into a sign-in.** Typing and a key that types or pastes inside one app are keys on your own screen, so
    they get the same sign-in check as any there (see **No typing into a sign-in**): while the agent's browser shows a
    window on your screen and one of its pages has the focus in a sign-in field, they are refused (`not_allowed`)
    before any key goes.
  - **The answer** carries `app`, `window` (the box it stayed inside), the real `x`, `y` it used and `watching`.
  - **Not offered inside one app:** `target`, `receipt` (`unsupported`) and `seq` (`bad_value`): they would read
    the screen around the app, so they are refused before you are asked. Copilot holds such a step as a proposal in
    words (its window is not outlined), and you can still change the text of a typing step.
- **Not yet:** a live view or the browser inside one app. `browser` with `app` is refused as a field it does not take
  (`bad_value`), and `screen_stream` with `app` as `unsupported`, before anything is asked or runs, rather than run
  on the whole screen. The `machine_use` details (`openvibe-link mcp`) do not name `app` yet.
- The machine says what it allows in its capabilities: `attach: {apps, screen: true, input: true|false, stream: false,
  front_only: true}`, only when the list is not empty and the tools are there; `input` is true only where the machine
  allows the mouse and keyboard (`allow_input`, `xdotool`).

### Approved routines, replayed without a model (`browser` `routine`, plan item 310)

`{"kind": "browser", "action": "routine", "routine": {...}, "inputs": {"note": "..."}, "resume": "<token>", "confirm": []}`
replays a routine someone already taught and approved (Actor keeps them) on one tab: the tab it names (`tab`, a handle
from an earlier answer, as on every page action) or else the tab in front at its first look. Nothing in it opens an
address: the page must already be on the routine's one exact `https` origin, inside the task's `origins` if it has any.

- **The routine:** `name`, `version`, `origin`, `inputs` (the names it types) and up to 50 `steps`. A step is `id`,
  `do` (`click`, `fill` or `press` with `key`), `match`, `expect`, and if it wants them `input` (fill), `retries` (0 to
  2) and `confirm: true`. `match` is up to four candidates, each up to four CSS selectors that must all fit **one**
  element; the first candidate that fits exactly one is used. Nothing is healed or guessed: no fit, two fits, a
  disabled or covered element, or a link to another origin holds the routine where it is.
- **An approved revision never changes:** a revision is the sha256 of the routine's canonical JSON. The first time a
  revision runs on this machine the person at the machine approves it, at every level (the approval shows its
  revision, steps and input lengths); after that it runs at the level, except with the owner's `copilot: true`, where
  every run asks the person at the machine (a routine is many browser steps under one command). The same `name` and
  `version` with any other step is refused: a change is a new version. Approved revisions are kept while the Link
  runs; after a restart a routine asks again. What runs is the copy that was checked.
- **Checked before every effect:** right before each click, fill or key the Link looks again at its stop, the level
  (an approved run needs `ask`, one that ran at `trusted` or `full` needs that level still), the command's deadline,
  the page in front (still the routine's tab, of the same browser process) and its origin; the page script checks the
  origin again as it acts. Every look and every effect is addressed to that tab's own session, so a popup or a person's
  tab that came to the front gets nothing: the routine holds (`context`). Any of them holds the routine before anything
  is sent. An effect is not started with less than 5 s left of the deadline: the
  core stops waiting at the deadline, so the hold (`expired`) is answered while its receipt and `resume` still arrive.
  Every wait of a routine, the browser's own included (a page that loads slowly after a click, a page script a
  `confirm()` dialog blocks), ends 1 s before the deadline: the step then holds `uncertain` and is answered in time.
- **Confirmed, sent or uncertain:** `expect` is `{"text": ...}` the page shows or `{"url": ...}` it starts with, on the
  routine's origin; every click and press and the last step need one. A step whose `expect` shows is `verified`; a
  fill with no `expect` is `sent`. A step that acted but whose `expect` did not show, or whose browser failed while it
  acted, is **uncertain**: the routine holds with `hold: "uncertain"` and `uncertain` naming it. An effect is sent at
  most once: `retries` only look for the element again, and a resume at an uncertain step only looks for its
  `expect` (it goes on if it shows, holds again if not) and never sends it again.
- **Held, then resumed:** the answer is `state` `done` or `held` with `hold` (`confirm`, `uncertain`, `not_found`,
  `ambiguous`, `disabled`, `covered`, `outside_origin`, `left_origin`, `context`, `not_allowed`, `stopped`, `level`,
  `expired`, `lost`, `taken_over`), the step `at`, the `checkpoint` (steps before it are verified or sent) and `resume`.
  The checkpoint is the Link's: only `resume`, a token this Link issued for that revision, those inputs and that desk,
  resumes it, once, within an hour (`from` is refused).
- **No typing into a sign-in:** a routine's `fill` and a `press` that types (`Space`) get the sign-in check below
  (plan 315): a fill's element before it is focused and cleared, the focus again right before the words or the key go.
  A sign-in field, or one the check cannot see, holds the routine (`not_allowed`) with nothing typed.
- **Confirmation is the person's:** a command whose `confirm` names a step asks the person at the machine first, at
  every level (`ask`, `trusted` and `full`); observe refuses routines.
- **Masked receipt:** `steps` lists each done step's `id`, `do`, `tries`, `outcome` (`verified` or `sent`), the
  candidate used and, for a fill, only `chars`. No input value or page text is in the answer, the approval or the log.
  A stop does not swallow the receipt: whoever sent the routine learns which step may have happened. Like every page
  answer it names `tab` (the tab it ran on, with its `focus`) and `front` (the tab in front when it answered).

### The live screen (`screen_stream`, Link v0.12.0)

You can watch your machine's screen live on openvibe.bot (**Your machines** → **Show screen**), for 30 seconds to
30 minutes at a time:

- **Only you see it.** Bot gives your machine's start command the WHIP address and key of its own private
  OpenRestream stream (no recording, never on Live). No operator or agent supplies them, and agents cannot start it.
- **How it works.** The plugin captures a JPEG frame with the same tools as `screen`, 1 to 5 times a second (2 by
  default), at most 1600 px wide when Pillow is installed. The core encodes the frames (ffmpeg, else its built-in
  encoder) and publishes them on a WebRTC session of their own, separate from a robot's camera.
- **Through ov-desk (v0.75).** On an X11 session where `ov-desk` is installed (Linux; `OPENVIBE_SCREEN_NATIVE=0` turns
  it off), the plugin still applies your level and says the screen is live, but the core runs `ov-desk stream` instead.
  It reads the screen through MIT-SHM and encodes H.264 itself with OpenH264's screen-content mode, at 15 a second,
  at most 1600 px wide, about 2.5 Mbit/s with a keyframe every 2 seconds, and one at once when a viewer asks for it
  (a PLI or a new viewer: the core's RequestKeyframe signals ov-desk, SIGUSR1). No screenshot tool, Pillow or ffmpeg is needed.
  On one workstation (1280×800) a frame cost about 16 ms of CPU, against about 70 ms for the old path's forked `import`
  (51.6 ms) and its ffmpeg encoding, and a frame arrives every 66 ms instead of every 500. Wayland and other systems
  keep the frames path.
- **Published by ov-desk itself (v0.77).** Where ov-desk is v0.77 or newer, it also publishes the stream over WHIP
  (`ov-desk publish`, WebRTC by str0m), so the frames never cross into the Go core. The core only starts it and reads
  how it goes. The key reaches ov-desk in its environment, never in its arguments. A viewer's PLI or FIR makes the next
  frame a keyframe directly. When ov-desk finds no UDP path to the server, or is older than v0.77, the core falls back
  to the pipe and its own publisher, which can relay through TURN. `OPENVIBE_SCREEN_PUBLISH=0` turns this off.
  The owner wants Rust wherever it gains at all, so both paths were raced on the same Xvfb screen and receiver: 30 s
  a run, 3 runs a case, the median, counting the CPU of every sending process:

  | Screen | Path | CPU | Memory | Frames received |
  |---|---|---|---|---|
  | Still (a clock) | pipe + Go (pion) | 8.49 s | 57.9 MB | 444 |
  | | ov-desk publish (rust-crypto) | 8.54 s | 43.3 MB | 449 |
  | | ov-desk publish (aws-lc) | 8.20 s | 43.2 MB | 449 |
  | Moving video, full screen | pipe + Go (pion) | 11.22 s | 62.3 MB | 443 |
  | | ov-desk publish (rust-crypto) | 10.23 s (−9%) | 44.7 MB (−28%) | 449 |
  | | ov-desk publish (aws-lc) | 10.73 s (−4%) | 44.7 MB | 448 |

  On a still screen, capture and encoding (the same Rust code on both paths) are nearly all the work, so CPU ties.
  When the screen moves, Rust's media path wins, and it always uses about a quarter less memory. The pure-Rust crypto
  backend won, and it is the build. The media path alone was raced on real recordings as well: splitting the frames,
  RTP and SRTP took 11–44% less CPU in Rust (webrtc-rs) than in Go (pion).
- **Encoding on the GPU (plan 306, off by default).** `"screen": {"encoder": "vaapi"}` in this machine's config.json
  makes the core start `ov-desk stream` and `ov-desk publish` with `-encoder vaapi`. ov-desk then encodes H.264 through
  VA-API (ffmpeg's h264_vaapi on `/dev/dri/renderD128`), and uses OpenH264 where VA-API cannot run. Only the local
  config turns it on; no network role or command can. The Link reads the setting when it starts, and an ov-desk
  without `-encoder` ignores it. `openvibe-link desk check` encodes one test frame on the GPU and says whether VA-API
  H.264 works on this machine, and which encoder the setting asks for.
- **Skipping still frames (plan 306, off by default).** `"screen": {"skip_still": true}` in this machine's config.json
  makes the core start `ov-desk stream` and `ov-desk publish` with `-skip-still`: ov-desk converts only the rows that
  changed and sends a still screen 5 times a second instead of 15. Only the local config turns it on; no network role
  or command does. An ov-desk without the flag ignores it.
- **Screenshots of the screen through ov-desk (v0.78).** On X11, where ov-desk v0.78 or newer is installed,
  `screen` asks `ov-desk shot` for the picture: it is read through MIT-SHM, shrunk and encoded as JPEG by libjpeg-turbo
  in one process. Before, a forked `import` (or `scrot`) wrote a PNG that the plugin opened, shrank and encoded again
  with Pillow. On a 1280×800 screen at 640 wide, over 3 rounds of 40, CPU went from 165–169 ms to 11 ms a picture
  (−93%) and the wait from 145 ms to 14 ms. The pictures are about a quarter larger (24 KB against 19), since
  Pillow's optimized Huffman tables are not used. An older ov-desk, Wayland or `OPENVIBE_SCREEN_SHOT=0` keep the tool.
- **One helper for many screenshots (off by default).** With `OPENVIBE_SCREEN_SHOTS_KEEP=1` in the Link's
  environment, the plugin keeps one `ov-desk shots` running and asks it for each picture over a pipe, so a find or an
  input's two receipt pictures no longer start a process and open the display each time. The helper belongs to the
  stop it was started after: a stop or the plugin's exit ends it at once, the plugin ends it after a minute with no
  picture (and it ends itself then, or when the plugin's pipe closes), and a picture asked for across a stop or past its
  command's deadline is dropped, with no fallback. Each picture is of the screen as it is now: the helper checks the
  screen's size before each one and opens the display again after a resolution change. One deadline (15 s, never past
  the command's) covers the whole picture; an answer that is not exactly the picture asked for ends the helper. An
  ov-desk without `shots`, a helper that ends or hangs, or a bad answer fall back to `ov-desk shot` once per picture
  while that deadline lasts.
- **You are told.** The desktop says when it starts ("Your screen is live on OpenVibe"), and `openvibe-link status`
  shows `Screen: live … until …` while it runs.
- **It ends** when its time is up, when you press Stop, when capturing fails five times in a row, when the computer
  plugin's process goes down (a stream of its frames: the capture died with it), and at once on `openvibe-link stop`
  or an stop. While a stop is latched, a new start is refused. A start superseded before its answer came is told to
  stop once no newer start the plugin said yes to replaced it, so a refused newer start never leaves it capturing.
- **Levels.** It runs at every level, like a screenshot. To never offer it, set `allow_screen_stream: false`.
- **Without Pillow** the capture tool must write JPEG itself: `screencapture`, `grim`, `import` and `scrot` do;
  `gnome-screenshot` does not.

**Mouse and keyboard** (`input`) is an acting command like running a program: refused at `observe`, approved one by one
at `ask` (the approval says exactly what it would do: "click at 640, 360 of a 1280×720 picture of the screen",
"type 12 characters: 'hello there'", "press ctrl+s"). Coordinates are in the space of the screen picture the agent last
saw (`width` × `height`), scaled to your real screen. It uses `xdotool` on an X11 session and `cliclick` on macOS
(`brew install cliclick`; no scrolling there); Wayland has no general input tool yet, so it is not offered there. Typed
text and keys are passed to the tool as arguments, never through a shell, and `keys` takes only letters, digits, `+`,
`-` and `_`. Each part of `keys` must name a key (a letter or digit, `Return`/`enter`, `Tab`, `Escape`, `BackSpace`,
`Delete`, arrows, `Home`, `End`, `page_up`, `F1`–`F24`, `space`, `minus`, `plus` and the like) after modifiers (`ctrl`,
`alt`/`option`, `shift`, `super`/`cmd`/`meta`/`win`); any other word, such as `Hello` or `12`, is refused before the
approval is asked, on X11 (xdotool would skip it or read it as a raw keycode), on macOS and on a browser desk's page. Text is `type`. On X11
the approval also shows what xdotool is given when it differs ("press cmd+enter (super+Return)").

**The browser** (`browser`) is a Chromium-family browser (Chromium, Chrome, Edge or Brave) the agent drives:
- **Its own profile.** It runs in a folder of its own (`browser_profile`, by default `browser` in the [data folder](#the-data-folder)), so the agent never sees the sessions of your own browser unless you point it at one. Sign it in to a site yourself (`browser_headless: false` shows its window) if you want the agent to work there as you.
- **No port.** The Link starts it on the first command with `--remote-debugging-pipe`: it speaks the DevTools protocol over two file descriptors, so nothing else on the machine can drive it.
- **Levels.** `read`, `screenshot` and `close` run at every level. `open`, `click`, `fill`, `press` and `back` are acting commands: refused at `observe`, approved one by one at `ask`. The approval says exactly what would happen: "open https://… in the browser", "type 5 characters into #q in the browser: 'hello'".
- **No typing into a sign-in** (plan 315). The agent never types a password or a one-time code. `fill`, an approved routine's `fill` or `press Space`, a browser desk's `type`, a key that types (`press Space`, `key a`) or pastes (`ctrl+v`, `shift+Insert`) are refused with `not_allowed` when the words would go into a password field, a field marked `current-password`, `new-password` or `one-time-code`, or a field named like one (an input, a `textarea` or an editable element: a `textarea` marked `one-time-code` is one). The check looks into open shadow roots and frames from the same site. A frame from another site, a frame still loading its page, or a closed component (also a closed shadow root in a `div`, a `span` or the body) can't be checked, so typing there is refused too, as is a check that fails. `fill` checks its field before focusing it, so a password you typed is not cleared, asks again in the same page step that focuses and clears it (a page that put a sign-in field there meanwhile is refused, nothing cleared), and checks the focus again just before typing. The field it checks is the one it picks (the first shown match); for a custom field (`<sl-input>`) that is every field in its open inside, and a custom field closed to scripts is refused. The words and keys then go to the page that was checked, even if another page comes to the front meanwhile. The check runs in an isolated world, so the page's own scripts can't answer it. Enter, Tab, Backspace and shortcuts still work. Sign in yourself, or with a blind fill (`blind_fill`) you approve in the Companion. A blind fill goes only into fields you could see: shown, enabled, not faded out (shadow parts included), on the screen once scrolled to, at least 8 px each way, not clipped away and mostly not under anything else, a cover a click passes through (`pointer-events: none`) or an opaque label included; a page with no such fields, or with no shown code field when the fill brings a code, answers `no_fields` and nothing is filled. This holds on a browser desk you took over from its live screen too (**Taking one over** under [Browser desks](#browser-desks-kind-browser-link-v0230)): Bot sends your live-screen keys and an agent's commands alike, so the Link cannot tell your keys from the agent's there. Typing with xdotool or cliclick (`type`, a key that types or pastes) on a whole desk, or on your own screen, is refused the same way while the agent's browser shows a window there (a whole desk's, or yours with `browser_headless: false`) and any of its pages, a tab opened from the keyboard too, has the focus in a sign-in field or where the check cannot see: the keys go to whichever page has the window's focus, which the browser's pipe cannot tell. Other programs on that screen are not checked.
- **Downloads.** Below level `full`, the browser is told to deny every download (a page, a click or a redirect cannot put a file anywhere on the machine). At `full` a desk downloads into its own folder, and only when that folder resolves inside `roots` (it is never used from outside them).
- **Your own network.** Below level `full`, `open` refuses an address on the machine's own network (private, loopback or link-local, checked for every address the name resolves to).
- **The egress guard** (Link v0.25.0). A page the agent opened could still reach your network with its own scripts: a
  `fetch`, an image, a WebSocket or a redirect to your router, a printer or another computer at home. So every
  connection every agent browser makes (on your screen and on every desk) goes through a small proxy the plugin runs on
  `127.0.0.1`.
  - **Checked.** Each address is resolved and checked. A name with any address that is not on the public internet is
    refused below level `full`.
  - **Connected to what was checked.** The connection goes to the exact address that was checked, so a name cannot
    pass the check with one address and connect to another.
  - **Nothing around it.** Loopback goes through the guard too, WebRTC sends no UDP around it, and QUIC is off.
  - `browser_egress: "open"` turns the guard off, for a machine whose agent must reach a local service.
- **Task origins.** A browser command may carry `origins`, a list of exact `http(s)://host[:port]` origins. When present,
  the browser gets a proxy of its own: navigation, page resources, HTTPS tunnels and WebSocket connections to other
  origins are refused, even if `browser_egress` is `open`. The list has at most 32 origins; an empty list permits no
  network address. Shared desk hosts currently refuse an origin-bounded browser command because their sandbox has
  different network plumbing. A task must send the same list on every command; omitting it is legacy unrestricted
  access on a new browser.
- **Page text boundary.** Page text and the lines reported by an action receipt carry a random nonce and the page's
  origin in their markers. The source text is capped before those markers; `truncated` says when content was cut.
  The complete page answer, including links and elements, is capped at 48 KiB of serialized JSON.
- **Elements and receipts** (Link v0.21.0, the Desks plan's step D3). `open` and `read` list the page's interactive
  elements, one compact line each: `e7 button "Sign in"`, `e8 textbox "Email" (email)`, `e9 checkbox "Remember me"
  checked`. That is at most 120 visible links, buttons, fields, boxes and menus, named by their label, text or
  placeholder. Each element keeps its ref (`data-ov-ref`) while it stays on the page, so `click` or `fill` with the
  selector `[data-ov-ref="e7"]` acts on exactly that element. An agent works from the page's own structure first and
  needs a screenshot only when that is not enough. A field shows what it holds (`value="…"`, its first 40
  characters), except a sign-in field (the check below): it is listed as `e9 textbox "Password" (sign-in)`, never with
  its value and never named by it, so a password or a code you left filled in stays yours.
- **The page check** (`page_check`, Link v0.79). `{ "action": "page_check", "url", "widths"?, "themes"?, "shots"? }`
  opens a page once and draws it at each width (390 and 1280 by default, one to three from 320 to 1920) in each theme
  (dark and light), with Chrome's own device emulation and `prefers-color-scheme`. The emulation is cleared afterwards,
  whatever happened.
  - **Measured, per view.** What sticks out sideways, judged against the width being checked (a phone zooms out to fit
    a page that sticks out, so its own width can be wider). Also targets under 44 px on a phone, text under 12 px,
    native controls showing (not one kept under OpenVibe's own with `data-ov-native`) and pictures without alt. Each
    comes as counts and a few examples.
  - **Pictured.** With `shots` (the default), a JPEG of each view: a phone at its width, a desktop at most 900 px wide.
  - **Levels.** It opens a page, so it is an acting command like `open`: refused at `observe`, approved at `ask`. The
    egress guard and task origins apply.
- **A guided takeover** (`guide`, plan item 24). When an agent hands its person one step on its browser, such as a
  photo to upload, `{ "action": "guide", "selector", "why", "expect"? }` outlines that one field on the page and shows
  `why` (one sentence, at most 160 characters) just above or below it.
  - **Only on a page already open.** A guide never starts a browser: with none open (none yet, closed, ended on its
    own), on this machine or on a desk, or only another task's (bound to other `origins`, or a desk's warm browser that
    has had no command yet), it answers `not_ready` ("open a URL first") and nothing is started, closed or drawn.
  - **Never covers it.** The ring sits just outside the field, the words stay on the screen (at 390 px as at 1280 px,
    beside a field taller than the screen too), and neither takes a click. A file field the page hides behind its own
    button is outlined at that button: its label, or the one visible element that holds it and no other field. A field
    the person cannot see (hidden, see-through, off the page or covered) is refused, not outlined somewhere else, and
    so is one they cannot use: turned off (disabled, in a disabled fieldset, inert or aria-disabled), the field or the
    label they would press, as a browser click or fill refuses it. Like a click, a field counts as reachable when the
    middle of any of its boxes is on top, so a label that wraps onto a second line is outlined, not called covered.
    The place is asked again at every frame and every check: when the page points that label at another field (or
    the button comes to hold another field too), the ring moves to a place that still leads to the outlined field,
    and with none the guide ends (`gone`), so the person is never sent to another slot. Every place it moves to is
    asked the same: a label that wraps the field but whose `for` names another one (or anything inside or around such
    a label) opens that other picker, so it is never the place, at the start or later. A place it moves to must also
    pass the start's click check: one another control covers (or one off the screen) is not taken, and the guide ends
    (`gone`) rather than ring a spot where a press opens something else. A field (or its label or
    button) the page turns off after the guide began ends it the same way, as one turned off at the start is refused:
    the ring goes at the next frame, no answer is painted on it, and the check says `gone` with the words "The page
    turned this field off" (a frame that ends the guide between the check and its words leaves that reason too, as it
    does for a field made a sign-in).
  - **Readable.** Amber with dark words while waiting, green when ready and red when something is wrong, each at least
    4.5:1; the ring has a dark edge so it shows on light and dark pages.
  - **The checks.** `expect` (`{ "image"?, "aspect"?: "1:1", "min_width"?, "min_height"? }`) is what the slot should
    hold; a shape within 2 % fits, the boundary included. `guide_check` answers `waiting`, `checking` (a picture is
    still being read, the person is still changing it, or the page is busy: ask again), `ready`, `wrong_crop` (with the picture's size),
    `not_image`, `unreadable` (an image file this browser cannot open, so it is never `ready`), `other_slot` (a file
    went into, or replaced one in, another file field while the outlined slot is empty or still holds what it held
    when the guide began, so an earlier picture there is never taken for the new one) or `gone` (the page changed). An answer is only shown for the
    file it was read from: when the person picks another file while one is read, the new one is read. The other file
    fields are read as they are when the answer is given (after the picture is read) and must still be so when it is
    shown, so a file put in another slot meanwhile is never painted over with `ready`. When a picture is asked for
    (any `expect` but `{"image": false}`), a field that shows none (text typed, a box ticked) stays `waiting`, never `ready`.
    The words stay only while the slot holds what they are about: once the person picks another file, clears the field,
    unticks the box or changes another file slot, the agent's own words come back (no colour) until the next check.
  - **Ending it.** `guide_end` takes the outline away. When the field leaves the page the outline goes with it and the
    check answers `gone`; a refused new `guide` leaves the earlier one as it was; closing the browser ends it, and
    `guide_check`/`guide_end` never start a browser. A task bound to other `origins` than the browser's is not given its
    guide: its `guide_check` answers `gone` and its `guide_end` `was_shown: false`, nothing read or ended.
  - **Its tab.** A `guide` is drawn on the tab its command is bound to (the `tab` it names, else the agent's tab in
    front). `guide_check` and `guide_end` read that tab's own page, even when a popup came forward meanwhile, and their
    answer's `tab` names it; one that names another tab is refused with `not_ready` and leaves the guide as it was.
  - **What it reads.** Only facts: whether a file is there, whether it is a picture, and its pixel size. Never a file
    name, the file's contents or a typed value. It runs in its own isolated world, so the page's scripts can neither
    read the agent's words nor change what the check reports.
  - **What it refuses.** Password and one-time-code fields, also named by their label or by what holds them (their
    form, a shadow root, closed ones too, or a frame: read from the browser's own tree, which the page cannot hide from),
    and anything holding a frame from another site, which cannot be looked into: sign-ins are handed over whole, not
    guided. That holds for the whole guide: when the page later turns the outlined field into one (a reused input) or
    puts one under it, the outline goes at once and the next check answers `gone` ("The page made this a sign-in or
    code field") without reading whether anything was typed there. When the browser's tree of the field cannot be read
    at a check, the field is not known to be clean: the guide ends the same way (`gone`). A box to tick is `ready` only once it is ticked.
  - **A busy page.** A `guide` the page holds past the wait is answered `expired` ("guide again") and is never drawn
    later: the guide shown before stays as it was. So is one that waited behind another browser command past its own
    deadline: what its command has left bounds the drawing, not a fresh wait.
  - **What is drawn is what was checked.** The outline goes on the very element whose tree was checked for a sign-in;
    a page that swapped it since (a rerender) is answered `not_ready` ("guide again") and the guide shown stays.
  - **Levels.** Guiding draws but does not act on the site, so it runs at every level without an approval. The core
    still refuses it while the stop is latched.
- **Receipts.** `click`, `press` and `back` answer with a `receipt` of what they changed: `url_changed`, the first lines
  that `appeared` (up to 8) and how many lines are `gone`. An agent knows at once whether its click did anything,
  without another read.
- **The intended control, or why not** (plan item 23). Before `click` and `fill` touch an element, they check it the
  way a person would meet it. A control that is turned off, not shown, or under something else (an open suggestion
  list or a dialog over the Save button) is refused with `bad_value`. So is a field that is read-only, takes no typed
  words, or does not take the keyboard focus, since typed words go wherever the focus is. Nothing is clicked or typed.
  The message starts with the state: `disabled`, `hidden`, `covered` (with the covering element's tag and role, never
  its words), `read_only`, `not_text` or `not_focused`. Among several matches, the first one shown is the target, for
  `click` and `fill` alike. The origins check picks the same one. A control counts as on top when any of its boxes is
  (a link that wraps onto a second line has two), and a custom field that hands its focus to an input inside it is
  checked by that input.
- **Popups and new tabs** (Link v0.24.0). A page the page opens, such as a "Sign in with Google" popup or a link to a
  new tab, comes to the front. The agent reads and acts on it, and a browser desk shows it, with `"page": "opened"` in
  the receipt. When it closes (a sign-in popup closes itself), the page it came from is in front again
  (`"page": "closed"`). Pages are followed at most 5 deep, and only pages opened from the followed ones. The agent's
  clicks count as a person's (user activation), so a site may open its sign-in popup from them.
- **One owner per tab** (plan item 22). The browser reserves a tab for the agent before it attaches to it, and attaches
  only to tabs it reserved in the browser process that is running: its first page and the popups those pages open. A
  tab a person opens in the same browser is never driven. A tab's handle (`tab-<8 hex>-<n>`) is drawn once in the
  plugin's life, across the main browser and every desk's, so it never names another desk's tab, a tab of a browser
  that was closed or restarted, or one from before the plugin restarted. Every page answer (not saved sign-ins) carries
  `tab`, the tab the command acted on (or, for a read, the tab it read), and `front`, the tab whose page the answer
  shows (read after the action; without such a read, the tab in front when it answered); they differ when the action
  opened a popup (`front` is the popup, its `from` the tab it came from) or closed its own page (`tab` then says
  `"closed": true`). Each has its handle and `kind` (`main` or `popup`); an action on a page that is not one of the
  agent's tabs answers `"tab": null`, never the front's name. After an action `tab` also carries `focus`,
  read before and after on that tab's own page: `kept`, `taken` (its window took the focus: DevTools never raises it, a
  page can), `lost`, or `unknown` when either reading could not be made (the tab closed, the browser restarted, the page
  would not say). Every command is bound to one tab until it acts: the tab it names (`tab`, a handle from an earlier
  `front`), else the tab its first read finds in front. Its reads and checks (the page, the top origin, a screenshot, a
  click's link checked against the task's origins, a desk point scaled to the page) and its action all run on that
  tab's page session in the same browser process, each addressed to that page explicitly; if another tab comes to the
  front, that tab closes or the browser restarts in between, the step is refused with `not_ready` before the page is
  touched. So a popup that comes forward meanwhile (a desk's live view follows it) never receives the step, and a call
  for a tab of a browser that restarted is never sent to the new one. A step whose own page closes fails rather than
  run again on the page behind it, and waiting for an action to settle waits for that tab's own navigation, never
  another tab's.
- **Closing.** It closes after `browser_idle_s` without a command and at the kill switch.
- **Platforms.** Linux and macOS; not offered on Windows yet.

### What this OS allows (`platform`, plan DESK-02)

`describe` also carries `platform`: `os`, `session` (`x11`, `wayland`, `macos`, `windows`, `mobile` or `none`) and
`surfaces`. Each surface (`screen`, `input`, `background`, `desk_desktop`, `desk_browser`) has one `status` and a short
`why`:
- `native`: verified native support. The OS's own screen or input, through a tool found here, on a session where that
  tool works (X11 with `import`, `scrot` or `gnome-screenshot`, and `xdotool`).
- `limited`: a limited fallback, with the limit in `why`. On a desk the plugin made (Xvfb or a browser page of its
  own), never your screen or windows; or an X11 tool on Wayland, which sees only XWayland windows.
- `unknown`: it depends on something checked only by trying. On macOS, screen and input need the Screen Recording and
  Accessibility permissions; on Wayland, `grim` works only where the compositor allows screencopy.
- `unavailable`: no way here: Windows screen and input, Wayland input, a missing tool, a phone, or your switch is off.

The statuses follow what `describe` offers: a tool or browser that is installed but turned off (`allow_input`,
`allow_desk`, `allow_browser`) is `unavailable`, and says so. `background` (a covered or minimized window, or while
you use the machine) is never `native`: the plugin sees and clicks only the visible screen, so background work is
`limited` to a desk, and `unavailable` when no desk is offered. `allow_input: false` holds on desks too: no mouse or
keyboard command reaches one and its `input` is `false`. Its `why` says "seen only" only where nothing else acts on it;
otherwise it names what still does: browser steps (`click`, `fill`, `press`) on a browser desk's page, or on a whole
desk where a browser is offered, and programs (`exec`) on a whole desk's display while `allow_exec` is on. A phone is
presence only: every surface is `unavailable`, `describe` offers nothing but `platform` (no files, terminal, probe,
browser or desk, whatever is installed or switched on) and every command is refused.

On a desk host for other people (`desk_isolation: sandbox`), `platform` describes only the isolated desks it lends:
`session` and `isolation` are `sandbox`, and `surfaces` holds `desk_browser` and/or `desk_desktop` (`limited`, each in a
sandbox of its own). With `allow_input` off a lent desktop is seen only, and a lent browser desk's page still takes
browser steps. Nothing of the machine's own session, screen or input is described, since none of it is offered.

### The private desk (`desk`, Link v0.15.0)

An agent can work on a desk of its own instead of your screen (plan track K: Vibe's agent mode):
- **What it is.** An Xvfb display on your machine with a window manager (metacity, openbox, xfwm4 or fluxbox, whichever
  is installed) and a D-Bus session of its own, so apps opened there open there, not on your screen. `desk start`
  answers once that window manager takes windows (a probe window mapped on the desk gets `WM_STATE`; at most 5 s, and
  one that never says so does not fail the start): a window mapped while it is still starting can stay unshown for good. Linux named
  desks give their child programs a private, per-start runtime directory instead of inheriting the signed-in
  desktop's Wayland, accessibility or audio endpoints. A whole desk uses only the D-Bus socket it started; when
  the bus is unavailable it doesn't look for another. The Linux headless browser desk does not start a bus.
  This keeps ordinary child programs from discovering the signed-in desktop by default. It is not a filesystem
  or same-user process sandbox, and it does not enable a Wayland desk.
- **What stop removes.** Stopping a desk removes its runtime and temp folders. If an app there mounted something in
  them (gvfs puts a FUSE mount at `gvfs` in the runtime folder), stop unmounts it with `fusermount3 -u -z` (or
  `fusermount`). It never deletes through a mount or a symlink, the folder's own name included (a link put in its place
  goes, not what it points to). A read-only folder there goes too. A mount that won't come off stays, and the stop
  answer names it in `left` (at most 20 paths; the folder stands for the rest). Stop itself doesn't fail because of it.
- **Ready means ready for windows.** `start` answers once the window manager takes windows: a 1×1 window mapped on
  the desk gets `WM_STATE` from it. openbox claims the screen before it reads map requests, and a window opened in
  between stayed unmapped for good (about one fresh desk in six lost its first app's window, 12-26). The wait is at
  most 5 s and never fails the start; a window manager that ends, or a machine without libX11, costs none.
- **Accessibility on a desk** (`desk_accessibility: true`, off by default; DESK-02). Each whole desk then starts a
  second bus of its own (`a11y` in its runtime folder) and `at-spi2-registryd` on it. The desk's programs
  get that bus as `AT_SPI_BUS_ADDRESS`, so a GTK app there publishes its windows' roles, names and boxes. They are
  published on the desk's bus only, never on the owner's. The desk's `status` says `"accessibility": true` only once
  the registry answers on that bus. A registry (or its bus) that is missing, does not start or does not answer within
  8 s gives a desk without it (`false`), and stopping the desk ends both. That wait holds no lock: telemetry, a
  status and the kill switch never wait for it, a stop meanwhile ends the desk at once and its start answers that it
  was stopped. A desk still starting is `"starting": true` in its status, and no running desk to telemetry or a list.
  `describe` says `desk.accessibility`: `at-spi` or `unavailable` (no `at-spi2-registryd`, `dbus-daemon` or `dbus-send`). A desk host for other people refuses the
  switch: a lent desktop runs no AT-SPI. Tested on a real Xvfb desk with a GTK window (role `frame`, its exact box
  and its button):
  `OPENVIBE_EXPECT_ATSPI=1 python3 plugins/computer/tests/test_desk_accessibility.py -v`.
  A desk stream's `password_field` curtain check reads this bus too (a helper in the desk's environment, one request
  at a time, a late answer never counts as clear). A desk without it is unsure and keeps its curtain up; the
  plugin's own bus, the owner's desktop, is never read for a desk ([stream.md](stream.md#the-curtain)).
- **Using it.** `desk` `{"action": "start", "width"?, "height"?}` (1280×800 by default), `stop` or `status`. Then
  `screen`, `screen_stream`, `input` and `browser` take `"desk": "private"`: screenshots and the live screen of the desk,
  the mouse and keyboard on the desk (points scale to the desk's own size), and the agent's browser shown on the desk
  in a profile of its own (`browser_profile` + `-desk`). Without `desk` (or with `main`) they act on your own screen,
  as before.
- **What a desk's picture shows** (plan item 170). A picture with a size is not yet a picture of anything: in the
  12-13 checks of Computer's live view, the still loaded and stayed white. So every `screen` of a desk (a browser desk,
  a whole desk, a desktop lent to other people's agents) also answers `frame`: `seq` (the picture's number; it moves
  by one only when the picture changes. A new run of a desk (after a stop, the local stop, or a desk that ended on its
  own and was started again) goes on above every number handed out before, and a restarted Link starts at a random
  number, not at 1, so a number of an ended run never names a picture of the next one), `changed` (this picture
  differs from the desk's last one) and, with Pillow, `blank` (every pixel is the same colour, such as an empty white
  page; a light grey loading bar is not blank). Pixels are compared, not bytes: the same picture at another
  `max_width`, as PNG or at another JPEG quality is not a new one, and a small change (one character typed) still is,
  also when two viewers at two widths ask in turn: the last picture at each width is compared exactly. A picture that
  turns blank or stops being blank is a new one, unless the blank one is smaller and what the other shows (a faint
  line, a dot) is lost when shrunk and encoded as it was: then two viewers at two widths do not see a fresh picture at
  every look; when that cannot be told, `changed` is left out and `seq` stays. Without Pillow a picture at another
  size or format cannot be compared, so `changed` is left out and `seq` stays. A picture taken as its desk stopped, or
  one that comes back after a newer look was admitted (two looks at once), carries no `frame`. A viewer
  can then say "nothing has loaded yet" rather than paint a white box, and skip a still it already has. Your own
  screen's `screen` answer is unchanged.
  A selected desk's still is pulled by a request, not by a timer. If another admitted look replaces one before it
  starts, or the desk ends, the older look expires without taking a picture. A busy refusal cannot displace a look
  already admitted, and neither can a look whose worker fails to start: a look is admitted only once its worker is
  running, so one refused `not_ready` never was the newest, not even for a moment, and the look before it is taken. The machine's existing two worker slots still bound in-flight work; a picture already being taken
  is not interrupted. When too many sizes may be stale under one number, or a size handed out under it has dropped
  out of the four it remembers, none is safe to aim at after a picture that cannot be compared, until a known change.
- **Input aimed at a picture** (plan item 170). An `input` with `x`, `y` on a desk may name the `seq` of the picture
  it was aimed at. The Link then maps the point with that picture's own size (it remembers the sizes it answered the
  picture at, up to four; give `width` and `height` only when it was answered at several), not a size the agent
  guessed. When the desk has shown another picture since, the input is refused with `expired` ("take a new one")
  before anything moves, and checked again when it runs, after any wait for approval: a click aimed at an old picture
  would land on whatever is there now. When a picture could not be compared (`changed` left out, so `seq` stayed), a
  size the number was answered at before it may have shown another picture: input aimed at that size is refused with
  `expired`, and input without `width` and `height` must give them. A copilot step acts where its outline was
  accepted. Without `seq`, input works as before.
- **Does the desk work? The acceptance check** (plan item 170, a test fixture only: nothing in the plugin changes).
  `openvibe-link desk check` says which desks this machine can offer. It does not say that a desk shows a page you
  can use. `plugins/computer/tests/desk_acceptance.py` checks that. It starts a browser desk through the plugin's
  own commands and opens a page of its own. Then it writes one `link.desk-page-acceptance@1` record with five checks:

  | check | passed when |
  |---|---|
  | `opened` | the page opened on the desk: its address, and its words with this run's random word |
  | `painted` | the picture has a `frame`, is not `blank`, and shows the page's green band where the page draws it |
  | `read` | the page's fenced words hold this run's word |
  | `click` | a click aimed at the button in the picture (its `seq`, `width`, `height`) pressed it exactly once, and the next picture is newer |
  | `type` | a click on the field and the typed words reach it exactly, and the next picture is newer |

  Each check is `passed`, `failed` (the machine answered, and it was wrong or refused) or `unknown` (no answer, or a
  picture with no `frame`). The record passes only when all five pass. A size alone is never `painted`. A page that
  did not open runs no read, click or typing. The desk is always stopped at the end, and a stop that returns home proves
  nothing. The 12-13 results are the failing cases: a white canvas with a size, no page opened. Run it where a
  Chromium-family browser and Pillow are installed: `python3 plugins/computer/tests/desk_acceptance.py`. CI runs it in
  `test_desk_acceptance.py`.
- **Several desks at once** (Link v0.19.0, the Desks plan's step D1). Every `desk` command and every `screen`,
  `screen_stream`, `input` and `browser` command may name a desk: `"desk": "desk-<name>"` (lower-case letters, digits
  and dashes, up to 24 after `desk-`; `private` is the first desk, as before). Each desk is a separate computer for
  its agent:
  - its own X display and D-Bus;
  - its own browser in its own profile (`browser_profile` + `-<name>`) and downloads folder (used at level `full`);
  - its own temp folder (`TMPDIR`), so its clipboard, cookies, files and windows never meet another desk's.

  Two agents can work at once without either seeing or driving the other's screen, and two desks' browsers act in
  parallel. `{"action": "list"}` reports the desks that run. A desk no command used for `desk_idle_s` (15 minutes by
  default) is stopped, with an event `desk_idle_stopped`: a desk an agent left behind when it crashed or restarted
  mid-task ends by itself. `max_desks` caps how many run at once (by default one per
  2 GiB of memory, 1 to 8); one more is refused (`not_ready`), never queued. Stopping a desk ends only its processes,
  and the kill switch stops them all. The desks' own folders are under `desk_dir`
  (`desks` in the [data folder](#the-data-folder)).
- **Levels.** Starting and stopping a desk are acting commands (refused at `observe`, approved one by one at `ask`);
  `status` and `list` run at every level. What runs on the desk keeps its own rules: input and the browser still act.
- **Watching and taking over.** Start the live screen with `"desk": "private"` (your desktop is not told, since nothing of
  yours is shown) and drive it the same way.
- **It ends** on `stop`, and at once on `openvibe-link stop` or an stop: every process the desk started is ended by
  handle, never by name.
- **Needs** Linux with `Xvfb` (Debian/Ubuntu: `apt install xvfb`), `xdotool` for input and ImageMagick `import` or `scrot`
  for screenshots. Not offered elsewhere; `allow_desk: false` turns it off.
- **Before setup** (`openvibe-link desk check [--json]`), the Link says which routes this Linux computer can offer. It
  is read-only: it looks at the session's variables and for programs on PATH (the PATH in the plugin's own `env`
  entries when it has one, since that is where the plugin looks), and installs and writes nothing; the only program it
  starts is ffmpeg, for the GPU's one test frame (see *Encoding on the GPU*), which goes nowhere. When the
  Link runs as a system service (the installer's `--computer`; its unit names the same `--home`, or none), the plugin
  gets the service's environment, not your terminal's: no `DISPLAY` or `WAYLAND_DISPLAY` unless its `env` names them,
  and systemd's PATH. The check reads it that way, so your own screen is `unsupported` there until you do.
  - **The routes.** It names the desktop and its compositor (Cinnamon's Muffin, GNOME's Mutter, KDE's KWin, sway…)
    and lists three routes, each `ready`, `needs setup`, `unsupported`, `unknown` or `off`. The state is what an agent
    gets now: the computer's prerequisites (`machine`) and the Link's own config (`policy`) together, and each route
    also shows both apart. No computer plugin (or a disabled one, or a config the plugin refuses at setup: any field, such
    as a `copilot` that is not true or false or a `browser_egress` it does not know) offers nothing, so
    every route is `off` while the computer's own readiness still shows. At level `observe` (the plugin's default) or
    with a stop latched the screen is `watch only` and the private desk is off (starting one acts); `allow_input: false`
    makes both `watch only`:
    - `private`, the private desk: Xvfb, a window manager, `import` or `scrot`, `xdotool`;
    - `screen`, your own screen: X11 under any window manager, or Wayland only on a wlroots compositor (`grim`, watch
      only). Cinnamon, GNOME and KDE on Wayland are unsupported; a compositor it does not know, or a session whose
      variables it cannot verify (`XDG_SESSION_TYPE` with no matching `DISPLAY`/`WAYLAND_DISPLAY`, read with the
      plugin's own `env` entries over this shell's), is `unknown`;
    - `greeter`, the login screen: always off. It needs root, and the check gives no recipe for it.
  - **What comes first.** The private desk is first wherever it can run and is offered, on Cinnamon too, so an agent
    never shares your windows, mouse or keyboard. When the config offers no route, nothing is first, and the setup line
    says which route would be.
  - **What is left.** It ends with the `apt install` line for what is missing, and says when the computer plugin is not
    configured or `allow_desk` is false. The global `--home` and `--log-level` may come before `desk` too.
  - **The encoder.** After the routes it says whether VA-API H.264 encoded its test frame on this machine (or why
    not), and which encoder `screen.encoder` asks for; `--json` gives the same as `vaapi` and `encoder` beside the
    routes. A config that cannot be read is an error, never the default.

### Browser desks (`"kind": "browser"`, Link v0.23.0)

Most agent work happens in a browser, and a browser does not need a screen. `{"action": "start", "desk": "desk-<name>",
"kind": "browser"}` starts a **browser desk** (the Desks plan's step D2): a headless browser alone, with no display or
window manager.
- **About half the cost of a whole desk.** A browser desk counts as half a desk against `max_desks`, so a machine with
  `max_desks: 2` runs four browser desks, or one whole desk and two browser desks.
- **The browser's pipe through ov-desk (v0.77).** Where ov-desk v0.77 or newer is installed (under /usr, /bin or /opt, and
  answering `ov-desk browser --check`), the plugin runs the browser as `ov-desk browser -- <browser argv>`.
  - **Every DevTools message passes through unchanged**, so everything the plugin does works as before.
  - **A browser desk's live frames are taken in Rust.** ov-desk asks for the picture, decodes it and writes the file,
    and the picture never passes through Python.
  - **Turning it off:** `OPENVIBE_BROWSER_RELAY=0`.
  - **Why:** the plugin's DevTools client in Python, raced against the same client in Rust on the same Chrome and page
    (median of 5), took 2.6–2.8 times the CPU a call and 1.8 times the memory:

    | Call | Python CPU | Rust CPU |
    |---|---|---|
    | Screenshot | 1,237 µs | 455 µs |
    | Evaluate | 69 µs | 27 µs |
    | Mouse move | 245 µs | 88 µs |

  - **A browser desk's live view, 30 s at 5 frames a second, median of 5:**
    - total CPU 0.353 → 0.204 s (−42%);
    - the plugin's own 0.353 → 0.044 s;
    - the same 150 frames.
  - **Agent screenshots too (v0.78).** An action's screenshot is taken scaled by Chrome and handed back by ov-desk as
    Chrome's own base64. Before, Python decoded the full-size picture, shrank it with Pillow and encoded it again. At
    640 wide, over 3 rounds of 60: 23–25 ms of CPU a screenshot became 0.7–0.9 ms (−96%), and 57–64 ms of waiting
    became 49–50 ms.
  - **What it costs:** the relay is one more process (6.4 MB), and an ordinary call takes one more hop (323 → 366 µs).
    Both shrink as more of the browser moves into it.
- **On a Mac too.** A browser desk needs only Chromium, Chrome, Edge or Brave, so it runs on macOS as well as Linux.
  `describe` lists the kinds a machine runs in `desk.kinds` (`desktop`, `browser`).
- **chrome-headless-shell where it is installed** (v0.69). A browser desk, and the agent's headless browser, run
  Chrome for Testing's headless build when it is there: measured on one machine against full Chrome with
  `--headless=new`, it started in 92 ms against 290, loaded a page in 15 ms against 105, took a screenshot in 49 ms
  against 69, and used 177 MB against 300 MB (PSS) in 5 processes against 10, so more desks fit on a machine. A desk
  host's installer (`--desk-host`, `--desktops`, Linux x86-64) puts it in `/opt/openvibe-link/chrome-headless-shell`, a
  link to a folder per version, and a daily timer (`openvibe-link-headless-shell.timer`) brings each Chrome stable
  release within a day; a desk already running keeps the version it started with. `browser_headless_shell` is `auto`
  (the default), `off`, or a path; the owner's `browser_path` and a browser shown on a display (a whole desk, a lent
  desktop) keep the full browser. `describe` says `browser.headless_shell`.
- **Its page is its screen.** `screen` takes a picture of the page. `input` is the page's own mouse and keyboard:
  clicks, the wheel, keys and chords in xdotool's names (`Return`, `ctrl+a`), and text. A click answers with what it
  changed (a receipt, as in the browser kind). `screen_stream` sends frames of the page, so you can watch a browser desk
  live and take it over like any desk. All of it goes through the browser's pipe: no display, no capture tool, no
  Pillow.
- **Taking one over** (plan item 22). From a desk's live screen, the person can take that desk over:
  `screen_stream` `{"action": "take", "desk": "desk-<name>"}` (or `private`), and `{"action": "give", ...}` to hand it
  back. Only the person's own live screen sends these: Bot sends `screen_stream` only for the owner's live screen, and
  the Link refuses them from another machine's grant. While the person has the desk:
  - the agent's `browser` steps on it are refused with `not_ready`, including `close`, so its browser is never closed
    under them, and so is `desk stop`; the desk is not stopped for being idle either;
  - a step sent before the takeover, still waiting for an approval or for the browser, is refused too, even after
    the hand back: the page may have changed under it;
  - the person's own mouse and keyboard on the live screen still reach the page (Bot holds the agent's input off a
    screen a person is using). Their typing gets the sign-in check (plan 315) as anyone's: Bot stamps their keys
    and an agent's commands alike, so the Link cannot prove which are theirs; they sign in with a blind fill they
    approve in the Companion, and another machine's grant is refused there (below);
  - a routine already running there holds (`taken_over`) before its next click, fill or key: the guard asked before
    every effect looks at the takeover too. Its `resume` goes on from that checkpoint once the desk is given back;
  - another machine's grant (`machine_use`) cannot end or replace that live screen (`not_allowed`): a start or stop
    from it would end the hold with the live screen. The person's own stop and start still do. Its `input` on that
    desk is refused too (`not_ready`), one that waited for an approval meanwhile included: a grant comes through the
    access relay, not Bot, which holds an agent's input off the desk;
  - other desks and the agent's work there go on as before; `desk status` says `"held": true`.

  The hold ends when the person gives the desk back, or when that live screen ends (stopped, time up, replaced, or the
  desk stopped by the kill switch). A take is refused unless the live screen shows that very desk now. The core also
  passes a start's `desk` to the plugin, so a desk's live screen shows that desk and never the person's own screen.
- **Like any desk.** It has its own profile (`browser_profile` + `-<name>`), downloads (at level `full`) and temp folder, and nothing of
  your session (no `DISPLAY`, session bus or X cookie). `browser` drives its page, and its page is exactly the desk's
  size (1280×800 by default).
- `private` is always a whole desk; a whole desk is `"kind": "desktop"`, the default.

### Programs on a desk (`exec` with `desk` and `detach`, Link v0.26.0)

A whole desk is a whole computer, so an agent can work in real applications there, never on your screen.
- **`"desk": "desk-<name>"`** (or `private`) runs the program in that desk's session: its display, session bus and
  temp folder. A program with windows opens on the desk.
- **`"detach": true`** starts a program that keeps running and answers at once with its `pid`: an office suite, a
  terminal, an editor. It is ended when its desk stops: by its agent, by `desk_idle_s`, or by the kill switch. At most
  16 run on one desk.
- **Never on your own session or a browser desk.** A browser desk has no screen for windows.
- **Desk templates** come from this: a *research desk* is a browser desk; an *office desk* is a whole desk with an
  office suite opened on it (`libreoffice --writer report.odt`); a *dev desk* is a whole desk with a terminal and an
  editor. On a desk host, install the applications its desks should have (`apt install libreoffice xterm`).
- `exec` keeps its rules: the folders you allow, the level (approved one by one at `ask`), and `allow_exec`.
  `describe` says `terminal.desks: true`.

**A measured native window (plan card 22, DESK-02, a test fixture only).** `plugins/computer/tests/native_fixture.py`
puts a harmless window on a fresh Linux desk. The window is one solid colour, with no files or network, and ends
after 60 s at most. The fixture uses only the plugin's own `desk`, `exec` (detach), `screen` and `input` commands, as
an agent would. It writes one `link.desk-native-fixture@1` record for each state:

| `state` | what happens on the desk | what a record on Linux X11 shows |
|---|---|---|
| `foreground` | the window is on top | `visible: true`, `landed_on: "fixture"` |
| `covered` | a second window is put on top of it | `visible: false`, `landed_on: "cover"` |
| `minimized` | `xdotool windowminimize`; this needs the desk's window manager | `visible: false`, `landed_on: "nothing"`; with no window manager, `status: "unsupported"` |

Each record also has these times, in milliseconds from the launch:
- `app_drawn_ms`: the window's first Expose.
- `first_frame_ms`: the first desk frame that shows the window. This includes the time the capture takes.

`click_ms` runs from the `input` command to the click reaching a window. `landed_on: "nothing"` needs the desk to
say the pointer is over a window that is not the fixture's (`xdotool getmouselocation`). When no window logs the click
and the desk does not say where it landed, the record is `status: "unknown"` with `landed_on: "unknown"`, never
`measured`. A minimized window counts only while it stays unmapped: a window manager that takes it over late unmaps
it and maps it straight back, which is `unsupported`, and a window mapped again before the click is measured makes the
record `unknown`. So does a window that ended or was unmapped before the click was measured (a covered fixture
whose cover went, a window whose process ended), and a `windowminimize` that failed itself, since that says nothing
about what the desk can minimize. `teardown` is `clean` when the desk's stop ended every window, and `unknown` when a window's start gave no
pid to check. The windows' logs are read as untrusted: a line that is not a whole record, or one from before this run's
launch, is skipped, so it can't stop a record or give it a negative time. A state that can't be measured at all is an
`unknown` record of its own and never costs the other states theirs. One passing state proves nothing about another. A covered or minimized window gets no click:
the plugin never claims to control a window in the background on its own. Run it on a test machine, never on a
person's desktop:

```sh
OPENVIBE_EXPECT_X11=1 python3 plugins/computer/tests/test_native_fixture.py -v RealNativeFixtureTest
```

**The same window on a lent desktop.** Each record says where it ran: `"surface": "private_desk"` (the machine's own
desk) or `"surface": "lent_desktop"` (a desk host's desktop for other people, in its own `openvibe-link desk-sandbox`).
A pass on one surface says nothing about the other. An agent on a lent desktop has no `exec`, so the fixture starts the
window as that agent would: a click on the desktop's terminal, then the command typed there. It first waits (up to 60
s) until the terminal is on the screen, and the browser too when the desktop has one, because the browser takes the
keyboard when it shows. It types only after the click has given the terminal the keyboard; otherwise nothing is typed
and the record is `unknown`, never "the fixture never drew". The window must be
installed where the sandbox can see it (`/usr/local/lib/openvibe-desk-fixture/`). The harness reads the window's log
through the desktop's helper and checks that stopping the desk ended the whole sandbox. A desktop that is gone in the
middle of a state, or whose helper answers its logs with an error, makes that record `unknown`; neither is ever
read as an empty log. A terminal gives no pid, so whether a window still runs is asked of the desktop's display
(`xdotool getwindowgeometry` through its helper), and the typed `windowminimize` writes its exit code to the desktop's
logs. openbox puts a new window under the pointer when the browser and the terminal fill the screen, so the fixture
lands on the spot where the terminal was just clicked: each later click goes to the terminal's bottom line beside every
window the fixture opened (where their logs place them, with room for their frames). A window across that whole line
keeps the typing from the terminal: the minimize never runs, so that state is `unknown`, neither a pass nor
`unsupported`. CI's root step runs it
(`RealLentNativeFixtureTest`, which needs root, a delegated cgroup and the Node).

**More outcomes of the same window (DESK-02, a test fixture only).** `plugins/computer/tests/native_outcomes.py` writes
one `link.desk-native-outcome@1` record for each outcome below, each on a fresh desk. A click "the owner must accept"
is a `copilot: true` click: it waits as a proposal, as on a real machine.

| `outcome` | what happens on the desk | what a measured record shows |
|---|---|---|
| `no_change` | a click with `receipt: true` on the window, which never changes | `changed` (the whole desk's receipt) and `window_changed: false` |
| `pending` | a click the owner must accept; they accept after 2.5 s | `held: true` (nothing happened while it waited), then `landed_on: "fixture"` |
| `refusal` | the owner skips the click | `answer: "skipped"`, `landed_on: null` |
| `deadline` | nobody answers within the 1.5 s deadline; an accept comes later | `answer: "not_allowed"`, `landed_on: null` |
| `offline` | the core goes quiet while the click waits, then comes back; an accept comes later | `answer: "local_stop"`, `answers: 1`, `windows_ended: true`, `landed_on: null` |
| `owner_focus` | a second window, standing for the owner's work, holds the focus; the agent clicks the fixture | `focus_kept`: whether the owner's window still has the focus |
| `accessibility` | the desk is asked for the window's name and box | `name`, `box`, `box_exact`, `box_shows_fixture`; `tree: "unsupported"` |

- A click that should not run but reached the window makes the record `failed`.
- `answers` counts what the machine answered for a click the owner must accept. More than one makes the record
  `failed`: something ran after the first answer. After `offline` the stop has ended the window, so a late
  accept that runs can no longer land on it. Only its second answer shows that it ran.
- What nothing confirmed is `unknown`.
- `window_changed` asks whether the change reaches inside the window. A window manager that focuses the window on a
  click repaints its frame, which is a change on the desk, not in the window. A window that moved during the click
  makes the record `unknown`.
- The window logs where it is (`placed`) each time a window manager frames or moves it. Each outcome waits until the
  window has stayed still for 1 s.
- On metacity, an agent's click takes the focus (`focus_kept: false`). `xdotool getwindowgeometry` gave a box that
  is not the window's own (`box_exact: false`), but it still shows the window.
- A private desk runs no AT-SPI, so there is no tree of roles and states.
- `owner_focus` uses a stand-in window on the desk: the owner's own screen is never used.

```sh
OPENVIBE_EXPECT_X11=1 python3 plugins/computer/tests/test_native_outcomes.py -v RealOutcomesTest
```

### Kept profiles (`"profile": "<name>"`, Link v0.24.0)

Each agent task gets a desk of its own, and with it a fresh browser. A **kept profile** carries the person's sign-ins
from desk to desk: `{"action": "start", "desk": "desk-<name>", "profile": "agent"}`. OpenVibe.Actor starts every
task's desk from the profile `agent`.
- **Sign in once.** The desk's browser starts from a copy of the kept profile: its cookies and site storage. When the
  person signs in on an agent's desk (a "Needs you" step), the next task is already signed in.
- **Saved when the desk stops.** The browser is asked to quit first, so it writes its cookies down. The desk's profile
  is then saved back (`profile_saved` in the answer), and the desk's own copy is removed, so a desk per task leaves
  nothing behind. On a Link node only one running desk may write a given kept profile. Another start using it
  returns `not_ready` until the browser exit is confirmed; if it cannot be confirmed, stop the desk again. Use a
  different profile for parallel work. Kept-profile browsers use the direct Chromium pipe on Linux and macOS rather
  than the optional frame relay, so Link can confirm that Chromium itself exited. A running desk cannot switch profiles.
- **Session sign-ins too** (Link v0.24.1). Many sites sign people in with a cookie that ends when the browser quits,
  and Chrome throws those away as it closes. Before the desk's browser quits, its session cookies are kept beside the
  profile (`ov-session-cookies.json`, 0600), and the next desk's browser gets them back as soon as it starts.
- **Not kept:** caches, crash reports, locks and the last session's tabs. A profile larger than `desk_profile_max_mb`
  (256 MB) is not saved, and an event `desk_profile_too_big` says so. The kill switch saves nothing.
- **Where.** `browser_profile` + `-kept-<name>`, 0700, on this machine only. Profiles that move between machines are
  the Desks plan's step D7, later.
- The private desk keeps its own profile, as before. `describe` says `desk.profiles: true`.

### Desk hosts (`--desk-host`, Link v0.20.0)

An old laptop, a mini PC or a spare workstation can host desks for your agents: no screen, keyboard or login needed.
```
curl -fsSL https://openvibe.link/install | sh -s -- --network … --pairing pair_… --code … --desk-host
```
- **Its own account.** The Link runs as `openvibe-desk` (home `/var/lib/openvibe-desk`), never as a person. An agent
  there never reaches anyone's own files, browser or sessions. The computer plugin runs at `trusted` for that account's
  folder only (`--computer` sets another level).
- **What desks need.** On apt systems the installer adds Xvfb, openbox, D-Bus, xdotool, ImageMagick, fonts and
  Chromium. Elsewhere it lists them.
- **Sized to the machine.** `max_desks` defaults to one desk per 2 GiB of memory (1 to 8), and the installer says how
  many. Each agent task gets a desk of its own (OpenVibe.Actor with OpenVibe.Bot, Link v0.19.0): its own screen,
  browser profile, downloads and temp folder. A task beyond `max_desks` is told the machine is busy (its desk does not
  start); it never shares another task's desk.
- **No screen of its own.** A desk host offers no screen, mouse or keyboard of its own, only its desks'. The Link gives
  `screen`, `screen_stream` and `input` to the plugin with desks, which acts on the desk named and refuses the host's
  own screen (Link v0.23.0).
- **Then** turn on "Let my agent use this computer" for the machine on openvibe.link/machines. Watch any desk live from
  there, and take it over the same way.

### Desk hosts for other people (`--desk-host --shared`, Link v0.32.0)

A desk host OpenVibe or a community member runs for **other people's** agents (the Desks plan's step D5, second part)
must keep each person's desk away from the machine and from every other desk. Such a host runs browser desks only, and
each desk's browser runs in the job worker's sandbox (docs/worker.md):
```
curl -fsSL https://openvibe.link/install | sudo sh -s -- --network … --pairing pair_… --code … --desk-host --shared
```
- **Each desk sandboxed.** The plugin starts a desk's browser as `openvibe-link desk-sandbox -- <browser> …`: its own
  user, mount, network, PID and IPC namespaces, as the unprivileged `openvibe-job` (`worker.run_as`), in a cgroup of its
  own with `desk_memory_mb` of memory (swap off: running out ends that desk alone), `desk_cpu_millis` of CPU,
  `desk_pids` processes and a `desk_disk_mb` private `/tmp`, where its profile and downloads live. It sees only the
  system's own files read-only, the browser's install directory and the fonts; never the Link's config or credential,
  another desk, or a home. Its network is the public internet only (`desk_egress: public`), enforced by the kernel
  (the worker's veth and nftables rules), never the machine's own network or the host itself. Chrome's own sandbox is
  off inside it (ours replaces it; it cannot nest), and the browser gets nothing of the plugin's environment.
- **Nothing of the machine.** `exec`, `fs`, `probe`, the machine's own screen, mouse, keyboard and browser, whole desks,
  kept profiles and `screen_stream` (the machine's one live stream is its operator's) are refused; `screen`, `input` and
  `browser` act on a browser desk. `describe` reports only `desk`, with `isolation: "sandbox"` and the limits.
- **What it runs as.** The Link runs as root, which the sandbox needs (namespaces, a cgroup per desk, its network), with
  its worker on (no functions: no jobs offered) so it sets up its cgroup before any desk starts; the computer plugin
  runs as root only here, at level `trusted` (nobody is at the machine to approve), and starts nothing unconfined.
- **What it needs.** Linux 5.14+ with cgroup v2 and the Link's service delegated (`Delegate=yes`), a browser installed
  under `/usr` or `/opt` (Google Chrome's .deb on amd64, Debian's Chromium on ARM; a snap cannot run sandboxed),
  nftables, iproute2 and IPv4 forwarding. The installer adds them, sizes `max_desks` to the machine (a desk may use
  1 GiB; a browser desk counts half) and keeps your own sizes on a second run.
- **A browser kept warm** (`desk_warm`, v0.95.0). A browser's cold start in a fresh sandbox takes 3 to 16 s, and the
  first page waited for it. The host keeps `desk_warm` browsers (0 to 2; 1 by default where it lends browser desks and
  `max_desks` is 2 or more, 0 everywhere else: never on Windows or macOS, where `sandbox` is refused) started ahead, blank and unused, each in its own sandbox with a fresh
  profile, at 1280×800 and the default egress. A new browser desk takes one, resized to what it asked for; it is that
  desk's alone and ends with it, and the next one starts in the background a few seconds later. A warm browser counts
  as a browser desk against `max_desks`, gives way to a desk that needs its room (it has ended, a starting one too,
  before that desk starts), does not start while the machine has less than a desk's memory and 512 MB to spare, and
  shows in no list. A cloud desk (its egress through the Network) takes only a warm browser started as a cloud desk's:
  once a cloud desk has started on the host, the next warm ones start with their bridge in place
  (`desk-sandbox --link-egress-late`) and reach nothing at all until a lease takes one. Before that desk's first
  command goes on, its own plan (session, cap, opt-out, site exceptions) is bound to that bridge, once; one that cannot
  be bound within 15 s is ended and the desk starts its own browser (cold). A plain warm browser never goes to a cloud
  desk, a cloud one never to another desk, and a desk with a kept profile or task origins starts its own, as before;
  the log says `its warm browser took this desk's browsing plan in … s`. One whose end cannot be confirmed still counts, and is ended again at the next poll or stop. It is
  renewed after an hour and after a browser update; one that dies is replaced, after 5, 10, 20 … s (at most 10 minutes)
  if it keeps dying. Each browser desk's start is in the log: `its browser was ready in … (warm …)` or `its browser
  started in … (cold)`. A browser's first page that could not open is tried once more, a second later, before the
  command answers.

### Lending whole desktops too (`--desktops`, Link v0.65.0)

Some agents work a whole computer, not a browser: a terminal, a file manager, any program. A desk host for other people
may lend **desktops** as well, when its owner says so:
```
curl -fsSL https://openvibe.link/install | sudo sh -s -- --network … --pairing pair_… --code … --desk-host --shared --desktops
```
That sets `desk_shared_kinds: ["browser", "desktop"]` and installs Xvfb, openbox, xdotool, ImageMagick and xterm. On
openvibe.link/machines the owner also turns on "Lend desktops to other people's agents"; OpenVibe.Bot leases a desktop
only where both are on.

- **The whole desktop is inside the desk's sandbox.** A desktop desk (`desk start` with `kind: "desktop"`, named
  `desk-<name>`; never `private`, the machine's own) is the same `openvibe-link desk-sandbox` a browser desk runs in,
  with its own limits (`desk_desktop_memory_mb` 2048, `desk_desktop_cpu_millis` 2000, `desk_desktop_disk_mb` 1024,
  `desk_desktop_pids` 1024). Inside it, the system's own Python runs a small helper (`sandbox_desk.py`) that starts the
  display (Xvfb, in the sandbox's own `/tmp` and network namespace), a window manager, a browser and a terminal, all as
  `openvibe-job`. Nothing of the desktop runs on the machine itself; two desktops share no display, process, file or
  network, and the public internet is all any of them reaches (`desk_egress`). Its terminal gets pseudo-terminals of its own
  (`desk-sandbox --ptys`, v0.65.1: a new devpts instance and `/dev/tty`, nothing of the host's terminals) and a real
  shell (the sandbox user's login shell is nologin); each program's output is kept in the desk's `/tmp` (the helper's
  `logs`), so a desktop that shows nothing says why.
- **It looks finished** (`desk_look.py`, 2026-12-29). The terminal is xterm in a scalable 15 px monospace font, UTF-8,
  on OpenVibe's background (`#0a0f1c`, text `#e8eefc`, the accent `#3b82f6` and 16 colours from the same tokens), with
  a prompt that shows the folder. The ground behind the windows is the same background (an 8×8 picture X tiles; a
  whole-screen one with the mark stays in the X server twice, +8 MB at 1280×800). openbox draws slim dark title bars
  with 10 px close, maximise and minimise buttons. The browser opens a local start page (dark, the mark, "Where to?")
  that the desk's shell writes into its own HOME, so nothing is fetched. The browser fills the top and the terminal
  the bottom, with no gap between them. All of it is arguments to the programs the desk already starts; a desk without
  ImageMagick's `display`, a scalable font, openbox or xterm starts as before. Measured 2026-12-29 at 1280×800 on the
  Python helper (6 runs each): time to running 0.857 s before, 0.869 s after (medians); the desk without its browser
  59.6 MB before, 65.1 MB after (PSS: Xvfb +1.3, xterm +2.8, openbox +1.2), and the browser +5 MB (median of 8
  runs side by side; Chrome alone swings between about 205 and 305 MB from one run to the next).
- **Screen, mouse and keyboard only.** `screen` and `input` on a desktop go to the helper over the sandbox's pipe (fds 3
  and 4). Where the sandbox sees the Link's own binary (installed under /usr or /opt), the helper is Go
  (`openvibe-link desk-display`, v0.67): it sends a JPEG already at the asked width and size, and does the mouse and
  keyboard through XTest in-process (measured on one machine: a click 3.7 ms against 103 ms for the Python helper
  forking xdotool); a character with no key on the keymap still goes to xdotool. Since v0.68 it reads the screen
  through MIT-SHM (the X server writes the picture into memory it shares with the helper inside the sandbox: 0.44 ms
  for 1280×800, against 3.2 ms over the socket) and encodes X's own BGRX pixels with libjpeg-turbo, loaded at run time
  so the Link stays one binary without cgo (2.6 ms against 24 ms for Go's encoder). A whole 1280×800 picture is about
  3 ms; the Python helper took 74-82 ms. Where libjpeg-turbo is missing (the installer adds `libturbojpeg0`, or
  `libturbojpeg` on Ubuntu 24.04, with `--desktops`) Go's encoder runs, and where MIT-SHM is refused the socket does;
  the helper's ready message says which (`capture`: `shm` or `socket`, `encoder`: `libjpeg-turbo` or `go`). A narrower
  picture than the desk is shrunk by averaging, so text stays legible. Elsewhere the Python helper (a PNG, the same xdotool
  commands) runs.
- **ov-desk, the Rust helper (v0.74).** Where the sandbox sees `ov-desk` (the installer, the .deb, the .rpm and the Linux
  tarballs put it beside `openvibe-link`), the plugin runs it before the Go helper. It speaks the same protocol, line
  for line ([desk/README.md](../desk/README.md)), and its ready message adds `helper: "ov-desk"` (its own encoder, where
  libjpeg-turbo is missing, is `rust`: 10 ms a 1280×800 picture against 21 ms for Go's). It replaced the Go loop after
  a race on one workstation (2026-11-17). The two ran the same loop on a real 1280×800 desktop frame on Xvfb: MIT-SHM,
  the same shrink, the same libjpeg-turbo call. Each case ran twice for 60 s at 30 a second, in alternating order, then
  flat out:

  | Case | Go: frame p50 / p99, CPU a frame | Rust: frame p50 / p99, CPU a frame | CPU | Memory (Go / Rust) |
  | --- | --- | --- | --- | --- |
  | Full 1280×800, 30 a second | 4.9 / 17.7 ms, 5.74 ms | 5.0 / 17.6 ms, 5.75 ms | same | 17 / 7 MB |
  | Shrunk to 1024, 30 a second | 16.3 / 42.5 ms, 17.93 ms | 11.9 / 26.6 ms, 12.42 ms | −31% | 19 / 9 MB |
  | Full, flat out (217 vs 266 a second) | 3.9 / 12.5 ms, 4.06 ms | 3.5 / 5.9 ms, 3.10 ms | −24% | 17 / 7 MB |
  | Shrunk, flat out (62 vs 118 a second) | 14.1 / 38.5 ms, 15.58 ms | 8.1 / 13.5 ms, 7.76 ms | −50% | 19 / 9 MB |

  Where libjpeg-turbo does the work they tie. Where our own code does (the shrink, frames as fast as they go), Rust
  takes a quarter to half off the CPU and about half off the worst case, in 10 MB less memory. A mouse move (an XTest
  round trip) is 0.04 ms either way. The same crate is where native capture goes next: Windows, macOS and Wayland. The plugin trusts
  nothing the helper answers beyond its shape, its size (32 MB) and its time. `browser` on a desktop is refused (its
  browser is a window there), as are `exec`, `fs`, `screen_stream` and everything else of the machine.
- **One protocol, one screen.** Each helper's ready message names its protocol (`proto: 1`) and the screen X opened
  (`width`, `height`, as the X server says it; the Python helper asks `xdotool getdisplaygeometry` and does not start
  when it cannot). The plugin ends a helper of another protocol ("install the Link and ov-desk from the same release"),
  one that names its protocol but not both `width` and `height`, and one whose screen is not the size it asked for, since
  every click is scaled to that size. Its status says `screen: "verified"`. A helper from before the protocol says
  none of `proto`, `width` and `height`: it is taken as speaking 1 and its status says `screen: "unknown"`, never
  verified. One without `proto` that does say a size is held to the same rule: missing one of the two, not a whole
  number above 0, or not the size asked for, it is ended; else it too is `"unknown"`. A `desk start` on any desk
  that already runs takes it back only at the size asked for: one without `width` and `height` takes it as it runs, and
  another size is refused (`not_ready`, "stop it first") instead of quietly handing back the old screen.
- **What `describe` says.** `desk.kinds` lists `desktop` when it is lent and the machine has everything a desktop needs
  (else only `browser`, and starting one says what is missing), with `window_manager` and `desktop_limits`. A desktop
  counts as a whole desk against `max_desks`.
- **A cloud desktop goes out through its plan only.** A lent desktop Run assigned (a cloud desk, `desk-s…`) starts with
  `desk-sandbox --link-egress-desk <desk> --link-egress-app browser`, not `--egress public`: its network reaches the
  Link's bridge for that desk's Network plan and nothing else (no direct connection, DNS, QUIC, WebRTC UDP, IPv6 or
  host port), for every program in it, the terminal too. Its browser gets the bridge's flags; the other programs are
  not told of it and reach nothing. With `desk_egress: public` and desktops lent, `describe` says
  `desk.desktop_egress: "plan"`; OpenVibe.Bot lends a desktop on a machine kept for its owner only then. Under
  `desk_egress: none` a desktop reaches nothing and `describe` says nothing of it. A desktop with any other name starts as
  before (`--egress public`).

## Config

| key                  | default        | meaning |
|----------------------|----------------|---------|
| `level`              | `observe`      | `observe`, `ask`, `trusted` or `full` |
| `roots`              | your home      | the folders it may use (absolute) |
| `allow_exec`         | `true`         | `false`: never run programs (no `terminal` capability) |
| `timeout_s`          | 30 (≤ 600)     | the longest a program runs |
| `max_output_bytes`   | 65536 (≤ 192 KB) | stdout and stderr are each cut there |
| `max_read_bytes`     | 262144 (≤ 256 KB) | the most one read or write moves |
| `approval_timeout_s` | 120 (≤ 600)    | how long a request waits for you |
| `copilot`            | `false`        | `true`: every mouse, keyboard and browser step is a proposal you accept, edit or skip, at every level that acts (see "Copilot"); a command cannot turn it off |
| `attach_apps`        | `[]`           | the apps an agent may attach to, one yes each (X11 class names, up to 10; see "An app you have open") |
| `notify`             | `true`         | the plugin's own prompt when a request waits and no tray shows it (graphical session only) |
| `probe`              | `true`         | `false`: no probes (OpenVibe.Watch's `node` source) |
| `allow_input`        | `true`         | `false`: never use the mouse or keyboard (no `input` capability, and `desk.input` is `false`) |
| `allow_desk`         | `true`         | `false`: never start a private desk (no `desk` capability) |
| `max_desks`          | memory / 2 GiB, 1 to 8 | how many whole desks run at once (1 to 10); a browser desk counts as half |
| `desk_idle_s`        | `900`          | a desk no command used this long is stopped (60 to 86400) |
| `desk_dir`           | `desks` in the [data folder](#the-data-folder) | each desk's own temp and downloads folders |
| `desk_profile_max_mb` | `256`         | a kept profile larger than this is not saved (16 to 4096) |
| `desk_isolation`     | `none`         | `sandbox`: a desk host for other people: browser desks only, each in its own sandbox, nothing of the machine offered (Linux, the Link as root with its worker on) |
| `desk_memory_mb`     | `1024`         | with `sandbox`: each desk's memory (256 to 16384; swap off) |
| `desk_cpu_millis`    | `1000`         | with `sandbox`: each desk's CPU in thousandths of a core (100 to 16000) |
| `desk_disk_mb`       | `512`          | with `sandbox`: each desk's private `/tmp`, its profile and downloads (64 to 16384) |
| `desk_pids`          | `512`          | with `sandbox`: each desk's processes and threads (64 to 8192) |
| `desk_egress`        | `public`       | with `sandbox`: `public` (the public internet only) or `none` |
| `desk_shared_kinds`  | `["browser"]`  | with `sandbox` (v0.65.0): what it lends, `browser` and/or `desktop` (whole desktops, each in its own sandbox) |
| `desk_warm`          | `1` where it lends browsers and `max_desks` ≥ 2, else `0` | with `sandbox` (v0.95.0): browsers started ahead for new browser desks (0 to 2; see "A browser kept warm") |
| `desk_desktop_memory_mb` | `2048`     | with `desktop` lent: each desktop's memory (512 to 32768; swap off) |
| `desk_desktop_cpu_millis` | `2000`    | with `desktop` lent: each desktop's CPU in thousandths of a core (100 to 16000) |
| `desk_desktop_disk_mb` | `1024`       | with `desktop` lent: each desktop's private `/tmp` (128 to 32768) |
| `desk_desktop_pids`  | `1024`         | with `desktop` lent: each desktop's processes and threads (128 to 8192) |
| `allow_browser`      | `true`         | `false`: no browser (no `browser` capability) |
| `allow_screen_stream` | `true`        | `false`: never show the screen live (`screen.stream` is false) |
| `browser_path`       | found on PATH  | the browser to drive (Chromium, Chrome, Edge or Brave) |
| `browser_profile`    | `browser` in the [data folder](#the-data-folder) | its profile folder: the agent's own, unless you choose another |
| `browser_egress`     | `public`       | `public`: every agent browser goes through the egress guard (never your own network below level `full`); `open`: no guard |
| `browser_headless`   | `true`         | `false`: show its window |
| `browser_headless_shell` | `auto`     | `auto`: chrome-headless-shell for a headless browser where it is installed; `off`; or its path |
| `browser_idle_s`     | 600            | close it after this long without a command |

`describe` reports `terminal`, `files`, `screen`, `input` and `browser` with the level and folders, so Bot shows what the machine allows;
telemetry carries the sensors `computer_level` (observe while a stop is latched), `computer_waiting`,
`computer_running` and `computer_screen_stream` (`live` or `off`). `screen.stream` says whether the live screen is
offered.
Every request is logged by the Link (`journalctl -u openvibe-link`), with what it would do, approved or denied.

### The data folder

The agent's browser profile (with its desk and kept profiles beside it) and the desks' folders live in the platform's
own data folder (computer plugin 0.16.0):

| OS      | Folder |
| ------- | ------ |
| Linux   | `$XDG_DATA_HOME/openvibe-link`, or `~/.local/share/openvibe-link` when it is not set |
| macOS   | `~/Library/Application Support/openvibe-link` (before 0.16.0: `~/.local/share/openvibe-link`) |
| Windows | `%LOCALAPPDATA%\openvibe-link` (before Link 0.31: `~/.local/share/openvibe-link`) |

A machine whose old `~/.local/share/openvibe-link` holds a profile or desks, while the new folder holds none, keeps
the old one, so its sign-ins are not lost. The platform's folder is never used when it is the Link's own config or
state folder: a Link run in your own session on macOS keeps those in `~/Library/Application Support/openvibe-link`
too, and the file API refuses everything there (a desk's downloads could not be read), so that Mac keeps the old
folder. Nothing is moved. `describe` says which is in use as
`browser.profile_folder`: `platform`, `old` or `configured` (you set `browser_profile`). It names no path. The old
folder stays supported until no Link in use reports `old`.
