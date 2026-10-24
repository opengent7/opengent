from enum import Enum


class EgressReapplyItemStatus(str, Enum):
    APPLIED = "applied"
    FAILED = "failed"
    NOT_RUNNING = "not_running"
    UNSUPPORTED = "unsupported"

    def __str__(self) -> str:
        return str(self.value)
