from enum import Enum


class UpdateMcpServerConfigRequestStatus(str, Enum):
    ACTIVE = "active"
    BLOCKED = "blocked"
    DISABLED = "disabled"

    def __str__(self) -> str:
        return str(self.value)
