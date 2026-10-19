from enum import Enum


class CreateAgentPluginRequestAgent(str, Enum):
    CLAUDE_CODE = "claude-code"
    CODEX = "codex"

    def __str__(self) -> str:
        return str(self.value)
