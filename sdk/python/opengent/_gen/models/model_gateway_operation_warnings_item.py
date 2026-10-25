from enum import Enum


class ModelGatewayOperationWarningsItem(str, Enum):
    CLEANUP_PENDING = "cleanup_pending"
    OLD_KEY_NOT_REVOKED = "old_key_not_revoked"
    ORIGINAL_KEY_KEPT = "original_key_kept"

    def __str__(self) -> str:
        return str(self.value)
