from enum import Enum


class ModelRouteMemberHealthStatus(str, Enum):
    COOLING = "cooling"
    DEGRADED = "degraded"
    DISABLED = "disabled"
    HEALTHY = "healthy"
    NO_ACCOUNTS = "no_accounts"
    UNKNOWN = "unknown"

    def __str__(self) -> str:
        return str(self.value)
