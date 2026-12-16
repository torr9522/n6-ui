const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');
const crypto = require('crypto');

const root = path.resolve(__dirname, '..');
const context = {
    console, Math, Date, Object, Array, String, Number, Boolean, RegExp, JSON,
    parseInt, parseFloat, isNaN,
    atob: (str) => Buffer.from(str, 'base64').toString('binary'),
    btoa: (str) => Buffer.from(str, 'binary').toString('base64'),
    location: { hostname: '127.0.0.1' },
};
vm.createContext(context);

function loadScript(rel) {
    const code = fs.readFileSync(path.join(root, rel), 'utf8');
    vm.runInContext(code, context, { filename: rel });
}

loadScript('web/assets/js/util/common.js');
loadScript('web/assets/js/util/utils.js');
loadScript('web/assets/js/model/xray.js');
loadScript('web/assets/js/model/models.js');

const { Protocols, SSMethods, ShadowsocksCredential, Inbound, DBInbound } = vm.runInContext(
    '({ Protocols, SSMethods, ShadowsocksCredential, Inbound, DBInbound })',
    context
);

assert.strictEqual(SSMethods.AES_256_GCM, 'aes-256-gcm');
assert.strictEqual(SSMethods.BLAKE3_AES_256_GCM_2022, '2022-blake3-aes-256-gcm');

const valid32 = crypto.randomBytes(32).toString('base64');
const valid16 = crypto.randomBytes(16).toString('base64');
assert.strictEqual(ShadowsocksCredential.isValid2022Key(SSMethods.BLAKE3_AES_256_GCM_2022, valid32), true);
assert.strictEqual(ShadowsocksCredential.isValid2022Key(SSMethods.BLAKE3_AES_256_GCM_2022, valid16), false);
assert.strictEqual(ShadowsocksCredential.isValid2022Key(SSMethods.BLAKE3_AES_256_GCM_2022, 'bad-b64!'), false);

for (const netMode of ['tcp', 'udp', 'tcp,udp']) {
    const aesInb = new Inbound(26400, '', Protocols.SHADOWSOCKS);
    aesInb.settings.method = SSMethods.AES_256_GCM;
    aesInb.settings.password = 'N6AesSecret';
    aesInb.settings.network = netMode;
    assert.strictEqual(aesInb.validateBasic(), '');

    const ss22Inb = new Inbound(26401, '', Protocols.SHADOWSOCKS);
    ss22Inb.settings.method = SSMethods.BLAKE3_AES_256_GCM_2022;
    ss22Inb.settings.password = valid32;
    ss22Inb.settings.network = netMode;
    assert.strictEqual(ss22Inb.validateBasic(), '');

    ss22Inb.settings.password = 'not-a-valid-psk';
    assert.notStrictEqual(ss22Inb.validateBasic(), '', 'invalid SS2022 PSK must fail validate()');
}

// Firewall IP limit and rate limit UI controls must be absent; total traffic & expiry time must remain
const formHtml = fs.readFileSync(path.join(root, 'web/html/xui/form/inbound.html'), 'utf8');
const listHtml = fs.readFileSync(path.join(root, 'web/html/xui/inbounds.html'), 'utf8');
for (const forbidden of ['ipLimit', '_ipTimeout', '_portRate', '_ipRate', 'syncPortLimit', 'showPortLimitStatus', 'showPortLimitLogs', 'showPortLimitDiag', 'IP 限制', '超额封禁', 'Port 速率', 'IP 速率']) {
    assert.strictEqual(formHtml.includes(forbidden), false, `N6 form/inbound.html must not contain ${forbidden}`);
    assert.strictEqual(listHtml.includes(forbidden), false, `N6 inbounds.html must not contain ${forbidden}`);
}
assert.strictEqual(formHtml.includes('总流量(GB)'), true);
assert.strictEqual(formHtml.includes('到期时间'), true);
assert.strictEqual(listHtml.includes('到期时间'), true);

const dbi = new DBInbound();
assert.strictEqual(dbi.ipLimit, undefined);
assert.strictEqual(dbi.ipTimeout, undefined);
assert.strictEqual(dbi.portRate, undefined);
assert.strictEqual(dbi.ipRate, undefined);

console.log('N6 Shadowsocks & firewall-removal model checks passed.');
