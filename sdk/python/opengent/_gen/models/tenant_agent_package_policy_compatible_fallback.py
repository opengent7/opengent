from enum import Enum


class TenantAgentPackagePolicyCompatibleFallback(str, Enum):
    DISABLED = "disabled"
    ENABLED = "enabled"
    INHERIT = "inherit"

    def __str__(self) -> str:
        return str(self.value)
