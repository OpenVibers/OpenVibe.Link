'use strict';
// Makes own-seal.json: values sealed by OpenRestream's own server/own-seal.js, for ownseal_test.go.
//   node internal/restream/testdata/own-seal-fixture.js <OpenRestream checkout> > internal/restream/testdata/own-seal.json
// The machine key in it is made here for the test and is nobody's.
const crypto = require('crypto');
const path = require('path');

const dir = process.argv[2] || process.env.OPENRE_DIR;
if (!dir) { console.error('usage: own-seal-fixture.js <OpenRestream checkout>'); process.exit(2); }
const { seal, open, ALG } = require(path.join(path.resolve(dir), 'server', 'own-seal.js'));

const kp = crypto.generateKeyPairSync('x25519');
const jwk = kp.privateKey.export({ format: 'jwk' });
const cases = [
    { context: 'wkr_fixture/out_fixture/7/stream_key', plain: 'live_fixture_key_0123456789' },
    { context: 'wkr_fixture/out_fixture/8/stream_key', plain: 'sk-ünïcode-key-€' },
    { context: 'wkr_fixture/out_other/1/srt_passphrase', plain: 'a passphrase with spaces' },
].map((c) => {
    const sealed = seal(c.plain, jwk.x, c.context);
    if (open(sealed, kp.privateKey, c.context) !== c.plain) throw new Error('own-seal.js does not open its own seal');
    return { ...c, sealed };
});
process.stdout.write(JSON.stringify({ alg: ALG, test_machine: { d: jwk.d, x: jwk.x }, cases }, null, 2) + '\n');
