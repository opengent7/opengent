# M0 PoC：实例 Runtime 镜像（验证项 1）
FROM node:24-trixie-slim
ARG T3_VERSION=0.0.46-nightly.20261010.2922
RUN apt-get update \
 && apt-get install -y --no-install-recommends git ca-certificates curl tini ripgrep procps python3 sqlite3 libatomic1 bubblewrap \
 && rm -rf /var/lib/apt/lists/*
# agent：成员工作负载；og-runtime：平台伴随进程（PRD §8.2）
RUN groupadd -g 10001 agent && useradd -m -u 10001 -g agent -s /bin/bash agent \
 && groupadd -g 10002 og-runtime && useradd -m -u 10002 -g og-runtime -s /usr/sbin/nologin og-runtime \
 && mkdir -p /workspace && chown agent:agent /workspace
RUN npm install -g "t3@${T3_VERSION}" @openai/codex @anthropic-ai/claude-code && npm cache clean --force
COPY entrypoint.sh /usr/local/bin/og-entrypoint
ENTRYPOINT ["tini", "--", "/usr/local/bin/og-entrypoint"]
