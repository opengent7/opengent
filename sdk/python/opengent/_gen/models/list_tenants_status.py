from enum import Enum


class ListTenantsStatus(str, Enum):
    ACTIVE = "active"
    DELETING = "deleting"
    SUSPENDED = "suspended"

    def __str__(self) -> str:
        return str(self.value)
