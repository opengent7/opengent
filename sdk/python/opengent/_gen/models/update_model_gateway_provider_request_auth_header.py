from enum import Enum


class UpdateModelGatewayProviderRequestAuthHeader(str, Enum):
    BEARER = "bearer"
    BOTH = "both"
    VALUE_0 = ""
    X_API_KEY = "x-api-key"

    def __str__(self) -> str:
        return str(self.value)
