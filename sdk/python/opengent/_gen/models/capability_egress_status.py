from enum import Enum


class CapabilityEgressStatus(str, Enum):
    ALLOWED = "allowed"
    DENIED = "denied"
    MISSING = "missing"
    PENDING = "pending"

    def __str__(self) -> str:
        return str(self.value)
