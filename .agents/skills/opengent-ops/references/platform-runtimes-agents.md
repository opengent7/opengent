# 平台超管：Runtime 发布灰度、Agent 目录与桌面端发布

对应平面：`ogctl platform`（仅使用 `OPENGENT_PLATFORM_TOKEN`）。

---

## 1. Runtime 版本与灰度发布（`runtimes`）

### 标准上线 Runbook（登记 → 校验 → 发布 → 灰度 → 全量/默认）

1. **查看当前版本、灰度与自动登记策略**：
   ```bash
   ./bin/ogctl platform call listRuntimes
   ./bin/ogctl platform call listRuntimeRollouts --all-pages
   ./bin/ogctl platform call getRuntimeRegistrationSettings
   ```
2. **从镜像自描述自动登记新 Runtime 版本（D-131，推荐）**（镜像引用须带不可变 `@sha256:...` digest，控制面自动读取 OCI Labels 中的版本号、T3 版本、`features` 与预装 CLI 清单，并按策略自动发起验证）：
   ```bash
   ./bin/ogctl platform runtime register \
     --from-image registry.cn-hangzhou.aliyuncs.com/opengent/runtime@sha256:<64位十六进制> --dry-run
   ./bin/ogctl platform runtime register \
     --from-image registry.cn-hangzhou.aliyuncs.com/opengent/runtime@sha256:<64位十六进制>
   ```
   - 离线或无法直连镜像仓库时，可传入镜像内的 `/opt/opengent/runtime.json` 副本：`--manifest-file ./runtime.json`；
   - 兼容无 OCI Labels 的历史旧镜像时，再回退手工登记 `./bin/ogctl platform call createRuntime -d @runtime.json`。
3. **可选：开启验证通过自动发布并设为默认（单租户/私有化）**：
   ```bash
   ./bin/ogctl platform describe updateRuntimeRegistrationSettings
   ./bin/ogctl platform call updateRuntimeRegistrationSettings \
     -d '{"auto_verify_on_register":true,"auto_promote":"on_verified"}' --dry-run
   ```
4. **查看或手动触发验证结果**（`auto_verify_on_register=true` 且已配置验证项目时登记后已自动触发）：
   ```bash
   ./bin/ogctl platform call listRuntimeVerifications -p runtime_version=v0.1.15 --all-pages
   ./bin/ogctl platform call verifyRuntime -p runtime_version=v0.1.15
   ```
5. **发布为可用版本**（`auto_promote=manual` 时）：
   ```bash
   ./bin/ogctl platform call publishRuntime -p runtime_version=v0.1.15
   ```
6. **创建灰度发布（Rollout）并逐步推进**：
   ```bash
   ./bin/ogctl platform describe createRuntimeRollout
   ./bin/ogctl platform call createRuntimeRollout -d @rollout.json --dry-run
   ./bin/ogctl platform call createRuntimeRollout -d @rollout.json

   # 观察进度
   ./bin/ogctl platform call getRuntimeRollout -p rollout=rlo_...

   # 暂停 / 恢复 / 取消 / 扩大比例（promote / cancel 为高危，需先 dry-run 并确认后 --yes）
   ./bin/ogctl platform call pauseRuntimeRollout -p rollout=rlo_...
   ./bin/ogctl platform call resumeRuntimeRollout -p rollout=rlo_...
   ./bin/ogctl platform call promoteRuntimeRollout -p rollout=rlo_... -d '{"canary_percent":50}' --dry-run
   ./bin/ogctl platform call cancelRuntimeRollout -p rollout=rlo_... --dry-run
   ```
7. **设为默认 / 弃用 / 紧急拉黑（高危，需 `--yes`）**：
   ```bash
   ./bin/ogctl platform call setDefaultRuntime -p runtime_version=v0.1.15 --dry-run
   ./bin/ogctl platform call deprecateRuntime -p runtime_version=v0.1.13 --dry-run
   ./bin/ogctl platform call blockRuntime -p runtime_version=v0.1.12 -d '{"reason":"CVE-XXXX"}' --dry-run
   ```

---

## 2. 全局 Agent 目录与制品治理（`agents`）

### 标准版本治理 Runbook（创建 → 拉取或离线上传制品 → 验证 → 发布 → 弃用/拉黑）

1. **查看目录与版本**：
   ```bash
   ./bin/ogctl platform call listAgents
   ./bin/ogctl platform call getAgent -p agent=claude-code
   ./bin/ogctl platform call listAgentVersions -p agent=claude-code
   ```
2. **手动添加新版本**：
   ```bash
   ./bin/ogctl platform describe createAgentVersion
   ./bin/ogctl platform call createAgentVersion -p agent=claude-code -d @version.json
   ```
3. **在线拉取制品 或 离线上传二进制归档（`application/gzip`）**：
   ```bash
   # 在线拉取
   ./bin/ogctl platform call fetchAgentArtifacts -p agent=claude-code -p version=2.1.0

   # 离线上传（使用 --file 而非 --data）
   ./bin/ogctl platform call uploadAgentArtifact \
     -p agent=claude-code -p version=2.1.0 -p platform=linux-amd64 \
     --file ./claude-code-2.1.0-linux-amd64.tar.gz --dry-run
   ```
4. **标记已验证并发布到通道**：
   ```bash
   ./bin/ogctl platform call verifyAgentVersion -p agent=claude-code -p version=2.1.0
   ./bin/ogctl platform describe publishAgentVersion
   ./bin/ogctl platform call publishAgentVersion -p agent=claude-code -p version=2.1.0 -d '{"channel":"stable"}'
   ```
5. **修改默认启用策略 / 弃用 / 拉黑（高危，需 `--yes`）**：
   ```bash
   ./bin/ogctl platform call updateAgent -p agent=claude-code -d '{"enabled_by_default":true}' --dry-run
   ./bin/ogctl platform call deprecateAgentVersion -p agent=claude-code -p version=2.0.0 --dry-run
   ./bin/ogctl platform call blockAgentVersion -p agent=claude-code -p version=1.9.0 -d '{"reason":"安全漏洞"}' --dry-run
   ```

---

## 3. 桌面端版本与更新策略（`desktop-releases`）

```bash
# 查看已登记版本与当前通道策略
./bin/ogctl platform call listDesktopReleases --all-pages
./bin/ogctl platform call getDesktopReleasePolicy

# 登记新版本
./bin/ogctl platform describe createDesktopRelease
./bin/ogctl platform call createDesktopRelease -d @release.json --dry-run

# 更新通道策略（高危，影响全部桌面端更新行为）
./bin/ogctl platform describe updateDesktopReleasePolicy
./bin/ogctl platform call updateDesktopReleasePolicy -p channel=stable -d @policy.json --dry-run
```
