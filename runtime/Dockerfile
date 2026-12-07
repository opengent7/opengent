# OpenGent 实例 Runtime 镜像（M1a 任务 T2；需求文档 §9.6，布局见 docs/design/plan-execution-runtime.md 第 2 节）。
#
# 构建（在仓库根目录）：make runtime-image（单一架构）或 make runtime-image-multiarch（amd64 + arm64 的多架构 index）
# og-init 与 runtime-agent 由 make 在宿主机按目标架构交叉编译到 runtime/.build/linux-<arch>/ 后复制进镜像（构建上下文只有 runtime/，
# 镜像构建只需访问 Debian、npm 源与 GitHub 发布页（code-server，校验 sha256）。
# 发布后以固定 digest 登记为 Runtime 版本（POST /api/v1/runtimes，镜像引用必须带 @sha256:…）。
#
# 进程：tini → og-init（root，只保留 CAP_SETUID / CAP_SETGID）→ runtime-agent（og-runtime，10002）与 T3 Runtime（agent，10001）。
# T3 只监听 127.0.0.1:3773；入站一律经 Runtime Agent 的 mTLS 转发端口 7443（D-011）。
# M1a 中 Codex 与 Claude Code 预装在镜像里（计划第二节）；经审核的 ACP Agent（M6 A2）在实例启动时安装。
#
# 基础镜像按多架构 index digest 固定，保证同一份 Dockerfile 重建出相同的基础层。升级时标签与 digest 一起改：
#   docker buildx imagetools inspect node:24-trixie-slim   # 取顶部 Digest（index，不是单架构 manifest）

# CubeSandbox 的 envd（沙箱内执行命令 / 写文件的数据面，Apache-2.0）：E2B 协议的沙箱平台经 envd 以 root 启动 og-init。
# E2B 在构建模板时注入自己的 envd（覆盖同一路径）；CubeSandbox 的公开 API 不注入，镜像必须自带（M2 U7）。
FROM ghcr.io/tencentcloud/cubesandbox-base:2026.16@sha256:a1dd972a4eef85448f967daed3bda42c6be2b7f42bf64c1f4d38e63b3e935472 AS cube-envd

FROM node:24-trixie-slim@sha256:7f486cabe892bff8fef04c0f7da8dba84a560be3e4e2740b7a86afc57ebec315
ARG T3_VERSION=0.1.14
ARG CODEX_VERSION=0.162.1
ARG CLAUDE_CODE_VERSION=2.1.300
# libatomic1：npm 发布的 t3 是原生二进制，依赖它（M0 发现 1）；bubblewrap：Codex 在 Linux 上的自带沙箱。
# apt 使用 Debian 默认的 HTTP 源（索引有签名校验）；基础镜像不含 ca-certificates，不能直接改用 HTTPS 源。
RUN apt-get update \
 && apt-get install -y --no-install-recommends git ca-certificates curl tini ripgrep fd-find jq procps python3 sqlite3 libatomic1 bubblewrap \
 && rm -rf /var/lib/apt/lists/*
# T3 浏览器标签页与 HTML 预览使用 chrome-headless-shell（首次使用时由 T3 下载），这里预装它的系统依赖
# （与 t3 browser setup 的 DEBIAN_PACKAGES 一致；Debian 13 的包名带 t64 后缀）。
RUN apt-get update \
 && apt-get install -y --no-install-recommends libnss3 libglib2.0-0t64 libatk1.0-0t64 libatk-bridge2.0-0t64 libatspi2.0-0t64 \
    libdbus-1-3 libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxrandr2 libxkbcommon0 libgbm1 libasound2t64 libexpat1 \
    fonts-liberation \
 && rm -rf /var/lib/apt/lists/*
# agent：成员工作负载（家目录 0700，root 无 DAC 能力也进不去）；og-runtime：平台伴随进程，无登录 shell、无家目录。
RUN groupadd -g 10001 agent && useradd -m -u 10001 -g agent -s /bin/bash agent && chmod 0700 /home/agent \
 && groupadd -g 10002 og-runtime && useradd -M -d /nonexistent -u 10002 -g og-runtime -s /usr/sbin/nologin og-runtime \
 && mkdir -p /workspace && chown agent:agent /workspace
# npm 下载可选依赖（Codex 的平台二进制）失败时只告警，镜像照样构建成功而 Codex 无法启动：安装后实际运行一次，失败即构建失败。
RUN npm install -g "@openai/codex@${CODEX_VERSION}" "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && codex --version && claude --version \
 && npm cache clean --force
# code-server（M6 C17，IDE 联动；放在 T3 归档之前：T3 随子模块频繁更新，固定版本的 code-server 层保持缓存）：官方发布包，固定版本并校验 sha256（两种架构）；不在构建时联网安装扩展。登记 Runtime 版本时
# 声明 features 含 ide:code-server，所有者才能经 :open-ide 打开。og-init 按需以 agent 身份启动它（只监听 127.0.0.1:13337，
# --auth none 只因为外部访问一律经 Gateway 端口预览的所有者校验），关闭遥测、更新检查与内置端口代理，空闲 30 分钟后退出。
# 升级时版本与两个 sha256 一起改（发布页的 .tar.gz 摘要：gh api repos/coder/code-server/releases/tags/v<版本> --jq '.assets[].digest'）。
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
# T3 Runtime（M3 R-B）：优先安装从私有镜像源码构建的 CLI 归档（make t3-runtime → .build/t3-archive/*.tar.gz，含平台模式改动）；
# 没有归档时退回 npm 上同版本的上游包（只用于本地开发，平台模式改动不生效）。安装来源记录在 /opt/t3/SOURCE。
COPY .build/t3-archive/ /tmp/t3-archive/
RUN set -eu; case "$(uname -m)" in x86_64) key=linux-x64 ;; aarch64) key=linux-arm64 ;; *) key=unknown ;; esac; \
    archive="$(find /tmp/t3-archive -maxdepth 1 -name "*-$key.tar.gz" | sort | tail -n 1)"; \
    if [ -n "$archive" ]; then \
      mkdir -p /opt/t3 && tar -xzf "$archive" -C /opt/t3 --strip-components=1 --no-same-owner \
      && chmod -R a+rX /opt/t3 && chmod a+rx /opt/t3/t3 \
      && ln -sf /opt/t3/t3 /usr/local/bin/t3 && echo "archive $(basename "$archive")" > /opt/t3/SOURCE; \
    else \
      npm install -g "t3@${T3_VERSION}" && npm cache clean --force \
      && mkdir -p /opt/t3 && echo "npm t3@${T3_VERSION}" > /opt/t3/SOURCE; \
    fi; rm -rf /tmp/t3-archive; su -s /bin/sh agent -c 't3 --version'
# Agent 包装脚本（R8）：拒绝订阅登录子命令；og-init 让 agent 的 PATH 以 /opt/opengent/bin 开头。
# claude、codex 在 OPENGENT_AGENT_HOME_<KEY> 指向的制品可用时执行制品中的 CLI（PRD §9.7），否则执行上面预装的版本；登记 Runtime 版本
# 时声明 features 含 agent-packages，平台开关为 package 时控制面才为实例挂载制品（plan-execution-runtime.md 6.1）。
# qwen（M6 A2，D-074）执行 og-init install-acp 安装到持久卷 ~/.opengent/acp/qwen-code 的固定版本；镜像不预装 Qwen Code。
# 登记 Runtime 版本时声明 features 含 acp:qwen-code，控制面才下发租户启用的 Qwen Code。
COPY --chmod=0755 bin/ /opt/opengent/bin/
# 登录 shell（bash -l）与交互式 shell 的 /etc/profile 会把 /usr/local/bin 放到 PATH 前面，遮蔽 /opt/opengent/bin 下的 R8 包装脚本。
COPY --chmod=0644 etc/profile.d/00-opengent-path.sh /etc/profile.d/00-opengent-path.sh
RUN chmod 0755 /etc/profile.d && printf '\n[ -r /etc/profile.d/00-opengent-path.sh ] && . /etc/profile.d/00-opengent-path.sh\n' >> /etc/bash.bashrc
# Qwen Code 的系统级设置（root 所有，成员改不了）：认证方式强制为 openai（API Key，经凭据代换），关闭使用统计与遥测。
COPY --chmod=0644 etc/qwen-code/settings.json /etc/qwen-code/settings.json
# COPY --chmod 同样作用于隐式创建的父目录（0644、没有执行位），agent 用户会因 EACCES 读不到目录中的任何文件：系统级设置
# 不生效，Qwen Code 0.26 起读取 system-defaults.json 失败时直接拒绝启动。
RUN chmod 0755 /etc/qwen-code
# og-init 与 runtime-agent 由 make 按目标架构交叉编译到 .build/linux-<arch>/（多架构构建时两种架构都有，见 make runtime-image-multiarch）。
ARG TARGETARCH
COPY .build/linux-${TARGETARCH}/og-init .build/linux-${TARGETARCH}/runtime-agent /opt/opengent/runtime/
COPY --from=cube-envd /usr/bin/envd /usr/bin/envd
ENV OPENGENT_T3_BIN=/usr/local/bin/t3
ENTRYPOINT ["tini", "--", "/opt/opengent/runtime/og-init"]
