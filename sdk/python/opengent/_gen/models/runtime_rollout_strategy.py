from enum import Enum


class RuntimeRolloutStrategy(str, Enum):
    CANARY = "canary"
    ON_NEXT_START = "on_next_start"
    SCHEDULED = "scheduled"
    WHEN_IDLE = "when_idle"

    def __str__(self) -> str:
        return str(self.value)
