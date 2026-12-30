# OpenGent 实例 Runtime 镜像（make runtime-image 或 make runtime-image-multiarch 构建，上下文为 runtime/）。
# 进程树：tini → og-init（仅留 CAP_SETUID/SETGID）→ runtime-agent（og-runtime:10002）+ T3（agent:10001，只监听 127.0.0.1:3773）。
# 模块化分层架构（D-143）：
#   1. 5 个内置 Provider CLI 在独立多阶段目标中并行安装，各自仅输出自身文件与 /opt/opengent/runtime.d/cli/<key>.json；
#   2. base 目标（0 Provider，~531 MiB）：基础 OS 与 Chrome 依赖 → envd → code-server → R8 包装脚本与 /etc 配置 → T3 归档 → 平台二进制与基础清单；
#   3. full 默认目标：FROM base + 5 个 COPY --link 独立 CLI 层（零父层耦合，供控制面按需直接合成任意 Provider 子集变体基座）。
# 版本元数据（OCI Labels 与 /opt/opengent/runtime.json + /opt/opengent/runtime.d/cli/*.json）统一由构建脚本注入，先导出 runtime-metadata，验证通过后构建 base/full。
# 基础镜像按多架构 index digest 固定，升级时同步更新标签与顶部 index digest：
#   docker buildx imagetools inspect node:24-trixie-slim

ARG NODE_BASE_IMAGE=node:24-trixie-slim@sha256:7f486cabe892bff8fef04c0f7da8dba84a560be3e4e2740b7a86afc57ebec315
ARG CODEX_VERSION=0.162.1
ARG CLAUDE_CODE_VERSION=2.1.300
ARG OPENCODE_VERSION=2.4.6
ARG PI_VERSION=1.8.0
ARG ANTIGRAVITY_VERSION=1.5.26
ARG ANTIGRAVITY_BUILD_ID=5842117080252416
ARG ANTIGRAVITY_SHA512_AMD64=329e6075826b130477140cc53d19c51dc92336d417283902d33414a0bef4e3fbc9c504c93d8c3174ed5e2449d9378edffefbaeaca0c0a1c40a4b2fb74fb7fe81
ARG ANTIGRAVITY_SHA512_ARM64=e4c21ab9f2d4e201f987eac13a57a984874d5ac5baea8f8aed7a976bd218f1a691c6cb6ac67aa9316f1653c4da83bc1df2d44748d00b4748cfe507ee5f0c7f4a

# CubeSandbox 不像 E2B 自动注入 envd，镜像需自带 envd 供沙箱数据面以 root 启动 og-init。
FROM ghcr.io/tencentcloud/cubesandbox-base:2026.16@sha256:a1dd972a4eef85448f967daed3bda42c6be2b7f42bf64c1f4d38e63b3e935472 AS cube-envd

FROM ${NODE_BASE_IMAGE} AS os-deps
# openssh-client / gh 供实例内 Git SSH 克隆与 GitHub 工作流；libatomic1 为原生 t3 二进制依赖；bubblewrap 为 Codex Linux 沙箱；同时装 T3 chrome-headless-shell 系统依赖（Debian 13 使用 t64 后缀）。
# 基础镜像尚无 ca-certificates，apt 保持默认签名校验的 HTTP 源。
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
    git openssh-client gh ca-certificates curl tini ripgrep fd-find jq procps python3 sqlite3 libatomic1 bubblewrap \
    libnss3 libglib2.0-0t64 libatk1.0-0t64 libatk-bridge2.0-0t64 libatspi2.0-0t64 \
    libdbus-1-3 libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxrandr2 libxkbcommon0 libgbm1 libasound2t64 libexpat1 \
    fonts-liberation \
 && rm -rf /var/lib/apt/lists/*

# ---------------------------------------------------------------------------
# 模块化核心 Agent CLI 独立构建阶段（D-131、D-143）：
# 各阶段完全独立于 T3 / 平台二进制变更且零路径重叠；产出的 /out-<key> 经 COPY --link
# 追加到 full 尾部，使任意 Provider 子集变体与标准版共享逐字节一致的层 digest。
# ---------------------------------------------------------------------------

FROM ${NODE_BASE_IMAGE} AS cli-claude-code
ARG TARGETARCH
ARG CLAUDE_CODE_VERSION
RUN --mount=type=cache,id=runtime-npm-claude-${TARGETARCH},target=/root/.npm \
    mkdir -p /out-claude-code/usr/local /out-claude-code/opt/opengent/runtime.d/cli \
 && npm install -g --prefix /out-claude-code/usr/local "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && /out-claude-code/usr/local/bin/claude --version \
 && printf '{"key":"claude-code","version":"%s","order":1}\n' "${CLAUDE_CODE_VERSION}" > /out-claude-code/opt/opengent/runtime.d/cli/claude-code.json \
 && chmod -R a+rX /out-claude-code && chmod 0644 /out-claude-code/opt/opengent/runtime.d/cli/claude-code.json \
 && rm -rf /root/.config /root/.cache /root/.local /root/.claude*

FROM ${NODE_BASE_IMAGE} AS cli-codex
ARG TARGETARCH
ARG CODEX_VERSION
RUN --mount=type=cache,id=runtime-npm-codex-${TARGETARCH},target=/root/.npm \
    mkdir -p /out-codex/usr/local /out-codex/opt/opengent/runtime.d/cli \
 && npm install -g --prefix /out-codex/usr/local "@openai/codex@${CODEX_VERSION}" \
 && /out-codex/usr/local/bin/codex --version \
 && printf '{"key":"codex","version":"%s","order":2}\n' "${CODEX_VERSION}" > /out-codex/opt/opengent/runtime.d/cli/codex.json \
 && chmod -R a+rX /out-codex && chmod 0644 /out-codex/opt/opengent/runtime.d/cli/codex.json \
 && rm -rf /root/.config /root/.cache /root/.local /root/.codex

FROM ${NODE_BASE_IMAGE} AS cli-opencode
ARG TARGETARCH
ARG OPENCODE_VERSION
# 安装后固定单份平台二进制并清理 @opencode/cli 冗余架构/musl 副本（amd64 节省 ~780 MiB、arm64 节省 ~255 MiB，并锁定 x64-baseline 防止无 AVX2 沙箱宿主机 SIGILL）。
RUN --mount=type=cache,id=runtime-npm-opencode-${TARGETARCH},target=/root/.npm \
    mkdir -p /out-opencode/usr/local /out-opencode/opt/opengent/runtime.d/cli \
 && npm install -g --prefix /out-opencode/usr/local "@opencode/cli@${OPENCODE_VERSION}" \
 && case "$(uname -m)" in \
      x86_64)  oc_bin="/out-opencode/usr/local/lib/node_modules/@opencode/cli/node_modules/@opencode/cli-linux-x64-baseline/bin/opencode" ;; \
      aarch64) oc_bin="/out-opencode/usr/local/lib/node_modules/@opencode/cli/node_modules/@opencode/cli-linux-arm64/bin/opencode" ;; \
      *)       oc_bin="" ;; \
    esac \
 && if [ -n "$oc_bin" ] && [ -f "$oc_bin" ]; then \
      ln -f "$oc_bin" /out-opencode/usr/local/lib/node_modules/@opencode/cli/bin/opencode.exe; \
    fi \
 && rm -rf /out-opencode/usr/local/lib/node_modules/@opencode/cli/node_modules/@opencode \
 && /out-opencode/usr/local/bin/opencode --version \
 && printf '{"key":"opencode","version":"%s","order":3}\n' "${OPENCODE_VERSION}" > /out-opencode/opt/opengent/runtime.d/cli/opencode.json \
 && chmod -R a+rX /out-opencode && chmod 0644 /out-opencode/opt/opengent/runtime.d/cli/opencode.json \
 && rm -rf /root/.config /root/.cache /root/.local /root/.opencode

FROM ${NODE_BASE_IMAGE} AS cli-pi
ARG TARGETARCH
ARG PI_VERSION
RUN --mount=type=cache,id=runtime-npm-pi-${TARGETARCH},target=/root/.npm \
    mkdir -p /out-pi/usr/local /out-pi/opt/opengent/runtime.d/cli \
 && npm install -g --prefix /out-pi/usr/local "@earendil-works/pi-coding-agent@${PI_VERSION}" \
 && /out-pi/usr/local/bin/pi --version \
 && printf '{"key":"pi","version":"%s","order":4}\n' "${PI_VERSION}" > /out-pi/opt/opengent/runtime.d/cli/pi.json \
 && chmod -R a+rX /out-pi && chmod 0644 /out-pi/opt/opengent/runtime.d/cli/pi.json \
 && rm -rf /root/.config /root/.cache /root/.local /root/.pi

# Antigravity（agy）CLI 固定版本层：官方多架构 tar.gz + sha512 校验；默认受 R8 包装脚本禁用个人 OAuth 登录（D-131）。
FROM os-deps AS cli-antigravity
ARG ANTIGRAVITY_VERSION
ARG ANTIGRAVITY_BUILD_ID
ARG ANTIGRAVITY_SHA512_AMD64
ARG ANTIGRAVITY_SHA512_ARM64
RUN set -eu; case "$(uname -m)" in \
      x86_64) folder="linux-x64"; file="cli_linux_x64.tar.gz"; sum="$ANTIGRAVITY_SHA512_AMD64" ;; \
      aarch64) folder="linux-arm"; file="cli_linux_arm64.tar.gz"; sum="$ANTIGRAVITY_SHA512_ARM64" ;; \
      *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;; \
    esac; \
    url="https://storage.googleapis.com/antigravity-public/antigravity-cli/${ANTIGRAVITY_VERSION}-${ANTIGRAVITY_BUILD_ID}/${folder}/${file}"; \
    curl -fsSL --retry 3 -o /tmp/antigravity.tar.gz "$url"; \
    echo "${sum}  /tmp/antigravity.tar.gz" | sha512sum -c -; \
    mkdir -p /out-antigravity/opt/antigravity /out-antigravity/usr/local/bin /out-antigravity/opt/opengent/runtime.d/cli; \
    tar -xzf /tmp/antigravity.tar.gz -C /out-antigravity/opt/antigravity --no-same-owner; \
    rm -f /tmp/antigravity.tar.gz; \
    bin="$(find /out-antigravity/opt/antigravity -maxdepth 3 -type f \( -name antigravity -o -name agy \) | sort | head -n 1)"; \
    if [ -z "$bin" ]; then echo "antigravity binary not found in archive" >&2; exit 1; fi; \
    rel="${bin#/out-antigravity}"; \
    chmod -R a+rX /out-antigravity/opt/antigravity && chmod a+rx "$bin"; \
    AGY_CLI_DISABLE_AUTO_UPDATE=true "$bin" --version >/dev/null; \
    ln -sf "$rel" /out-antigravity/usr/local/bin/antigravity && ln -sf "$rel" /out-antigravity/usr/local/bin/agy; \
    printf '{"key":"antigravity","version":"%s","order":5}\n' "${ANTIGRAVITY_VERSION}" > /out-antigravity/opt/opengent/runtime.d/cli/antigravity.json; \
    chmod 0644 /out-antigravity/opt/opengent/runtime.d/cli/antigravity.json

# ---------------------------------------------------------------------------
# base 目标（0 Provider 最小底座，~531 MiB）
# ---------------------------------------------------------------------------
FROM os-deps AS runtime-seed
ARG TARGETARCH
# agent（10001，家目录 0700）：工作负载；og-runtime（10002，无登录 shell/家目录）：平台伴随进程。
RUN groupadd -g 10001 agent && useradd -m -u 10001 -g agent -s /bin/bash agent && chmod 0700 /home/agent \
 && groupadd -g 10002 og-runtime && useradd -M -d /nonexistent -u 10002 -g og-runtime -s /usr/sbin/nologin og-runtime \
 && mkdir -p /workspace && chown agent:agent /workspace
COPY --from=cube-envd /usr/bin/envd /usr/bin/envd
# code-server 置于高频变更的 T3 归档之前以复用层缓存；校验双架构 sha256，升级时同步更新版本与摘要。
# 运行时按需以 agent 启动并只监听 127.0.0.1:13337（--auth none 依赖 Gateway 端口预览的所有者校验）。
ARG CODE_SERVER_VERSION=4.141.0
ARG CODE_SERVER_SHA256_AMD64=65bcd20b524d03eb1b5adb7f360244599ef0e5b74089a46a982d32c074b97a29
ARG CODE_SERVER_SHA256_ARM64=e5cc78da1d631c6cf6162f9b18eeaa8ee9d3239e1a88bb99d0602cdc5fa1852d
RUN set -eu; case "$(uname -m)" in \
      x86_64) arch=amd64; sum="$CODE_SERVER_SHA256_AMD64" ;; \
      aarch64) arch=arm64; sum="$CODE_SERVER_SHA256_ARM64" ;; \
      *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;; \
    esac; \
    pkg="code-server-${CODE_SERVER_VERSION}-linux-${arch}"; \
    curl -fsSL --retry 3 -o /tmp/code-server.tar.gz "https://github.com/coder/code-server/releases/download/v${CODE_SERVER_VERSION}/${pkg}.tar.gz"; \
    echo "${sum}  /tmp/code-server.tar.gz" | sha256sum -c -; \
    mkdir -p /opt/code-server && tar -xzf /tmp/code-server.tar.gz -C /opt/code-server --strip-components=1 --no-same-owner; \
    rm -f /tmp/code-server.tar.gz; /opt/code-server/bin/code-server --version >/dev/null; rm -rf /root/.config /root/.local
# Agent R8 包装脚本（禁止个人订阅登录，支持挂载制品与按需安装 ACP Agent）；og-init 将 /opt/opengent/bin 置于 PATH 首位。
COPY --chmod=0755 bin/ /opt/opengent/bin/
# 防止登录/交互式 shell 的 /etc/profile 将 /usr/local/bin 放到前面遮蔽 R8 包装脚本。
COPY --chmod=0644 etc/profile.d/00-opengent-path.sh /etc/profile.d/00-opengent-path.sh
RUN chmod 0755 /etc/profile.d && printf '\n[ -r /etc/profile.d/00-opengent-path.sh ] && . /etc/profile.d/00-opengent-path.sh\n' >> /etc/bash.bashrc
# Qwen Code 系统级设置（root 所有，强制 openai 认证并关闭遥测）。
COPY --chmod=0644 etc/qwen-code/settings.json /etc/qwen-code/settings.json
# COPY --chmod 会把隐式创建的父目录也设为 0644（无执行位），导致 agent 读不到设置并在 Qwen Code 0.26+ 拒绝启动。
RUN chmod 0755 /etc/qwen-code
# T3Code 系统级 ManagedPolicy 入口（D-131 Phase 3）：只读根文件系统（Docker/K8s/SSH）下将固定路径符号链接至
# 每实例独立的 root:root 0755 tmpfs（/run/opengent/t3code-policy.json），由 og-init 原子写入 0644，agent 仅可读不可改。
RUN mkdir -p /etc/t3code && chown root:root /etc/t3code && chmod 0755 /etc/t3code \
 && ln -s /run/opengent/t3code-policy.json /etc/t3code/policy.json
# T3 Runtime（高频变更层）：使用 BuildKit bind mount 挂载 .build/t3-archive/ 避免死层写入镜像；无归档时退回上游 npm（仅限本地开发）。
# 同一 RUN 层内裁剪平台模式无用资产：/opt/t3/client（用户 Web 由 Gateway /opt/opengent/web 提供）、无头 Linux 不可用的 Vulkan 语音库
# @transcribe-cpp（t3code 平台模式已门控 voiceTranscription=false）与 glibc 镜像中无用的 musl 二进制；保留 @cursor/sdk（D-129 一等 Driver）。
# 构建期预热 V8 compile cache：t3 --version / t3 serve --help 均早于 import("../server.ts") 退出，须以 agent 实际拉起 t3 serve
# 并轮询 /.well-known/t3/desktop-readiness 返回非 000/503 后优雅 SIGTERM，仅拷贝 compile-cache 并清理临时目录（零 SQLite/密钥残留）。
# 注：构建期 /etc/t3code/policy.json 为指向尚未创建的 /run/opengent/t3code-policy.json 的悬空软链，t3code 的 readManagedPolicyFile
# 经 fs.exists(access) 视其为无策略，与 T3CODE_OPENGENT_PLATFORM=1 兼容；环境变量在 su 内部 export 防止 util-linux su 将 HOME 重置回 /home/agent。
# ARG 紧贴使用层声明，仅改动 og-init / runtime-agent 时本层同样命中缓存。
ARG T3_VERSION=0.1.18
RUN --mount=type=bind,source=.build/t3-archive,target=/tmp/t3-archive,ro \
    --mount=type=bind,source=scripts/read-t3-migration-ids.py,target=/tmp/read-t3-migration-ids.py,ro \
    set -eu; case "$(uname -m)" in x86_64) key=linux-x64 ;; aarch64) key=linux-arm64 ;; *) key=unknown ;; esac; \
    archive="$(find /tmp/t3-archive -maxdepth 1 -name "*-$key.tar.gz" | sort | tail -n 1)"; \
    if [ -n "$archive" ]; then \
      mkdir -p /opt/t3 && tar -xzf "$archive" -C /opt/t3 --strip-components=1 --no-same-owner \
      && rm -rf /opt/t3/client /opt/t3/node_modules/@transcribe-cpp /opt/t3/node_modules/transcribe-cpp /opt/t3/node_modules/@yuuang/ffi-rs-linux-*-musl \
      && chmod -R a+rX /opt/t3 && chmod a+rx /opt/t3/t3 \
      && ln -sf /opt/t3/t3 /usr/local/bin/t3 && echo "archive $(basename "$archive")" > /opt/t3/SOURCE; \
    else \
      npm install -g "t3@${T3_VERSION}" && npm cache clean --force \
      && mkdir -p /opt/t3 && echo "npm t3@${T3_VERSION}" > /opt/t3/SOURCE; \
    fi; \
    trap 'rm -rf /tmp/t3-cache-seed /tmp/t3-ephemeral-home' EXIT; \
    trap 'rm -rf /tmp/t3-cache-seed /tmp/t3-ephemeral-home; exit 130' INT; \
    trap 'rm -rf /tmp/t3-cache-seed /tmp/t3-ephemeral-home; exit 143' TERM; \
    mkdir -p /tmp/t3-cache-seed /tmp/t3-ephemeral-home/tmp \
    && chown -R agent:agent /tmp/t3-cache-seed /tmp/t3-ephemeral-home \
    && su -s /bin/sh agent -c ' \
         set -eu; \
         export HOME=/tmp/t3-ephemeral-home \
                XDG_CACHE_HOME=/tmp/t3-cache-seed \
                T3CODE_HOME=/tmp/t3-ephemeral-home/.t3 \
                TMPDIR=/tmp/t3-ephemeral-home/tmp \
                T3CODE_SERVER_BROWSER_SANDBOX=0 \
                T3CODE_TELEMETRY_ENABLED=false; \
         # Build-time warmup runs on overlayfs without a tmpfs secret-store key file,
         # so keep T3CODE_OPENGENT_PLATFORM unset here: local mode runs the identical
         # effect_sql_migrations and warms the V8 compile cache, and /tmp/t3-ephemeral-home
         # is deleted before this layer finishes.
         cd /tmp/t3-ephemeral-home; \
         t3 --version; \
         pid=""; \
         stop_seed() { \
           if [ -n "$pid" ]; then \
             if kill -0 "$pid" 2>/dev/null; then \
               kill -TERM "$pid" 2>/dev/null || true; \
               j=0; \
               while [ "$j" -lt 20 ] && kill -0 "$pid" 2>/dev/null; do \
                 sleep 0.5; \
                 j=$((j + 1)); \
               done; \
               if kill -0 "$pid" 2>/dev/null; then \
                 kill -KILL "$pid" 2>/dev/null || true; \
               fi; \
             fi; \
             wait "$pid" 2>/dev/null || true; \
             pid=""; \
           fi; \
         }; \
         trap stop_seed EXIT; \
         trap "stop_seed; exit 130" INT; \
         trap "stop_seed; exit 143" TERM; \
         t3 serve --host 127.0.0.1 --port 3773 --no-browser >/tmp/t3-ephemeral-home/seed.log 2>&1 & \
         pid=$!; \
         ready=0; died=0; code=000; i=0; \
         while [ "$i" -lt 120 ]; do \
           if ! kill -0 "$pid" 2>/dev/null; then \
             died=1; break; \
           fi; \
           code="$(curl --noproxy "*" -s -o /dev/null -w "%{http_code}" --connect-timeout 1 --max-time 2 http://127.0.0.1:3773/.well-known/t3/desktop-readiness 2>/dev/null || true)"; \
           case "$code" in \
             [234][0-9][0-9]) ready=1; break ;; \
             *) ;; \
           esac; \
           sleep 0.5; \
           i=$((i + 1)); \
         done; \
         stop_seed; \
         if [ "$ready" -eq 1 ] && [ "$died" -eq 0 ]; then \
           : > /tmp/t3-ephemeral-home/.seed-ready; \
         elif [ "$died" -eq 1 ]; then \
           echo "ERROR: t3 compile-cache/migration seed exited before readiness (last HTTP ${code:-000})" >&2; \
           tail -n 40 /tmp/t3-ephemeral-home/seed.log >&2 || true; \
           exit 1; \
         else \
           echo "ERROR: t3 compile-cache/migration seed timed out after 60s (last HTTP ${code:-000})" >&2; \
           tail -n 40 /tmp/t3-ephemeral-home/seed.log >&2 || true; \
           exit 1; \
         fi \
       ' \
    && test -f /tmp/t3-ephemeral-home/.seed-ready \
    && test -f /tmp/t3-ephemeral-home/.t3/userdata/statev2.sqlite \
    && python3 /tmp/read-t3-migration-ids.py /tmp/t3-ephemeral-home/.t3/userdata/statev2.sqlite > /opt/t3/MIGRATIONS.json \
    && chown root:root /opt/t3/MIGRATIONS.json \
    && chmod 0644 /opt/t3/MIGRATIONS.json \
    && test -s /opt/t3/MIGRATIONS.json \
    && if [ -d /tmp/t3-cache-seed/t3code/compile-cache ]; then \
         mkdir -p /opt/t3/compile-cache-seed \
         && cp -a /tmp/t3-cache-seed/t3code/compile-cache/. /opt/t3/compile-cache-seed/ \
         && python3 -c 'import hashlib, pathlib, stat; root = pathlib.Path("/opt/t3/compile-cache-seed"); entries = [f"{eng.name}/{f.name}:{f.lstat().st_size}\n" for eng in sorted(root.iterdir(), key=lambda p: p.name) if eng.is_dir() and not eng.name.startswith(".") for f in sorted(eng.iterdir(), key=lambda p: p.name) if not f.name.startswith(".") and not f.is_symlink() and stat.S_ISREG(f.lstat().st_mode)]; entries and (root / ".seed-digest").write_text(hashlib.sha256("".join(entries).encode()).hexdigest() + "\n")' \
         && chown -R root:root /opt/t3/compile-cache-seed \
         && chmod -R a+rX /opt/t3/compile-cache-seed; \
       fi \
    && rm -rf /tmp/t3-cache-seed /tmp/t3-ephemeral-home
# 镜像自描述元数据（D-131、D-143）：base 的 runtime.json 仅声明空 clis，各 Provider CLI 层通过 /opt/opengent/runtime.d/cli/<key>.json 独立补充。
ARG RUNTIME_VERSION=""
ARG RUNTIME_AGENT_VERSION=""
ARG MIN_CLIENT_VERSION=""
ARG SETTINGS_DEFAULTS_DIGEST=""
ARG RUNTIME_FEATURES="ide:code-server,acp:qwen-code,agent-packages,managed_policy,provider_hot_reload"
RUN --mount=type=bind,source=scripts/write-runtime-manifest.py,target=/tmp/write-runtime-manifest.py,ro \
    --mount=type=bind,source=scripts/detect-controlled-access-v2.py,target=/tmp/detect-controlled-access-v2.py,ro \
    set -eu; \
    mkdir -p /opt/opengent/runtime.d/cli; chmod 0755 /opt/opengent /opt/opengent/runtime.d /opt/opengent/runtime.d/cli; \
    if [ -x /opt/t3/t3 ]; then \
      detected_ca_v2="$(python3 /tmp/detect-controlled-access-v2.py --dir /opt/t3)"; \
    else \
      detected_ca_v2="$(python3 /tmp/detect-controlled-access-v2.py --dir "$(npm root -g)/t3")"; \
    fi; \
    python3 /tmp/write-runtime-manifest.py "${RUNTIME_VERSION:-${T3_VERSION}}" "${T3_VERSION}" "${MIN_CLIENT_VERSION}" "${RUNTIME_FEATURES}" \
      --runtime-agent-version "${RUNTIME_AGENT_VERSION}" --settings-defaults-digest "${SETTINGS_DEFAULTS_DIGEST}" \
      --migrations-file /opt/t3/MIGRATIONS.json --controlled-access-v2="${detected_ca_v2}"

# 两个入口只取出清单与真实启动得到的迁移 ID，不导出 T3 或 SQLite 文件。
FROM scratch AS runtime-metadata
COPY --from=runtime-seed /opt/opengent/runtime.json /runtime.json
COPY --from=runtime-seed /opt/t3/MIGRATIONS.json /MIGRATIONS.json

FROM runtime-seed AS base
ARG T3_V2_MIGRATIONS
ARG T3_V2_MIGRATIONS_KNOWN
ARG CONTROLLED_ACCESS_V2
ARG CONTROLLED_ACCESS_V2_KNOWN
ARG RUNTIME_MANIFEST_SHA256
RUN --mount=type=bind,source=scripts/verify-runtime-build-inputs.py,target=/tmp/verify-runtime-build-inputs.py,ro \
    python3 /tmp/verify-runtime-build-inputs.py --final
COPY .build/linux-${TARGETARCH}/og-init .build/linux-${TARGETARCH}/runtime-agent /opt/opengent/runtime/
RUN ln -s og-init /opt/opengent/runtime/og-identity \
 && ln -s og-init /opt/opengent/runtime/og-tokendrop-client
LABEL io.opengent.runtime.schema="1" \
      io.opengent.runtime.version="${RUNTIME_VERSION:-${T3_VERSION}}" \
      io.opengent.runtime.t3_version="${T3_VERSION}" \
      io.opengent.runtime.runtime_agent_version="${RUNTIME_AGENT_VERSION}" \
      io.opengent.runtime.min_client_version="${MIN_CLIENT_VERSION}" \
      io.opengent.runtime.settings_defaults_digest="${SETTINGS_DEFAULTS_DIGEST}" \
      io.opengent.runtime.t3_v2_migrations="${T3_V2_MIGRATIONS}" \
      io.opengent.runtime.t3_v2_migrations_known="${T3_V2_MIGRATIONS_KNOWN}" \
      io.opengent.runtime.controlled_access_v2="${CONTROLLED_ACCESS_V2}" \
      io.opengent.runtime.controlled_access_v2_known="${CONTROLLED_ACCESS_V2_KNOWN}" \
      io.opengent.runtime.features="${RUNTIME_FEATURES}" \
      io.opengent.runtime.clis_known="true" \
      io.opengent.runtime.variant="base"
ENV OPENGENT_T3_BIN=/usr/local/bin/t3
ENTRYPOINT ["tini", "--", "/opt/opengent/runtime/og-init"]

# ---------------------------------------------------------------------------
# full 默认目标（base + 5 个 COPY --link Provider CLI 层，顺序与 cli_order 一一对应；
# 各阶段使用唯一源目录 /out-<key>/ 以便 BuildKit 在 OCI History 中记录 "COPY /out-<key>/ / # buildkit"，
# 供控制面无需下载未选中层即可做 O(1) 对齐校验）。
# ---------------------------------------------------------------------------
FROM base AS full
ARG CLAUDE_CODE_VERSION
ARG CODEX_VERSION
ARG OPENCODE_VERSION
ARG PI_VERSION
ARG ANTIGRAVITY_VERSION
COPY --link --from=cli-claude-code /out-claude-code/ /
COPY --link --from=cli-codex /out-codex/ /
COPY --link --from=cli-opencode /out-opencode/ /
COPY --link --from=cli-pi /out-pi/ /
COPY --link --from=cli-antigravity /out-antigravity/ /
LABEL io.opengent.runtime.variant="full" \
      io.opengent.runtime.cli_order="claude-code,codex,opencode,pi,antigravity" \
      io.opengent.runtime.cli.claude-code="${CLAUDE_CODE_VERSION}" \
      io.opengent.runtime.cli.codex="${CODEX_VERSION}" \
      io.opengent.runtime.cli.opencode="${OPENCODE_VERSION}" \
      io.opengent.runtime.cli.pi="${PI_VERSION}" \
      io.opengent.runtime.cli.antigravity="${ANTIGRAVITY_VERSION}"
