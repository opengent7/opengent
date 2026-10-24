from enum import Enum


class ModelGatewayManagementTier(str, Enum):
    DEDICATED = "dedicated"
    INFERENCE = "inference"
    SELF = "self"

    def __str__(self) -> str:
        return str(self.value)
