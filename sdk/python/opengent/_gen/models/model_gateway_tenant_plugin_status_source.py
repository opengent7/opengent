from enum import Enum


class ModelGatewayTenantPluginStatusSource(str, Enum):
    DEFAULT = "default"
    TENANT = "tenant"

    def __str__(self) -> str:
        return str(self.value)
