from enum import Enum


class TenantSecurityPolicyModelGatewayRestartChanges(str, Enum):
    IDLE_RESTART = "idle_restart"
    ON_NEXT_START = "on_next_start"
    WARN = "warn"

    def __str__(self) -> str:
        return str(self.value)
