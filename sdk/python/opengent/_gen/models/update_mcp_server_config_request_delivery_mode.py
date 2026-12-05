from enum import Enum


class UpdateMcpServerConfigRequestDeliveryMode(str, Enum):
    DIRECT = "direct"

    def __str__(self) -> str:
        return str(self.value)
