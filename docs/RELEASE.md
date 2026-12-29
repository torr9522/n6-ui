# N6-UI 正式发布与回滚流程

## 1. 零中断窗口发布顺序（核心原则）
`main/install.sh` 中的默认安装标签 `XUI_RELEASE_TAG` 指向正式 Release 资产。为避免 `main` 先切换版本号而 Release 资产尚未上传导致用户安装失败，必须遵循以下顺序：
1. 在发布分支（如 `release/v0.1.4`）更新 `config/version`、`install.sh`、`CHANGELOG.md`、`README.md`、`README_EN.md` 与文档。
2. 推送发布分支到 `origin`，确认 GitHub Actions CI 全部通过。
3. 基于该精确通过 CI 的 Commit 构建正式发布包 `x-ui-linux-amd64.tar.gz`，配齐验证过的固定 `Xray-linux-64.zip`（内含 `xray` SHA256 `a73db60b5ba3a52629368f1f25f16717381901dc2a376a048bb736a79ed63714`）并生成 `SHA256SUMS`。
4. 在该 Commit 上创建 Annotated Tag（如 `v0.1.4`）并推送，创建正式 GitHub Release 并上传 `x-ui-linux-amd64.tar.gz`、`Xray-linux-64.zip`、`SHA256SUMS`。
5. 通过**无认证公网 `curl`** 验证上述 3 个资产全部可下载且 `SHA256SUMS` 校验一致。
6. 将 `main` 快进合并（fast-forward）到同一 Commit 并推送，确认 `main` 分支 GitHub Actions CI 再次全绿。
7. 在全新隔离环境执行永久安装命令完成最终公网验收：
   ```bash
   bash <(curl -Ls https://raw.githubusercontent.com/torr9522/n6-ui/main/install.sh)
   ```

## 2. 禁止事项
- 严禁强推 `main`，严禁删除或覆盖历史正式 Tag 与既有 Release 资产。
- 发现已发布版本存在真实 Bug 时，必须递增补丁版本号规范发布，不得静默替换旧 Tag。
- 严禁混用 `n5-ui` 与 `n6-ui` 的面板包与 Xray 核心。

## 3. 发布异常回滚
若新版本在公网安装验收中出现阻断：
- 立即提交一条新提交把 `main/install.sh` 的 `XUI_RELEASE_TAG` 指回上一稳定版本（如 `v0.1.3`）并推送，保障永久安装命令立即可用；
- 历史固定版本安装命令始终可用：`XUI_RELEASE_TAG=v0.1.3 bash <(curl -Ls https://raw.githubusercontent.com/torr9522/n6-ui/main/install.sh)`。

## SOCKS5 / Mixed 1:1 NAT UDP Relay 自动适配规范（正式版）
- **核心模块**：`web/service/socks_nat_relay.go`、`web/job/socks_nat_relay_job.go`、`web/service/xray.go`、`web/web.go`、`web/service/inbound.go`、`database/db.go`。
- **优先级**：1) 手动 `UDP Relay IP`（最高，含公网/内网/CGNAT/回环）> 2) 显式非通配 `listen`（保护 CN2/IPS 内网组网与 `127.0.0.1`）> 3) 本机存在非虚拟全局公网 IPv4 网卡（0 次外部探测，原生 Xray）> 4) 纯私网网卡 1:1 NAT 自动探测（仅在运行时注入 `bin/config.json`，不写库）。
- **恢复与防抖策略**：同步冷探测上限 `1.5s`/端点、`2.0s` 总预算，且 `httpServer.Serve` 先于 `startTask()` 启动；离线/失败后按 `30s -> 60s -> 120s -> 300s` 退避自动恢复并做 30 分钟日志去重；稳态每 5 分钟复核，遇第三方瞬断且网卡指纹未变时保留 `lastValidIP` 不中断在用 UDP；公网 IP 变更需间隔 15 秒连续两次 2 源共识确认后才执行一次重载（最坏约 `5m15s`），并重读最新 DB 防止覆盖用户并发修改。
- **旧库兼容与遗留 `127.0.0.1`**：保持单文件 `x-ui.db`（`journal_mode=delete`）与未知 JSON 扩展字段/多账号保留；历史库中已显式写入 `settings.ip="127.0.0.1"` 的节点默认保守保留，如需切回自动模式请在面板编辑清空 `UDP Relay IP` 并保存。
- **TLS 证书迁移规范**：数据库中仅保存证书路径（`webCertFile`/`webKeyFile` 及 `stream_settings.tlsSettings.certificates`），不包含私钥正文；跨机或原机迁移带证书面板时，除使用 SQLite `.backup` 备份 `x-ui.db` 外，必须完整保留实际引用的证书目录、软链接目标、私钥 `0600` 权限、`/etc/x-ui/share_addresses.json` 以及 ACME 续签/重载脚本。
- **Debian 11 构建说明**：Debian 11 系统 glibc 为 2.31，若预编译二进制在更高 glibc 环境构建，应在 Debian 11 容器或本机使用独立 Go 1.26.0 工具链（不覆盖系统 Go）按正式 Tag 源码编译。
- **已知边界限制**：PAT 外部映射端口 != 内部监听端口、纯私网非对称多出口（入口 IP != 出口 IP）、以及可上网 NAT 主机上仅供内网使用的通配节点仍需手动填写 `listen` 或 `UDP Relay IP`。
