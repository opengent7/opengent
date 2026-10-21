from enum import Enum


class ModelGatewayProviderProviderKind(str, Enum):
    EXTERNAL_CONNECTOR = "external_connector"
    NATIVE = "native"

    def __str__(self) -> str:
        return str(self.value)
