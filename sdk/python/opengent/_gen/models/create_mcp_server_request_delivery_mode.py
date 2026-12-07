from enum import Enum


class CreateMcpServerRequestDeliveryMode(str, Enum):
    DIRECT = "direct"

    def __str__(self) -> str:
        return str(self.value)
