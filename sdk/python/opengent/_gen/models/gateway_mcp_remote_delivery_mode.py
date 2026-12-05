from enum import Enum


class GatewayMcpRemoteDeliveryMode(str, Enum):
    GATEWAY = "gateway"

    def __str__(self) -> str:
        return str(self.value)
