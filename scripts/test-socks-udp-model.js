'use strict';

const assert = require('assert');
const fs = require('fs');
const path = require('path');
const vm = require('vm');

global.ObjectUtil = {
    isEmpty(value) {
        return value === undefined || value === null || value === '';
    },
    isArrEmpty(value) {
        return !Array.isArray(value) || value.length === 0;
    },
};
global.RandomUtil = {
    randomSeq() { return 'test-value'; },
};
global.normalizeShareAddress = value => value;

const modelPath = path.join(__dirname, '..', 'web', 'assets', 'js', 'model', 'xray.js');
const modelSource = fs.readFileSync(modelPath, 'utf8') +
    '\n;globalThis.__N5Inbound = Inbound; globalThis.__N5Protocols = Protocols;';
vm.runInThisContext(modelSource, {filename: modelPath});

function createInbound(protocol, settings, listen='') {
    return new __N5Inbound(22000, listen, protocol, settings, {security: 'none'}, '', {});
}

for (const protocol of [__N5Protocols.SOCKS, __N5Protocols.MIXED]) {
    const settings = __N5Inbound.Settings.getSettings(protocol);
    const inbound = createInbound(protocol, settings);
    assert.strictEqual(settings.udp, true, `${protocol} UDP must default to enabled`);
    assert.strictEqual(settings.ip, '', `${protocol} Relay IP must default to empty`);
    assert.strictEqual(inbound.listen, '', `${protocol} listen must default to empty`);
    assert.ok(!Object.prototype.hasOwnProperty.call(settings.toJson(), 'ip'),
        `${protocol} empty Relay IP must be omitted`);

    const fromMissingIP = __N5Inbound.Settings.fromJson(protocol, {auth: 'noauth', udp: true});
    assert.strictEqual(fromMissingIP.ip, '', `${protocol} missing Relay IP must stay empty`);
    const fromEmptyIP = __N5Inbound.Settings.fromJson(protocol, {auth: 'noauth', udp: true, ip: ''});
    assert.strictEqual(fromEmptyIP.ip, '', `${protocol} empty Relay IP must stay empty`);

    const custom = __N5Inbound.Settings.fromJson(protocol, {
        auth: 'noauth', udp: true, ip: ' 10.37.110.2 ',
    });
    assert.strictEqual(custom.ip, '10.37.110.2', `${protocol} custom Relay IP must be trimmed`);
    assert.strictEqual(custom.toJson().ip, '10.37.110.2', `${protocol} custom Relay IP must serialize`);

    const customInbound = createInbound(protocol, custom, '10.37.110.3');
    custom.ip = '10.37.110.2';
    assert.strictEqual(customInbound.listen, '10.37.110.3', `${protocol} Relay IP changed listen`);
    customInbound.listen = '10.37.110.4';
    assert.strictEqual(custom.ip, '10.37.110.2', `${protocol} listen changed Relay IP`);

    custom.ip = '999.1.1.1';
    assert.strictEqual(customInbound.validateBasic(), 'UDP Relay IP 必须是合法 IPv4 地址');
    custom.ip = '100.64.0.1';
    assert.strictEqual(customInbound.validateBasic(), '');
    custom.ip = '198.51.100.10';
    assert.strictEqual(customInbound.validateBasic(), '');
    custom.ip = '2001:db8::1';
    assert.strictEqual(customInbound.validateBasic(), 'UDP Relay IP 必须是合法 IPv4 地址');

    custom.udp = false;
    assert.ok(!Object.prototype.hasOwnProperty.call(custom.toJson(), 'ip'),
        `${protocol} disabled UDP must omit Relay IP`);
}

console.log('SOCKS/Mixed UDP Relay frontend model: PASS (2 protocols, 30 assertions)');
