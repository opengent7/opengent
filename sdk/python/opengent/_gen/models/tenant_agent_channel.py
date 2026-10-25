from enum import Enum


class TenantAgentChannel(str, Enum):
    BETA = "beta"
    STABLE = "stable"

    def __str__(self) -> str:
        return str(self.value)
