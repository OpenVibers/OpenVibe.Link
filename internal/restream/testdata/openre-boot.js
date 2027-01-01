'use strict';
// The real OpenRestream for openre_test.go, booted with OpenRestream's own test helper (PGlite in memory):
//   node openre-boot.js <OpenRestream checkout> <place server_url> <place stream key>
// It switches own machines on (short heartbeat and lease), makes one person's live where: own stream with one place,
// runs the coordinator every 200 ms, and prints JSON lines: first { base, token, lease_ms } (a Link node token for the
// person, made with the helper's test Network key), then { output, worker, epoch, state } whenever the output changes.
// It ends when its stdin closes.
const path = require('path');
const { createRequire } = require('module');

const [dirArg, server, key] = process.argv.slice(2);
if (!dirArg || !server || !key) { console.error('usage: openre-boot.js <OpenRestream checkout> <server_url> <stream key>'); process.exit(2); }
const dir = path.resolve(dirArg);
const h = require(path.join(dir, 'test', 'helpers.js'));
const { serviceAuth } = createRequire(path.join(dir, 'package.json'))('openvibe-contracts');
const { createCoordinator } = require(path.join(dir, 'server', 'coordinator.js'));
const LINK = 'lnk_01J0000000000000000000000G';

async function main() {
    const api = await h.bootApi({ env: { OPENRE_OWN_MACHINES: '1', OPENRE_WORKER_HEARTBEAT_MS: '300', OPENRE_WORKER_LEASE_MS: '2500' } });
    const { rt } = api;
    const me = h.userToken();
    const s = await h.request(api.base, 'POST', '/api/v1/streams', { token: me, body: { title: 'From Link', show_on_live: false } });
    const id = s.body.stream.id;
    await h.request(api.base, 'PATCH', `/api/v1/streams/${id}`, { token: me, body: { where: 'own' } });
    const d = await h.request(api.base, 'POST', `/api/v1/streams/${id}/destinations`, { token: me, body: { platform: 'custom', name: 'Local place', server_url: server, stream_key: key } });
    if (d.status !== 201) throw new Error(`destination: ${d.text}`);
    const ingest = await rt.store.workers.register({ kind: 'rtmp-ingest' });
    await rt.store.workers.ready(ingest.id);
    const admitted = await rt.store.sessions.admit({ definition: await rt.store.definitions.get(id), key: null, protocol: 'rtmp', worker: await rt.store.workers.get(ingest.id) });
    await rt.store.sessions.transition(admitted.session.id, 'live');
    const coordinator = createCoordinator({ rt, media: null, log: h.silent });
    const now = Math.floor(Date.now() / 1000);
    const token = serviceAuth.signServiceToken({
        iss: h.ISSUER, sub: `link:${LINK}`, actor_type: 'link', aud: ['openvibe.openre'], cap: ['openre.output.write'], ns: [],
        iat: now, exp: now + 3600, jti: `tok_link_go_${now}`, on_behalf_of: h.OWNER,
    }, h.privateKey);
    process.stdout.write(JSON.stringify({ base: api.base, token, lease_ms: rt.config.workers.leaseMs }) + '\n');
    let seen = '';
    let busy = false;
    const tick = setInterval(async () => {
        if (busy) return;
        busy = true;
        try {
            await rt.store.workers.heartbeat(ingest.id);
            await coordinator.syncTick();
            for (const o of await rt.db.prepare('SELECT id, worker_id, delivery_epoch, state FROM outputs').all()) {
                const line = JSON.stringify({ output: o.id, worker: o.worker_id, epoch: Number(o.delivery_epoch), state: o.state });
                if (line !== seen) { seen = line; process.stdout.write(line + '\n'); }
            }
        } catch (err) { console.error(err && err.stack ? err.stack : String(err)); } finally { busy = false; }
    }, 200);
    process.stdin.resume();
    process.stdin.on('end', async () => { clearInterval(tick); await api.close(); process.exit(0); });
}
main().catch((err) => { console.error(err && err.stack ? err.stack : String(err)); process.exit(1); });
