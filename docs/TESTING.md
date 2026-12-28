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
