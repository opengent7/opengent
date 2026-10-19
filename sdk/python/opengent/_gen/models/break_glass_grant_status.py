from enum import Enum


class BreakGlassGrantStatus(str, Enum):
    ACTIVE = "active"
    DENIED = "denied"
    EXPIRED = "expired"
    PENDING = "pending"
    REVOKED = "revoked"

    def __str__(self) -> str:
        return str(self.value)
