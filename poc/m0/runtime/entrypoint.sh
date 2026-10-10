#!/bin/sh
# M0 PoC 入口：以 agent 身份准备目录与配置，再以 agent 身份启动 T3 Runtime（只监听 127.0.0.1）。
# 容器去掉了全部 capabilities，root 无法进入 agent 的 0700 家目录，因此 agent 目录下的操作都以 agent 身份执行。
set -eu
T3CODE_HOME=/home/agent/.t3
as_agent() { runuser -u agent -- env HOME=/home/agent "$@"; }

as_agent install -d -m 0700 "$T3CODE_HOME" /home/agent/.codex

# Codex 走 OpenAI 兼容接口；正式方案中由 Runtime Agent 从平台密钥生成（PRD §6.5）。
if ! as_agent test -f /home/agent/.codex/config.toml; then
  as_agent sh -c 'umask 077; cat > /home/agent/.codex/config.toml' <<TOML
model = "${OG_MODEL:-gpt-6-luna}"
model_provider = "og"

[model_providers.og]
name = "OpenGent PoC"
base_url = "${OPENAI_BASE_URL}"
env_key = "OPENAI_API_KEY"
wire_api = "responses"
TOML
fi

# 密钥通过环境变量白名单传递，不出现在进程参数里（ps 可见）。
export HOME=/home/agent T3CODE_HOME
exec runuser -u agent -w HOME,T3CODE_HOME,OPENAI_API_KEY,ANTHROPIC_BASE_URL,ANTHROPIC_AUTH_TOKEN,ANTHROPIC_MODEL -- \
  t3 serve --host 127.0.0.1 --port 3773 --no-browser "$@"
