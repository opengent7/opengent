from enum import Enum


class CreateModelGatewayProviderRequestConversion(str, Enum):
    BACKEND = "backend"
    OPENGENT = "opengent"

    def __str__(self) -> str:
        return str(self.value)
