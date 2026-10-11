# OpenGent 实例 Runtime 镜像（M1a 任务 T2；需求文档 §9.6，布局见 docs/design/plan-execution-runtime.md 第 2 节）。
#
# 构建（在仓库根目录）：make runtime-image
# og-init 与 runtime-agent 由 make 在宿主机交叉编译到 runtime/.build/ 后复制进镜像（构建上下文只有 runtime/，
# 镜像构建只需访问 Debian 与 npm 源）。
# 发布后以固定 digest 登记为 Runtime 版本（POST /api/v1/runtimes，镜像引用必须带 @sha256:…）。
#
# 进程：tini → og-init（root，只保留 CAP_SETUID / CAP_SETGID）→ runtime-agent（og-runtime，10002）与 T3 Runtime（agent，10001）。
# T3 只监听 127.0.0.1:3773；入站一律经 Runtime Agent 的 mTLS 转发端口 7443（D-011）。
# M1a 中 Codex 与 Claude Code 预装在镜像里（计划第二节），Agent Package 分发在 M1b / M2。

FROM node:24-trixie-slim
ARG T3_VERSION=0.0.46-nightly.20261010.2922
ARG CODEX_VERSION=latest
ARG CLAUDE_CODE_VERSION=latest
# libatomic1：npm 发布的 t3 是原生二进制，依赖它（M0 发现 1）；bubblewrap：Codex 在 Linux 上的自带沙箱。
# apt 使用 Debian 默认的 HTTP 源（索引有签名校验）；基础镜像不含 ca-certificates，不能直接改用 HTTPS 源。
RUN apt-get update \
 && apt-get install -y --no-install-recommends git ca-certificates curl tini ripgrep fd-find jq procps python3 sqlite3 libatomic1 bubblewrap \
 && rm -rf /var/lib/apt/lists/*
# agent：成员工作负载（家目录 0700，root 无 DAC 能力也进不去）；og-runtime：平台伴随进程，无登录 shell、无家目录。
RUN groupadd -g 10001 agent && useradd -m -u 10001 -g agent -s /bin/bash agent && chmod 0700 /home/agent \
 && groupadd -g 10002 og-runtime && useradd -M -d /nonexistent -u 10002 -g og-runtime -s /usr/sbin/nologin og-runtime \
 && mkdir -p /workspace && chown agent:agent /workspace
RUN npm install -g "t3@${T3_VERSION}" "@openai/codex@${CODEX_VERSION}" "@anthropic-ai/claude-code@${CLAUDE_CODE_VERSION}" \
 && npm cache clean --force
COPY .build/og-init .build/runtime-agent /opt/opengent/runtime/
ENV OPENGENT_T3_BIN=/usr/local/bin/t3
ENTRYPOINT ["tini", "--", "/opt/opengent/runtime/og-init"]
