from enum import Enum


class UpdateTenantAgentPackagePolicyRequestCompatibleFallback(str, Enum):
    DISABLED = "disabled"
    ENABLED = "enabled"
    INHERIT = "inherit"

    def __str__(self) -> str:
        return str(self.value)
