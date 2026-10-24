from enum import Enum


class TenantImagePolicyBlockedRuntimeAction(str, Enum):
    FALLBACK = "fallback"
    STAY = "stay"

    def __str__(self) -> str:
        return str(self.value)
