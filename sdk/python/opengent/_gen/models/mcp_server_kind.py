from enum import Enum


class McpServerKind(str, Enum):
    REMOTE = "remote"
    STDIO = "stdio"

    def __str__(self) -> str:
        return str(self.value)
