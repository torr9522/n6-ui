const assert = require('assert');
const fs = require('fs');
const path = require('path');

const root = path.resolve(__dirname, '..');
const css = fs.readFileSync(path.join(root, 'web/assets/css/custom.css'), 'utf8');
const inbounds = fs.readFileSync(path.join(root, 'web/html/xui/inbounds.html'), 'utf8');

// 1. Mobile sidebar must be hidden without residual shadow/border line
assert(
    css.includes('.n5-light-sidebar.ant-layout-sider-collapsed') &&
    css.includes('box-shadow: none !important;'),
    'collapsed sidebar must suppress box-shadow'
);
const mobileBlockMatch = css.match(/@media\s*\(max-width:\s*768px\)\s*\{([\s\S]*)\}/);
assert(mobileBlockMatch, 'mobile media query must exist');
const mobileBlock = mobileBlockMatch[1];
assert(mobileBlock.includes('#sider') && mobileBlock.includes('display: none !important;'), 'mobile must hide #sider');
assert(mobileBlock.includes('.drawer-handle') && mobileBlock.includes('top: 10px;'), 'mobile drawer handle must sit in top bar');
assert(mobileBlock.includes('margin: 54px 8px 16px !important;'), 'mobile content must reserve top clearance for drawer handle');
assert(mobileBlock.includes('overflow: visible;') && mobileBlock.includes('text-overflow: clip;'), 'mobile table cells must not globally clip controls with ellipsis');
assert(!/\.ant-table-wrapper\s+\.ant-table\s*\{\s*min-width:\s*max-content;/.test(mobileBlock), 'mobile must not force conflicting .ant-table min-width: max-content');

// 2. Inbounds table column widths must be realistic so WebKit/iOS never truncates controls
const colMatches = [...inbounds.matchAll(/title:\s*"([^"]+)"[\s\S]*?width:\s*(\d+)/g)];
const colWidths = Object.fromEntries(colMatches.map((m) => [m[1], Number(m[2])]));
assert(colWidths['操作'] >= 64, `操作 width too narrow: ${colWidths['操作']}`);
assert(colWidths['启用'] >= 72, `启用 width too narrow: ${colWidths['启用']}`);
assert(colWidths['id'] >= 50, `id width too narrow: ${colWidths['id']}`);
assert(colWidths['备注'] >= 150, `备注 width too narrow: ${colWidths['备注']}`);
assert(colWidths['详情'] >= 80, `详情 width too narrow: ${colWidths['详情']}`);

console.log('mobile UI layout regression checks passed:', colWidths);
