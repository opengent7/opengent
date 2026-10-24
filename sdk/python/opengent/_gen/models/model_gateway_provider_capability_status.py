from enum import Enum


class ModelGatewayProviderCapabilityStatus(str, Enum):
    SUPPORTED = "supported"
    UNSUPPORTED = "unsupported"

    def __str__(self) -> str:
        return str(self.value)
