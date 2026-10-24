from enum import Enum


class ModelGatewayBackendAccountStatus(str, Enum):
    ACTIVE = "active"
    DISABLED = "disabled"
    ERROR = "error"
    OTHER = "other"
    PENDING = "pending"
    RATE_LIMITED = "rate_limited"
    UNAVAILABLE = "unavailable"

    def __str__(self) -> str:
        return str(self.value)
