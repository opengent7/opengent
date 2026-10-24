from enum import Enum


class TenantImagePolicyRevisionRollout(str, Enum):
    ON_NEXT_START = "on_next_start"
    WHEN_IDLE = "when_idle"

    def __str__(self) -> str:
        return str(self.value)
