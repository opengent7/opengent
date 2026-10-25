from enum import Enum


class AgentPackageSettingsIneffectiveReason(str, Enum):
    OBJECT_STORAGE_NOT_CONFIGURED = "object_storage_not_configured"

    def __str__(self) -> str:
        return str(self.value)
