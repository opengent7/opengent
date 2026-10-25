from enum import Enum


class CreateModelGatewayProviderRequestReconcileScope(str, Enum):
    BACKEND_USER = "backend_user"
    CURRENT_TOKEN = "current_token"

    def __str__(self) -> str:
        return str(self.value)
