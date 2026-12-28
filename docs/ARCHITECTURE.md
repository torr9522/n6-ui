# N6-UI 源码架构与功能定位索引

## 1. 总体架构
`N6-UI` 采用单体 Go Web 服务（Gin + GORM/SQLite + 嵌入式 HTML/Vue/Ant Design Vue 1.x 模板）管理独立子进程 `bin/xray-linux-amd64`。

```mermaid
flowchart LR
    UI["Vue / Ant Design 模板<br/>web/html/*"] --> API["Gin Controllers<br/>web/controller/*"]
    API --> SVC["业务 Services<br/>web/service/*"]
    SVC --> LOCK["database.WithWriteLock<br/>SQLite delete 模式"]
    LOCK --> DB[("/etc/x-ui/x-ui.db")]
    SVC --> MERGE["XrayMergeService + XrayExtService<br/>规则合并 / 紧邻压缩 / 黑洞隔离"]
    MERGE --> XSVC["XrayService.RestartXray<br/>TestConfig -> Stop -> Start / Rollback"]
    XSVC --> XRAY["bin/xray-linux-amd64<br/>(Xray 26.5.3 Custom)"]
```

## 2. 目录结构
- `main.go`：CLI 入口（启动 Web、重置账号端口、旧库迁移）。
- `config/`：`version` 文件与版本读取逻辑。
- `database/`：`db.go`（SQLite 连接、`_busy_timeout=10000`、自动建表）、`lock.go`（全局串行写锁 + 8 次有界重试）、`model/` 与 `model/n5/`（ORM 模型）。
- `web/web.go`：Gin 路由、定时任务（`CheckXrayRunningJob`、`XrayTrafficJob`、`AccessIPJob`、`CheckInboundJob`）。
- `web/controller/`：核心面板控制器（`inbound.go` 含 `@every 10s` 重启调度器、`xui.go`、`setting.go`、`access_ip.go`、`n5/` 与 `n5/simple/`）。
- `web/service/`：核心服务（`inbound.go`、`xray.go`、`xray_apply_state.go`、`setting.go`、`access_ip.go`、`n5/` 与 `n5/simple/`）。
- `web/html/` & `web/assets/`：服务端渲染模板（`common/js.html` 注入 `basePath`、`resolvePanelApiUrl` 与 `<n5-config-apply-banner>`）、前端协议模型（`web/assets/js/model/xray.js`）。
- `xray/`：`process.go`（Xray 进程启停、`TestConfig`、`xray -version` 缓存、gRPC 流量采集）、`config.go`。
- `xray-core/`：独立 Go module，包含当前自定义 Xray 26.5.3 核心完整源码。
- `scripts/`：面板构建/打包脚本与前端模型/UI 回归测试（`test-*.js`）。
- `install.sh` / `x-ui.sh` / `x-ui.service`：远程永久安装脚本、运维脚本与 systemd 单元。

## 3. 功能到源码精确索引

| 要修改或排查的功能 | 精确源码文件 |
|---|---|
| 面板版本号与 Xray 版本常量 | `config/version`, `install.sh` |
| SQLite 初始化、忙超时、全局写锁与重试 | `database/db.go`, `database/lock.go` |
| 入站增删改、传输白名单、流量落库 | `web/service/inbound.go`, `web/controller/inbound.go` |
| SOCKS / Mixed UDP Relay IP 与协议前端模型 | `web/assets/js/model/xray.js`, `web/html/xui/inbound_modal.html`, `scripts/test-socks-udp-model.js` |
| 废弃传输（kcp/http/quic）拦截 | `web/service/inbound.go`, `web/assets/js/model/xray.js`, `scripts/test-transport-model.js` |
| Dokodemo-door / Tunnel 默认与分流优先级 | `web/service/xray.go` (`ensureDokodemoTunnelRouting`) |
| N5 出口校验与 CRUD | `web/service/n5/common.go`, `web/service/n5/egress.go`, `web/service/n5/simple/egress.go` |
| 规则组永久身份 `groupUid` 与历史快照判定 | `web/service/n5/simple/group_identity.go`, `web/service/n5/simple/live_sync.go` |
| 分流规则组 CRUD、默认 AI 26 条域名模板、批量保存与预览 | `web/service/n5/simple/traffic_rule_group.go`, `web/service/n5/templates/` |
| 简易出口规则 CRUD、主动同步预览与删除保护 | `web/service/n5/simple/rule.go`, `web/controller/n5/simple/rule.go` |
| 高级分流策略 API 及简易规则写保护 | `web/service/n5/traffic_policy.go`, `web/controller/n5/traffic_policy.go` |
| Xray 路由生成、紧邻同目标合并、黑洞隔离与模板合并 | `web/service/n5/xray_ext.go`, `web/service/n5/xray_merge.go` |
| Xray 重启、失败自动回滚、坏历史出口隔离、`apply-status` | `web/service/xray.go`, `web/service/xray_apply_state.go`, `web/controller/n5/xray.go` |
| Xray 子进程启停、`TestConfig`、版本缓存 | `xray/process.go` |
| 自定义 `webBasePath` 统一解析与全局失败告警横幅 | `web/html/common/js.html`, `web/html/n5/simple_traffic_rule_group.html` |
| 单端口访问 IP 记录 | `web/service/access_ip.go`, `web/controller/access_ip.go`, `web/job/access_ip_job.go` |
| 订阅与分享地址（`share_addresses.json`） | `web/service/n5/subscription.go`, `web/controller/n5/subscription.go`, `web/assets/js/model/xray.js` |
| 手机端布局与表格列宽 | `web/html/xui/inbounds.html`, `web/html/common/sider.html`, `scripts/test-mobile-ui-layout.js` |
