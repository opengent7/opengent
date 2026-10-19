from enum import Enum


class CapabilityType(str, Enum):
    MCP = "mcp"
    PLUGIN = "plugin"
    SKILL = "skill"

    def __str__(self) -> str:
        return str(self.value)
