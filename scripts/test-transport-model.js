"use strict";

const assert = require("assert");
const fs = require("fs");
const path = require("path");
const vm = require("vm");

global.ObjectUtil = {
    isEmpty(value) {
        return value === undefined || value === null || value === "";
    },
    isArrEmpty(arr) {
        return !Array.isArray(arr) || arr.length === 0;
    },
    clone(obj) {
        return JSON.parse(JSON.stringify(obj));
    },
};
global.RandomUtil = {
    randomUUID() { return "11111111-1111-1111-1111-111111111111"; },
    randomSeq(n) { return "a".repeat(n); },
    randomIntRange(a) { return a; },
    randomLowerAndNum(n) { return "a".repeat(n); },
};
global.normalizeShareAddress = value => value;
global.base64 = s => Buffer.from(s, "utf8").toString("base64");
global.safeBase64 = s => Buffer.from(s, "utf8").toString("base64");

const modelPath = path.join(__dirname, "..", "web", "assets", "js", "model", "xray.js");
const modelSource = fs.readFileSync(modelPath, "utf8") + "\n;globalThis.__Inbound = Inbound; globalThis.__Protocols = Protocols;";
vm.runInThisContext(modelSource, { filename: modelPath });

// 1. Template check: stream_settings.html must NOT offer kcp/http/quic options
const htmlPath = path.join(__dirname, "..", "web", "html", "xui", "form", "stream", "stream_settings.html");
const html = fs.readFileSync(htmlPath, "utf8");
assert(!html.includes('value="kcp"'), "stream_settings.html still contains kcp option");
assert(!html.includes('value="http"'), "stream_settings.html still contains legacy http option");
assert(!html.includes('value="quic"'), "stream_settings.html still contains quic option");
assert(html.includes('value="tcp"'), "stream_settings.html missing tcp option");
assert(html.includes('value="ws"'), "stream_settings.html missing ws option");
assert(html.includes('value="grpc"'), "stream_settings.html missing grpc option");

// 2. validateStreamNetwork & normalizeShareNetwork whitelist
for (const okNet of ["tcp", "TCP", "raw", "ws", "grpc", "httpupgrade", "xhttp", "splithttp"]) {
    assert.strictEqual(__Inbound.validateStreamNetwork(okNet), "", "should allow " + okNet);
    assert.ok(__Inbound.normalizeShareNetwork(okNet), "normalizeShareNetwork should allow " + okNet);
}
for (const badNet of ["kcp", "KCP", "http", "HTTP", "h2", "H2", "quic", "QUIC"]) {
    assert.notStrictEqual(__Inbound.validateStreamNetwork(badNet), "", "should reject " + badNet);
    assert.throws(() => __Inbound.normalizeShareNetwork(badNet), "normalizeShareNetwork should throw for " + badNet);
}

// 3. validateBasic rejects kcp/http/quic on VMess, VLESS, Trojan, while HTTP proxy inbound is untouched!
for (const proto of [__Protocols.VMESS, __Protocols.VLESS, __Protocols.TROJAN]) {
    const inb = new __Inbound(44301, "", proto);
    inb.stream.network = "tcp";
    assert.strictEqual(inb.validateBasic(), "", proto + " tcp should pass validateBasic");
    assert.strictEqual(inb.hasUnsupportedStreamNetwork(), false);

    for (const badNet of ["kcp", "http", "quic"]) {
        inb.stream.network = badNet;
        assert.notStrictEqual(inb.validateBasic(), "", proto + " " + badNet + " must fail validateBasic");
        assert.strictEqual(inb.hasUnsupportedStreamNetwork(), true);
        const stJson = inb.stream.toJson();
        assert.strictEqual(stJson.kcpSettings, undefined, "toJson must not emit kcpSettings");
        assert.strictEqual(stJson.httpSettings, undefined, "toJson must not emit httpSettings");
        assert.strictEqual(stJson.quicSettings, undefined, "toJson must not emit quicSettings");
    }
}

const httpProxy = new __Inbound(44302, "", __Protocols.HTTP);
assert.strictEqual(httpProxy.validateBasic(), "", "HTTP proxy inbound must pass validateBasic");
assert.strictEqual(httpProxy.hasUnsupportedStreamNetwork(), false);

// 4. Share link import rejects kcp/h2/quic links
const badVless = "vless://11111111-1111-1111-1111-111111111111@example.com:443?type=quic&security=none#bad";
assert.throws(() => __Inbound.fromLink(badVless), "fromLink should reject quic share link");
const badVmessPayload = Buffer.from(JSON.stringify({ v: "2", ps: "bad", add: "example.com", port: 443, id: "11111111-1111-1111-1111-111111111111", aid: 0, net: "h2", tls: "none" })).toString("base64");
assert.throws(() => __Inbound.fromLink("vmess://" + badVmessPayload), "fromLink should reject h2 vmess share link");

console.log("Frontend stream transport model regression: PASS");
