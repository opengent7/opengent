from enum import Enum


class ModelRouteAccountHealthStatus(str, Enum):
    BUSY = "busy"
    COOLING = "cooling"
    DISABLED = "disabled"
    HEALTHY = "healthy"
    UNKNOWN = "unknown"

    def __str__(self) -> str:
        return str(self.value)
