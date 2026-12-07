from enum import Enum


class ModelGatewayPolicyCallerKind(str, Enum):
    INSTANCE = "instance"
    VIRTUAL_KEY = "virtual_key"

    def __str__(self) -> str:
        return str(self.value)
