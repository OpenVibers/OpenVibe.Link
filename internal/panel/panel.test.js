// The window's roles, run in the real ui/panel.js against a small stand-in DOM: each of the five states is said in
// words, an older state answer that arrives after a newer one is not drawn, and when Link stops answering the last
// roles stay shown as unknown (nothing still claims to be on); and the private network never calls a machine not
// connected when Network's grant list was cut off. Run: node --test internal/panel/panel.test.js
'use strict';
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'ui', 'panel.js'), 'utf8');

class El {
    constructor(tag) { this.tagName = tag; this.children = []; this.attrs = {}; this.hidden = false; this.className = ''; this.own = ''; this.listeners = {}; this.style = { setProperty() {} }; this.classList = { add() {}, remove() {} }; this.dataset = {}; this.value = ''; this.checked = false; }
    get textContent() { return this.own + this.children.map((c) => c.textContent).join(''); }
    set textContent(t) { this.own = String(t); this.children = []; }
    get options() { return this.children; }
    append(...c) { for (const x of c) this.children.push(typeof x === 'string' ? Object.assign(new El('#text'), { own: x }) : x); }
    replaceChildren(...c) { this.children = c; }
    add(o) { this.children.push(o); }
    setAttribute(k, v) { this.attrs[k] = String(v); }
    getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
    addEventListener(t, f) { (this.listeners[t] = this.listeners[t] || []).push(f); }
    querySelectorAll() { return []; }
    reset() {}
}

// The window, with fetch answered by the test: every state load waits until the test settles it.
function windowUnderTest(network, lends) {
    const found = new Map();
    const root = new El('main');
    root.querySelector = (sel) => { if (!found.has(sel)) found.set(sel, new El('x')); return found.get(sel); };
    const docListeners = {};
    const loads = [], notices = [], posts = [];
    const sandbox = {
        document: {
            querySelector: (sel) => (sel === '.lk' ? root : null),
            createElement: (tag) => new El(tag),
            createTextNode: (t) => Object.assign(new El('#text'), { own: String(t) }),
            addEventListener: (t, f) => { (docListeners[t] = docListeners[t] || []).push(f); },
            visibilityState: 'visible',
        },
        location: { hash: '#t=abcdefghijklmnopqrstuvwxyz012345' },
        navigator: {},
        window: { confirm: () => false },
        Option: function Option(text, value) { const o = new El('option'); o.own = text; o.value = value; return o; },
        setInterval: () => 0,
        setTimeout: () => 0,
        fetch: (url, init) => {
            if (url.startsWith('/panel/api/restream/lends') && !lends) return new Promise(() => {}); // the lends load: not the upload test
            if (url.startsWith('/panel/api/restream/lends')) { lends.asked.push([(init && init.method) || 'GET', url, init && init.body]); return Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(lends.answer) }); }
            if (url === '/panel/api/pairing-words') return new Promise(resolve => notices.push(body => resolve({ ok: true, json: async () => body })));
            if (url === '/panel/api/network' && network) return Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(network) });
            if (url !== '/panel/api/state') { if (url.startsWith('/panel/api/restream/')) posts.push(url); return new Promise(() => {}); }
            return new Promise((resolve, reject) => loads.push({
                answer: (state) => resolve({ ok: true, status: 200, json: () => Promise.resolve(state) }),
                fail: () => reject(new Error('connection refused')),
            }));
        },
        Promise, Error, Date, Number, String, Array, Object, JSON, Math, isFinite, isNaN,
    };
    vm.runInNewContext(source, sandbox, { filename: 'panel.js' });
    const roles = () => found.get('[data-lk-roles]').children.map((li) => ({ state: li.getAttribute('data-state'), on: li.className === 'is-on', text: li.textContent }));
    return {
        loads, notices, posts,
        q: (sel) => root.querySelector(sel),
        words: () => root.querySelector('[data-lk-pair-words]'),
        roles,
        voice: () => root.querySelector("[data-lk-voice]").textContent,
        rolesHidden: () => found.get('[data-lk-sec="roles"]').hidden,
        network: () => found.get('[data-lk-net]').children.map((li) => li.children.map((c) => (c.tagName === 'ul' ? c.children.map((g) => g.textContent) : c.textContent))),
        networkSay: () => { const p = found.get('[data-lk-net-say]'); return p.hidden ? '' : p.textContent; },
        refresh: () => docListeners.visibilitychange.forEach((f) => f()),
        lendForm: () => found.get('[data-lk-lend-form]'),
        lends: () => found.get('[data-lk-lends]').children,
        lendSay: () => found.get('[data-lk-lend-say]').textContent,
    };
}
const settle = () => new Promise((resolve) => setImmediate(resolve));
const role = (id, state, note) => ({ id, name: id, state, on: state === 'on', note });

test('each role state is said in its own words, and only "on" is drawn as on', async () => {
    const w = windowUnderTest();
    w.loads[0].answer({ machine: { name: 'x' }, roles: [
        role('codes.worker', 'on', 'On here'),
        role('desks.host', 'configured', 'Set up here, but the driver is starting'),
        role('ai.host', 'off', 'Paused on this computer: nothing runs until you resume'),
        role('bot.robot', 'assigned', 'No robot driver is set up on this computer'),
        role('nope.nope', 'unknown', 'This version of Link does not know this role'),
    ] });
    await settle();
    assert.equal(w.rolesHidden(), false);
    assert.deepEqual(w.roles(), [
        { state: 'on', on: true, text: 'codes.workerOn here' },
        { state: 'configured', on: false, text: 'desks.hostSet up, not ready · Set up here, but the driver is starting' },
        { state: 'off', on: false, text: 'ai.hostOff here · Paused on this computer: nothing runs until you resume' },
        { state: 'assigned', on: false, text: 'bot.robotNot set up here · No robot driver is set up on this computer' },
        { state: 'unknown', on: false, text: 'nope.nopeUnknown · This version of Link does not know this role' },
    ]);
});

test('a role with no state it knows, even one that says on, is not drawn as on', async () => {
    const w = windowUnderTest();
    w.loads[0].answer({ roles: [{ id: 'codes.worker', name: 'Runs your coding jobs', on: true, note: 'On here' }] });
    await settle();
    assert.deepEqual(w.roles().map((r) => [r.state, r.on]), [['unknown', false]]);
});

test('an older state that arrives after a newer one is not drawn', async () => {
    const w = windowUnderTest();
    w.refresh();
    assert.equal(w.loads.length, 2);
    w.loads[1].answer({ roles: [role('codes.worker', 'off', 'Off in this computer\u2019s settings')] });
    await settle();
    w.loads[0].answer({ roles: [role('codes.worker', 'on', 'On here')] });
    await settle();
    assert.deepEqual(w.roles().map((r) => [r.state, r.on]), [['off', false]]);
    // And an older load that fails after a newer one answered does not mark the window down.
    w.refresh();
    w.refresh();
    w.loads[3].answer({ roles: [role('codes.worker', 'on', 'On here')] });
    await settle();
    w.loads[2].fail();
    await settle();
    assert.deepEqual(w.roles().map((r) => [r.state, r.on]), [['on', true]]);
});

test('when Link stops answering, the last roles stay shown as unknown, not on', async () => {
    const w = windowUnderTest();
    w.loads[0].answer({ roles: [role('codes.worker', 'on', 'On here'), role('bot.robot', 'assigned', 'No robot driver is set up on this computer')] });
    await settle();
    w.refresh();
    w.loads[1].fail();
    await settle();
    assert.equal(w.rolesHidden(), false);
    assert.deepEqual(w.roles(), [
        { state: 'unknown', on: false, text: 'codes.workerUnknown · Last known: Link is not answering' },
        { state: 'unknown', on: false, text: 'bot.robotUnknown · Last known: Link is not answering' },
    ]);
    // Back again: the daemon's answer is drawn as it says.
    w.refresh();
    w.loads[2].answer({ roles: [role('codes.worker', 'on', 'On here')] });
    await settle();
    assert.deepEqual(w.roles().map((r) => [r.state, r.on]), [['on', true]]);
});

test('a machine with no listed grant is not connected, unless Network\'s grant list was cut off', async () => {
    const nas = { id: 'lnk_nas', name: 'NAS', online: true, grants: [] };
    const pi = { id: 'lnk_pi', name: 'Pi', online: false, grants: [{ id: 'grt_1', direction: 'in', scopes: ['send'], expires_at: null }] };
    const whole = windowUnderTest({ machines: [nas, pi], grants_incomplete: false });
    await settle();
    assert.deepEqual(whole.network(), [
        ['NAS', 'Online when Network last saw it', ['Not connected to this computer']],
        ['Pi', 'Offline when Network last saw it', ['It may use this computer: send files · until you take it back']],
    ]);
    assert.equal(whole.networkSay(), '');

    const cut = windowUnderTest({ machines: [{ ...nas, grants_incomplete: true }, { ...pi, grants_incomplete: true }], grants_incomplete: true });
    await settle();
    assert.deepEqual(cut.network(), [
        ['NAS', 'Online when Network last saw it', ['No current grant among those Network listed; an older one may still connect it']],
        ['Pi', 'Offline when Network last saw it', ['It may use this computer: send files · until you take it back', 'More grants may exist: Network\'s list was cut off']],
    ]);
    assert.match(cut.networkSay(), /newest 100 grants/);

    const none = windowUnderTest({ machines: [], grants_incomplete: true });
    await settle();
    assert.deepEqual(none.network(), []);
    assert.doesNotMatch(none.networkSay(), /no grant connects/);
    assert.match(none.networkSay(), /may be missing/);
});

test('voice status shows the local call word, replaces it on stop, and forgets it on disconnect', async () => {
    const w = windowUnderTest();
    w.loads[0].answer({ machine: { voice: 'set to listen for “hey desk”' } });
    await settle();
    assert.equal(w.voice(), 'Voice: set to listen for “hey desk”');
    w.refresh();
    w.refresh();
    w.loads[2].answer({ machine: { voice: 'paused by stop' } });
    await settle();
    w.loads[1].answer({ machine: { voice: 'set to listen for “old word”' } });
    await settle();
    assert.equal(w.voice(), 'Voice: paused by stop');
    w.refresh();
    w.loads[3].fail();
    await settle();
    assert.equal(w.voice(), 'Voice: unavailable');
    w.refresh();
    w.loads[4].answer({ machine: {} }); // Older daemon supplies no voice state.
    await settle();
    assert.equal(w.voice(), 'Voice: unavailable');
});

test('first run shows the current public pairing line and links, not a late answer', async () => {
    const w = windowUnderTest();
    const state = id => ({ first_run: true, machine: { id } });
    w.loads[0].answer(state('one')); await settle();
    assert.equal(w.notices.length, 1);
    w.refresh(); w.loads[1].answer(state('two')); await settle();
    const href = 'https://openvibe.link/#browsing';
    w.notices[1]({ text: 'Use <this> connection.', links: [{ text: 'connection', href }] });
    await settle();
    w.notices[0]({ text: 'Old machine' }); await settle();
    assert.equal(w.words().children[0].textContent, 'Use <this> connection.');
    assert.equal(w.words().children[1].children[0].href, href);
    assert.equal(w.words().children[1].children[0].textContent, 'connection');
    w.refresh(); w.loads[2].answer(state('two')); await settle();
    assert.equal(w.notices.length, 2, 'ordinary panel polling does not refetch the notice');
    w.refresh(); w.loads[3].answer({ first_run: false }); await settle();
    assert.equal(w.words().textContent, '');
});

test('Lend this machine: each lend says what it allows and whether it carries now, and ends at once', async () => {
    const lends = { asked: [], answer: { lends: [{ to: 'sam', places: 2, upload_kbps: 6000, hours: '18:00-23:00', until: '0001-01-01T00:00:00Z', open: false, why: 'outside the hours it is lent (18:00-23:00)' }] } };
    const w = windowUnderTest(null, lends);
    await settle();
    const [li] = w.lends();
    assert.match(li.textContent, /^Lent to sam2 places · 6 Mbit\/s · 18:00 to 23:00Nothing goes out for them now: outside the hours it is lent \(18:00-23:00\)\.End now$/);
    li.children[1].listeners.click[0]();
    await settle();
    assert.deepEqual(lends.asked.at(-2).slice(0, 2), ['DELETE', '/panel/api/restream/lends/sam']);
    assert.equal(w.lendSay(), 'Ended. sam\'s places stop within a few seconds.');

    const field = (value) => ({ value });
    const form = Object.assign(w.lendForm(), { to: field(' @Sam '), places: field('3'), upload: field('2.5'), from: field('18:00'), until_hour: field(''), ends: field('') });
    form.listeners.submit[0].call(form, { preventDefault() {} });
    assert.equal(w.lendSay(), 'Give both hours, or neither for any hour.');
    form.until_hour.value = '23:00';
    const before = lends.asked.length;
    form.listeners.submit[0].call(form, { preventDefault() {} });
    await settle();
    const [method, url, sent] = lends.asked[before];
    assert.deepEqual([method, url, JSON.parse(sent)], ['POST', '/panel/api/restream/lends', { to: 'sam', places: 3, upload_kbps: 2500, hours: '18:00-23:00' }]);
    assert.equal(w.lendSay(), 'Lent to sam. End it here at any time.');
});

test('restream: the places in words, the warning before start, and a test that runs only on its button', async () => {
    const w = windowUnderTest();
    w.loads[0].answer({ restream: { install: 'sudo apt install ffmpeg', quality_kbps: 6000, allow_private: false } });
    await settle();
    assert.equal(w.q('[data-lk-sec="restream"]').hidden, false);
    assert.equal(w.q('[data-lk-rs-ffmpeg]').textContent, 'ffmpeg is not installed. To install it, run sudo apt install ffmpeg');
    assert.equal(w.q('[data-lk-rs-source]').textContent, 'Not sending now');
    assert.equal(w.q('[data-lk-rs-keys-row]').hidden, true);
    assert.equal(w.q('[data-lk-rs-fits]').textContent, 'No test yet.');
    assert.equal(w.q('[data-lk-rs-warn]').hidden, true);
    assert.deepEqual(w.posts, [], 'drawing never starts the test');

    w.refresh();
    w.loads[1].answer({ restream: {
        ffmpeg: '/usr/bin/ffmpeg', source: 'openvibe', keys: 'sealed', upload_in_use_kbps: 12000, upload_kbps: 20000, quality_kbps: 6000, fits: 2,
        warning: '3 places are on, and your upload carries about 2 at 6 Mbit/s. Turn some off before you start, or the last ones will stutter.',
        places: [{ place: 'Twitch', state: 'live' }, { place: 'Kick', state: 'retrying', last_error: 'the place refused the key' }, { place: 'Home', state: 'refused' },
            { place: 'YouTube', state: 'waiting', waits: 'waits: at most 3 places (set on this machine)', last_error: 'the place closed the stream' }],
    } });
    await settle();
    assert.equal(w.q('[data-lk-rs-source]').textContent, 'Your stream on OpenVibe');
    assert.equal(w.q('[data-lk-rs-inuse]').textContent, '12 Mbit/s of 20 Mbit/s');
    assert.equal(w.q('[data-lk-rs-keys]').textContent, 'Sealed for this run');
    assert.deepEqual(w.q('[data-lk-rs-places]').children.map((li) => li.textContent), ['TwitchLive', 'KickTrying againthe place refused the key', 'HomeRefused',
        'YouTubeWaitingwaits: at most 3 places (set on this machine)']);
    assert.equal(w.q('[data-lk-rs-warn]').hidden, false);
    assert.match(w.q('[data-lk-rs-warn]').textContent, /before you start/);
    assert.match(w.q('[data-lk-rs-fits]').textContent, /^Your upload: 20 Mbit\/s\. About 2 places at 6 Mbit\/s\.$/);
    assert.equal(w.q('[data-lk-rs-test]').disabled, true, 'no test while sending');

    w.refresh();
    w.loads[2].answer({ restream: { ffmpeg: '/usr/bin/ffmpeg', source: 'here', keys: 'here', quality_kbps: 6000, places: [] } });
    await settle();
    assert.equal(w.q('[data-lk-rs-source]').textContent, 'OBS on this computer');
    assert.equal(w.q('[data-lk-rs-keys]').textContent, 'Kept only on this machine');

    w.refresh();
    w.loads[3].answer({ restream: { ffmpeg: '/usr/bin/ffmpeg', quality_kbps: 6000 } });
    await settle();
    assert.equal(w.q('[data-lk-rs-test]').disabled, false);
    w.q('[data-lk-rs-test]').listeners.click[0].call(w.q('[data-lk-rs-test]'));
    assert.deepEqual(w.posts, ['/panel/api/restream/upload-test']);
    assert.equal(w.q('[data-lk-rs-fits]').textContent, 'Testing\u2026 about 8 seconds');

    // Turning the address switch on asks first; a no sends nothing and leaves it off.
    const box = w.q('[data-lk-rs-private]');
    box.checked = true;
    box.listeners.change[0].call(box);
    assert.equal(box.checked, false);
    assert.deepEqual(w.posts, ['/panel/api/restream/upload-test']);
});

test('restream: "Send my streams from this machine" shows the switch, says it waits for ffmpeg, and posts only on change', async () => {
    const w = windowUnderTest();
    w.loads[0].answer({ restream: { install: 'sudo apt install ffmpeg', quality_kbps: 6000, send: true } });
    await settle();
    const box = w.q('[data-lk-rs-send]');
    assert.equal(box.checked, true);
    assert.equal(w.q('[data-lk-rs-ffmpeg]').textContent, 'ffmpeg is not installed. To install it, run sudo apt install ffmpeg');
    assert.equal(w.q('[data-lk-rs-now]').textContent, 'On. It is starting.');
    assert.deepEqual(w.posts, [], 'drawing never sets the switch');
    box.checked = false;
    box.listeners.change[0].call(box);
    assert.deepEqual(w.posts, ['/panel/api/restream/send']);

    w.refresh();
    w.loads[1].answer({ restream: { ffmpeg: '/usr/bin/ffmpeg', quality_kbps: 6000, send: false } });
    await settle();
    assert.equal(w.q('[data-lk-rs-send]').checked, false);
    assert.equal(w.q('[data-lk-rs-ffmpeg]').textContent, 'Uses ffmpeg at /usr/bin/ffmpeg');
    assert.equal(w.q('[data-lk-rs-now]').textContent, 'Off. Turn it on with the switch above.');
    assert.equal(w.q('[data-lk-rs-now]').hidden, false);
});

test('restream: on and not sending, the window says what Link waits for; sending, it says nothing of waiting', async () => {
    const w = windowUnderTest();
    const waits = 'On. It waits for ffmpeg: sudo apt install ffmpeg. Link tries again every minute.';
    w.loads[0].answer({ restream: { install: 'sudo apt install ffmpeg', quality_kbps: 6000, send: true, now: waits } });
    await settle();
    assert.equal(w.q('[data-lk-rs-now]').textContent, waits);
    assert.equal(w.q('[data-lk-rs-now]').hidden, false);
    w.refresh();
    w.loads[1].answer({ restream: { ffmpeg: '/usr/bin/ffmpeg', source: 'openvibe', keys: 'sealed', quality_kbps: 6000, send: true, places: [] } });
    await settle();
    assert.equal(w.q('[data-lk-rs-now]').hidden, true);
});
