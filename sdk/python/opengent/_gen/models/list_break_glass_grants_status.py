from enum import Enum


class ListBreakGlassGrantsStatus(str, Enum):
    ACTIVE = "active"
    DENIED = "denied"
    EXPIRED = "expired"
    PENDING = "pending"
    REVOKED = "revoked"

    def __str__(self) -> str:
        return str(self.value)
