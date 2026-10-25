from enum import Enum


class InstanceSessionRevocationStatus(str, Enum):
    PENDING = "pending"
    REVOKED = "revoked"

    def __str__(self) -> str:
        return str(self.value)
