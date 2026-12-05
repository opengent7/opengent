from enum import Enum


class ModelRouteCooldownBy(str, Enum):
    AUTH = "auth"
    BACKOFF = "backoff"
    COOLDOWN = "cooldown"
    RETRY_AFTER = "retry-after"

    def __str__(self) -> str:
        return str(self.value)
