from enum import Enum


class TenantImagePolicyViewUpgradeWhenImageNotReady(str, Enum):
    ERROR = "error"
    WAIT = "wait"

    def __str__(self) -> str:
        return str(self.value)
