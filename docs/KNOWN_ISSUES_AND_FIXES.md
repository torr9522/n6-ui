# N6-UI 历史故障与修复知识库

本文档记录项目演进过程中真实复现并修复的关键故障，防止后续迭代误改回退。

| # | 问题 | 根因与最终修复 | 关键文件 / 防回归测试 |
|---|---|---|---|
| 1 | SOCKS/Mixed UDP 默认回写 `127.0.0.1` | 前端模型默认填死 `127.0.0.1`；改为默认留空自动使用真实入站网卡地址 | `web/assets/js/model/xray.js`, `scripts/test-socks-udp-model.js` |
| 2 | `listen` 与 `UDP Relay IP` 互相覆盖 | 分离字段逻辑，支持公网自动回传与内网显式覆盖 | `web/html/xui/inbound_modal.html`, `scripts/test-socks-udp-model.js` |
| 3 | 防火墙 IP 限制/封禁与限速引发复杂冲突 | 正式移除防火墙 IP 限制、超额封禁及端口/IP 限速，仅保留总流量、到期时间与 Access IP 记录 | `scripts/test-shadowsocks-model.js` |
| 4 | SS2022 UDP 换源端口后回包中断（N6） | NAT/中转源端口变化未刷新会话回包目标；在 `n6-ui/xray-core` 修复重绑逻辑 | `xray-core/proxy/shadowsocks_2022/`（N6） |
| 5 | SS2022 单个异常 UDP 包打断会话（N6） | 单包解密异常导致会话退出；改为单包丢弃隔离 | `xray-core/proxy/shadowsocks_2022/`（N6） |
| 6 | SS2022 TCP EOF / 半关闭提前断流（N6） | `singbridge` 半关闭传播过早关闭对端；修复半关闭处理 | `xray-core/common/singbridge/`（N6） |
| 7 | Dokodemo-door / Tunnel 绑定分流被前置规则截断 | `dokodemo-freedom` 规则排在 N5 分流规则之前；调整合并顺序使 N5 规则优先 | `web/service/xray.go`, `web/service/n5/xray_merge.go` |
| 8 | Xray 26.5.3 已移除的 `kcp`/`http`/`quic` 可写入库导致全局校验失败 | 前后端增加传输白名单拦截，加载旧库时跳过废弃传输入站并告警 | `web/service/inbound.go`, `scripts/test-transport-model.js` |
| 9 | 历史库含非法传输节点拖垮启动 | `getXrayConfigWithMetaExcluding` 逐入站校验并跳过非法旧传输 | `web/service/xray.go` |
| 10 | 手机端入站表格列截断与横向错位 | 明确移动端列宽与响应式滚动配置 | `web/html/xui/inbounds.html`, `scripts/test-mobile-ui-layout.js` |
| 11 | 手机端折叠菜单遮挡顶部统计区域 | 修复抽屉导航定位与顶栏布局 | `web/html/common/sider.html`, `scripts/test-mobile-ui-layout.js` |
| 12 | 停用或删除出口导致全局 Xray 配置校验失败 | 引用失效出口的规则统一隔离到安全 `blackhole` 出站，不拖垮其他节点 | `web/service/n5/xray_ext.go`, `web/service/n5/xray_merge.go` |
| 13 | 出口删除与规则创建并发竞态 | 在全局数据库写锁事务内原子校验引用计数与删除 | `web/service/n5/simple/egress.go`, `web/service/n5/simple/rule.go` |
| 14 | 停用入站残留旧路由规则 | 合并阶段 `filterRoutingByActiveInbounds` 仅保留已启用入站路由 | `web/service/n5/xray_merge.go` |
| 15 | 自定义规则组删除后旧关联规则无法编辑 | 显式识别 `group_deleted` 状态并允许编辑/删除 | `web/service/n5/simple/live_sync.go`, `web/service/n5/simple/rule.go` |
| 16 | 规则组删除后 SQLite 自增 ID 复用串绑 (`NEW-P0-01`) | 引入永久随机 `groupUid`（`uid=...`）与保守历史归类 `identity_uncertain` | `web/service/n5/simple/group_identity.go`, `pre_release_r2_regression_test.go` |
| 17 | 历史独立快照巧合与组内一致后意外自动重新联动 (`NEW-P1-01`) | 显式持久化 `sync=snapshot`，禁止自动切回 `live`，仅支持预览确认后手动同步 | `web/service/n5/simple/live_sync.go`, `pre_release_r2_regression_test.go` |
| 18 | 模板更新/单条规则接口未递增版本导致多标签覆盖 (`NEW-P1-02`) | 全入口统一 `bumpGroupUpdatedAtTx` + `expectedUpdatedAt` + `expectedAssociationDigest` | `web/service/n5/simple/traffic_rule_group.go`, `pre_release_r2_regression_test.go` |
| 19 | 自定义 `webBasePath` 下新 `fetch()` 接口 404 (`NEW-P1-03`) | 全局 `window.resolvePanelApiUrl(url)` 统一拼接服务端 `basePath` | `web/html/common/js.html`, `scripts/test-pre-release-r2-ui.js` |
| 20 | 高级接口 `/n5/api/traffic-policy/rule/add` 绕过简易规则组保护 (`NEW-P1-04`) | 将 `n5-simple-group\|` 纳入 `isSimpleManagedTrafficPolicyRemark` 写保护 | `web/service/n5/traffic_policy.go`, `pre_release_r2_isolation_test.go` |
| 21 | 20 活跃入站高并发流量保存出现 `SQLITE_BUSY` (`NEW-P1-05`) | 保持 `journal_mode=delete`，启用 `_busy_timeout=10000` + 全局 `WithWriteLock` + 8 次重试 | `database/db.go`, `database/lock.go`, `pre_release_r2_regression_test.go` |
| 22 | 无关联/改名/取消预览触发无意义 Xray 重启 (`NEW-P2-01`) | 仅在已启用入站有效路由内容实际变化时置位 `SetToNeedRestart()` | `web/service/n5/simple/traffic_rule_group.go` |
| 23 | 用户模板存在同名 `n5-invalid-target-block` 标签冲突 (`NEW-P2-02`) | `resolveSafeBlackholeOutboundTag` 动态避让用户已有标签，生成新 `blackhole` | `web/service/n5/xray_merge.go`, `pre_release_r2_isolation_test.go` |
| 24 | 数据库保存成功但配置应用失败无持续告警 (`NEW-P2-03`) | 新增 `/n5/api/xray/apply-status`、`reapply` 与 5 页持久红色告警横幅 | `web/service/xray_apply_state.go`, `web/html/common/js.html` |
| 25 | 历史库损坏出口（如 `port: 99999`）拖垮全局加载 (`NEW-P2-04`) | 写入端严格校验；运行端整体校验失败时触发带缓存的逐出口黑洞隔离 + UI 徽章 | `web/service/n5/common.go`, `web/service/xray_apply_state.go` |
| 26 | `RestartXray` 成功/失败与回滚窗口状态异常（R2 额外 Bug #1 & #2） | 入口清除 `isNeedXrayRestart`，新增 `applyInProgress` 原子护栏，回滚落稳后再持久化 `failed` 历史 | `web/service/xray.go`, `web/service/xray_apply_state.go`, `xray_apply_state_test.go` |
| 27 | `common/js.html` 横幅模板字符串单引号未转义（R2 额外 Bug #3） | 转义全部引号并在 `scripts/test-pre-release-r2-ui.js` 新增 `vm.Script` 模板 `<script>` 语法校验 | `web/html/common/js.html`, `scripts/test-pre-release-r2-ui.js` |
| 28 | 早期测试探针吞咽异常样本与未捕获建链异常 | 严格记录全部尝试/失败/错误分类，禁止 `except Exception: pass` 与漏检线程退出 | 见 `docs/TESTING.md` |
| 29 | AI 规则扩充至 26 条后多入站路由规则爆炸导致重载变慢（本轮性能专项） | `GenerateRoutingFragmentsExcluding` 合并紧邻同目标同类型规则、批量加载 `inbounds` 消除 N+1、缓存 `xray -version`；50 入站校验提速 36×–48× | `web/service/n5/xray_ext.go`, `xray/process.go`, `xray_ext_coalesce_test.go` |

| 30 | 1:1 NAT 云服务器（网卡仅私网 IPv4）下 SOCKS5/Mixed 默认留空 UDP Relay 返回私网 `BND.ADDR` 导致严格 RFC 1928 / Xray / sing-box / Mihomo 客户端 UDP 失败 | 仅在运行时配置生成阶段（不写库、不改 UI、不改 Xray 核心）对 `enable && (socks/mixed) && wildcard listen && udp=true && ip=""` 节点执行网卡分类；存在公网网卡时零探测保持原生行为；纯私网网卡下复用 `install.sh` 三个 HTTPS 端点做 IPv4-only + TLS 1.2+ + 2 源共识探测、进程级缓存（5m/2m + 网卡指纹自动失效）与 singleflight 去重，失败时有界 4s 降级回原生行为 | `web/service/socks_nat_relay.go`, `web/service/xray.go`, `web/service/inbound.go`, `web/service/socks_nat_relay_test.go` |

| 31 | 1:1 NAT 开机离线/DNS 故障后无自动恢复、第三方瞬断误丢最近有效 IP、公网 IP 无人值守变更未自动切换及冷启动阻塞面板 HTTP | 新增 `web/job/socks_nat_relay_job.go` 统一低频上下文可取消监控、`lastValidIP` 保护、双次 15s 确认防抖、`30s→5m` 退避与 30m 日志去重；`web/web.go` 提前启动 `httpServer` 并将同步冷探测收口至 `1.5s/2.0s` | `web/service/socks_nat_relay.go`, `web/job/socks_nat_relay_job.go`, `web/web.go`, `web/service/socks_nat_relay_test.go` |
| 32 | `database/db.go` 与 `web/service/inbound.go` 结构体规范化丢失 SOCKS/Mixed 未知扩展字段并写出 `accounts: null` 且对非法类型放行 | 双仓库统一使用 `map[string]interface{}` + `validateAndNormalizeSocksSettings`，严格校验 `auth`/`accounts`/`udp`/`ip` 规范 IPv4，保留未知字段与多账号，无认证省略 `accounts` | `database/db.go`, `web/service/inbound.go`, `web/service/socks_nat_relay.go`, `web/service/socks_nat_relay_test.go` |

## 未确认的外部线路观察（如实记录）
- 历史上曾观察到“客户端 → 外部 IX 转发 → 海外落地”链路偶发分钟级中断后自动恢复的现象。经过长稳测试与协议隔离排查，**目前没有证据表明该外部现象由本面板配置或单一协议必然导致，也不能宣称本面板更新已彻底消除外部转发链路波动**。
