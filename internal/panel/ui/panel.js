/* OpenVibe Link's window: draws what the daemon reports (GET /panel/api/state every 3 s while visible) and sends the
   person's choices back. Every write carries the panel's session header (the daemon gives it in the page's
   address fragment, #t=…, and refuses writes without it). Text only: nothing from the daemon is ever parsed as HTML. */
(function () {
    'use strict';
    var root = document.querySelector('.lk');
    if (!root) return;
    var token = (/[#&]t=([A-Za-z0-9_-]{16,128})/.exec(location.hash) || [])[1] || '';
    var KIND = { agent: '✦', desk: '▣', share: '⇄', model: '◆' };
    var $ = function (sel) { return root.querySelector(sel); };
    function el(tag, cls, text) { var n = document.createElement(tag); if (cls) n.className = cls; if (text != null) n.textContent = text; return n; }
    function ago(iso) {
        var t = Date.parse(iso); if (!isFinite(t)) return '';
        var s = Math.max(0, (Date.now() - t) / 1000);
        return s < 60 ? 'just now' : s < 3600 ? Math.floor(s / 60) + ' min' : s < 86400 ? Math.floor(s / 3600) + ' h' : Math.floor(s / 86400) + ' d';
    }
    function hhmm(iso) { var d = new Date(iso); return isNaN(d) ? '' : d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }); }
    function send(path, method, body) {
        return fetch('/panel/api/' + path, { method: method || 'POST', headers: { 'Content-Type': 'application/json', 'X-Link-Panel': token }, body: body ? JSON.stringify(body) : undefined, credentials: 'same-origin' })
            .then(function (r) { if (!r.ok) throw new Error('Link said ' + r.status); return r.status === 204 ? null : r.json().catch(function () { return null; }); })
            .then(function () { load(); });
    }

    // Codes on this computer: each agent CLI's state in words, and the tasks with Open and (while working) Stop.
    var AGENT_STATE = { ready: 'ready', signin: 'sign in', missing: 'not installed' };
    var TASK_STATE = { running: 'Working', waiting: 'Waiting for you', done: 'Done', failed: 'Didn\u2019t finish', stopped: 'Stopped' };
    function drawCodes(c, machine) {
        var sec = root.querySelector('[data-lk-sec="codes"]');
        sec.hidden = !c;
        if (!c) return;
        var agents = c.agents || [], tasks = c.tasks || [];
        $('[data-lk-agents]').replaceChildren.apply($('[data-lk-agents]'), agents.map(function (a) {
            var li = el('li', 'lk-agent'); li.setAttribute('data-state', a.state || 'missing');
            li.append(document.createTextNode(a.name || a.id), el('small', '', AGENT_STATE[a.state] || a.state || ''));
            var setup = (a.state === 'signin' && a.hint) || (a.state === 'missing' && a.install) || '';
            if (setup) {
                var code = el('code', '', setup); var copy = el('button', '', 'Copy'); copy.type = 'button';
                copy.setAttribute('aria-label', 'Copy ' + setup);
                copy.addEventListener('click', function () { if (navigator.clipboard) navigator.clipboard.writeText(setup).then(function () { copy.textContent = 'Copied'; }); });
                li.append(code, copy);
            }
            return li;
        }));
        $('[data-lk-agents]').hidden = agents.length === 0;
        var open = tasks.filter(function (t) { return t.state === 'running' || t.state === 'waiting'; }).length;
        $('[data-lk-codes-n]').textContent = open ? '(' + open + ' working)' : '';
        $('[data-lk-tasks]').replaceChildren.apply($('[data-lk-tasks]'), tasks.map(function (t) {
            var li = el('li'); var main = el('span');
            var meta = el('small');
            var st = el('span', 'lk-state', TASK_STATE[t.state] || t.state || ''); st.setAttribute('data-state', t.state || '');
            meta.append(st);
            if (t.agent) meta.append(el('span', '', t.agent));
            if (t.started_at) meta.append(el('span', '', ago(t.started_at)));
            main.append(el('b', '', t.title || 'A coding task'));
            if (t.folder) main.append(el('code', '', t.folder));
            main.append(meta);
            var acts = el('span', 'lk-task-acts');
            if (t.url && /^https:\/\/openvibe\.codes\//.test(t.url)) {
                var a = el('a', 'lk-btn', t.state === 'waiting' ? 'Answer' : 'Open'); a.href = t.url; a.target = '_blank'; a.rel = 'noopener';
                if (t.state === 'waiting') a.className = 'lk-btn is-primary';
                acts.append(a);
            }
            if (t.state === 'running') {
                var stop = el('button', 'lk-btn is-stop', 'Stop'); stop.type = 'button'; stop.setAttribute('aria-label', 'Stop ' + (t.title || 'this task'));
                stop.addEventListener('click', function () { stop.disabled = true; send('codes/tasks/' + encodeURIComponent(t.id) + '/stop').catch(function () { stop.disabled = false; }); });
                acts.append(stop);
            }
            li.append(main, acts); return li;
        }));
        $('[data-lk-tasks-none]').hidden = tasks.length > 0;
        var nw = $('[data-lk-codes-new]');
        if (machine && machine.id) nw.href = 'https://openvibe.codes/?machine=' + encodeURIComponent(machine.id);
    }
    // The roles the owner picked on the hub, each in one of five states said in words (the local settings win). When
    // Link stops answering, the list stays as the last one it sent, every role unknown: nothing claims to be on.
    var ROLE_STATE = { on: 'On here', configured: 'Set up, not ready', off: 'Off here', assigned: 'Not set up here', unknown: 'Unknown' };
    var lastRoles = [];
    function drawRoles(roles, lastKnown) {
        lastRoles = roles;
        $('[data-lk-roles]').replaceChildren.apply($('[data-lk-roles]'), roles.map(function (r) {
            var state = lastKnown ? 'unknown' : ROLE_STATE[r.state] ? r.state : 'unknown';
            var note = lastKnown ? 'Last known: Link is not answering' : r.note || '';
            var li = el('li', state === 'on' ? 'is-on' : ''); li.setAttribute('data-state', state);
            li.append(el('b', '', r.name || r.id), el('small', '', ROLE_STATE[state] + (note && note !== ROLE_STATE[state] ? ' · ' + note : '')));
            return li;
        }));
        root.querySelector('[data-lk-sec="roles"]').hidden = roles.length === 0;
    }
    // Restream: the source, each place in its state, the upload in use and where the keys are; the
    // person's own upload test and "about N places"; the warning before too many are on; the switch for places
    // inside a network, which asks first. The test runs only on its button.
    var RS_STATE = { starting: 'Starting', live: 'Live', retrying: 'Trying again', waiting: 'Waiting', failed: 'Stopped trying', refused: 'Refused', stopped: 'Stopped' };
    var RS_SOURCE = { openvibe: 'Your stream on OpenVibe', here: 'OBS on this computer' };
    var RS_KEYS = { sealed: 'Sealed for this run', here: 'Kept only on this machine' };
    var rs = { busy: false, say: '' };
    function rate(kbps) { return kbps < 1000 ? kbps + ' kbit/s' : Math.floor(kbps / 100) / 10 + ' Mbit/s'; }
    function drawRestream(r) {
        var sec = root.querySelector('[data-lk-sec="restream"]');
        sec.hidden = !r;
        if (!r) return;
        var ff = $('[data-lk-rs-ffmpeg]');
        ff.replaceChildren();
        if (r.ffmpeg) ff.textContent = 'Uses ffmpeg at ' + r.ffmpeg;
        else if (r.install) ff.append('ffmpeg is not installed. To install it, run ', el('code', '', r.install));
        else ff.textContent = 'ffmpeg is not installed. Get it from ffmpeg.org.';
        $('[data-lk-rs-send]').checked = !!r.send;
        var places = Array.isArray(r.places) ? r.places : [];
        var sending = !!r.source;
        var now = $('[data-lk-rs-now]');
        now.hidden = sending;
        now.textContent = r.send ? r.now || 'On. It is starting.' : 'Off. Turn it on with the switch above.';
        $('[data-lk-rs-source]').textContent = sending ? RS_SOURCE[r.source] || r.source : 'Not sending now';
        $('[data-lk-rs-inuse-row]').hidden = !sending;
        $('[data-lk-rs-inuse]').textContent = rate(r.upload_in_use_kbps || 0) + (r.upload_kbps ? ' of ' + rate(r.upload_kbps) : '');
        $('[data-lk-rs-keys-row]').hidden = !sending;
        $('[data-lk-rs-keys]').textContent = RS_KEYS[r.keys] || '';
        $('[data-lk-rs-places]').replaceChildren.apply($('[data-lk-rs-places]'), places.map(function (p) {
            var li = el('li'); var st = el('span', '', RS_STATE[p.state] || p.state || ''); st.setAttribute('data-state', p.state || '');
            li.append(el('b', '', p.place || 'A place'), st);
            var why = [p.state === 'waiting' ? p.waits : p.last_error, p.state === 'retrying' && p.next_try ? 'next try ' + hhmm(p.next_try) : ''].filter(Boolean).join(' · ');
            if (why) li.append(el('small', '', why));
            return li;
        }));
        var warn = $('[data-lk-rs-warn]');
        warn.hidden = !r.warning;
        warn.textContent = r.warning || '';
        var quality = rate(r.quality_kbps || 6000);
        $('[data-lk-rs-fits]').textContent = rs.busy ? 'Testing\u2026 about 8 seconds' : rs.say ? rs.say
            : r.upload_kbps ? 'Your upload: ' + rate(r.upload_kbps) + (r.tested_at ? ', tested ' + ago(r.tested_at) + (ago(r.tested_at) === 'just now' ? '' : ' ago') : '') + '. About ' + (r.fits || 0) + (r.fits === 1 ? ' place' : ' places') + ' at ' + quality + '.'
                : 'No test yet.';
        var test = $('[data-lk-rs-test]');
        test.disabled = rs.busy || sending;
        test.title = sending ? 'Stop sending first: the test would take the upload your places use' : '';
        $('[data-lk-rs-private]').checked = !!r.allow_private;
    }
    $('[data-lk-rs-test]').addEventListener('click', function () {
        if (rs.busy) return;
        rs.busy = true; rs.say = ''; this.disabled = true;
        $('[data-lk-rs-fits]').textContent = 'Testing\u2026 about 8 seconds';
        panelApi('restream/upload-test', 'POST').then(function () { rs.busy = false; load(); }, function (e) {
            rs.busy = false; rs.say = 'The test did not finish: ' + e.message; load();
        });
    });
    $('[data-lk-rs-send]').addEventListener('change', function () {
        var box = this;
        send('restream/send', 'POST', { on: box.checked }).catch(function () { box.checked = !box.checked; });
    });
    $('[data-lk-rs-private]').addEventListener('change', function () {
        var box = this;
        if (box.checked && !window.confirm('Allow places inside your network? Only for a server you run yourself, at home or at work.')) { box.checked = false; return; }
        send('restream/allow-private', 'POST', { on: box.checked }).catch(function () { box.checked = !box.checked; });
    });
    // Once per first-run screen, never on every three-second refresh. A stale reply
    // must not paint a previous machine's settings links, or reopen a dismissed step.
    var pairingRequest = null;
    function pairingWords(first, id) {
        var box = $('[data-lk-pair-words]');
        if (!box) return;
        if (!first) {
            if (pairingRequest) box.replaceChildren();
            pairingRequest = null;
            return;
        }
        if (pairingRequest && pairingRequest.id === id) return;
        var mine = pairingRequest = { id: id };
        box.replaceChildren();
        panelApi('pairing-words').then(function (words) {
            if (pairingRequest !== mine || !words) return;
            var links = el('div', 'lk-pair-links');
            (words.links || []).forEach(function (link) {
                var a = el('a', '', link.text);
                a.href = link.href;
                a.target = '_blank';
                a.rel = 'noopener noreferrer';
                links.append(a);
            });
            box.replaceChildren(el('p', '', words.text), links);
        }).catch(function () {
            if (pairingRequest === mine) box.textContent = 'Pairing explanation unavailable. Check your sharing settings.';
        });
    }
    function draw(s) {
        var m = s.machine || {};
        var running = Array.isArray(s.running) ? s.running : [];
        root.setAttribute('aria-busy', 'false');
        root.setAttribute('data-state', m.paused ? 'paused' : running.length ? 'running' : 'online');
        root.setAttribute('data-needs', m.needs_you ? '1' : '0');
        root.style.setProperty('--fill', String(Math.max(10, 100 - Math.min(running.length, 4) * 22)));
        $('[data-lk-down]').hidden = true;
        settings.clipboard = !!s.clipboard;
        settings.auto_accept = !!s.auto_accept;
        if ($('[data-lk-clipboard]')) $('[data-lk-clipboard]').checked = settings.clipboard;
        if ($('[data-lk-auto-accept]')) $('[data-lk-auto-accept]').checked = settings.auto_accept;
        $('[data-lk-first]').hidden = !s.first_run;
        pairingWords(s.first_run, m.id);
        $('[data-lk-name]').textContent = m.name || 'This computer';
        $('[data-lk-voice]').textContent = 'Voice: ' + (m.voice || 'unavailable');
        drawCodes(s.codes, m);
        $('[data-lk-status]').textContent = m.paused ? 'Paused: nothing runs until you resume'
            : m.needs_you ? (m.needs_you === 1 ? 'Online · something needs you' : 'Online · ' + m.needs_you + ' things need you')
                : running.length ? 'Online · ' + running.length + ' running' : 'Online · ready';
        var pause = $('[data-lk-pause]');
        pause.setAttribute('aria-pressed', m.paused ? 'true' : 'false');
        $('[data-lk-pause-label]').textContent = m.paused ? 'Resume' : 'Pause everything';

        $('[data-lk-run-n]').textContent = running.length ? '(' + running.length + ')' : '';
        $('[data-lk-running]').replaceChildren.apply($('[data-lk-running]'), running.map(function (r) {
            var li = el('li'); var k = el('span', 'lk-kind', KIND[r.kind] || '•'); k.setAttribute('data-kind', r.kind || ''); k.setAttribute('aria-hidden', 'true');
            var t = el('span'); t.append(el('b', '', r.title || 'Working'), el('small', '', [r.detail, r.started_at ? ago(r.started_at) : ''].filter(Boolean).join(' · ')));
            // A row may name its own button: the agent's browser is taken over and given back, not stopped.
            var verb = r.action === 'take' ? 'Take over' : r.action === 'give' ? 'Give back' : 'Stop';
            var stop = el('button', verb === 'Stop' ? 'lk-btn is-stop' : 'lk-btn is-primary', verb); stop.type = 'button'; stop.setAttribute('aria-label', verb + ': ' + (r.title || 'this'));
            stop.addEventListener('click', function () { stop.disabled = true; send('running/' + encodeURIComponent(r.id) + '/stop').catch(function () { stop.disabled = false; }); });
            li.append(k, t, stop); return li;
        }));
        $('[data-lk-running-none]').hidden = running.length > 0;

        var caps = Array.isArray(s.capabilities) ? s.capabilities : [];
        $('[data-lk-caps]').replaceChildren.apply($('[data-lk-caps]'), caps.map(function (c) {
            var li = el('li', 'lk-cap'); var t = el('span'); t.append(el('b', '', c.name || c.id), el('small', '', c.who || ''));
            var sw = el('label', 'lk-switch'); var box = el('input'); box.type = 'checkbox'; box.checked = !!c.on; box.setAttribute('aria-label', c.name || c.id);
            box.addEventListener('change', function () {
                // Terminal and Desktop say what turning them on means, and wait for a yes.
                if (box.checked && c.confirm && !window.confirm(c.confirm)) { box.checked = false; return; }
                send('capabilities/' + encodeURIComponent(c.id), 'POST', { on: box.checked }).catch(function () { box.checked = !box.checked; });
            });
            sw.append(box, el('i')); li.append(t, sw); return li;
        }));
        root.querySelector('[data-lk-sec="caps"]').hidden = caps.length === 0;

        drawRoles(Array.isArray(s.roles) ? s.roles : [], false);
        drawRestream(s.restream);

        var shares = Array.isArray(s.shares) ? s.shares : [];
        $('[data-lk-shares]').replaceChildren.apply($('[data-lk-shares]'), shares.map(function (sh) {
            var li = el('li'); var t = el('span'); t.append(el('b', '', 'Port ' + sh.port), el('small', '', sh.url || ''));
            var copy = el('button', 'lk-btn', 'Copy'); copy.type = 'button';
            copy.addEventListener('click', function () { if (navigator.clipboard) navigator.clipboard.writeText(sh.url || '').then(function () { copy.textContent = 'Copied'; setTimeout(function () { copy.textContent = 'Copy'; }, 1500); }, function () {}); });
            var end = el('button', 'lk-btn is-stop', 'End'); end.type = 'button';
            end.addEventListener('click', function () { send('shares/' + encodeURIComponent(sh.port), 'DELETE'); });
            li.append(t, copy, end); return li;
        }));

        var gpu = s.gpu;
        root.querySelector('[data-lk-sec="gpu"]').hidden = !gpu;
        if (gpu) {
            $('[data-lk-gpu-name]').textContent = [gpu.name, gpu.vram_gb ? gpu.vram_gb + ' GB' : ''].filter(Boolean).join(' · ');
            $('[data-lk-models]').replaceChildren.apply($('[data-lk-models]'), (gpu.models || []).map(function (mo) {
                var li = el('li'); var t = el('span'); t.append(el('b', '', mo.name), el('small', '', mo.loaded ? 'Loaded' : 'Installed'));
                li.append(t, el('span', 'lk-tps', mo.tps ? mo.tps + ' tok/s' : '')); return li;
            }));
        }

        var devices = Array.isArray(s.devices) ? s.devices : [];
        $('[data-lk-devices]').replaceChildren.apply($('[data-lk-devices]'), devices.map(function (d) {
            var li = el('li', (d.online ? 'is-on' : '') + (d.here ? ' is-here' : ''));
            li.append(el('b', '', d.name || 'A device'), el('small', '', (d.here ? 'This one · ' : '') + (d.online ? 'Online' : 'Offline') + (d.kind ? ' · ' + d.kind : '')));
            return li;
        }));
        root.querySelector('[data-lk-sec="devices"]').hidden = devices.length === 0;

        var act = Array.isArray(s.activity) ? s.activity.slice(0, 30) : [];
        $('[data-lk-activity]').replaceChildren.apply($('[data-lk-activity]'), act.map(function (a) {
            var li = el('li'); var t = el('time', '', hhmm(a.at)); t.setAttribute('datetime', a.at || ''); li.append(t, el('span', '', a.text || ''));
            // An accepted job's receipt: Watch opens its Codes task, Stop (while it runs) stops the job that receipt accepted;
            // the Link refuses it once a later job holds the same id.
            var acts = el('span', 'lk-act-links');
            if (a.watch && /^https:\/\/openvibe\.codes\//.test(a.watch)) {
                var w = el('a', 'lk-btn', 'Watch'); w.href = a.watch; w.target = '_blank'; w.rel = 'noopener'; w.setAttribute('aria-label', 'Watch this job');
                acts.append(w);
            }
            if (a.stop) {
                var stop = el('button', 'lk-btn is-stop', 'Stop'); stop.type = 'button'; stop.setAttribute('aria-label', 'Stop this job');
                stop.addEventListener('click', function () { stop.disabled = true; send('running/' + encodeURIComponent(a.stop) + '/stop').catch(function () { stop.disabled = false; }); });
                acts.append(stop);
            }
            if (acts.childNodes.length) li.append(acts);
            return li;
        }));
        $('[data-lk-activity-none]').hidden = act.length > 0;

        var earn = $('[data-lk-earn]');
        earn.hidden = !(s.earnings_today && s.earnings_today.coins);
        if (net.data) drawNetwork();
        if (!earn.hidden) earn.textContent = 'Earned today: ' + Number(s.earnings_today.coins).toLocaleString() + ' OpenCoins';
    }
    // Your private network (read-only): the owner's other machines and the current grants with this one, read from
    // Network every 30 s while visible. A failed read clears the list and says so: it is never shown as "none", and a
    // late answer never replaces a newer one. A grant whose end passes between reads is dropped at the next draw.
    var NET_SCOPE = { agent: 'message agents', send: 'send files', screen: 'watch the screen', desk: 'use a private desk', computer: 'control it', worker: 'run jobs' };
    var net = { data: null, error: '', asked: 0, shown: 0, busy: false };
    function netUntil(iso) {
        if (iso == null) return 'until you take it back';
        var left = (Date.parse(iso) - Date.now()) / 60000;
        return left < 60 ? Math.ceil(left) + ' min left' : left < 1440 ? Math.floor(left / 60) + ' h ' + Math.floor(left % 60) + ' min left' : 'until ' + new Date(iso).toLocaleDateString();
    }
    function drawNetwork() {
        var list = $('[data-lk-net]'), note = $('[data-lk-net-say]');
        var machines = net.data && Array.isArray(net.data.machines) ? net.data.machines : [];
        list.replaceChildren.apply(list, machines.map(function (m) {
            var li = el('li', m.online && !m.not_listed ? 'is-on' : '');
            li.append(el('b', '', m.not_listed ? 'A machine not on your list' : (m.name || 'A machine with no name')));
            li.append(el('small', '', m.not_listed ? m.id + ' · a grant connects it' : (m.online ? 'Online' : 'Offline') + ' when Network last saw it'));
            var grants = (Array.isArray(m.grants) ? m.grants : []).filter(function (g) { return g.expires_at == null || Date.parse(g.expires_at) > Date.now(); });
            var ul = el('ul');
            var rows = grants.map(function (g) {
                var what = (g.scopes || []).map(function (sc) { return NET_SCOPE[sc]; }).filter(Boolean).join(', ');
                return el('li', '', (g.direction === 'in' ? 'It may use this computer: ' : 'This computer may use it: ') + what + ' · ' + netUntil(g.expires_at));
            });
            // Network lists only its newest grants, ended ones too: past that cap an older grant may still connect it,
            // so a machine with none listed is never called not connected.
            if (m.grants_incomplete) rows.push(el('li', 'is-none', grants.length ? 'More grants may exist: Network\'s list was cut off' : 'No current grant among those Network listed; an older one may still connect it'));
            else if (!grants.length) rows.push(el('li', 'is-none', 'Not connected to this computer'));
            ul.append.apply(ul, rows);
            li.append(ul);
            return li;
        }));
        var cut = !!(net.data && net.data.grants_incomplete);
        note.hidden = machines.length > 0 && !cut;
        note.textContent = net.error ? 'Could not list your private network: ' + net.error
            : !net.data ? 'Loading your machines…'
            : cut ? 'Network listed only this computer\'s newest 100 grants, so an older grant that still connects a machine may be missing.'
            : 'No other machine is on your list, and no grant connects this computer to another.';
    }
    function loadNetwork() {
        if (net.busy) return;
        net.busy = true;
        var n = ++net.asked;
        panelApi('network').then(function (body) {
            if (n < net.shown) return;
            net.shown = n; net.data = body || { machines: [] }; net.error = '';
        }, function (e) {
            if (n < net.shown) return;
            net.shown = n; net.data = null; net.error = e.message || 'Link did not answer';
        }).then(function () { net.busy = false; drawNetwork(); });
    }
    function down() {
        root.setAttribute('aria-busy', 'false');
        root.setAttribute('data-state', 'down');
        $('[data-lk-status]').textContent = 'Not connected';
        $('[data-lk-voice]').textContent = 'Voice: unavailable';
        $('[data-lk-down]').hidden = false;
        drawRoles(lastRoles, true);
    }
    var timer = 0;
    // Loads overlap (the 3 s tick, a tab coming back, every write): only an answer newer than the one shown is drawn,
    // so an older snapshot that arrives late never puts back what the daemon has since changed.
    var asked = 0, shown = 0;
    function load() {
        var n = ++asked;
        return fetch('/panel/api/state', { credentials: 'same-origin', headers: { 'X-Link-Panel': token } })
            .then(function (r) { if (!r.ok) throw new Error(String(r.status)); return r.json(); })
            .then(function (s) { if (n > shown) { shown = n; draw(s); } })
            .catch(function () { if (n >= shown) { shown = n; down(); } });
    }
    // The first run: the uses ticked, or Not now; the daemon then turns on what each says and stops asking.
    $('[data-lk-first-form]').addEventListener('submit', function (e) {
        e.preventDefault();
        var uses = Array.prototype.map.call(this.querySelectorAll('input[name=use]:checked'), function (i) { return i.value; });
        send('first-run', 'POST', { uses: uses });
    });
    $('[data-lk-first-skip]').addEventListener('click', function () { send('first-run', 'POST', { uses: [], skip: true }); });
    $('[data-lk-pause]').addEventListener('click', function () { var on = this.getAttribute('aria-pressed') !== 'true'; send('pause', 'POST', { paused: on }); });
    $('[data-lk-share-form]').addEventListener('submit', function (e) {
        e.preventDefault(); var port = Number(this.port.value);
        if (!(port >= 1 && port <= 65535)) return;
        var f = this; send('shares', 'POST', { port: port }).then(function () { f.reset(); });
    });
    var drop = $('[data-lk-drop]'), say = $('[data-lk-drop-say]'), targetSelect = $('[data-lk-send-target]');
    var sendKey = null, lockerModule = null;
    var settings = { clipboard: false, auto_accept: false };
    function panelApi(path, method, body) {
        return fetch('/panel/api/' + path, { method: method || 'GET', headers: Object.assign({ 'X-Link-Panel': token }, body ? { 'Content-Type': 'application/json' } : {}),
            body: body ? JSON.stringify(body) : undefined, credentials: 'same-origin' }).then(function (r) {
            if (!r.ok) return r.json().catch(function () { return {}; }).then(function (x) { throw new Error(x.error || 'Link said ' + r.status); });
            return r.status === 204 ? null : r.json();
        });
    }
    function base64(bytes) { var s = ''; for (var i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode.apply(null, bytes.subarray(i, i + 0x8000)); return btoa(s); }
    function unbase64(s) { var raw = atob(s), out = new Uint8Array(raw.length); for (var i = 0; i < raw.length; i++) out[i] = raw.charCodeAt(i); return out; }
    function packed(name, mime, data, kind) {
        var info = { name: name, mime: mime || 'application/octet-stream' };
        if (kind) info.kind = kind;
        var meta = new TextEncoder().encode(JSON.stringify(info));
        var out = new Uint8Array(4 + meta.length + data.length); new DataView(out.buffer).setUint32(0, meta.length); out.set(meta, 4); out.set(data, 4 + meta.length); return out;
    }
    function moduleLocker() { return lockerModule || (lockerModule = import('https://openvibe.link/locker.mjs').then(function (m) { return m.locker; })); }
    function loadTargets() {
        panelApi('send/targets').then(function (body) {
            var old = targetSelect.value; targetSelect.replaceChildren(new Option('Choose one of your machines', ''));
            (body.machines || []).forEach(function (m) { var opt = new Option(m.name + (m.online ? '' : ' (offline)'), m.id); opt.dataset.publicKey = JSON.stringify(m.public_key); targetSelect.add(opt); });
            if (old) targetSelect.value = old;
            if (targetSelect.options.length === 1) say('Open Link on another paired machine to turn on receiving.');
        }).catch(function (e) { if (targetSelect.options.length === 1) { targetSelect.replaceChildren(new Option('No receiving machine is ready', '')); say(e.message); } });
    }
    function sendPayload(name, mime, data, kind) {
        var opt = targetSelect.options[targetSelect.selectedIndex];
        if (!opt || !opt.value) { say('Choose one of your machines first.'); return Promise.resolve(); }
        if (data.length > 20 * 1024 * 1024) { say('Choose a file smaller than 20 MB for now.'); return Promise.resolve(); }
        say('Encrypting on this computer…');
        return moduleLocker().then(function (locker) {
            var publicKey = JSON.parse(opt.dataset.publicKey || '{}');
            var content = packed(name, mime, data, kind);
            return locker.seal(content, { lock: 'people', keys: [{ subject: { type: 'link', id: opt.value }, publicKey: publicKey }] }).then(function (sealed) {
                say('Sending encrypted data…');
                return panelApi('files', 'POST', { target_node: opt.value, envelope: base64(sealed.bytes) });
            });
        }).then(function () { say('Sent. The receiving machine will ask before saving it.'); loadTargets(); })
            .catch(function (e) { say(e.message || 'Link could not send this item.'); });
    }
    function sendFile(file) { return file.arrayBuffer().then(function (b) { return sendPayload(file.name, file.type, new Uint8Array(b)); }); }
    function sendNote() { var text = $('[data-lk-send-note]').value; if (!text.trim()) { say('Write a note first.'); return; } sendPayload('note.txt', 'text/plain;charset=utf-8', new TextEncoder().encode(text)).then(function () { $('[data-lk-send-note]').value = ''; }); }
    function saveFile(info, fileBytes, id) {
        var safeName = String(info.name || 'received-file').replace(/[\\/:*?"<>|\u0000-\u001f]/g, '_').slice(0, 180) || 'received-file';
        var url = URL.createObjectURL(new Blob([fileBytes], { type: info.mime || 'application/octet-stream' }));
        var a = document.createElement('a'); a.href = url; a.download = safeName; a.click(); setTimeout(function () { URL.revokeObjectURL(url); }, 30000);
        return panelApi('files/' + encodeURIComponent(id) + '/complete', 'POST', {}).then(function () { say('Accepted. Your browser saved ' + safeName + ' to Downloads.'); });
    }
    // While the window moves clipboard text by hand, the daemon's automatic sync waits, so the same text is not sent
    // twice and nothing is written over it. The window renews the pause every 10 seconds while it works, so a slow relay
    // does not outlast it; the daemon ends it by itself 30 seconds after the last renewal, and after 2 minutes at most.
    function withClipboardHold(work) {
        return panelApi('send/clipboard-hold', 'POST', {}).then(function (h) {
            var path = 'send/clipboard-hold/' + encodeURIComponent(h.hold);
            var renew = setInterval(function () { panelApi(path, 'POST', {}).catch(function () { clearInterval(renew); }); }, 10000);
            function done() { clearInterval(renew); return panelApi(path, 'DELETE').catch(function () {}); }
            return Promise.resolve(path).then(work).then(function (v) { return done().then(function () { return v; }); },
                function (e) { return done().then(function () { throw e; }); });
        });
    }
    function downloadAccepted(item) {
        return settings.clipboard ? withClipboardHold(function (hold) { return openAccepted(item, hold); }) : openAccepted(item, '');
    }
    // The window finishes a received clipboard item only when Link saw the clipboard change: the change count is read
    // just before the write and checked after it (or, where the system keeps none, the text must read back the same).
    // A browser that says "written" is not enough; without a yes the item stays waiting and the sender keeps waiting.
    // Where Link cannot look at the clipboard at all ("checked": false), the text is saved as a file instead, as when
    // the browser refuses the write, so the item does not wait however often the person clicks Accept.
    function writeClipboard(hold, text) {
        return panelApi(hold + '/before', 'POST', {}).then(function () {
            return navigator.clipboard.writeText(text).then(function () {
                return panelApi(hold + '/landed', 'POST', { text: text }).then(function (r) {
                    if (r && r.checked === false) return 'unchecked';
                    if (!r || r.landed !== true) throw new Error('Link could not see the text on this computer\'s clipboard. It is still waiting: try Accept again.');
                });
            }, function () { return 'refused'; });
        });
    }
    function openAccepted(item, hold) {
        var path = 'files/' + encodeURIComponent(item.id);
        return Promise.all([moduleLocker(), panelApi('send/key'), panelApi(path + '/accept', 'POST', {})]).then(function (parts) {
            var locker = parts[0], own = parts[1], envelope = unbase64(parts[2].envelope || '');
            if (!envelope.length) throw new Error('The encrypted item is no longer waiting.');
            return locker.open(envelope, { privateKey: own.private_key.privateKey || own.private_key, subject: own.subject });
        }).then(function (bytes) {
            var view = bytes instanceof Uint8Array ? bytes : new Uint8Array(bytes), n = new DataView(view.buffer, view.byteOffset, view.byteLength).getUint32(0);
            if (n < 2 || n > view.length - 4) throw new Error('The encrypted item is incomplete.');
            var info = JSON.parse(new TextDecoder().decode(view.subarray(4, 4 + n))), fileBytes = view.subarray(4 + n);
            if (info.kind === 'clipboard' && hold && navigator.clipboard && navigator.clipboard.writeText) {
                return writeClipboard(hold, new TextDecoder().decode(fileBytes)).then(function (refused) {
                    if (refused) return saveFile(info, fileBytes, item.id);
                    return panelApi('files/' + encodeURIComponent(item.id) + '/complete', 'POST', {}).then(function () {
                        say('Copied text from ' + (item.sender_name || 'your machine') + ' to this computer\'s clipboard.');
                    });
                });
            }
            return saveFile(info, fileBytes, item.id);
        });
    }
    function size(bytes) {
        var n = Number(bytes) || 0;
        return n < 1024 ? n + ' B' : n < 1048576 ? Math.round(n / 1024) + ' KB' : (n / 1048576).toFixed(1) + ' MB';
    }
    function loadInbox() {
        panelApi('send/inbox').then(function (body) {
            var list = $('[data-lk-send-inbox]');
            // Auto-accept runs in the daemon, even when this window is closed; doing it here too would save twice.
            list.replaceChildren.apply(list, (body.items || []).map(function (item) {
                var li = el('li', 'lk-send-item'), label = el('span', '', 'Encrypted item from ' + (item.sender_name || 'your machine') + ' · ' + size(item.bytes) + ' · ' + ago(item.created_at));
                var actions = el('div'), accept = el('button', '', 'Accept'), decline = el('button', '', 'Decline');
                accept.type = decline.type = 'button';
                accept.addEventListener('click', function () { accept.disabled = true; say('Opening the encrypted item…'); downloadAccepted(item).catch(function (e) { accept.disabled = false; say(e.message || 'The item could not be opened. It is still waiting.'); }); });
                decline.addEventListener('click', function () { decline.disabled = true; panelApi('files/' + encodeURIComponent(item.id) + '/decline', 'POST', {}).then(loadInbox).catch(function (e) { decline.disabled = false; say(e.message); }); });
                actions.append(accept, decline); li.append(label, actions); return li;
            }));
        }).catch(function () {});
    }
    var dropTarget = $('[data-lk-drop]');
    ['dragenter', 'dragover'].forEach(function (t) { drop.addEventListener(t, function (e) { e.preventDefault(); drop.classList.add('is-over'); }); });
    ['dragleave', 'drop'].forEach(function (t) { drop.addEventListener(t, function () { drop.classList.remove('is-over'); }); });
    dropTarget.addEventListener('drop', function (e) { e.preventDefault(); if (e.dataTransfer.files[0]) sendFile(e.dataTransfer.files[0]); });
    $('[data-lk-files]').addEventListener('change', function () { if (this.files[0]) sendFile(this.files[0]); this.value = ''; });
    $('[data-lk-send-note-button]').addEventListener('click', sendNote);
    if ($('[data-lk-clipboard]')) $('[data-lk-clipboard]').addEventListener('change', function () { send('clipboard', 'POST', { on: this.checked }); });
    if ($('[data-lk-auto-accept]')) $('[data-lk-auto-accept]').addEventListener('change', function () { send('send/auto-accept', 'POST', { on: this.checked }); });
    if ($('[data-lk-clipboard-button]')) $('[data-lk-clipboard-button]').addEventListener('click', function () {
        if (!settings.clipboard) { say('Turn on sharing copied text first.'); return; }
        if (!navigator.clipboard || !navigator.clipboard.readText) { say('This browser does not let Link read the clipboard.'); return; }
        navigator.clipboard.readText().then(function (text) {
            if (!text.trim()) { say('There is no text on this computer\'s clipboard.'); return; }
            return withClipboardHold(function () { return sendPayload('clipboard.txt', 'text/plain;charset=utf-8', new TextEncoder().encode(text), 'clipboard'); })
                .catch(function (e) { say(e.message || 'Link could not send the clipboard.'); });
        }, function () { say('Link could not read the clipboard. Click the page and try again.'); });
    });
    // Lend this machine: the lends kept here, each with what it allows, whether it carries anything now, and End now.
    function lendLine(l) {
        var bits = [l.places + (l.places === 1 ? ' place' : ' places'), l.upload_kbps ? (l.upload_kbps / 1000) + ' Mbit/s' : 'no upload limit of its own'];
        if (l.hours) bits.push(l.hours.replace('-', ' to '));
        if (l.until && Date.parse(l.until) > 0) bits.push('ends ' + new Date(l.until).toLocaleString([], { dateStyle: 'medium', timeStyle: 'short' }));
        return bits.join(' · ');
    }
    function lendSay(t) { $('[data-lk-lend-say]').textContent = t; }
    function loadLends() {
        return panelApi('restream/lends').then(function (body) {
            var lends = (body && body.lends) || [];
            $('[data-lk-lends]').replaceChildren.apply($('[data-lk-lends]'), lends.map(function (l) {
                var li = el('li'), text = el('span');
                text.append(el('b', null, 'Lent to ' + l.to), el('small', null, lendLine(l)), el('small', null, l.open ? 'Their places may go out from here now.' : 'Nothing goes out for them now: ' + l.why + '.'));
                var end = el('button', 'lk-btn is-stop', 'End now');
                end.type = 'button';
                end.addEventListener('click', function () {
                    end.disabled = true;
                    panelApi('restream/lends/' + encodeURIComponent(l.to), 'DELETE').then(function () { lendSay('Ended. ' + l.to + '\'s places stop within a few seconds.'); return loadLends(); })
                        .catch(function (e) { end.disabled = false; lendSay(e.message); });
                });
                li.append(text, end);
                return li;
            }));
        }, function (e) { lendSay('Could not read the lends here: ' + (e.message || 'Link did not answer')); });
    }
    $('[data-lk-lend-form]').addEventListener('submit', function (e) {
        e.preventDefault();
        var f = this, from = f.from.value, to = f.until_hour.value;
        if (!from !== !to) { lendSay('Give both hours, or neither for any hour.'); return; }
        var lend = { to: f.to.value.trim().replace(/^@/, '').toLowerCase(), places: Number(f.places.value), upload_kbps: Math.round(Number(f.upload.value || 0) * 1000),
            hours: from ? from + '-' + to : '' };
        if (f.ends.value) lend.until = new Date(f.ends.value).toISOString();
        panelApi('restream/lends', 'POST', lend).then(function () { lendSay('Lent to ' + lend.to + '. End it here at any time.'); f.reset(); return loadLends(); })
            .catch(function (e) { lendSay(e.message); });
    });
    loadLends(); setInterval(function () { if (document.visibilityState === 'visible') loadLends(); }, 30000);
    loadNetwork(); setInterval(function () { if (document.visibilityState === 'visible') loadNetwork(); }, 30000);
    loadTargets(); loadInbox(); setInterval(function () { if (document.visibilityState === 'visible') { loadTargets(); loadInbox(); } }, 3000);
    function tick() { if (document.visibilityState === 'visible') load(); }
    load();
    timer = setInterval(tick, 3000);
    document.addEventListener('visibilitychange', tick);
})();
