from enum import Enum


class TenantImagePolicyViewBlockedRuntimeAction(str, Enum):
    FALLBACK = "fallback"
    STAY = "stay"

    def __str__(self) -> str:
        return str(self.value)
