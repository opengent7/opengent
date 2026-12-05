from enum import Enum


class McpRemoteDeliveryMode(str, Enum):
    DIRECT = "direct"
    GATEWAY = "gateway"

    def __str__(self) -> str:
        return str(self.value)
