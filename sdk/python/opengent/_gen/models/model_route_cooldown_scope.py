from enum import Enum


class ModelRouteCooldownScope(str, Enum):
    ACCOUNT = "account"
    MODEL = "model"
    PROTOCOL = "protocol"

    def __str__(self) -> str:
        return str(self.value)
