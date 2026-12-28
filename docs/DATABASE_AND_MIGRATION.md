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
