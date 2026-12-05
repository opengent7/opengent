from enum import Enum


class ModelRouteAccountHealthAccountStatus(str, Enum):
    ACTIVE = "active"
    CONNECTION = "connection"
    DISABLED = "disabled"
    ERROR = "error"
    NO_CREDENTIAL = "no_credential"
    PENDING_AUTHORIZATION = "pending_authorization"

    def __str__(self) -> str:
        return str(self.value)
