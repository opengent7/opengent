# v0.1.7 发布与验收记录

> 状态：已完成
> 最后核对：2026-11-13（发布、发布后验收和办公室测试节点复核全部完成）
> 关联代码：docs/runtime/ops-release.md、docs/runtime/ops-desktop-release.md、server/、deploy/、t3code/

## 结论

OpenGent v0.1.7 发布门已于 2026-11-12 收口，发布后的节点复核于 2026-11-13 完成。该版本可以作为正式版本使用。

- 合并提交为 `c13e62b2`。
- `v0.1.7` 与 `sdk/go/v0.1.7` 已推送，均解析到合并提交。
- [GitHub Release v0.1.7](https://github.com/opengent7/opengent/releases/tag/v0.1.7) 为正式版，包含 20 个发布资产。
- Runtime 固定为 T3 Code `a8a43b64d6`。该提交未推送到 `opengent7/t3code`，源码由 t3code#74 补回为 `c3bab1c79e`（源码树相同），main 已在 #381 改指该提交，见下文。

## 发布前与发布后验收

- `make gen`、Go / SDK / Admin Web 检查、依赖审计和本地 CI 等价检查通过；GitHub Actions 因账单限制未运行。
- 成员恢复的三个回归通过：休眠唤醒恢复上次会话、会话撤销后保留草稿、运行中休眠后保留已有记录。
- 退出登录前后的 descriptor 请求与授权头检查通过。
- 浏览器预览真实键盘输入通过。
- Gateway `/p/`、`/m/` 真实回合和跨协议回合通过。
- Helm / K3s 使用内网主机名的平台地址场景通过。
- 办公室测试节点的 SSH、隧道端口和数据库 heartbeat 已恢复。

## 交付物

- 两种架构的平台镜像已推送。
- 两个 Helm Chart 已打包并上传。
- macOS arm64 / x64、Linux x64、Windows x64 安装包已构建并上传。
- Linux `SHA256SUMS` / `SHA256SUMS.asc` 校验通过；Windows Authenticode 签名存在，自签证书链不受系统默认信任属于预期现象。
- 平台 stable 已登记 macOS arm64 / x64、Linux x64、Windows x64 四条 `0.1.7` 版本，推荐版本和最低版本均为 `0.1.7`。
- `latest-mac.yml`、`latest-linux.yml`、`latest.yml` 及其引用的安装包、blockmap、校验文件经 Gateway `GET` / `HEAD` 验证通过。

## t3code 子模块提交的补救（2026-11-13）

合并 #380 时记录的 t3code 子模块提交 `a8a43b64d6` 只存在于发布工作树的本地子模块中，没有推送；该工作树删除后提交随之丢失，带子模块克隆 main 或 `v0.1.7` 会失败。

- 按产生该提交的会话日志，在 `53b39d58cd` 上依序重放改动、格式化与提交，得到相同的四个提交；跟踪文件数（31,805）与第二个提交的变更统计与日志一致。
- 用重建源码重新构建 Runtime 制品，与已发布的 `t3code:a8a43b64d6` 比较：归一化提交号与按内容哈希命名的分块后，Web 与 CLI 文件逐字节一致，只有 Vite manifest 的条目顺序不同。
- t3code#74 以 rebase 合并，t3code main 为 `c3bab1c79e`，源码树与核对过的重建提交相同；制品 `t3code:c3bab1c79e`（arm64 / x64 与用户 Web）已发布。
- 主仓库 #381 把子模块指向 `c3bab1c79e`。`v0.1.7` 标签已发布，不移动，仍记录 `a8a43b64d6`；GitHub Release 说明中写明从源码构建时执行 `git -C t3code checkout c3bab1c79e`。

## 发布范围外的延期项

以下事项不阻塞 v0.1.7：

- Claude provider 验证按约定跳过。
- GitHub Actions 账单恢复前不处理。
- PyPI / npm 发布延后。
- Windows 构建机恢复可达后清理临时签名材料。

后续版本仍使用 [版本与发布手册](../runtime/ops-release.md) 和[桌面端打包、签名与分发手册](../runtime/ops-desktop-release.md)。
