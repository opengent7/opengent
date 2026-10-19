from enum import Enum


class AgentKind(str, Enum):
    CLAUDE_CODE = "claude-code"
    CODEX = "codex"
    CURSOR = "cursor"
    OPENCODE = "opencode"

    def __str__(self) -> str:
        return str(self.value)
