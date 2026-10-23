from enum import Enum


class ModelGatewayPluginCapabilityStatus(str, Enum):
    SUPPORTED = "supported"
    UNSUPPORTED = "unsupported"

    def __str__(self) -> str:
        return str(self.value)
