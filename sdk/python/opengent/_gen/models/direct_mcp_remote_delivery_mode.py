from enum import Enum


class DirectMcpRemoteDeliveryMode(str, Enum):
    DIRECT = "direct"

    def __str__(self) -> str:
        return str(self.value)
