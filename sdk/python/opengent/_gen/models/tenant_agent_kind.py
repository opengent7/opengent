from enum import Enum


class TenantAgentKind(str, Enum):
    ACP = "acp"
    BUILTIN = "builtin"

    def __str__(self) -> str:
        return str(self.value)
