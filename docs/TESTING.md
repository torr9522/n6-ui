# N6-UI 自动化测试与隔离验收指南

## 1. 日常快速验证（可在任意开发机运行，不触碰 `/etc/x-ui`）
```bash
git diff --check
go vet ./...
CGO_ENABLED=1 go test -count=1 ./...
CGO_ENABLED=1 go test -race -count=1 ./database ./web/service ./web/service/n5 ./web/service/n5/simple
for f in scripts/test-*.js; do node "$f"; done
bash -n install.sh install_en.sh x-ui.sh
```

```bash
# N6 额外运行 xray-core SS2022 与 singbridge race 测试
(cd xray-core && go test -race -count=1 ./common/singbridge/... ./proxy/shadowsocks/... ./proxy/shadowsocks_2022/...)
```


## 2. 隔离实时运行与真实网络验收原则
因面板默认读写 `/etc/x-ui/x-ui.db` 并从工作目录启动 `bin/xray-linux-amd64`，**严禁在开发宿主机直接运行实时面板测试或 `install.sh`**。标准隔离方式：
1. **网络隔离**：创建独立 `ip netns` 与 veth 互联；在隔离 `netns` 的 `lo` 上配置多个可独立观测的源 IP（避开 `geoip:private` 网段，如离线 `netns` 内使用 `93.184.216.10/11/12/13/99`），搭建 TCP/UDP Echo 服务打印客户端真实源 IP（`SRC=<ip>|payload`）。
2. **文件系统隔离**：在 `ip netns exec <ns> unshare -m bash -c 'mount --make-rprivate / && mount --bind <tmp_etc> /etc/x-ui && mount --bind <tmp_bin> /usr/local/x-ui/bin && cd /usr/local/x-ui && exec <panel_bin>'` 中运行被测面板，确保宿主机 `/etc/x-ui` 与 `/usr/local/x-ui` 零修改。
3. **进程清理隔离**：仅遍历 `ip netns pids <ns>` 清理本命名空间内的测试进程，严禁使用宿主机范围的 `pkill`。

## 3. 核心验收清单
- **多出口真实转发**：分别配置 DIRECT 与多个上游代理出口（SOCKS5 / SS / VLESS），验证目标侧观测源 IP 严格匹配，断网时 0 次偷走直连，多入站共享同一规则组时 0 串线。
- **规则组实时联动与快照保护**：新增规则后检查全部 `live` 关联同步生效，检查 `snapshot` 规则不被自动改写，删除重建同名组不继承旧绑定。
- **自定义 `webBasePath`**：测试 `/`、`/custompanel/`、`/admin/`、`/a/b/` 下页面加载与新接口返回 HTTP 200。
- **配置应用失败反馈**：占用某入站端口制造真实启动失败，确认旧配置继续服务、5 个核心页面出现红色告警且刷新保留，释放端口后点击「重新应用」立即恢复 `applied`。
- **重载中断测量**：使用持续 TCP（100–150ms）与 UDP（150–200ms）探针，禁止吞咽异常或丢弃失败样本，区分正常运行期与主动重载期。
- **固定 Xray 核心核对**：校验 `bin/xray-linux-amd64` SHA256 严格等于 `a73db60b5ba3a52629368f1f25f16717381901dc2a376a048bb736a79ed63714`。

## SOCKS5 / Mixed 1:1 NAT UDP Relay 自动适配规范（正式版）
- **核心模块**：`web/service/socks_nat_relay.go`、`web/job/socks_nat_relay_job.go`、`web/service/xray.go`、`web/web.go`、`web/service/inbound.go`、`database/db.go`。
- **优先级**：1) 手动 `UDP Relay IP`（最高，含公网/内网/CGNAT/回环）> 2) 显式非通配 `listen`（保护 CN2/IPS 内网组网与 `127.0.0.1`）> 3) 本机存在非虚拟全局公网 IPv4 网卡（0 次外部探测，原生 Xray）> 4) 纯私网网卡 1:1 NAT 自动探测（仅在运行时注入 `bin/config.json`，不写库）。
- **恢复与防抖策略**：同步冷探测上限 `1.5s`/端点、`2.0s` 总预算，且 `httpServer.Serve` 先于 `startTask()` 启动；离线/失败后按 `30s -> 60s -> 120s -> 300s` 退避自动恢复并做 30 分钟日志去重；稳态每 5 分钟复核，遇第三方瞬断且网卡指纹未变时保留 `lastValidIP` 不中断在用 UDP；公网 IP 变更需间隔 15 秒连续两次 2 源共识确认后才执行一次重载（最坏约 `5m15s`），并重读最新 DB 防止覆盖用户并发修改。
- **旧库兼容与遗留 `127.0.0.1`**：保持单文件 `x-ui.db`（`journal_mode=delete`）与未知 JSON 扩展字段/多账号保留；历史库中已显式写入 `settings.ip="127.0.0.1"` 的节点默认保守保留，如需切回自动模式请在面板编辑清空 `UDP Relay IP` 并保存。
- **TLS 证书迁移规范**：数据库中仅保存证书路径（`webCertFile`/`webKeyFile` 及 `stream_settings.tlsSettings.certificates`），不包含私钥正文；跨机或原机迁移带证书面板时，除使用 SQLite `.backup` 备份 `x-ui.db` 外，必须完整保留实际引用的证书目录、软链接目标、私钥 `0600` 权限、`/etc/x-ui/share_addresses.json` 以及 ACME 续签/重载脚本。
- **Debian 11 构建说明**：Debian 11 系统 glibc 为 2.31，若预编译二进制在更高 glibc 环境构建，应在 Debian 11 容器或本机使用独立 Go 1.26.0 工具链（不覆盖系统 Go）按正式 Tag 源码编译。
- **已知边界限制**：PAT 外部映射端口 != 内部监听端口、纯私网非对称多出口（入口 IP != 出口 IP）、以及可上网 NAT 主机上仅供内网使用的通配节点仍需手动填写 `listen` 或 `UDP Relay IP`。
