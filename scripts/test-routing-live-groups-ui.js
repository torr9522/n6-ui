const assert = require('assert');
const fs = require('fs');
const path = require('path');

const root = path.resolve(__dirname, '..');
const simple = fs.readFileSync(path.join(root, 'web/html/n5/simple.html'), 'utf8');
const rules = fs.readFileSync(path.join(root, 'web/html/n5/simple_rules.html'), 'utf8');
const groups = fs.readFileSync(path.join(root, 'web/html/n5/simple_traffic_rules.html'), 'utf8');
const detail = fs.readFileSync(path.join(root, 'web/html/n5/simple_traffic_rule_group.html'), 'utf8');

// BUG-06: Delete confirmation dialogs on all 3 simple management pages
assert(simple.includes('confirmDeleteEgress(row)') && simple.includes('确定删除该出口？'), 'simple.html missing egress delete confirmation');
assert(rules.includes('confirmDeleteRule(row)') && rules.includes('确定删除该出口规则？'), 'simple_rules.html missing rule delete confirmation');
assert(groups.includes('confirmDeleteGroup(row)') && groups.includes('确定删除该分流规则组？'), 'simple_traffic_rules.html missing group delete confirmation');

// Live group UI semantics on simple_traffic_rules.html
assert(!groups.includes('已生成执行规则'), 'simple_traffic_rules.html must replace 已生成执行规则 with 关联出口规则');
assert(!groups.includes('不会自动影响已创建的出口规则'), 'simple_traffic_rules.html banner must reflect live auto-sync');
assert(groups.includes('关联出口规则') && groups.includes('查看关联') && groups.includes('/associations'), 'simple_traffic_rules.html missing associations modal');

// Batch draft editing & confirmation modal on simple_traffic_rule_group.html
assert(detail.includes('保存并应用') && detail.includes('/preview-save') && detail.includes('/save'), 'simple_traffic_rule_group.html missing batch preview/save flow');
assert(detail.includes('确认保存并同步出口规则') && detail.includes('affectedAssociations'), 'simple_traffic_rule_group.html missing impact confirmation modal');
assert(detail.includes('检查默认规则更新') && detail.includes('/template-updates') && detail.includes('/apply-template-updates'), 'simple_traffic_rule_group.html missing AI template update helper');

// Historical snapshot & broken egress visibility on simple_rules.html
assert(rules.includes('snapshot_diverged') && rules.includes('同步为自动联动') && rules.includes('/n5/api/simple/rule/sync-group'), 'simple_rules.html missing historical snapshot sync action');
assert(rules.includes('egressInvalid') && rules.includes('出口异常'), 'simple_rules.html missing invalid egress indicator');
assert(rules.includes('group_deleted') && rules.includes('原规则组已删除'), 'simple_rules.html missing deleted group indicator');

console.log('routing & live rule group UI regression checks passed!');
