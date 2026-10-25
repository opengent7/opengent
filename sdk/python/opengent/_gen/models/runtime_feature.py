from enum import Enum


class RuntimeFeature(str, Enum):
    ACPQWEN_CODE = "acp:qwen-code"
    AGENT_PACKAGES = "agent-packages"
    IDECODE_SERVER = "ide:code-server"
    MCP_ASSERTION = "mcp_assertion"
    TRUSTED_ISSUER = "trusted_issuer"

    def __str__(self) -> str:
        return str(self.value)
