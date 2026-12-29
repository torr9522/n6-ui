# N6-UI 数据库结构、并发保护与备份迁移指南

## 1. 数据库位置与 SQLite 运行契约
- **默认路径**：`/etc/x-ui/x-ui.db`
- **连接参数**：`file:/etc/x-ui/x-ui.db?_busy_timeout=10000`
- **日志模式**：`PRAGMA journal_mode=delete`（**刻意不开启 WAL**），确保目录中只存在单个 `x-ui.db` 文件，不产生 `-wal`/`-shm` 依赖，完全兼容单文件备份与迁移。
- **并发写保护**：所有前后台写操作（规则组/出口/规则、入站 CRUD、`AddTraffic`、`DisableInvalidInbounds`、`AccessIPService`、`XrayMergeService` 历史落库）均经由 `database.WithWriteLock` 串行化并支持最多 8 次有界整事务重试，20–50 活跃入站高并发流量下 0 次用户可见 `SQLITE_BUSY`。

## 2. 核心数据表与外部文件边界

### 数据库内保存的数据（位于 `x-ui.db`）
- `users`：管理员账号与密码哈希。
- `settings`：面板端口、监听地址、`webBasePath`、面板 HTTPS 证书路径、Xray 模板配置、N5 扩展开关等。
- `inbounds`：全部入站节点（端口、协议、UUID/密码、Reality 私钥/公钥/shortIds、TLS 证书**路径**、流量上下行、总流量上限、到期时间、启停状态）。
- `n5_egresses`、`n5_egress_pools`、`n5_egress_pool_members`：出口节点与出口池定义。
- `n5_traffic_policies`、`n5_traffic_policy_rules`、`n5_traffic_policy_bindings`：分流规则组、执行策略与绑定关系。
- `n5_xray_config_history`：配置合并与应用状态历史。
- `n5_subscriptions` / `inbound_access_ips`：订阅元数据与单端口访问 IP 统计。

### 数据库外的必要文件（迁移时须按需额外保存）
> **注意**：`x-ui.db` 中对普通 TLS 证书仅保存**绝对文件路径**，不保存 PEM 证书正文与私钥！Reality 密钥则保存在 `inbounds.stream_settings` JSON 内，无需外部文件。
1. **面板 HTTPS 与节点 TLS 证书目录**（若使用 TLS）：通常位于 `/etc/x-ui/certs/`、`/root/cert/` 或 Let's Encrypt/acme.sh 部署的目标目录；迁移前请核对 `settings`（`webCertFile`/`webKeyFile`）与 `inbounds.stream_settings` 引用的全部绝对路径，并在新环境恢复到相同路径（私钥权限 `0600`）。
2. **自定义分享地址配置**（若存在）：`/etc/x-ui/share_addresses.json`。
3. **自动续签配置**（如 `acme.sh` / `certbot` cron/systemd timer）：记录续签域名与部署钩子，按需在新机重建，不建议盲目跨机拷贝整个 `/root/.acme.sh` 账户目录。

## 3. 安全迁移标准操作步骤（适用于旧版升级及 N5 → N6 迁移）
> 切勿在面板运行且正在写入时直接 `cp /etc/x-ui/x-ui.db` 作为唯一备份；优先使用 `sqlite3 .backup` 或先停服务再拷贝。

```bash
# 1. 创建高权限备份目录并做一致性备份
mkdir -p /root/xui-migration-backup && chmod 700 /root/xui-migration-backup
sqlite3 /etc/x-ui/x-ui.db ".backup '/root/xui-migration-backup/x-ui.db'"
sqlite3 /root/xui-migration-backup/x-ui.db "PRAGMA integrity_check;"   # 必须输出 ok

# 2. 备份必要外部文件（如存在）
[ -d /etc/x-ui/certs ] && cp -a /etc/x-ui/certs /root/xui-migration-backup/
[ -f /etc/x-ui/share_addresses.json ] && cp -a /etc/x-ui/share_addresses.json /root/xui-migration-backup/

# 3. 停止旧面板并记录 SHA256
systemctl stop x-ui
sha256sum /root/xui-migration-backup/x-ui.db > /root/xui-migration-backup/SHA256SUMS

# 4. 使用目标项目永久安装命令安装最新正式版
bash <(curl -Ls https://raw.githubusercontent.com/torr9522/n6-ui/main/install.sh)

# 5. 停止新装面板，恢复旧库与必要外部文件
systemctl stop x-ui
cp -f /root/xui-migration-backup/x-ui.db /etc/x-ui/x-ui.db
rm -f /etc/x-ui/x-ui.db-wal /etc/x-ui/x-ui.db-shm
[ -d /root/xui-migration-backup/certs ] && cp -a /root/xui-migration-backup/certs /etc/x-ui/
[ -f /root/xui-migration-backup/share_addresses.json ] && cp -a /root/xui-migration-backup/share_addresses.json /etc/x-ui/

# 6. 启动并验收
systemctl start x-ui
systemctl status x-ui --no-pager
```

## 4. 旧版 AI 规则保留与回滚说明
- **不静默覆盖旧规则**：从 `N5 v0.3.1`/`v0.3.4` 或 `N6 v0.1.3` 恢复旧数据库后，原有的 12 条 AI 默认域名和历史独立快照会完整保留，不会擅自改写；如需追加 `muse.ai` 等新版默认域名（共 26 条），请进入「分流规则 → AI 分流 → 检查默认规则更新」确认后一键追加并自动同步正常关联节点。
- **幂等与回滚**：重复重启面板多次对数据库完全幂等；若需回滚，停止服务后恢复 `/root/xui-migration-backup/x-ui.db` 并重新安装原历史固定版本即可。

## SOCKS5 / Mixed 1:1 NAT UDP Relay 自动适配规范（正式版）
- **核心模块**：`web/service/socks_nat_relay.go`、`web/job/socks_nat_relay_job.go`、`web/service/xray.go`、`web/web.go`、`web/service/inbound.go`、`database/db.go`。
- **优先级**：1) 手动 `UDP Relay IP`（最高，含公网/内网/CGNAT/回环）> 2) 显式非通配 `listen`（保护 CN2/IPS 内网组网与 `127.0.0.1`）> 3) 本机存在非虚拟全局公网 IPv4 网卡（0 次外部探测，原生 Xray）> 4) 纯私网网卡 1:1 NAT 自动探测（仅在运行时注入 `bin/config.json`，不写库）。
- **恢复与防抖策略**：同步冷探测上限 `1.5s`/端点、`2.0s` 总预算，且 `httpServer.Serve` 先于 `startTask()` 启动；离线/失败后按 `30s -> 60s -> 120s -> 300s` 退避自动恢复并做 30 分钟日志去重；稳态每 5 分钟复核，遇第三方瞬断且网卡指纹未变时保留 `lastValidIP` 不中断在用 UDP；公网 IP 变更需间隔 15 秒连续两次 2 源共识确认后才执行一次重载（最坏约 `5m15s`），并重读最新 DB 防止覆盖用户并发修改。
- **旧库兼容与遗留 `127.0.0.1`**：保持单文件 `x-ui.db`（`journal_mode=delete`）与未知 JSON 扩展字段/多账号保留；历史库中已显式写入 `settings.ip="127.0.0.1"` 的节点默认保守保留，如需切回自动模式请在面板编辑清空 `UDP Relay IP` 并保存。
- **TLS 证书迁移规范**：数据库中仅保存证书路径（`webCertFile`/`webKeyFile` 及 `stream_settings.tlsSettings.certificates`），不包含私钥正文；跨机或原机迁移带证书面板时，除使用 SQLite `.backup` 备份 `x-ui.db` 外，必须完整保留实际引用的证书目录、软链接目标、私钥 `0600` 权限、`/etc/x-ui/share_addresses.json` 以及 ACME 续签/重载脚本。
- **Debian 11 构建说明**：Debian 11 系统 glibc 为 2.31，若预编译二进制在更高 glibc 环境构建，应在 Debian 11 容器或本机使用独立 Go 1.26.0 工具链（不覆盖系统 Go）按正式 Tag 源码编译。
- **已知边界限制**：PAT 外部映射端口 != 内部监听端口、纯私网非对称多出口（入口 IP != 出口 IP）、以及可上网 NAT 主机上仅供内网使用的通配节点仍需手动填写 `listen` 或 `UDP Relay IP`。

---

## TLS Certificate Auto-Reload & Batch Production Migration Standard

### 1. How TLS Certificate Auto-Reload Works
- **Xray Inbound TLS (Fixed Custom Core)**:
  - Both N5 (`128f9c34...`) and N6 (`a73db60b...`) fixed Xray 26.5.3 cores run `setupOcspTicker()` for file-path certificates (`certificateFile` + `keyFile`) whenever `oneTimeLoading` is omitted or `false`.
  - Default reload interval is **3600 seconds (1 hour)** (or `ocspStapling` seconds if configured). Existing TCP/SSH connections are NOT dropped during reload.
  - **Caveat**: If a certificate or key file is temporarily missing/unreadable at the exact ticker moment (`filesystem.ReadCert` error), Xray's `setupOcspTicker` returns and stops reloading until next Xray restart. Always deploy renewed certificates in-place or via atomic symlink/file replacement (as `acme.sh --install-cert` does), never `rm` followed by slow copy.
  - When `acme.sh --install-cert` deploys directly to `/etc/x-ui/certs/<domain>/{fullchain.pem,privkey.pem}` and `oneTimeLoading` is not `true`, leaving `Le_ReloadCmd` empty does NOT block Xray from picking up renewed certificates within 1 hour, and avoids unnecessary `systemctl restart x-ui` disconnects on proxy-carried SSH sessions.
- **Panel HTTPS (`webCertFile` / `webKeyFile`)**:
  - As of N5 `v0.3.7` / N6 `v0.1.6`, `web/tls_reloader.go` provides a thread-safe `GetCertificate` hot-reloader (30s stat + symlink check). Panel HTTPS picks up renewed certs automatically without restarting `x-ui` and retains the last valid certificate across transient missing-file or cert/key mismatch states.

### 2. Standard Batch Production Migration Procedure
1. **Read-Only Audit First**: OS, GLIBC (`ldd --version`), NICs (public vs 1:1 NAT), current panel version, Xray SHA256, `PRAGMA integrity_check`, inbounds/egresses/policies/bindings, other web services (`caddy`/`nginx`/`r2-drive`/`dx-3fv-agent`), and all certificate paths + ACME cron/prereqs (`socat`, port 80/DNS, `Le_RealFullChainPath`, `Le_RealKeyPath`).
2. **Independent Root-Only Backup (`0700`)**: Store under `/root/n6-migration-backup/<ip>/<ts>-before-<target>/` with online SQLite `.backup`, stopped DB snapshot, old `/usr/local/x-ui` archive, `/etc/x-ui/certs`, `/etc/x-ui/share_addresses.json`, systemd units, `/usr/bin/x-ui`, ACME configs, `SHA256SUMS`, and `ROLLBACK.md`.
3. **Prepare Target Binary Before Stopping Old Panel**:
   - **Debian 12+ (GLIBC >= 2.34)**: Download official GitHub Release `x-ui-linux-amd64.tar.gz` + `SHA256SUMS` and verify checksums before stopping the running service.
   - **Debian 11 (GLIBC 2.31)**: Build natively from the exact official GitHub Release Tag using an isolated Go 1.26.0 toolchain in `/tmp` (never modify system Go) and delete the temp build dir after swap; always keep the verified official Xray binary.
4. **Minimal-Downtime Swap & Post-Verification**:
   - Stop `x-ui` -> take stopped DB snapshot -> atomic binary swap -> start `x-ui` (typically `< 1s`~`2.5s` downtime).
   - Verify `integrity_check=ok`, unchanged admin/inbound hashes, preserved `auth=noauth` or custom auth, preserved custom ports/routing/AI rules, real external TCP/UDP/TLS/routing checks, and >= 5~10 min zero-extra-restart observation.
