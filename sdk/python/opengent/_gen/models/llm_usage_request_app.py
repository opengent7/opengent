from enum import Enum


class LlmUsageRequestApp(str, Enum):
    CLAUDE_CODE = "claude_code"
    CODEX = "codex"
    QWEN_CODE = "qwen_code"

    def __str__(self) -> str:
        return str(self.value)
