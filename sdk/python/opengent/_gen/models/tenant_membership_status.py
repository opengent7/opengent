from enum import Enum


class TenantMembershipStatus(str, Enum):
    ACTIVE = "active"
    DELETING = "deleting"
    SUSPENDED = "suspended"

    def __str__(self) -> str:
        return str(self.value)
