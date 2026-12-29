# Changelog — N6-UI

## v0.1.6 (2026-12-29)

### Long-Term Stability & Production Readiness Fixes
- **Unified NAT Public IP Hysteresis State Machine (`web/service/socks_nat_relay.go`)**:
  - Unified foreground `Resolve()` and background `CheckAndRefresh()` onto a single `applyProbeResultLocked()` state machine with monotonic `probeSeq` deduplication.
  - Eliminated cache-expiry confirmation bypass: warm steady-state foreground config generation can no longer promote an unconfirmed `A -> B` candidate before the 15-second two-check consensus confirmation completes, and concurrent singleflight callers cannot double-count one probe.
  - Decoupled singleflight network probe context from individual foreground request cancellation while respecting panel shutdown context.
- **Exact Runtime Applied-State & Rollback Tracking (`web/service/xray.go`, `web/service/socks_nat_relay.go`)**:
  - Removed premature `recordAppliedState()` from config construction (`applyAutoNATUDPRelayToConfigs()`), so config previews, `xray run -test` failures, and failed process starts never pollute applied state.
  - Applied state is now committed strictly after Xray validation and startup/rollback outcomes, with bounded apply retry backoff (`30s -> 60s -> 120s -> 300s`) preventing restart storms while preserving unattended recovery.
  - Fixed trailing `isNeedXrayRestart.Store(false)` in `RestartXray()` that could swallow concurrent user edits arriving mid-restart; cleanly clears NAT state when all inbounds are disabled/removed or Xray stops.
- **Lightweight Background Scheduling & Clean Shutdown (`web/service/inbound.go`, `web/web.go`, `xray/process.go`)**:
  - Replaced full-table `GetAllInbounds()` inside 15-second NAT polling with lightweight `HasAutoNATSocksInbound()` (`WHERE enable = 1 AND protocol IN ('socks', 'mixed')`), keeping pure-SS and multi-inbound servers at zero unnecessary overhead.
  - Made delayed cron startup goroutines context-cancellable and fixed `Server.Stop()` to pass a fresh 3-second shutdown timeout to `httpServer.Shutdown()`.
  - Synchronized `xray/process.go` process state reads/writes in N5 to eliminate historical Go data race under `-race`.
- **Panel HTTPS Certificate Hot-Reload (`web/tls_reloader.go`, `web/web.go`)**:
  - Replaced one-shot startup `tls.LoadX509KeyPair` with a thread-safe `GetCertificate` hot-reloader (30s throttled stat + symlink target check). Renewed panel HTTPS certs load automatically without restarting `x-ui`, while preserving the last valid certificate across transient missing-file or mid-write mismatch states.
- **Fixed Custom Xray Core Unchanged**: SHA256 remains `a73db60b5ba3a52629368f1f25f16717381901dc2a376a048bb736a79ed63714`.

## v0.1.5 (2026-12-29)

### SOCKS5 / Mixed 1:1 NAT UDP Relay 自动公网地址适配与稳定性修复
- **1:1 NAT 自动公网 UDP Relay（不写库、不改 UI、不改核心）**：在 `XrayService` 生成运行时配置阶段，对 `enable && (socks/mixed) && wildcard listen && udp=true && ip=""` 入站自动区分主机网络环境：
  - 普通直连公网 VPS（含公网+内网多网卡）：零外部探测，完全沿用 Xray 原生行为；
  - 纯私网网卡 1:1 NAT 主机：使用纯 Go HTTPS（强制 IPv4、TLS 1.2+、禁用环境代理与重定向、128B 限流、2 源一致共识校验）自动识别公网 IPv4 并仅注入运行时 `config.json`，绝不写回 `x-ui.db`，单文件数据库跨机迁移无旧 IP 残留。
- **离线/故障自动恢复与最近有效地址保护**：新增统一低频可取消后台任务 `web/job/socks_nat_relay_job.go`（与面板 `Server.Stop()` 生命周期绑定）。开机断网/DNS 故障/503/冲突下采用 `30s -> 60s -> 120s -> 300s` 有界指数退避与 30 分钟日志去重自动恢复；已获取有效公网 IP 后遇第三方探测瞬断时，只要本机网卡指纹未变即保留最近有效公网 IP，确保在用 UDP 不断流、不触发无意义 Xray 重启。
- **公网 IP 变更自动识别（双次确认防抖）**：每 5 分钟静默复核一次；发现公网 IP 变为新地址 `B` 时需间隔 15 秒完成连续两次 2 源共识确认后才应用一次配置变更（最坏约 `5m15s` 自动恢复，单周期抖动触发 0 次重启），并在触发重载前重新核对最新数据库状态避免覆盖用户并发手动修改。
- **面板启动与超时性能优化**：将 HTTP 服务启动提前至同步 Xray 初始化之前，同步公网探测收口至单端点 `1.5s` / 总预算 `2.0s`，最坏全挂起场景面板登录仍约 `140ms` 可用、API 保存耗时 `< 6ms`。
- **SOCKS/Mixed 校验与未知字段保留加固**：`web/service/inbound.go` 与 `database/db.go` 统一改为 `map[string]interface{}` 规范化，严格校验 `auth`/`accounts`/`udp`/`ip`（与前端规范 IPv4 一致），完整保留历史未知扩展字段与多账号，无认证模式下省略多余 `accounts` 字段；遗留显式 `127.0.0.1` 默认保守保留不静默篡改。
- **固定核心与边界不变**：N6 Xray 26.5.3 自定义核心（含 SS2022 UDP 重绑与 TCP 半关闭修复）保持原 SHA256 (`a73db60b5ba3a52629368f1f25f16717381901dc2a376a048bb736a79ed63714`) 不变，UI 布局与永久安装命令保持不变。

## v0.1.4 (2026-12-28)

### 新增与改进
- **分流规则组自动联动**：修改规则组并批量保存时自动同步所有处于 `live` 状态的关联出口规则；不同入站共享同一规则组时严格保留各自指定出口；提供修改差异与影响范围预览弹窗。
- **规则组永久身份 (`groupUid`) 与历史快照持久化 (`syncMode`)**：彻底杜绝删除重建同名规则组因 SQLite ID 复用导致的串绑或旧绑定复活；历史独立快照默认保持独立，仅在用户主动预览确认后才重新联动。
- **并发一致性与全写路径乐观锁**：统一批量保存、默认规则更新与单条规则增删改的版本号单调递增，新增 `expectedAssociationDigest` 拦截多标签页过期覆盖。
- **SQLite 单文件高并发加固**：保持 `journal_mode=delete`（完全兼容原有单文件 `x-ui.db` 备份迁移习惯），启用 `_busy_timeout=10000` 与全局串行写锁及有界重试，20–50 活跃入站并发流量下 0 次 `SQLITE_BUSY`。
- **配置应用失败持续告警与一键恢复**：新增 `/n5/api/xray/apply-status`、`/n5/api/xray/reapply` 及跨 5 个核心页面的持久红色告警横幅；应用失败自动回滚保活上一次有效配置，回滚窗口内状态不误报。
- **异常历史出口黑洞隔离与标签防冲突**：写入端严格拦截非法出站参数与已移除传输；历史库损坏出口自动隔离到动态无冲突 `blackhole` 出站（绝不偷走直连，不拖垮其他好节点）。
- **自定义后台路径 (`webBasePath`) 全兼容**：统一通过 `window.resolvePanelApiUrl` 解析新接口与配置历史链接。
- **AI 默认分流规则扩充至 26 条**：新增 `muse.ai` 等主流 AI 服务域名；从旧库恢复时保留原规则，可在页面主动点击「检查默认规则更新」按需追加。
- **Xray 路由生成与重载性能大幅优化**：合并紧邻同目标同类型路由规则、批量加载 `inbounds` 消除 N+1 查询并缓存 `xray -version`。实测 10 入站中断 P50 `393.8ms` / max `457.2ms`、20 入站中断 P50 `392.3ms` / max `510.9ms`（较优化前 R2 `1901.3ms` 降低 ~73%，较原正式版 `v0.1.3` `1085.3ms` 降低 ~53%）、50 入站中断 P50 `581.3ms` / max `709.0ms`（`xray -test` 由 `8206.3ms` 降至 `226.2ms`，提速 36.3×）；无关联规则组/改名/取消预览 0 次 Xray 重启。
- **完整长期项目文档体系**：新增 `AGENTS.md` 及 `docs/PROJECT_HANDOVER.md`、`ARCHITECTURE.md`、`ROUTING_AND_EGRESS.md`、`DATABASE_AND_MIGRATION.md`、`XRAY_CORE_BASELINE.md`、`KNOWN_ISSUES_AND_FIXES.md`、`TESTING.md`、`RELEASE.md`。

### 兼容性与已知说明
- **固定 Xray 核心不变**：继续使用 `Xray 26.5.3 Custom`（SHA256 `a73db60b5ba3a52629368f1f25f16717381901dc2a376a048bb736a79ed63714`）。
- **数据库兼容**：兼容旧版单文件 `x-ui.db` 直接恢复（含 N5 v0.3.1/v0.3.4/v0.3.5 → N6 v0.1.4 及 N6 v0.1.0–v0.1.3 升级）。
- **已知限制**：正常触发 Xray 重载时，经代理承载的现有长连接（如 SSH over Proxy）仍会断开并需重连。

## v0.1.3
- 移动端侧边栏、卡片工具栏与入站表格布局优化。
