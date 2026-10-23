from enum import Enum


class ModelGatewayModelSyncModelSync(str, Enum):
    OFF = "off"
    ON = "on"

    def __str__(self) -> str:
        return str(self.value)
