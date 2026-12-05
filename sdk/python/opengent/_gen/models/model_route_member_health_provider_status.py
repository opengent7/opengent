from enum import Enum


class ModelRouteMemberHealthProviderStatus(str, Enum):
    ACTIVE = "active"
    DISABLED = "disabled"
    MISSING = "missing"

    def __str__(self) -> str:
        return str(self.value)
