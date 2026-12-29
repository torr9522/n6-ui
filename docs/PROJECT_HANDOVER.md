# N6-UI 项目交接与长期开发指南

## 1. 项目来源与演进脉络
- **上游渊源**：起源于开源 `vaxilu/x-ui` 生态，经早期个人分支迭代后独立建立 `torr9522/n6-ui` 仓库维护。
- **兼容性策略**：保留 `x-ui` 运行时契约（systemd 服务名 `x-ui`、安装目录 `/usr/local/x-ui`、数据库 `/etc/x-ui/x-ui.db`、管理脚本 `x-ui`、旧 API 路径），使旧面板备份数据库可平滑恢复。
- **N6-UI 与 N5-UI 的关系**：N6-UI 以 N5-UI 为功能基线并新增单用户 Shadowsocks 2022 支持与 SS2022 核心稳定性修复（`xray-core/` 内含 UDP 换源端口重绑、单包异常处理、TCP EOF/半关闭与路由上下文保留），定位为逐步承接旧面板迁移的新一代主线。
- **已验证演进里程碑（以真实 Git 历史为准）**：
  - 早期基线：引入 N5 简易模式（出口管理、出口规则、分流规则组）、配置合并与历史记录、单端口访问 IP 统计、订阅与分享地址扩展。
  - SOCKS/Mixed UDP 修复：修复 SOCKS/Mixed 默认 UDP Relay IP 写死 `127.0.0.1` 的问题，使 `listen` 与 `UDP Relay IP` 独立且默认留空自动回传真实地址。
  - 精简与核心加固：彻底移除不再使用的防火墙 IP 限制/封禁与限速模块；保留总流量、到期时间与 Access IP 统计；修复 SS2022 传输与 UDP 换源端口问题；修复 Dokodemo-door/Tunnel 分流优先级与移除 Xray 26.5.3 已废弃的 `kcp`/`http`/`quic` 传输。
  - 移动端 UI 适配：修复手机端侧边栏遮挡、操作列与表格列宽截断。
  - **`v0.1.4`（本轮正式发布）**：完成分流规则组自动联动重构、永久 `groupUid` 身份、历史快照持久化防误联动、跨入口乐观锁与预览摘要校验、自定义 `webBasePath` 统一解析、SQLite 单文件高并发无锁死写入、异常历史出口黑洞隔离与标签防冲突、跨 5 页配置应用失败持久告警横幅、AI 默认规则扩充至 26 条（含 `muse.ai`），以及 Xray 路由规则紧邻合并性能重构（50 入站校验提速 36×–48×，20 入站真实中断降至 ~0.36–0.51 秒）。

## 2. 当前稳定能力清单
- **入站协议**：VMess、VLESS（含 Reality 分享）、Trojan、Shadowsocks（Legacy Shadowsocks AEAD（`aes-256-gcm` 等）+ Shadowsocks 2022 单用户（`2022-blake3-aes-128-gcm`、`2022-blake3-aes-256-gcm`、`2022-blake3-chacha20-poly1305`；不支持 multi-user / EIH / multi-key））、SOCKS、Mixed、HTTP、Dokodemo-door、Tunnel。
- **分流与出口**：N5 出口（SOCKS5 / Shadowsocks / VLESS / VMess / Trojan / 出口池兼容）、分流规则组（内置 AI 26 条默认域名 + 自定义规则组）、规则组批量编辑与影响范围预览、多入站共享同一规则组但各自保留独立出口、出口故障黑洞隔离不回退直连。
- **运维与体验**：桌面端 & 移动端响应式页面、自定义后台路径 `webBasePath`、配置应用失败持久告警与一键重新应用、单文件 `x-ui.db` 备份恢复兼容。

## 3. 当前已知限制（如实声明）
1. **配置重载与代理承载长连接**：面板沿用 Xray 进程重启式重载（未做热更新）。当发生真实 Xray 重载时，经由代理承载的现有 TCP/SSH 长连接会断开并需重连；本版本通过跳过无关联/仅改名/取消预览的无效重启，以及路由规则合并将 10/20/50 入站重载中断压缩到 ~0.4–0.7 秒。
2. **外部网络波动**：历史上曾观察到真实外部 IX 转发至海外落地线路的偶发分钟级中断，尚未被证明由单一协议或面板配置引起；排查此类外部线路问题时应优先结合端到端抓包与中间转发链路定位，切勿直接归因于面板。
3. **单用户 SS2022 边界**（N6 适用）：N6 仅支持单用户 SS2022，不支持 multi-user / EIH / multi-key。

## 4. 新开发机从零接手步骤（仅依赖 GitHub）
```bash
# 1. 克隆正式仓库
git clone https://github.com/torr9522/n6-ui.git
cd n6-ui

# 2. 确认处于最新正式主干与版本
git log -n 5 --oneline
cat config/version

# 3. 确认工具链（Go 1.26.0 + gcc/cgo + Node 18+）
go version && gcc --version | head -n 1 && node -v

# 4. 运行完整本地校验
go vet ./...
CGO_ENABLED=1 go test -count=1 ./...
for f in scripts/test-*.js; do node "$f"; done
bash -n install.sh x-ui.sh

# 5. 编译面板并获取对应正式 Release 的固定 Xray 核心
CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o x-ui .
curl -fL -o Xray-linux-64.zip "https://github.com/torr9522/n6-ui/releases/download/v0.1.1/Xray-linux-64.zip"
mkdir -p bin && unzip -p Xray-linux-64.zip xray > bin/xray-linux-amd64 && chmod +x bin/xray-linux-amd64
unzip -p Xray-linux-64.zip geoip.dat > bin/geoip.dat
unzip -p Xray-linux-64.zip geosite.dat > bin/geosite.dat
echo "a73db60b5ba3a52629368f1f25f16717381901dc2a376a048bb736a79ed63714  bin/xray-linux-amd64" | sha256sum -c -
```

## SOCKS5 / Mixed 1:1 NAT UDP Relay 自动公网地址适配（本地候选）
- **实现位置**：`web/service/socks_nat_relay.go`（在 `XrayService.getXrayConfigWithMetaExcluding()` 运行时注入，位于 `xray.TestConfig` 与 `p.Stop()` 之前、SQLite 事务之外）。
- **数据库纯净性**：自动模式下数据库不持久化自动探测到的公网 IPv4，保证单文件 `x-ui.db` 跨服务器迁移无残留旧 IP；历史遗留显式 `settings.ip="127.0.0.1"` 默认保留不静默篡改，需用户手动清空恢复自动模式。
- **优先级**：显式手动 `UDP Relay IP` > 显式非通配 `listen`（保护 CN2/IPS 内网组网与 `127.0.0.1`）> 本机存在全局公网 IPv4 网卡（零外部探测，沿用 Xray 原生行为）> 纯私网网卡 1:1 NAT 自动探测（复用 `install.sh` 三个 HTTPS IPv4 端点、严格 2 源一致校验、4s 有界超时、5m 正缓存 / 2m 负缓存 + 网卡指纹变更失效）。
- **已知边界**：PAT 外部端口与内部监听端口不一致、多出口或入口 IP 与出口 IP 不同的服务器、以及可上网 NAT 主机上的纯内网通配节点仍需显式指定 `listen` 或 `UDP Relay IP`。

## SOCKS5 / Mixed 1:1 NAT UDP Relay 自动适配规范（正式版）
- **核心模块**：`web/service/socks_nat_relay.go`、`web/job/socks_nat_relay_job.go`、`web/service/xray.go`、`web/web.go`、`web/service/inbound.go`、`database/db.go`。
- **优先级**：1) 手动 `UDP Relay IP`（最高，含公网/内网/CGNAT/回环）> 2) 显式非通配 `listen`（保护 CN2/IPS 内网组网与 `127.0.0.1`）> 3) 本机存在非虚拟全局公网 IPv4 网卡（0 次外部探测，原生 Xray）> 4) 纯私网网卡 1:1 NAT 自动探测（仅在运行时注入 `bin/config.json`，不写库）。
- **恢复与防抖策略**：同步冷探测上限 `1.5s`/端点、`2.0s` 总预算，且 `httpServer.Serve` 先于 `startTask()` 启动；离线/失败后按 `30s -> 60s -> 120s -> 300s` 退避自动恢复并做 30 分钟日志去重；稳态每 5 分钟复核，遇第三方瞬断且网卡指纹未变时保留 `lastValidIP` 不中断在用 UDP；公网 IP 变更需间隔 15 秒连续两次 2 源共识确认后才执行一次重载（最坏约 `5m15s`），并重读最新 DB 防止覆盖用户并发修改。
- **旧库兼容与遗留 `127.0.0.1`**：保持单文件 `x-ui.db`（`journal_mode=delete`）与未知 JSON 扩展字段/多账号保留；历史库中已显式写入 `settings.ip="127.0.0.1"` 的节点默认保守保留，如需切回自动模式请在面板编辑清空 `UDP Relay IP` 并保存。
- **TLS 证书迁移规范**：数据库中仅保存证书路径（`webCertFile`/`webKeyFile` 及 `stream_settings.tlsSettings.certificates`），不包含私钥正文；跨机或原机迁移带证书面板时，除使用 SQLite `.backup` 备份 `x-ui.db` 外，必须完整保留实际引用的证书目录、软链接目标、私钥 `0600` 权限、`/etc/x-ui/share_addresses.json` 以及 ACME 续签/重载脚本。
- **Debian 11 构建说明**：Debian 11 系统 glibc 为 2.31，若预编译二进制在更高 glibc 环境构建，应在 Debian 11 容器或本机使用独立 Go 1.26.0 工具链（不覆盖系统 Go）按正式 Tag 源码编译。
- **已知边界限制**：PAT 外部映射端口 != 内部监听端口、纯私网非对称多出口（入口 IP != 出口 IP）、以及可上网 NAT 主机上仅供内网使用的通配节点仍需手动填写 `listen` 或 `UDP Relay IP`。
