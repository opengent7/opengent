from enum import Enum


class ModelGatewayPresetCategory(str, Enum):
    RELAY = "relay"
    VENDOR = "vendor"

    def __str__(self) -> str:
        return str(self.value)
