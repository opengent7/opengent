from enum import Enum


class ModelGatewayOperationWarningsItem(str, Enum):
    CLEANUP_PENDING = "cleanup_pending"
    OLD_KEY_NOT_REVOKED = "old_key_not_revoked"

    def __str__(self) -> str:
        return str(self.value)
