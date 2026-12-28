# N6-UI Xray 核心长期基线与源码溯源

## 1. 固定运行时契约
- **Xray 版本**：`Xray 26.5.3 Custom`（Linux amd64）
- **固定 `xray` 主程序 SHA256**：`a73db60b5ba3a52629368f1f25f16717381901dc2a376a048bb736a79ed63714`
- **运行时位置**：`/usr/local/x-ui/bin/xray-linux-amd64`（由 `xray/process.go` 调度，与根目录 `go.mod` 编译出的面板 `x-ui` 为两个独立二进制）。
- **公开获取地址**：每个正式 Release 均附带 `Xray-linux-64.zip`（含 `xray`、`geoip.dat`、`geosite.dat`）及 `SHA256SUMS`；不可变基线归档位于 `https://github.com/torr9522/n6-ui/releases/download/v0.1.1/Xray-linux-64.zip`。

## 2. 四维度可复现性核实（实测真相）

| 核实维度 | 状态 | 说明 |
|---|---|---|
| 1. 面板 `x-ui` 源码可从 GitHub 独立重编 | **YES** | 根目录 `go.mod` + Go `1.26.0` + CGO，详见 `AGENTS.md` |
| 2. 固定 Xray 二进制可从 GitHub Release 无认证直接取得 | **YES** | 正式 Release 资产 `Xray-linux-64.zip` + `SHA256SUMS` |
| 3. 自定义 Xray 核心源码已在仓库内且可独立继续二开 | **YES** | 完整源码位于仓库 `xray-core/` 独立 Go module，无需本地私密补丁 |
| 4. `xray-core/` 使用标准构建命令是否逐字节复现当前发布核心 | **YES（逐字节一致）** | 见下方构建与核对说明 |

- `xray-core/` 源码已完整包含 SS2022 稳定性修复（提交 `e51284f` 与 `bd88f9b`）。
- 使用 Go 1.26.0 执行 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" -o xray ./main` 可**逐字节复现**正式发布固定核心 SHA256：`a73db60b5ba3a52629368f1f25f16717381901dc2a376a048bb736a79ed63714`。

## 3. N6 独有 Xray 核心二开内容（`xray-core/`）
1. **Shadowsocks 2022 UDP 源端口重绑**：当客户端经 NAT 或中转链路发生 UDP 源端口变化时，正确复用/更新回包会话连接，避免回包丢失导致断流。
2. **Shadowsocks 2022 单包异常隔离**：单个异常加密包不再中断整条 UDP 会话或波及后续正常数据包。
3. **singbridge TCP EOF 与半关闭修复**：修复 TCP 单向半关闭提前撕毁双向流的问题。
4. **路由上下文保留**：采用 `context.WithoutCancel` 保留 `InboundTag` 与 Dispatcher 所需 Context Value，确保 SS2022 入站流量准确命中 N5/N6 分流规则。
5. **访问 IP 日志支持**：保留面板单端口访问 IP 统计所需的 Xray access log 兼容能力。


## 4. 从 `xray-core/` 编译与校验命令
```bash
cd xray-core
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 \
  go build -trimpath -buildvcs=false -ldflags "-s -w -buildid=" \
  -o ../bin/xray-linux-amd64 ./main
../bin/xray-linux-amd64 version
sha256sum ../bin/xray-linux-amd64
```
