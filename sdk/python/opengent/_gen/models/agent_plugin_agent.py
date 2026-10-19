from enum import Enum


class AgentPluginAgent(str, Enum):
    CLAUDE_CODE = "claude-code"
    CODEX = "codex"

    def __str__(self) -> str:
        return str(self.value)
