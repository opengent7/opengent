from enum import Enum


class ModelGatewayAccountStatus(str, Enum):
    ACTIVE = "active"
    DISABLED = "disabled"
    ERROR = "error"
    PENDING_AUTHORIZATION = "pending_authorization"

    def __str__(self) -> str:
        return str(self.value)
