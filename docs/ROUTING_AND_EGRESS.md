# N6-UI 分流规则组、出口规则与黑洞隔离业务设计

## 1. 四层数据模型与内部标识
面板底层复用 N5 策略表（`n5_egresses`、`n5_traffic_policies`、`n5_traffic_policy_rules`、`n5_traffic_policy_bindings`），通过 `n5_traffic_policies.remark` 前缀区分简易模式托管对象，并由高级策略接口保护（禁止绕过简易模式直接篡改）：

| 内部标识前缀 | 含义 | 备注元数据示例 |
|---|---|---|
| `n5-simple-group\|` | 分流规则组（域名名单母本） | `n5-simple-group\|builtin=ai\|uid=builtin-ai` 或 `n5-simple-group\|custom\|uid=<rand-hex>` |
| `n5-simple-exec\|` | 某入站的简易执行策略 | `n5-simple-exec\|inbound=5\|type=group\|gid=1\|guid=builtin-ai\|sync=live` |
| `n5-simple\|` | 兼容历史版本的简易策略标识 | 自动识别并按保守策略归类 |

```mermaid
flowchart TD
    G["分流规则组<br/>n5-simple-group|... uid=GROUP_UID"] -- "一对多实时同步<br/>仅同步规则内容, 绝不改动各入站出口" --> P1["执行策略 A<br/>n5-simple-exec|inbound=1|guid=UID|sync=live"]
    G -- "同步" --> P2["执行策略 B<br/>n5-simple-exec|inbound=2|guid=UID|sync=live"]
    G -. "sync=snapshot 不自动覆盖" .-> P3["历史独立快照<br/>sync=snapshot"]
    P1 --> B1["Binding -> 入站 1"] --> E1["出口 A (如家宽 1)"]
    P2 --> B2["Binding -> 入站 2"] --> E2["出口 B (如家宽 2)"]
```

## 2. 永久身份 (`groupUid`) 与同步状态 (`syncMode`)
- **永久身份**：每个新建自定义规则组分配不可复用的随机 `groupUid`（内置 AI 组固定 `builtin-ai`）。即使删除规则组后 SQLite 复用了旧的自增数字 `id`，新创建的同名规则组也会拥有全新的 `groupUid`，旧绑定永远不会误关联或复活。
- **四种显式 `syncMode`**：
  1. `live`：正常实时联动。编辑规则组批量保存时，仅更新规则内容，各关联入站原有目标出口保持不变。
  2. `snapshot`：历史独立快照。一经持久化为 `snapshot`，即便后续组内域名碰巧与快照再次一致，也**绝不会静默切回 `live`**；仅在用户主动点击同步并通过 `/n5/api/simple/rule/preview-sync-group` 预览确认后才切换回 `live`。
  3. `group_deleted`：原关联规则组已被删除，规则作为独立快照保留并在 UI 给出提示，可编辑或解绑删除。
  4. `identity_uncertain`：从极老无 `guid` 数据库升级且存在名称/历史删除歧义时采用保守判定，绝不盲目自动联动，交由用户确认。

## 3. 并发写保护与零无效重启
- **全写路径统一递增版本**：批量保存、`ApplyTemplateUpdates`、单条规则增删改启停均在事务内调用单调递增 `bumpGroupUpdatedAtTx`（同毫秒自动 `+1`）。
- **双锁护栏**：保存前提交 `expectedUpdatedAt` 与预览返回的 `expectedAssociationDigest`，拦截过期标签页覆盖以及预览到确认期间关联发生变化的并发写。
- **跳过无效重启**：修改无关联规则组、仅修改规则组名称、预览后取消、仅关联停用入站或规则无实际差异时，不调用 `SetToNeedRestart()`，Xray 0 次重启。

## 4. 路由优先级、紧邻合并与黑洞隔离
1. **严格优先级（由高到低）**：`自定义域名规则` > `自定义规则组` > `内置分流规则组（如 AI）` > `入站默认全部流量` > `Dokodemo/Tunnel 默认直连` > `全局模板路由`。
2. **紧邻同目标合并（`web/service/n5/xray_ext.go`）**：在生成 Xray `routing.rules` 时，将紧邻且 `(inboundTag, ruleType[domain|ip], targetField[outboundTag|balancerTag], targetTag)` 完全相同的规则合并为单条带完整 `domain`/`ip` 数组的规则。
   - **语义不变量**：绝不跨不同目标合并（严格保持先匹配先命中）；绝不混拼 `domain` 与 `ip`（Xray 中同条规则同时含 `domain` 与 `ip` 为逻辑 AND）。
   - **性能收益**：20 入站 × 26 AI 域名由 520 条压缩至 20 条，50 入站由 1300 条压缩至 50 条，Xray 校验提速 36×–48×。
3. **黑洞隔离与标签防冲突**：
   - 当某规则指向的出口被禁用、删除、健康失败或因历史库损坏被隔离时，规则路由指向黑洞出站（绝不静默回退 `freedom` 直连）。
   - 若用户自定义模板中已存在同名 `n5-invalid-target-block` 出站（哪怕定义为 `freedom`），`xray_merge.go` 会自动生成 `n5-invalid-target-block-1` 等全新 `blackhole` 标签并改写引用。
4. **删除与停用保护**：正在被出口规则引用的出口与规则组禁止直接删除；删除入站时自动级联清理其执行策略与绑定，0 悬空引用、0 孤儿策略；用户主动解绑最后一条规则后，入站恢复默认直连路由。
