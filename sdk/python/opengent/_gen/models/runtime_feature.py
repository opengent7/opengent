from enum import Enum


class RuntimeFeature(str, Enum):
    MCP_ASSERTION = "mcp_assertion"
    TRUSTED_ISSUER = "trusted_issuer"

    def __str__(self) -> str:
        return str(self.value)
