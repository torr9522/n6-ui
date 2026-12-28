const assert = require('assert');
const fs = require('fs');
const path = require('path');

const root = path.resolve(__dirname, '..');
const jsHtml = fs.readFileSync(path.join(root, 'web/html/common/js.html'), 'utf8');
const detailHtml = fs.readFileSync(path.join(root, 'web/html/n5/simple_traffic_rule_group.html'), 'utf8');
const rulesHtml = fs.readFileSync(path.join(root, 'web/html/n5/simple_rules.html'), 'utf8');
const simpleHtml = fs.readFileSync(path.join(root, 'web/html/n5/simple.html'), 'utf8');
const groupsHtml = fs.readFileSync(path.join(root, 'web/html/n5/simple_traffic_rules.html'), 'utf8');
const inboundsHtml = fs.readFileSync(path.join(root, 'web/html/xui/inbounds.html'), 'utf8');

// 1. Verify resolvePanelApiUrl behavior across all webBasePath variants
function makeResolver(basePath) {
    const fnMatch = jsHtml.match(/window\.resolvePanelApiUrl\s*=\s*function\(url\)\s*\{([\s\S]*?)\n\s*\};/);
    assert(fnMatch, 'resolvePanelApiUrl must exist in common/js.html');
    return new Function('basePath', 'url', fnMatch[1]).bind(null, basePath);
}

for (const [bp, input, expected] of [
    ['/', '/n5/api/simple/traffic-rule-group/1/save', '/n5/api/simple/traffic-rule-group/1/save'],
    ['/custompanel/', '/n5/api/simple/traffic-rule-group/1/save', '/custompanel/n5/api/simple/traffic-rule-group/1/save'],
    ['/custompanel', '/n5/api/simple/traffic-rule-group/1/save', '/custompanel/n5/api/simple/traffic-rule-group/1/save'],
    ['/admin/', '/n5/api/xray/apply-status', '/admin/n5/api/xray/apply-status'],
    ['/panel-test-8291/', '/n5/api/xray/reapply', '/panel-test-8291/n5/api/xray/reapply'],
    ['/a/b/', '/n5/api/simple/traffic-rule-group/1/preview-save', '/a/b/n5/api/simple/traffic-rule-group/1/preview-save'],
    ['/custompanel/', '/custompanel/n5/api/xray/apply-status', '/custompanel/n5/api/xray/apply-status'],
]) {
    const resolve = makeResolver(bp);
    assert.strictEqual(resolve(input), expected, `basePath=${bp} input=${input}`);
}

// 2. Verify NO raw un-resolved fetch(url) in simple_traffic_rule_group.html
assert(!detailHtml.includes('await fetch(url,'), 'postJSON must use resolveUrl(url), not raw fetch(url)');
assert(detailHtml.includes('await fetch(this.resolveUrl(url),'), 'postJSON must call fetch(this.resolveUrl(url), ...)');
assert(detailHtml.includes('expectedAssociationDigest'), 'confirmSaveBatch must send expectedAssociationDigest');
assert(detailHtml.includes('expectedUpdatedAt'), 'applyTemplateUpdates must send expectedUpdatedAt');

// 3. Verify <n5-config-apply-banner> mounted in all 5 required pages
for (const [name, content] of [
    ['inbounds.html', inboundsHtml],
    ['simple.html', simpleHtml],
    ['simple_rules.html', rulesHtml],
    ['simple_traffic_rules.html', groupsHtml],
    ['simple_traffic_rule_group.html', detailHtml],
]) {
    assert(content.includes('<n5-config-apply-banner></n5-config-apply-banner>'), `${name} must mount <n5-config-apply-banner>`);
}

// 4. Verify identity_uncertain tag & preview-sync-group in simple_rules.html, and configInvalid in simple.html
assert(rulesHtml.includes("row.syncState === 'identity_uncertain'"), 'simple_rules.html must render identity_uncertain badge');
assert(rulesHtml.includes('/n5/api/simple/rule/preview-sync-group'), 'simple_rules.html must preview diff before confirming sync');
assert(simpleHtml.includes('row.configInvalid'), 'simple.html must flag invalid historical egress');


// 5. Parse-check inline <script> blocks in common/js.html and modified N5 templates
const vm = require('vm');
for (const rel of [
  'web/html/common/js.html',
  'web/html/n5/simple_traffic_rule_group.html',
  'web/html/n5/simple_traffic_rules.html',
  'web/html/n5/simple_rules.html',
  'web/html/n5/simple.html',
]) {
  const html = fs.readFileSync(path.join(__dirname, '..', rel), 'utf8');
  const scriptRegex = /<script(?:\s[^>]*)?>([\s\S]*?)<\/script>/gi;
  let m, idx = 0;
  while ((m = scriptRegex.exec(html)) !== null) {
    const code = m[1].trim();
    if (!code) continue;
    idx++;
    const sanitized = code.replace(/\{\{[^{}]*\}\}/g, '""');
    try {
      new vm.Script(sanitized, { filename: `${rel}#script${idx}` });
    } catch (err) {
      assert.fail(`JS syntax error in ${rel} script #${idx}: ${err.message}`);
    }
  }
}

console.log('Pre-release R2 frontend & custom webBasePath regression: PASS');
