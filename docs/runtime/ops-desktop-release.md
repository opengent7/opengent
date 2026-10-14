# 桌面端打包、签名与分发

> 状态：有效
> 最后核对：2026-10-14（M3 D1 / D2 开发阶段）
> 关联代码：scripts/desktop-dev-signing.sh、t3code/scripts/build-desktop-artifact.ts、t3code/scripts/lib/opengent-desktop.ts、t3code/scripts/lib/opengent-adhoc-sign.ts

本文是 OpenGent 桌面端（T3 Code 私有镜像以 `OPENGENT_REMOTE=1` 构建）的打包与签名手册。需求见 PRD §11.9，决策见 D-037。

**当前阶段：开发测试使用自签名材料。** Apple Developer ID 与 Windows Authenticode 证书到位之前，安装包用自签证书（macOS）与开发 GPG 密钥（Linux）签名。这些包只用于开发测试，Gatekeeper / SmartScreen 会拦截，不得对外分发。正式签名与公证（D2 的完成标准）在证书到位后进行，届时只替换签名身份与 CI 密钥。

## 打包

在 `t3code/` 中执行（需要 Node.js、pnpm 与上游工具链，见 `t3code/AGENTS.md`）：

```bash
OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:arm64     # macOS arm64 dmg + zip
OPENGENT_REMOTE=1 pnpm dist:desktop:linux         # Linux x64 AppImage + deb（在 Linux 或 Linux 容器中）
```

`OPENGENT_REMOTE=1` 时安装包使用 OpenGent 的身份：应用 ID `com.opengent.desktop`、产品名 OpenGent、包名 `opengent`、`opengent://` 协议、OpenGent 图标与元数据，不带上游的更新源。产物在 `t3code/release/`。

## 开发签名材料

```bash
scripts/desktop-dev-signing.sh init      # 一次：生成自签代码签名证书与 GPG 签名密钥
```

材料放在 `OPENGENT_DEV_SIGNING_DIR`（默认 `~/.opengent-dev-signing`，权限 0700）：

| 文件 | 用途 |
| --- | --- |
| `cert.pem` | 自签证书（CN `OpenGent Dev Signing`，仅限代码签名，825 天） |
| `signing.p12`、`p12-password` | 证书与私钥（CI 密钥库保存这两项） |
| `signing.keychain-db`、`keychain-password` | macOS 独立钥匙串文件；不修改登录钥匙串，也不加入搜索列表 |
| `gnupg/`、`gpg-public.asc` | Linux 校验文件的签名密钥（独立 GNUPGHOME）与公钥 |

不要把这些文件提交到仓库，也不要用于正式发布。

## macOS：自签名构建

```bash
scripts/desktop-dev-signing.sh unlock
eval "$(scripts/desktop-dev-signing.sh env)"   # OPENGENT_MAC_SIGN_IDENTITY / OPENGENT_MAC_SIGN_KEYCHAIN
cd t3code && OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:arm64
```

未签名构建（不带 `--signed`）的 afterPack 钩子用 `OPENGENT_MAC_SIGN_IDENTITY` 签名整个应用；没有设置时退回 ad-hoc 签名。核对：

```bash
codesign -dv --verbose=2 /Applications/OpenGent.app 2>&1 | grep Authority   # Authority=OpenGent Dev Signing
codesign --verify --deep --strict /Applications/OpenGent.app
```

自签名的好处是签名身份稳定：更新后钥匙串中保存的平台登录凭据与系统隐私权限仍然有效（ad-hoc 签名每次构建都不同）。首次打开仍需在 Finder 中右键"打开"，或在"系统设置 → 隐私与安全性"中允许。

## Linux：校验文件与签名

```bash
scripts/desktop-dev-signing.sh checksums t3code/release
gpg --verify SHA256SUMS.asc SHA256SUMS                  # 测试者先导入 gpg-public.asc
sha256sum -c SHA256SUMS
```

## Windows

Windows 打包验证与签名一起暂缓（2026-10-14 决定）。开发阶段计划用 PowerShell `New-SelfSignedCertificate -Type CodeSigningCert` 生成自签证书，通过 electron-builder 的 `CSC_LINK` / `CSC_KEY_PASSWORD` 签名；正式发布使用 Azure Trusted Signing 或 EV 证书。

## CI

- 签名材料只保存在 CI 密钥库：`signing.p12` 以 base64 保存，另存其密码；Linux 签名私钥以 `gpg --export-secret-keys --armor` 的结果保存。
- 构建作业在临时目录中创建钥匙串、导入 `signing.p12`，设置 `OPENGENT_MAC_SIGN_IDENTITY` 与 `OPENGENT_MAC_SIGN_KEYCHAIN` 后构建，结束时删除钥匙串。

## 正式签名（证书到位后）

| 平台 | 方式 | 说明 |
| --- | --- | --- |
| macOS | Developer ID Application + Hardened Runtime + notarytool | 走上游的 `--signed` 流程；凭据在 CI 密钥库 |
| Windows | Azure Trusted Signing 或 EV 证书 | 上游已有 Azure Trusted Signing 配置 |
| Linux | 正式 GPG 发布密钥 | `SHA256SUMS.asc`，公钥公布在下载页 |
