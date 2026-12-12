# OpenGent 实例 Runtime 镜像（make runtime-image 或 make runtime-image-multiarch 构建，上下文为 runtime/）。
# 进程树：tini → og-init（仅留 CAP_SETUID/SETGID）→ runtime-agent（og-runtime:10002）+ T3（agent:10001，只监听 127.0.0.1:3773）。
# 分层顺序（按变更频率由低到高排列，避免高频 t3code / 平台二进制改动击穿核心 CLI 层缓存）：
#   基础 OS 与 Chrome 依赖 → envd → code-server → 核心 Agent CLI（npm + agy）→ R8 包装脚本与 /etc 配置 → T3 归档 → 平台二进制与元数据。
# 版本元数据（OCI Labels 与 /opt/opengent/runtime.json）统一由构建脚本注入，直接 docker build 时回退到默认值。
# 基础镜像按多架构 index digest 固定，升级时同步更新标签与顶部 index digest：
#   docker buildx imagetools inspect node:24-trixie-slim

# CubeSandbox 不像 E2B 自动注入 envd，镜像需自带 envd 供沙箱数据面以 root 启动 og-init。
FROM ghcr.io/tencentcloud/cubesandbox-base:2026.16@sha256:a1dd972a4eef85448f967daed3bda42c6be2b7f42bf64c1f4d38e63b3e935472 AS cube-envd

FROM node:24-trixie-slim@sha256:7f486cabe892bff8fef04c0f7da8dba84a560be3e4e2740b7a86afc57ebec315
# libatomic1 为原生 t3 二进制依赖；bubblewrap 为 Codex Linux 沙箱；同时装 T3 chrome-headless-shell 系统依赖（Debian 13 使用 t64 后缀）。
# 基础镜像尚无 ca-certificates，apt 保持默认签名校验的 HTTP 源。
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
    git ca-certificates curl tini ripgrep fd-find jq procps python3 sqlite3 libatomic1 bubblewrap \
    libnss3 libglib2.0-0t64 libatk1.0-0t64 libatk-bridge2.0-0t64 libatspi2.0-0t64 \
    libdbus-1-3 libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxrandr2 libxkbcommon0 libgbm1 libasound2t64 libexpat1 \
    fonts-liberation \
 && rm -rf /var/lib/apt/lists/*
# agent（10001，家目录 0700）：工作负载；og-runtime（10002，无登录 shell/家目录）：平台伴随进程。
RUN groupadd -g 10001 agent && useradd -m -u 10001 -g agent -s /bin/bash agent && chmod 0700 /home/agent \
 && groupadd -g 10002 og-runtime && useradd -M -d /nonexistent -u 10002 -g og-runtime -s /usr/sbin/nologin og-runtime \
 && mkdir -p /workspace && chown agent:agent /workspace
COPY --from=cube-envd /usr/bin/envd /usr/bin/envd
# code-server 置于核心 CLI 与 T3 归档之前以复用层缓存；校验双架构 sha256，升级时同步更新版本与摘要。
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
# 核心 Agent CLI 固定版本层（置于高频变更的 T3_VERSION 之前，避免每次 t3code 提交重装并重传双架构 CLI 层；D-131）。
# npm 下载可选平台二进制失败时仅告警：安装后固定单份平台二进制并清理 @opencode/cli 冗余架构/musl 副本（amd64 节省 ~780 MiB、arm64 节省 ~255 MiB，并锁定 x64-baseline 防止无 AVX2 沙箱宿主机 SIGILL），随后实测 --version 确保可执行；使用 BuildKit cache mount 缓存 npm 包。
ARG TARGETARCH
ARG CODEX_VERSION=0.162.1
ARG CLAUDE_CODE_VERSION=2.1.300
ARG OPENCODE_VERSION=2.4.6
ARG PI_VERSION=1.8.0
RUN --mount=type=cache,id=runtime-npm-${TARGETARCH},target=/root/.npm \
    npm install -g \
      "@openai/codex@${CODEX_VERSION}" \
      "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
      "@opencode/cli@${OPENCODE_VERSION}" \
      "@earendil-works/pi-coding-agent@${PI_VERSION}" \
 && case "$(uname -m)" in \
      x86_64)  oc_bin="/usr/local/lib/node_modules/@opencode/cli/node_modules/@opencode/cli-linux-x64-baseline/bin/opencode" ;; \
      aarch64) oc_bin="/usr/local/lib/node_modules/@opencode/cli/node_modules/@opencode/cli-linux-arm64/bin/opencode" ;; \
      *)       oc_bin="" ;; \
    esac \
 && if [ -n "$oc_bin" ] && [ -f "$oc_bin" ]; then \
      ln -f "$oc_bin" /usr/local/lib/node_modules/@opencode/cli/bin/opencode.exe; \
    fi \
 && rm -rf /usr/local/lib/node_modules/@opencode/cli/node_modules/@opencode \
 && codex --version && claude --version && opencode --version && pi --version \
 && rm -rf /root/.config /root/.cache /root/.local /root/.claude* /root/.codex /root/.opencode /root/.pi
# Antigravity（agy）CLI 固定版本层：官方多架构 tar.gz + sha512 校验；默认受 R8 包装脚本禁用个人 OAuth 登录（D-131）。
ARG ANTIGRAVITY_VERSION=1.5.26
ARG ANTIGRAVITY_BUILD_ID=5842117080252416
ARG ANTIGRAVITY_SHA512_AMD64=329e6075826b130477140cc53d19c51dc92336d417283902d33414a0bef4e3fbc9c504c93d8c3174ed5e2449d9378edffefbaeaca0c0a1c40a4b2fb74fb7fe81
ARG ANTIGRAVITY_SHA512_ARM64=e4c21ab9f2d4e201f987eac13a57a984874d5ac5baea8f8aed7a976bd218f1a691c6cb6ac67aa9316f1653c4da83bc1df2d44748d00b4748cfe507ee5f0c7f4a
RUN set -eu; case "$(uname -m)" in \
      x86_64) folder="linux-x64"; file="cli_linux_x64.tar.gz"; sum="$ANTIGRAVITY_SHA512_AMD64" ;; \
      aarch64) folder="linux-arm"; file="cli_linux_arm64.tar.gz"; sum="$ANTIGRAVITY_SHA512_ARM64" ;; \
      *) echo "unsupported architecture $(uname -m)" >&2; exit 1 ;; \
    esac; \
    url="https://storage.googleapis.com/antigravity-public/antigravity-cli/${ANTIGRAVITY_VERSION}-${ANTIGRAVITY_BUILD_ID}/${folder}/${file}"; \
    curl -fsSL --retry 3 -o /tmp/antigravity.tar.gz "$url"; \
    echo "${sum}  /tmp/antigravity.tar.gz" | sha512sum -c -; \
    mkdir -p /opt/antigravity && tar -xzf /tmp/antigravity.tar.gz -C /opt/antigravity --no-same-owner; \
    rm -f /tmp/antigravity.tar.gz; \
    bin="$(find /opt/antigravity -maxdepth 3 -type f \( -name antigravity -o -name agy \) | sort | head -n 1)"; \
    if [ -z "$bin" ]; then echo "antigravity binary not found in archive" >&2; exit 1; fi; \
    chmod -R a+rX /opt/antigravity && chmod a+rx "$bin"; \
    ln -sf "$bin" /usr/local/bin/antigravity && ln -sf "$bin" /usr/local/bin/agy; \
    AGY_CLI_DISABLE_AUTO_UPDATE=true agy --version >/dev/null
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
# T3 Runtime（高频变更层置于固定 CLI 层之后）：使用 BuildKit bind mount 挂载 .build/t3-archive/ 避免死层写入镜像；无归档时退回上游 npm（仅限本地开发）。
# 同一 RUN 层内裁剪平台模式无用资产：/opt/t3/client（用户 Web 由 Gateway /opt/opengent/web 提供）、无头 Linux 不可用的 Vulkan 语音库
# @transcribe-cpp（t3code 平台模式已门控 voiceTranscription=false）与 glibc 镜像中无用的 musl 二进制；保留 @cursor/sdk（D-129 一等 Driver）。
# ARG 紧贴使用层声明，仅改动 og-init / runtime-agent 时本层同样命中缓存。
ARG T3_VERSION=0.1.15
RUN --mount=type=bind,source=.build/t3-archive,target=/tmp/t3-archive,ro \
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
    mkdir -p /tmp/t3-cache-seed && chown agent:agent /tmp/t3-cache-seed \
    && XDG_CACHE_HOME=/tmp/t3-cache-seed su -s /bin/sh agent -c 't3 --version && t3 serve --help >/dev/null' \
    && if [ -d /tmp/t3-cache-seed/t3code/compile-cache ]; then \
         mkdir -p /opt/t3/compile-cache-seed \
         && cp -a /tmp/t3-cache-seed/t3code/compile-cache/. /opt/t3/compile-cache-seed/ \
         && chmod -R a+rX /opt/t3/compile-cache-seed; \
       fi \
    && rm -rf /tmp/t3-cache-seed
COPY .build/linux-${TARGETARCH}/og-init .build/linux-${TARGETARCH}/runtime-agent /opt/opengent/runtime/
# 镜像自描述元数据（D-131）：OCI Labels 与 /opt/opengent/runtime.json 语义等价，由同一组 ARG 生成。
# agent-packages 将按 D-131 在 Phase 3 废弃，当前镜像仍保留包装脚本支持故暂声明。
ARG RUNTIME_VERSION=""
ARG MIN_CLIENT_VERSION=""
ARG RUNTIME_FEATURES="ide:code-server,acp:qwen-code,agent-packages,managed_policy"
LABEL io.opengent.runtime.schema="1" \
      io.opengent.runtime.version="${RUNTIME_VERSION:-${T3_VERSION}}" \
      io.opengent.runtime.t3_version="${T3_VERSION}" \
      io.opengent.runtime.min_client_version="${MIN_CLIENT_VERSION}" \
      io.opengent.runtime.features="${RUNTIME_FEATURES}" \
      io.opengent.runtime.cli.claude-code="${CLAUDE_CODE_VERSION}" \
      io.opengent.runtime.cli.codex="${CODEX_VERSION}" \
      io.opengent.runtime.cli.opencode="${OPENCODE_VERSION}" \
      io.opengent.runtime.cli.pi="${PI_VERSION}" \
      io.opengent.runtime.cli.antigravity="${ANTIGRAVITY_VERSION}"
RUN --mount=type=bind,source=scripts/write-runtime-manifest.py,target=/tmp/write-runtime-manifest.py,ro \
    python3 /tmp/write-runtime-manifest.py \
      "${RUNTIME_VERSION:-${T3_VERSION}}" \
      "${T3_VERSION}" \
      "${MIN_CLIENT_VERSION}" \
      "${RUNTIME_FEATURES}" \
      --cli "claude-code=${CLAUDE_CODE_VERSION}" \
      --cli "codex=${CODEX_VERSION}" \
      --cli "opencode=${OPENCODE_VERSION}" \
      --cli "pi=${PI_VERSION}" \
      --cli "antigravity=${ANTIGRAVITY_VERSION}"
ENV OPENGENT_T3_BIN=/usr/local/bin/t3
ENTRYPOINT ["tini", "--", "/opt/opengent/runtime/og-init"]
