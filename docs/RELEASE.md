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
