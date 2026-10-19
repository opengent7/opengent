from enum import Enum


class CreateMcpServerRequestKind(str, Enum):
    REMOTE = "remote"
    STDIO = "stdio"

    def __str__(self) -> str:
        return str(self.value)
