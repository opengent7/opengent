from enum import Enum


class ModelGatewayPluginTenantDefaultRequestTenantDefaultStatus(str, Enum):
    DISABLED = "disabled"
    ENABLED = "enabled"

    def __str__(self) -> str:
        return str(self.value)
