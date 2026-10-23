from enum import Enum


class UpdateModelGatewayProviderRequestConversion(str, Enum):
    BACKEND = "backend"
    OPENGENT = "opengent"

    def __str__(self) -> str:
        return str(self.value)
