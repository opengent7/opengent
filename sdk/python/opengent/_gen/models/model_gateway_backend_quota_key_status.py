from enum import Enum


class ModelGatewayBackendQuotaKeyStatus(str, Enum):
    ACTIVE = "active"
    DISABLED = "disabled"
    EXHAUSTED = "exhausted"
    EXPIRED = "expired"
    OTHER = "other"

    def __str__(self) -> str:
        return str(self.value)
