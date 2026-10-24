from enum import Enum


class ModelGatewayTenantPluginDefaultStatus(str, Enum):
    DISABLED = "disabled"
    ENABLED = "enabled"

    def __str__(self) -> str:
        return str(self.value)
