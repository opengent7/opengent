from enum import Enum


class SystemComponentStatus(str, Enum):
    DEGRADED = "degraded"
    DISABLED = "disabled"
    OK = "ok"
    UNKNOWN = "unknown"

    def __str__(self) -> str:
        return str(self.value)
