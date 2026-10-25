from enum import Enum


class UpdateTenantAgentRequestChannel(str, Enum):
    BETA = "beta"
    STABLE = "stable"

    def __str__(self) -> str:
        return str(self.value)
