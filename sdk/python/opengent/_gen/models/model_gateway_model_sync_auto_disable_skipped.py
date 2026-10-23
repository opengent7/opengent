from enum import Enum


class ModelGatewayModelSyncAutoDisableSkipped(str, Enum):
    EMPTY = "empty"
    TRUNCATED = "truncated"

    def __str__(self) -> str:
        return str(self.value)
