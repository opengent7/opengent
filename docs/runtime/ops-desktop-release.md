# 桌面端打包、签名与分发

> 状态：有效
> 最后核对：2026-12-12（改进 `desktop-dev-signing.ps1` 非提权 SSH 会话下仅修改 DACL 的幂等权限保护、自动探测 NuGet/用户目录 Python 3，以及可选 `-CopyToDir` 产物归档参数）。此前 2026-12-10（增加打包前防脏树与已推送门禁 `scripts/t3code-preflight.sh` / `-AllowDirty` 及构建溯源 `SOURCE.txt`）。此前 2026-12-08（v0.1.15 发布同步工具链版本 Node 26.14.0 / pnpm 12.26.0）。此前 2026-12-02（基线提交 13de2009；同步当前 Windows 打包步骤的 pnpm 12 与交叉构建示例的 Node 26.13.1）。此前 2026-11-26（附带的 WSL runtime 必须是同一提交的 OpenGent CLI 归档，D-113）。此前 2026-11-19（Windows 构建与 `desktop-dev-signing.ps1` 改为 Node.js 26；基线：主仓库 `d4df4ed6`、镜像 `22ffebfdcb`，即 t3code#80；修复 macOS launcher UUID 冲突与签名流程，局域网授权仍需安装后实测）。此前 2026-11-13（v0.1.7 三平台产物、更新源登记与下载验证完成）。此前 2026-11-07（v0.1.7 Windows 构建：密码登录才能签名、Node 24 与 electron-builder 镜像、t3code#72 恢复 Windows 自签名）。此前 2026-10-26（D1、D2 当前自签名方案与 D-087）
> 关联代码：server/internal/gateway/downloads.go、server/internal/app/gatewayapp/gateway.go、deploy/compose/docker-compose.yml、deploy/helm/opengent/templates/_helpers.tpl、server/internal/service/desktop_release.go、admin-web/src/features/desktop-releases/、scripts/t3code-preflight.sh、scripts/desktop-dev-signing.sh、scripts/desktop-dev-signing.ps1、t3code/scripts/build-desktop-artifact.ts、t3code/scripts/lib/opengent-desktop.ts、t3code/scripts/lib/opengent-adhoc-sign.ts、t3code/scripts/lib/opengent-mac-after-pack.ts、t3code/scripts/lib/opengent-mac-uuid.ts、t3code/scripts/lib/opengent-nsis.nsh

本文是 OpenGent 桌面端（T3 Code 私有镜像以 `OPENGENT_REMOTE=1` 构建）的打包与签名手册。需求见 PRD §11.9，当前决策见 D-087；D-037 保留为历史记录。

**当前桌面交付采用自签名方案。** macOS / Windows 使用稳定的自签代码签名证书，Linux 发布 SHA-256 校验和与 GPG 签名。D2 已完成（自签名方案），当前自签名交付范围已按产品负责人确认完成，不以 Apple Developer ID、Azure Trusted Signing / EV 证书或公证作为前置条件。自签名不提供操作系统默认信任，Gatekeeper / SmartScreen 仍可能提示或拦截；安装时可能需要用户允许，组织设备策略仍适用。

**D1 已完成（2026-10-26，按产品负责人指示确认）。** 相关打包修复已随[主仓库 PR #341](https://github.com/opengent7/opengent/pull/341) 和[镜像 PR #64](https://github.com/opengent7/t3code/pull/64) 合并。以下两项为人工状态确认；本轮仅更新文档，未新增构建、真机运行或自动化测试证据。CI 签名流水线及各平台细项执行证据独立维护，本轮未新增 CI 执行或测试结果。

| 平台 | D1 状态 |
| --- | --- |
| macOS x64 | 成功（按产品负责人 2026-10-26 指示确认） |
| Windows arm64 | 成功（按产品负责人 2026-10-26 指示确认） |

v0.1.7 的三平台产物、更新源登记和下载验证记录已归档到 [release-v0.1.7.md](../archive/release-v0.1.7.md)。

## 打包

在 `t3code/` 中执行（工具链版本以 `t3code/package.json` 为准，当前 Node.js 26.14.0、pnpm 12.26.0；macOS 先按下文配置自签身份）：

```bash
OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:arm64     # macOS arm64 dmg + zip
OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:x64       # macOS x64 dmg + zip
OPENGENT_REMOTE=1 pnpm dist:desktop:linux         # Linux x64 AppImage + deb（在 Linux 或 Linux 容器中）
```

`OPENGENT_REMOTE=1` 时安装包使用 OpenGent 的身份：应用 ID `com.opengent.desktop`、产品名 OpenGent、包名 `opengent`、`opengent://` 协议、OpenGent 图标与元数据，不带上游的更新源。产物在 `t3code/release/`。

## 自签名材料

```bash
scripts/desktop-dev-signing.sh init      # 一次：生成自签代码签名证书与 GPG 签名密钥
```

材料放在 `OPENGENT_DEV_SIGNING_DIR`（默认 `~/.opengent-dev-signing`，权限 0700）：

| 文件 | 用途 |
| --- | --- |
| `cert.pem` | 自签证书（CN `OpenGent Dev Signing`，仅限代码签名，825 天） |
| `signing.p12`、`p12-password` | 证书与私钥（CI 密钥库保存这两项） |
| `signing.pfx`、`signing.cer` | `export-windows` 导出的同一 PKCS#12 私钥容器与 DER 公共证书；密码仍为 `p12-password` |
| `signing.keychain-db`、`keychain-password` | macOS 独立钥匙串文件；不修改登录钥匙串，也不加入搜索列表 |
| `gnupg/`、`gpg-public.asc` | Linux 校验文件的签名密钥（独立 GNUPGHOME）与公钥 |

私钥、证书容器及密码不得提交到仓库。本地构建使用上述权限受限目录与独立钥匙串；CI 使用密钥库。公开证书与 GPG 公钥可提供给安装者核对签名身份，私钥与密码不随安装包分发。

如果 `init` 已生成 P12、但钥匙串导入失败，不要删除证书或重新生成身份；在可访问 macOS 钥匙串服务的会话执行 `scripts/desktop-dev-signing.sh import-macos` 恢复导入。此时 `export-windows` 仍可从已有 P12 导出 Windows 材料；中断的 `init` 不代表后续 GPG 初始化已完成。

## macOS：自签名构建

```bash
scripts/desktop-dev-signing.sh preflight       # 确认 t3code 工作区干净、HEAD 已推送至 origin/main 且 SDK 副本已同步
scripts/desktop-dev-signing.sh unlock
eval "$(scripts/desktop-dev-signing.sh env)"   # OPENGENT_MAC_SIGN_IDENTITY / OPENGENT_MAC_SIGN_KEYCHAIN
cd t3code && OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:arm64
```

macOS 默认构建（不带 `--signed`）的 afterPack 钩子先生成服务端编译缓存，再重写主程序与所有 Electron Helper 的 Mach-O `LC_UUID`，最后用 `OPENGENT_MAC_SIGN_IDENTITY` 签名整个应用并验证完整性及应用标识。UUID 按应用 ID、可执行文件名和 CPU 类型 / 子类型确定，区分 OpenGent、各 Helper 与原版 Electron / T3 Code；支持 arm64、x64 与 universal 的每个 slice，不修改 Electron Framework 的 UUID。后续构建器的签名发现与 DMG 签名被关闭，避免覆盖该身份。没有配置身份时仍可生成 ad-hoc 调试包，但这不能代替稳定自签名的发布验收。核对：

```bash
codesign -dv --verbose=2 /Applications/OpenGent.app 2>&1 | grep Authority   # Authority=OpenGent Dev Signing
codesign --verify --deep --strict /Applications/OpenGent.app
codesign --verify --strict -R='identifier "com.opengent.desktop"' /Applications/OpenGent.app
xcrun dwarfdump --uuid /Applications/OpenGent.app/Contents/MacOS/OpenGent
```

自签名提供稳定的签名身份；后续构建应复用同一身份，并实际验证更新后的钥匙串访问与系统权限。首次打开可能需要在“系统设置 → 隐私与安全性”中对该应用选择“仍要打开”，见[成员安装说明](guide-member-client.md#桌面端安装)。

### macOS：局域网权限归属异常

如果已经允许 OpenGent 访问局域网，却仍出现 `EHOSTUNREACH` / `No route to host`，先检查上面的签名与 UUID。`CFBundleIdentifier=com.opengent.desktop` 但签名为 `Identifier=Electron`、`Info.plist=not bound`，或整包校验失败，均不能视为正确签名。主程序 UUID 不应与同架构的 T3 Code / 原版 Electron 相同。Apple [TN3179](https://developer.apple.com/documentation/technotes/tn3179-understanding-local-network-privacy#Build-time-considerations) 明确要求唯一主程序 UUID 与可识别的代码签名；上游 [T3 Code 问题记录](https://github.com/pingdotgg/t3code/issues/18221) 和 [electron-builder 跟踪](https://github.com/electron-userland/electron-builder/issues/10297) 尚未提供可直接采用的上游修复。

退出旧版后安装重新构建、完整签名的应用，保留原有用户数据。在 Finder / Dock 中打开应用，通过应用实际使用的终端 / Agent 或远程环境连接重试同一局域网设备，并只为 OpenGent 授权；不要以从 Terminal 启动的应用测试代替权限验收，命令行父进程会影响权限归属。重写 UUID 后可能重新弹出授权提示。核对系统不再按 Electron / T3 Code UUID 归属本次连接，同时验证允许后可连接、拒绝后被阻止。不要通过给其他 Electron 应用授权、全局重置隐私数据库或关闭系统保护绕过问题。构建脚本不会安装应用或修改用户权限，签名校验通过也不代表这项实机测试已经通过。

### macOS x64：Apple Silicon 交叉打包与启动

```bash
export PATH="$HOME/.local/share/mise/installs/node/26.14.0/bin:$PATH"
export HTTPS_PROXY=http://127.0.0.1:6152 NODE_USE_ENV_PROXY=1
export CARGO_HTTP_PROXY="$HTTPS_PROXY"
rustup target add x86_64-apple-darwin
scripts/desktop-dev-signing.sh unlock
eval "$(scripts/desktop-dev-signing.sh env)"
(cd t3code && OPENGENT_REMOTE=1 pnpm dist:desktop:dmg:x64)

# 挂载生成的 DMG 后，将路径指向其中的 OpenGent.app。
app=/Volumes/OpenGent/OpenGent.app
/usr/libexec/PlistBuddy -c 'Print CFBundleIdentifier' "$app/Contents/Info.plist"
/usr/libexec/PlistBuddy -c 'Print CFBundleName' "$app/Contents/Info.plist"
/usr/libexec/PlistBuddy -c 'Print CFBundleURLTypes' "$app/Contents/Info.plist"
file "$app/Contents/MacOS/OpenGent" "$app/Contents/Resources/resource-monitor/t3-resource-monitor"
codesign -dv --verbose=2 "$app" 2>&1
codesign --verify --deep --strict "$app"
T3CODE_HOME="$(mktemp -d)" arch -x86_64 "$app/Contents/MacOS/OpenGent"
```

预期身份为 `com.opengent.desktop` / `OpenGent` / `opengent`，签名为 `Authority=OpenGent Dev Signing`。启动使用独立 `T3CODE_HOME`，不要覆盖 `HOME` 或使用已有用户数据；核对内置服务端实际就绪及持续存活，不能只看窗口出现。结束后关闭自己启动的应用并删除测试数据目录。执行 x64 启动检查需要 Rosetta；未执行的检查不记为实测通过。当前 D1 状态按上述产品负责人确认记录，历史执行边界见下文。

只生成待签名产物时，在没有签名环境变量的 shell 中使用显式开关：

```bash
(cd t3code && OPENGENT_REMOTE=1 OPENGENT_MAC_SKIP_SIGNING=1 pnpm dist:desktop:dmg:x64 --keep-stage)
```

`OPENGENT_MAC_SKIP_SIGNING=1` 仅允许 OpenGent 的 macOS 未指定 `--signed` 构建：afterPack 仍准备编译缓存并重写 UUID，但省略签名，设置 `mac.identity=null`、`mac.notarize=false`、`dmg.sign=false`，不执行 ad-hoc 签名。与 `--signed`、自签身份/钥匙串或 CSC 签名配置并用会报错，不会静默忽略签名意图。此模式只用于先产出文件、再在沙箱外签名；不能作为自签名验收通过。指定 `--signed` 的 Developer ID 路径也在 afterPack 中重写 UUID，再交给正常签名流程。

此前执行记录（2026-10-26，rebase 前镜像 `1bdb9bcbba888546b47cc39b3c6ad05824d12ee7`）：以下保留当时的构建与检查结果，114 项测试等未在 rebase 后提交上重跑。当前 macOS x64 的 D1 状态已按产品负责人确认成功；本次确认没有新增构建或运行记录。

- **已验证**：恢复 Windows NSIS 协议注册、显式 PFX 签名配置、按实际产品名检查 Windows 可执行文件，以及 sharp 背景/PNG ICNS 生成。3 个聚焦测试文件共 114 项通过，scripts 类型检查与定向 lint 通过。上述结果属于 rebase 前基线。
- **已生成并核对**：无签名 x64 `.app` 与 ZIP（含 ZIP blockmap）。`PlistBuddy` 返回 `com.opengent.desktop` / `OpenGent` / `opengent`；主程序和 resource-monitor 的 `file` 均为 `Mach-O 64-bit executable x86_64`。`unzip -tq` 返回 `No errors detected`；`iconutil -c iconset` 成功反解出 10 个图标尺寸。node-pty x64 构建完成，构建日志明确输出 `skipped macOS code signing reason=identity explicitly is set to null`。
- **当时的 DMG 结果**：完整命令退出 1，`hdiutil: create failed - 设备未配置`，随后 dmgbuild 报 `plistlib.InvalidFileException`；当时未生成 DMG。此为此前执行记录，当前 D1 已按产品负责人确认完成，不将这次失败重新列为当前待办。
- **自签名与 codesign 验证：通过（2026-10-26，沙箱外）**。`init`/`import-macos` 补好独立钥匙串后，对 x64 `.app` 副本执行 `codesign --force --deep --sign "OpenGent Dev Signing" --keychain …/signing.keychain-db`（与 afterPack 钩子相同的参数），`codesign --verify --deep --strict` 输出 `valid on disk` / `satisfies its Designated Requirement`；`codesign -dv`：`Identifier=com.opengent.desktop`、`Format=app bundle with Mach-O thin (x86_64)`、`Authority=OpenGent Dev Signing`。自签证书在 `security find-identity` 中为 `CSSMERR_TP_NOT_TRUSTED`，属预期。当时签名后未重新打包 ZIP 或重算摘要；DMG 在受限沙箱内因 `hdiutil` 失败，未在沙箱外重试。
- **当时的启动记录**：该次构建时本机未安装 Rosetta，没有启动 x64 应用，也未记录内置服务端持续存活结果；当前 D1 的成功状态来自上述产品负责人确认，不追记为该次已实测。

该次构建的 `pnpm install --frozen-lockfile` 完成依赖链接后，prepare 的 `vp config --no-agent` 因 Git 公共配置文件不可写而失败。随后以 `--frozen-lockfile --ignore-scripts` 恢复锁定依赖，构建进程设置 `pnpm_config_verify_deps_before_run=false` 避免 pnpm 自动重装再次触发该步骤，未提交锁文件变更。Rust target 与 Cargo 下载使用可写的临时 `RUSTUP_HOME` / `CARGO_HOME`；`HTTPS_PROXY=http://127.0.0.1:6152`、`NODE_USE_ENV_PROXY=1`、`CARGO_HTTP_PROXY` 按要求设置，未覆盖 `HOME`。

用户级 Electron 缓存不可写时，可设置 `ELECTRON_DOWNLOAD_CACHE_MODE=1`（electron-builder 26.15.6 的只读缓存模式）、`ELECTRON_BUILDER_CACHE=<可写临时目录>` 与 `TMPDIR=<可写临时目录>`。这些设置不代替签名或启动验证。

## Linux：校验文件与签名

```bash
scripts/desktop-dev-signing.sh checksums t3code/release
gpg --verify SHA256SUMS.asc SHA256SUMS                  # 测试者先导入 gpg-public.asc
sha256sum -c SHA256SUMS
```

## Windows

### 自签名构建：一条命令

Windows 构建机先安装 Node.js 26、pnpm 12（跟随 `t3code/package.json` 的 `packageManager`，当前 `12.26.0`）、Rust（目标 `x86_64-pc-windows-msvc` / `aarch64-pc-windows-msvc`）、Python 3、Visual Studio Build Tools 的对应 C++ 工具、对应架构的 Spectre 库与 Windows SDK，检出子模块并执行 `pnpm -C t3code install --frozen-lockfile`。附带 WSL runtime 时还需要 `tar.exe` 和相应 Linux CLI 归档，且必须是同一 t3code 提交用 `scripts/build-t3-runtime.sh` 构建的 OpenGent 归档：上游的 CLI 不认 OpenGent 的遥测开关，会按上游默认发送使用数据（D-113）；普通 Windows 包不必提供它。

在主仓库根目录执行：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/desktop-dev-signing.ps1 Build -Arch x64
# ARM64 包改用 -Arch arm64；如需构建后自动归档到指定目录（如 D 盘发布目录），附加 -CopyToDir D:\OpenGent-0.1.15-x64
```

首次执行会在 `OPENGENT_DEV_SIGNING_DIR`（默认用户目录的 `.opengent-dev-signing`）生成 `CodeSigningCert` 自签证书，导出 PFX、公共证书和随机密码，并通过仅操作 DACL（`GetAccessControl('Access')` / `SetAccessControl`）的方式幂等收紧凭据访问权限（兼容非提权 OpenSSH 会话，无需 `SeSecurityPrivilege`）；已有材料则复用，不轮换身份、不添加系统信任。若需复用 macOS/Linux 已有证书，先执行 `scripts/desktop-dev-signing.sh export-windows`，再安全传递 `signing.pfx`、`signing.cer`、`p12-password` 到 Windows 的材料目录。不要复制 macOS 钥匙串，不要将任何凭据放进仓库。

脚本在打包前默认校验 `t3code` 工作区干净且 `HEAD` 已推送至 `origin/main`（严禁从含未提交改动的脏工作区打正式发布包；仅本地联调可显式传 `-AllowDirty`），自动探测可用的 Python 3（自动跳过 `WindowsApps` 占位别名并兼容 NuGet `tools\Python*\tools\python.exe` 等非交互 SSH 未入 `PATH` 的安装位置，注入 `PYTHON`），随后通过环境变量设置 `OPENGENT_REMOTE=1`、`OPENGENT_WINDOWS_DEV_SIGNING=1`、`CSC_LINK`、`CSC_KEY_PASSWORD`，执行 `pnpm dist:desktop:win:<arch> --signed`，并在 `t3code/release/SOURCE.txt` 记录 `t3code` 与主仓库提交 SHA 及脏标记（传入 `-CopyToDir` 时一并复制安装包、blockmap、YAML 与 `SOURCE*.txt` 并校验字节长度），结束后恢复原环境。该显式自签名路径使用 SHA-256 Authenticode 并要求签名成功；缺少凭据会失败，不会退回未签名包。没有开发标记的 `--signed` 仍走上游 Azure Trusted Signing。helper 不把密码写入 pnpm 参数或 staged 配置；electron-builder 的标准 SignTool 后端仍会通过子进程参数传递密码。示例 `-ExecutionPolicy Bypass` 只作用于本次 PowerShell 进程，不修改持久执行策略；组织组策略仍优先。

NSIS 使用专用 include 注册 `opengent://`，按每用户/全机安装作用域写 `Software\Classes\opengent`，启动命令为 `"<安装目录>\OpenGent.exe" "%1"`。卸载只移除仍指向当前安装目录的注册，更新过程保留；单独设置 electron-builder 顶层 `protocols` 不足以给 NSIS 注册协议。

### 验收与 SmartScreen

在目标架构 Windows 上安装后，检查安装器、主程序和解包原生模块的 Authenticode 签名、签名证书与预期证书一致；自签证书尚未被测试机信任时，系统信任校验失败是预期行为，不等于文件没有签名。

```powershell
Get-AuthenticodeSignature '<安装包.exe>' | Format-List Status, StatusMessage, SignerCertificate
Get-AuthenticodeSignature '<安装目录>\OpenGent.exe' | Format-List Status, StatusMessage, SignerCertificate
reg query HKCU\Software\Classes\opengent /s
# 全机安装查 HKLM\Software\Classes\opengent
Start-Process 'opengent://callback'
```

最后一条只验证系统调用正确应用；完整登录回调必须使用真实登录流程，不能把测试链接当登录成功。还需验证内置服务端就绪、升级及卸载后的注册行为。x64 主机产出 ARM64 安装包不能代替 ARM64 Windows 运行验收，构建脚本也会跳过不同宿主架构的原生加载探针。

自签名不建立发布者公有信任或应用信誉。SmartScreen 仍可能显示 “Windows protected your PC”，组织策略或 Smart App Control 可能禁止继续；导入测试证书也不能承诺消除 SmartScreen。D1 与 D2 的完成状态按当前自签名方案记录，不承诺系统默认信任。[Microsoft SmartScreen 说明](https://learn.microsoft.com/en-us/windows/apps/package-and-deploy/smartscreen-reputation)、[Smart App Control 签名要求](https://learn.microsoft.com/en-us/windows/apps/develop/smart-app-control/code-signing-for-smart-app-control)。

### Windows 验证边界（2026-10-26）

- **已验证（2026-10-26，真实 Windows 10 企业版 x64）**：VS Build Tools 17.14（MSVC 14.44、x64 与 arm64 的 `link.exe` 与 Spectre 库、Windows SDK 22621）、Node 24.22.1、pnpm 11.10.0、Rust 1.99.1、Python 3.12.8 下，`desktop-dev-signing.ps1 Build -Arch x64` 退出码 0，产出 `OpenGent-0.0.45-x64.exe`（141.4 MB）、`latest.yml` 与 blockmap；构建日志 `Validated Windows payload (54 files, 12 sidecar natives)`。脚本在该机生成自签证书；`Get-AuthenticodeSignature` 显示签名者 `CN=OpenGent Dev Signing, O=OpenGent Development`、带 DigiCert 时间戳，`Status=UnknownError`（"证书链终止于不受信任的根证书"），符合自签预期。`VersionInfo.ProductName=OpenGent`。
- **安装运行（产品负责人口头确认，2026-10-26）**：在构建机上安装并测试，反馈"没有问题"；未留存注册表项、`opengent://` 回调、升级与卸载的逐项输出，这些细项仍按"未单独验证"对待。
- **当前 arm64 状态与此前证据边界**：Windows arm64 已按产品负责人 2026-10-26 指示确认成功；此前因缺 ARM64 Windows 主机，没有构建与真机运行记录，本轮未新增这些记录。升级与卸载后的注册行为仍未留存逐项输出，独立记录证据，不改变当前 D1 / D2 完成状态。
- **此前已验证**：rebase 前镜像 `1bdb9bcbba` 上的 114 项聚焦测试、scripts 类型检查、定向 lint、两架构 electron-builder 配置 schema；P12 → PFX/公共证书导出与权限；Linux NSIS 3.11 协议宏编译探针；rebase 后未重跑。
- **构建机注意事项**：
  - 通过 SSH 登录的会话里 `winget` 不可用（应用别名报 `Access is denied`），工具链需用官方安装包安装；Windows OpenSSH 会在会话结束时杀掉后台子进程，长任务用计划任务或保持 SSH 会话。
  - 构建 Web 时 `third-party-licenses` 插件会从 `raw.githubusercontent.com` 下载 SPDX 模板；该域名不可达时，先在能访问的机器上 `pnpm licenses:sync`，再把 `t3code/.generated/` 拷到构建机，构建会优先读缓存。
  - VS Build Tools 安装退出码 3010 表示成功但建议重启，构建不需要重启即可进行。
  - 签名必须在**密码登录**的会话中执行（2026-11-07，v0.1.7）：OpenSSH 公钥登录的会话没有用户凭据，DPAPI 无法保存导入的私钥，`signtool /f signing.pfx` 报 "After Private Key filter, 0 certs were left"（`Import-PfxCertificate` 也不返回证书）。远程构建时用密码登录（例如 `sshpass -f <0600 文件> ssh -o PubkeyAuthentication=no …`）运行 `desktop-dev-signing.ps1 Build`。
  - `desktop-dev-signing.ps1` 要求 Node.js 26；electron-builder 从 GitHub 下载 NSIS / winCodeSign 超时时，设置 `ELECTRON_BUILDER_BINARIES_MIRROR=https://npmmirror.com/mirrors/electron-builder-binaries/`。
  - t3code#72 之前的镜像（D-094 基线之后）在 Windows 构建中丢弃了 `CSC_LINK`，自签名构建会因没有证书失败。

在 macOS 上构建 Windows 包不可行：上游脚本只在 Windows 宿主运行 Windows 前置检查，并未在 macOS/Linux 上直接拒绝，但仍要求 Windows MSVC 原生组件。通用 electron-builder 可用 Wine/Linux 构建 NSIS，但不能因此跳过 OpenGent 的原生依赖。当前机器没有 Wine，不能将最小 NSIS 语法探针冒充完整交叉包。[electron-builder 跨平台限制](https://www.electron.build/v26/docs/features/multi-platform-build/)、[签名环境变量](https://www.electron.build/v26/docs/features/code-signing/)。

## CI 签名约定

- CI 所需的证书容器、私钥与密码保存在 CI 密钥库：`signing.p12` 以 base64 保存，另存其密码；Windows 使用 PFX 容器及其密码；Linux 签名私钥以 `gpg --export-secret-keys --armor` 的结果保存。
- 构建作业在临时目录中创建钥匙串、导入 `signing.p12`，设置 `OPENGENT_MAC_SIGN_IDENTITY` 与 `OPENGENT_MAC_SIGN_KEYCHAIN` 后构建，结束时删除钥匙串。

## 当前签名方式与验收

| 平台 | 方式 | 说明 |
| --- | --- | --- |
| macOS | 稳定自签代码签名证书 | 核对签名身份，运行 `codesign --verify --deep --strict`；允许系统提示后验证安装、启动及更新；当前不要求 Developer ID 与公证 |
| Windows | 自签证书的 Authenticode 签名 | 核对签名完整性与发布者身份，验证安装、启动及更新；证书链不受系统信任不能单独判定为文件未签名 |
| Linux | SHA-256 校验和与 GPG 分离签名 | 验证 `SHA256SUMS` 与 `SHA256SUMS.asc`，向使用者提供 GPG 公钥 |

D2 已完成（自签名方案），当前交付范围按产品负责人确认收口。实际构建与签名校验、安装、自动更新和 CI 执行证据分别留存；此状态不追认未执行的检查，本轮未新增 CI 验证结果。后续若需要系统默认信任或公证，可另行采用 Apple Developer ID、Azure Trusted Signing / EV 与公证流程；这些是可选扩展，不属于当前交付前置条件。

## 桌面端版本与更新源

更新源由 Gateway 在 `/downloads/desktop/{channel}/{file}` 提供，文件优先来自对象存储（M2 S5）：Gateway 配置了 `objectstore.*`（与控制面相同的 `OPENGENT_OBJECTSTORE__*`，Compose 与 Helm 已同时传给控制面与 Gateway）时，从桶中的 `platform/downloads/desktop/<channel>/<file>` 读取并经 Gateway 转发（不重定向到预签名地址：URL、缓存头与 Range 行为不变，对象存储不必对客户端可达）；桶中没有的文件回退到本地目录 `http.downloads_dir`（`OPENGENT_HTTP__DOWNLOADS_DIR`，迁移期间两处并存；Compose 已配置 `/srv/opengent/downloads` 只读命名卷）。对象存储读取失败时返回 502，不回退到本地目录，避免客户端拿到过时的清单。两者都未配置时禁用下载。

发布到对象存储：用任意 S3 客户端写入上述前缀，先上传安装包、zip 与 blockmap，最后上传 `latest*.yml`。例如（MinIO 客户端，`og` 为已配置的别名）：

```bash
mc cp dist/OpenGent-1.2.3-arm64.dmg dist/OpenGent-1.2.3-arm64-mac.zip dist/*.blockmap og/<bucket>/platform/downloads/desktop/stable/
mc cp dist/latest-mac.yml og/<bucket>/platform/downloads/desktop/stable/
```

AWS CLI 对应 `aws s3 cp … s3://<bucket>/platform/downloads/desktop/stable/ --endpoint-url …`。仍使用本地目录时，将命名卷以可写方式挂载到发布工具容器，Gateway 保持只读。

1. 将 electron-builder 的安装包、更新所需的 zip、blockmap 与 `latest*.yml`（例如 `latest-mac.yml`、`latest-linux.yml`、`latest.yml`；若构建器输出 `beta*.yml`，也一并保留）上传到对象存储的 `platform/downloads/desktop/<channel>/`（或复制到 `<downloads_dir>/desktop/<channel>/`）。通道只有 `stable` / `beta`；文件名必须匹配 `^[A-Za-z0-9][A-Za-z0-9._-]*$`，不能有空格或子目录，构建时应按此设置 artifactName。先发布安装包和 blockmap，最后原子替换 YAML，避免客户端下载尚不存在的文件。macOS 自动更新还需要 zip，只发布 dmg 不够。
2. 分批发布在 YAML 中设置 `stagingPercentage: 25`（0–100），由 electron-updater 执行分批选择；完整发布设为 100。保留 electron-builder 生成的版本、文件大小与 SHA-512 字段；安装包内容变更后必须重新生成清单，不手改摘要。
3. 超级管理员调用 `POST /api/v1/desktop-releases` 登记元数据。`version` 是不带 `v` 的严格 SemVer，`platform` 是 `mac` / `win` / `linux`，`arch` 例如 `arm64` / `x64`。`files` 填写文件的 `name`、字节数 `size`、Base64 SHA-512 `sha512`；`sha256` 为主安装包的 64 位十六进制 SHA-256。`staging_percentage` 记录与 YAML 相同的比例（省略默认 100）；API 不生成或改写 YAML，也不上传文件。通道、平台、架构和版本重复时返回 `CONFLICT`。
4. 在 Admin Web → 平台 → 系统设置 → 桌面端版本，查看登记列表并分别设置 stable / beta 的推荐版本与最低版本。两者都设置时最低版本不能高于推荐版本；留空可清除。公开的 `GET /api/v1/desktop-releases/policy` 返回两个通道及更新地址，使用控制面的 `http.public_url`，未配置地址时返回相对路径。
5. 验证 `GET` / `HEAD /downloads/desktop/stable/latest-mac.yml` 及清单引用的文件。YAML 响应 `Cache-Control: no-cache`，安装包与 blockmap 长期缓存（immutable），所以发布新版本必须使用新的文件名；不要覆盖已经发布的同名安装包。下载支持 Range，缺失或非法文件返回 404。

桌面端 generic provider 使用策略中的 `update_url` 作为 base URL，再请求相应的通道 YAML；目录和构建器的清单文件名必须与 electron-updater 的 channel 设置一致。客户端按 `arch-client.md`"桌面端更新"读取策略：推荐 / 最低版本为空表示不限制，低于最低版本时只阻止平台模式。已有产品负责人确认自签名安装包经平台更新源从 0.0.45 自动升级至 0.0.46 的记录（见 M3 计划 D3）；各平台与 CI 的验收仍以各自执行记录为准。
